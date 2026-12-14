// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo, useRef, useState} from 'react';
import {defineMessages, useIntl, type MessageDescriptor} from 'react-intl';
import {useDispatch, useSelector} from 'react-redux';
import styled, {css, keyframes} from 'styled-components';

import {Button} from '@mattermost/compass-ui/components/button';
import {UserAvatar} from '@mattermost/compass-ui/components/user-avatar';

import {createPost, getProfilePictureUrl, renderCustomPrompt} from '@/client';
import type {LLMBot} from '@/bots';
import {AdvancedTextEditor} from '@/mm_webapp';
import {noMotionWhenReduced} from '@/components/llmbot_post/motion';
import {fetchCustomPrompts, fetchPinnedPromptIds} from '@/redux';
import {getCustomPrompts, getPinnedPromptIds, isCustomPromptsLoaded, isPinnedPromptIdsLoaded} from '@/selectors';
import type {CustomPrompt} from '@/types';

import {CHAT_CONTENT_MAX_WIDTH, HOST_COMPOSER_CONTAINER_CLASS, hostComposerInset} from './agent_chat_host_styles';
import InterceptedComposer from './intercepted_composer';
import PinnedSkills from './pinned_skills';

// Greeting pairs for the new-chat state. The titles are the prototype's
// EMPTY_CHAT_TITLES; each subtitle belongs to its title, so both are picked
// together by one index.
const greetingMessages = defineMessages({
    helpTodayTitle: {defaultMessage: 'How can I help today?'},
    helpTodaySubtitle: {defaultMessage: 'Ask a question, draft something, or hand off a task.'},
    getWorkDoneTitle: {defaultMessage: 'Let\'s get some work done'},
    getWorkDoneSubtitle: {defaultMessage: 'Tell me what you\'re working on and we\'ll start there.'},
    tackleTitle: {defaultMessage: 'What should we tackle?'},
    tackleSubtitle: {defaultMessage: 'Pick a project, a problem, or just a rough idea.'},
    readyTitle: {defaultMessage: 'Ready when you are'},
    readySubtitle: {defaultMessage: 'Start with a question or describe what you need.'},
    startTitle: {defaultMessage: 'Where should we start?'},
    startSubtitle: {defaultMessage: 'Describe the goal and we\'ll work through it together.'},
    onYourMindTitle: {defaultMessage: 'Got something on your mind?'},
    onYourMindSubtitle: {defaultMessage: 'Share a thought, a question, or something you\'re stuck on.'},
});

export const NEW_CHAT_GREETINGS: ReadonlyArray<{title: MessageDescriptor; subtitle: MessageDescriptor}> = [
    {title: greetingMessages.helpTodayTitle, subtitle: greetingMessages.helpTodaySubtitle},
    {title: greetingMessages.getWorkDoneTitle, subtitle: greetingMessages.getWorkDoneSubtitle},
    {title: greetingMessages.tackleTitle, subtitle: greetingMessages.tackleSubtitle},
    {title: greetingMessages.readyTitle, subtitle: greetingMessages.readySubtitle},
    {title: greetingMessages.startTitle, subtitle: greetingMessages.startSubtitle},
    {title: greetingMessages.onYourMindTitle, subtitle: greetingMessages.onYourMindSubtitle},
];

// Secondary text emphasis, as in the prototype (0.72 opacity over the text
// color). No compass token covers text emphasis levels.
const SUBTITLE_EMPHASIS = '72%';

// 'page': the product view's centered 800px column.
// 'panel': fills a narrow container (the RHS or an embedded side panel).
export type AgentNewChatLayout = 'page' | 'panel';

export interface AgentNewChatEmptyState {
    title?: string;
    subtitle?: string;
    prompts?: Array<{label: string; prompt: string}>;
}

interface AgentNewChatProps {
    bot: LLMBot;
    channelId: string;
    onCreated: (rootId: string, channelId?: string) => void;
    layout: AgentNewChatLayout;

    // Overrides the host AdvancedTextEditor location. Embedded surfaces pass 'CENTER'
    // even in panel layout so focus and shortcuts do not collide with Mattermost's RHS.
    composerLocation?: 'CENTER' | 'RHS_COMMENT';
    hidePinnedSkills?: boolean;
    emptyState?: AgentNewChatEmptyState;
    onBeforeSend?: (message: string, botId: string) => Promise<{rootId: string; channelId: string} | null>;
}

// What the host composer's afterSubmit receives (actions/views/create_comment.tsx
// SubmitPostReturnType): the created post for a message, nothing for a slash command.
interface HostSubmitResult {
    created?: {id?: string};
}

// The new-chat state: the agent's avatar, a greeting, the pinned skills, and the
// host's message composer (AdvancedTextEditor), centered until the first post
// creates the thread and the reply composer takes the bottom. The pinned skills
// sit just above the field. The whole group fades in and rises. The composer
// posts a root post to the agent's DM, exactly as the Channels DM composer does
// (drafts, uploads, slash commands, AI actions included), and its afterSubmit
// opens the new thread.
const AgentNewChat = ({
    bot,
    channelId,
    onCreated,
    layout,
    composerLocation,
    hidePinnedSkills = false,
    emptyState,
    onBeforeSend,
}: AgentNewChatProps) => {
    const intl = useIntl();
    const dispatch = useDispatch();
    const prompts = useSelector(getCustomPrompts);
    const pinnedIds = useSelector(getPinnedPromptIds);
    const promptsLoaded = useSelector(isCustomPromptsLoaded);
    const pinsLoaded = useSelector(isPinnedPromptIdsLoaded);
    const [runningId, setRunningId] = useState<string | null>(null);
    const [pinnedSkillError, setPinnedSkillError] = useState<string | null>(null);
    const [sendError, setSendError] = useState<string | null>(null);

    // Set synchronously, so two clicks in the same tick (before a re-render disables the buttons)
    // cannot both start a run. runningId is only for the disabled look.
    const inFlight = useRef(false);

    // Whether this chat already has its first message (from the composer or a pinned skill), and whether
    // the view is still showing. A pinned skill that finishes after either must not start a second chat
    // or pull the user away from where they went.
    const firstMessageCreated = useRef(false);
    const mounted = useRef(true);
    useEffect(() => {
        mounted.current = true;
        return () => {
            mounted.current = false;
        };
    }, []);

    // The lists are fetched once and kept fresh by the prompts page and menu, so a new chat only
    // fetches what has not loaded yet (a failed fetch leaves it unloaded, and is not retried here).
    useEffect(() => {
        if (!hidePinnedSkills && !promptsLoaded) {
            dispatch(fetchCustomPrompts() as any);
        }
    }, [dispatch, hidePinnedSkills, promptsLoaded]);

    useEffect(() => {
        if (!hidePinnedSkills && !pinsLoaded) {
            dispatch(fetchPinnedPromptIds() as any);
        }
    }, [dispatch, hidePinnedSkills, pinsLoaded]);

    const pinned = useMemo(() => {
        if (hidePinnedSkills) {
            return [];
        }
        return pinnedIds.
            map((id) => prompts.find((p) => p.id === id)).
            filter((p): p is CustomPrompt => Boolean(p));
    }, [hidePinnedSkills, prompts, pinnedIds]);

    const releaseInFlight = useCallback(() => {
        inFlight.current = false;
        if (mounted.current) {
            setRunningId(null);
        }
    }, []);

    const dispatchFirstMessage = useCallback(async (text: string): Promise<'created' | 'cancelled' | 'failed'> => {
        if (onBeforeSend) {
            const bound = await onBeforeSend(text, bot.id);
            if (!bound) {
                return 'cancelled';
            }
            if (bound.rootId) {
                const chatAlreadyOpened = firstMessageCreated.current || !mounted.current;
                firstMessageCreated.current = true;
                if (!chatAlreadyOpened) {
                    onCreated(bound.rootId, bound.channelId || channelId);
                }
                return 'created';
            }
            return 'failed';
        }

        const created = await createPost({channel_id: channelId, message: text, root_id: ''});
        if (created?.id) {
            const chatAlreadyOpened = firstMessageCreated.current || !mounted.current;
            firstMessageCreated.current = true;
            if (!chatAlreadyOpened) {
                onCreated(created.id);
            }
            return 'created';
        }
        return 'failed';
    }, [onBeforeSend, bot.id, channelId, onCreated]);

    // A pinned skill runs on click, as the old pinned buttons did: it posts the rendered prompt as the
    // chat's first message instead of putting it in the composer to edit.
    const runPinnedSkill = useCallback(async (prompt: CustomPrompt) => {
        if (inFlight.current || firstMessageCreated.current) {
            return;
        }
        inFlight.current = true;
        setRunningId(prompt.id);
        setPinnedSkillError(null);
        setSendError(null);

        try {
            const {rendered} = await renderCustomPrompt(prompt.id, channelId, bot.id);
            if (firstMessageCreated.current || !mounted.current) {
                releaseInFlight();
                return;
            }
            const outcome = await dispatchFirstMessage(rendered);
            if (outcome === 'created') {
                return;
            }
            if (outcome === 'cancelled') {
                releaseInFlight();
                return;
            }
        } catch (e) {
            console.error('Failed to run custom prompt:', e); // eslint-disable-line no-console
        }
        releaseInFlight();
        if (mounted.current) {
            setPinnedSkillError(intl.formatMessage({defaultMessage: 'Couldn\'t run that skill. Please try again.'}));
        }
    }, [channelId, bot.id, dispatchFirstMessage, releaseInFlight, intl]);

    const sendExplicitMessage = useCallback(async (text: string, runKey: string): Promise<boolean> => {
        if (inFlight.current || firstMessageCreated.current) {
            return false;
        }
        inFlight.current = true;
        setRunningId(runKey);
        setPinnedSkillError(null);
        setSendError(null);

        try {
            const outcome = await dispatchFirstMessage(text);
            if (outcome === 'created') {
                return true;
            }
            if (outcome === 'cancelled') {
                releaseInFlight();
                return false;
            }
        } catch (e) {
            console.error('Failed to start agent chat:', e); // eslint-disable-line no-console
        }
        releaseInFlight();
        if (mounted.current) {
            setSendError(intl.formatMessage({defaultMessage: 'Couldn\'t send your message. Please try again.'}));
        }
        return false;
    }, [dispatchFirstMessage, releaseInFlight, intl]);

    const handleInterceptedSend = useCallback((message: string) => (
        sendExplicitMessage(message, 'composer')
    ), [sendExplicitMessage]);

    const afterSubmit = useCallback((result: HostSubmitResult) => {
        if (result?.created?.id) {
            firstMessageCreated.current = true;
            onCreated(result.created.id);
        }
    }, [onCreated]);

    // One index per mount picks title and subtitle together, so they always
    // match and re-renders don't change them.
    const [greeting] = useState(() => NEW_CHAT_GREETINGS[Math.floor(Math.random() * NEW_CHAT_GREETINGS.length)]);
    const hasCustomEmptyState = Boolean(emptyState?.title || emptyState?.subtitle);
    const titleText = emptyState?.title ?? (hasCustomEmptyState ? '' : intl.formatMessage(greeting.title));
    const subtitleText = emptyState?.subtitle ?? (hasCustomEmptyState ? '' : intl.formatMessage(greeting.subtitle));
    const starterPrompts = emptyState?.prompts ?? [];
    const placeholder = intl.formatMessage({defaultMessage: 'Message {name}'}, {name: bot.displayName});
    const effectiveLocation = composerLocation ?? (layout === 'page' ? 'CENTER' : 'RHS_COMMENT');

    return (
        <EmptyChat
            $layout={layout}
            data-testid='agent-chat-new-chat'
        >
            <EmptyIntro>
                <UserAvatar
                    src={getProfilePictureUrl(bot.id, bot.lastIconUpdate)}
                    alt={bot.displayName}
                    name={bot.displayName}
                    size='64'
                />
                <Greeting>
                    {titleText && <EmptyTitle $layout={layout}>{titleText}</EmptyTitle>}
                    {subtitleText && <EmptySubtitle>{subtitleText}</EmptySubtitle>}
                </Greeting>
            </EmptyIntro>
            <ComposerGroup>
                {starterPrompts.length > 0 && (
                    <StarterPromptsGroup
                        role='group'
                        aria-label={intl.formatMessage({defaultMessage: 'Suggested prompts'})}
                        data-testid='agent-chat-starter-prompts'
                    >
                        {starterPrompts.map((item, idx) => (
                            <StarterPromptButton
                                key={`${item.label}-${idx}`} // eslint-disable-line react/no-array-index-key -- labels may not be unique
                                disabled={runningId !== null}
                                onClick={() => sendExplicitMessage(item.prompt, `starter-${idx}`)}
                            >
                                {item.label}
                            </StarterPromptButton>
                        ))}
                    </StarterPromptsGroup>
                )}
                {pinned.length > 0 && (
                    <PinnedSkills
                        prompts={pinned}
                        disabled={runningId !== null}
                        error={pinnedSkillError}
                        onPick={runPinnedSkill}
                    />
                )}
                {sendError && <SendError role='alert'>{sendError}</SendError>}
                {onBeforeSend ? (
                    <InterceptedComposer
                        placeholder={placeholder}
                        disabled={runningId !== null}
                        onSend={handleInterceptedSend}
                    />
                ) : AdvancedTextEditor && (
                    <Composer
                        className={HOST_COMPOSER_CONTAINER_CLASS}
                        data-testid='agent-chat-new-composer'

                        // The host composer has no disabled prop. While a pinned skill renders and posts, the
                        // composer cannot be typed in or submitted, so the two cannot both create the first post.
                        inert={runningId !== null}
                        $busy={runningId !== null}
                    >
                        {/* In the RHS, RHS_COMMENT makes the host treat it as the RHS composer (focus, ids, suggestion list). */}
                        <AdvancedTextEditor
                            location={effectiveLocation}
                            channelId={channelId}
                            rootId=''
                            placeholder={placeholder}
                            afterSubmit={afterSubmit}

                            // Host agent mode: hide channel chrome for this composer only.
                            // Older servers ignore the prop.
                            agentMode={true}
                        />
                    </Composer>
                )}
            </ComposerGroup>
        </EmptyChat>
    );
};

const pageLayout = css`
    max-width: ${CHAT_CONTENT_MAX_WIDTH};
    margin-inline: auto;
    padding: var(--spacing-xxxxl);

    /* Sit slightly above true center, as in the prototype. */
    --empty-chat-lift: calc(var(--spacing-xxxxxl) + var(--spacing-l) + var(--spacing-xxl));

    /* Room between the greeting and the prompts-plus-field, which stay close to each other. */
    --intro-gap: var(--spacing-xxxxl);
`;

// The RHS is short as well as narrow, so the lift and the gap under the greeting are smaller.
// 24px padding on all sides.
const panelLayout = css`
    padding: var(--spacing-xxl);
    --empty-chat-lift: calc(2 * var(--spacing-xxl));
    --intro-gap: var(--spacing-xxxl);
`;

// The group fades in and rises 24px into its lifted position. The element's own transform holds
// the end state, so the animation only fills backwards.
const emptyChatEnter = keyframes`
    from {
        opacity: 0;
        transform: translateY(calc(var(--spacing-xxl) - var(--empty-chat-lift)));
    }

    to {
        opacity: 1;
        transform: translateY(calc(-1 * var(--empty-chat-lift)));
    }
`;

const EmptyChat = styled.div<{$layout: AgentNewChatLayout}>`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    width: 100%;
    min-height: 0;

    ${({$layout}) => ($layout === 'page' ? pageLayout : panelLayout)}
    transform: translateY(calc(-1 * var(--empty-chat-lift)));
    animation: ${emptyChatEnter} var(--duration-moderate) var(--ease-entrance) backwards;

    ${noMotionWhenReduced}
`;

const EmptyIntro = styled.div`
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--spacing-m);
    width: 100%;
    text-align: center;
`;

// The pinned skills and the field, close together, with the greeting's gap above them.
const ComposerGroup = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
    width: 100%;
    margin-top: var(--intro-gap);
`;

const StarterPromptsGroup = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: var(--spacing-xs);
    width: 100%;
`;

const StarterPromptButton = styled(Button).attrs({emphasis: 'dim', size: 'x-small', compact: true})`
    && {
        background: rgba(var(--center-channel-color-rgb), 0.04);
    }
`;

const SendError = styled.p`
    margin: 0;
    font-size: var(--font-size-75);
    line-height: var(--line-height-75);
    color: var(--error-text);
    text-align: center;
`;

// The host composer fills the column; the column's own padding is its inset, so the host's is
// removed. The host adds 12px above an RHS composer, which would split the skills from the field.
const Composer = styled.div<{$busy: boolean}>`
    && {
        width: 100%;
    }

    && .AdvancedTextEditor {
        padding-top: 0;
    }

    opacity: ${({$busy}) => ($busy ? 0.56 : 1)};
    transition: opacity var(--duration-quick) var(--ease-transition);

    ${hostComposerInset('0')}
`;

const Greeting = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
`;

// The product view's title is larger (36px); the narrow RHS keeps the smaller one.
const EmptyTitle = styled.h2<{$layout: AgentNewChatLayout}>`
    margin: 0;
    font-family: var(--font-family-heading);
    font-size: ${({$layout}) => ($layout === 'page' ? 'var(--font-size-900)' : 'var(--font-size-600)')};
    font-weight: var(--font-weight-semibold);
    line-height: ${({$layout}) => ($layout === 'page' ? 'var(--line-height-900)' : 'var(--line-height-600)')};
    letter-spacing: ${({$layout}) => ($layout === 'page' ? '-0.015em' : 'normal')};
    color: var(--center-channel-color);
`;

const EmptySubtitle = styled.p`
    margin: 0;
    font-family: var(--font-family-body);
    font-size: var(--font-size-100);
    font-weight: var(--font-weight-regular);
    line-height: var(--line-height-200);
    color: color-mix(in srgb, var(--center-channel-color) ${SUBTITLE_EMPHASIS}, transparent);
`;

export default AgentNewChat;
