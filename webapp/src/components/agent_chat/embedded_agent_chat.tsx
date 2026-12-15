// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useRef, useState} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';

import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {
    AGENTS_EMBED_CONTEXT_PROP,
    toEmbedContextProp,
    type EmbeddedAgentChatProps,
} from '@/agents_embed';
import {useBotlist, type LLMBot} from '@/bots';
import {createPost} from '@/client';
import AgentChatTitleBar from '@/components/agents/agent_chat_title_bar';
import {useAgentDMChannel} from '@/components/agents/use_agent_dm_channel';
import {useRefreshAgentThreads} from '@/hooks/use_agent_threads';

import AgentChatDropZone from './agent_chat_drop_zone';
import AgentNewChat from './agent_new_chat';
import AgentValidatedThread from './agent_validated_thread';
import ChatSetupStatus from './chat_setup_status';
import {useIsThreadGenerating} from './use_thread_generating';

const isEditableTarget = (target: EventTarget | null): boolean => {
    if (!(target instanceof HTMLElement)) {
        return false;
    }
    const tag = target.tagName;
    return tag === 'TEXTAREA' || tag === 'INPUT' || target.isContentEditable;
};

const isolateThreadKeyboard = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape' && !isEditableTarget(e.target)) {
        return;
    }
    e.stopPropagation();
};

const isolateThreadFocus = (e: React.FocusEvent) => {
    e.stopPropagation();
};

// Embeddable Agents chat surface extracted from AgentChatPage for cross-plugin
// hosts (e.g. Weave, Playbooks). Avoids AgentDMChannelView's channel-route and
// global RHS side effects, and uses CENTER composer location so focus and
// keyboard shortcuts do not collide with Mattermost's RHS.
const EmbeddedAgentChat = (props: EmbeddedAgentChatProps) => {
    const {context, botId, rootId} = props;
    const {bots, activeBot} = useBotlist();
    const bot = botId ? bots?.find((b) => b.id === botId) ?? null : activeBot;
    const session = JSON.stringify([context?.pluginId, context?.resourceType, context?.resourceId, bot?.id, rootId || '']);
    const initialMessageSentRef = useRef(Boolean(rootId));
    return (
        <ChatSession
            key={session}
            {...props}
            bots={bots}
            bot={bot}
            initialMessageSentRef={initialMessageSentRef}
        />
    );
};

interface ChatSessionProps extends EmbeddedAgentChatProps {
    bots: LLMBot[] | null;
    bot: LLMBot | null;
    initialMessageSentRef: React.RefObject<boolean>;
}

const ChatSession = ({
    layout,
    bots,
    bot,
    initialMessageSentRef,
    rootId,
    context,
    initialMessage,
    chrome,
    emptyState,
    onThreadCreated,
    onGeneratingChange,
    onBotChange,
}: ChatSessionProps) => {
    const intl = useIntl();
    const resolvedBotId = bot?.id ?? '';
    const dm = useAgentDMChannel(bot);
    const refreshThreads = useRefreshAgentThreads();
    const [validRootId, setValidRootId] = useState<string | null>(null);
    const [effectiveRootId, setEffectiveRootId] = useState(rootId || '');
    const [sendingInitialMessage, setSendingInitialMessage] = useState(false);
    const [initialSendError, setInitialSendError] = useState<string | null>(null);

    const mountedRef = useRef(true);
    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    const onGeneratingChangeRef = useRef(onGeneratingChange);
    onGeneratingChangeRef.current = onGeneratingChange;
    const generating = useIsThreadGenerating(effectiveRootId ?? '');
    const generatingRef = useRef(generating);
    generatingRef.current = generating;

    useEffect(() => {
        onGeneratingChangeRef.current?.(generating);
    }, [generating]);

    useEffect(() => () => {
        if (generatingRef.current) {
            onGeneratingChangeRef.current?.(false);
        }
    }, []);

    const handleSwitchAgent = useCallback((other: LLMBot) => {
        onBotChange?.(other.id);
    }, [onBotChange]);

    const handleCreated = useCallback((newRootId: string) => {
        if (!mountedRef.current) {
            return;
        }
        setEffectiveRootId(newRootId);
        refreshThreads();
        onThreadCreated?.({
            rootId: newRootId,
            channelId: dm.channelId,
            botId: resolvedBotId,
        });
    }, [refreshThreads, dm.channelId, resolvedBotId, onThreadCreated]);

    // Send initialMessage at most once per component instance when no rootId is set.
    useEffect(() => {
        if (
            initialMessageSentRef.current ||
            !initialMessage?.trim() ||
            effectiveRootId ||
            !bot ||
            dm.status !== 'ready' ||
            !dm.channelId
        ) {
            return;
        }
        initialMessageSentRef.current = true;
        setSendingInitialMessage(true);
        setInitialSendError(null);

        const postPayload: Record<string, unknown> = {
            channel_id: dm.channelId,
            message: initialMessage,
            root_id: '',
        };
        if (context) {
            postPayload.props = {
                [AGENTS_EMBED_CONTEXT_PROP]: toEmbedContextProp(context),
            };
        }

        createPost(postPayload).then((created) => {
            if (!mountedRef.current) {
                return;
            }
            setSendingInitialMessage(false);
            if (created?.id) {
                handleCreated(created.id);
            } else {
                setInitialSendError(intl.formatMessage({defaultMessage: 'Couldn\'t send your message. Please try again.'}));
            }
        }).catch((error: unknown) => {
            console.error('Failed to send initial agent chat message:', error); // eslint-disable-line no-console
            if (mountedRef.current) {
                setSendingInitialMessage(false);
                setInitialSendError(intl.formatMessage({defaultMessage: 'Couldn\'t send your message. Please try again.'}));
            }
        });
    }, [initialMessageSentRef, initialMessage, effectiveRootId, bot, dm.status, dm.channelId, context, handleCreated, intl]);

    if (!bots) {
        return (
            <CenteredState>
                <Spinner size='20'/>
            </CenteredState>
        );
    }

    if (!bot) {
        return (
            <CenteredState>
                <EmptyState
                    title={intl.formatMessage({defaultMessage: 'This agent isn\'t available'})}
                    description={intl.formatMessage({defaultMessage: 'It may have been removed, or you may not have access to it.'})}
                />
            </CenteredState>
        );
    }

    let body: React.ReactNode;
    if (dm.status === 'error') {
        body = (
            <CenteredState>
                <EmptyState
                    title={intl.formatMessage({defaultMessage: 'Couldn\'t open this chat'})}
                    description={intl.formatMessage({defaultMessage: 'Something went wrong while setting up the chat. Please try again later.'})}
                />
            </CenteredState>
        );
    } else if (dm.status === 'loading' || sendingInitialMessage) {
        body = <ChatSetupStatus/>;
    } else if (effectiveRootId) {
        body = (
            <AgentValidatedThread
                key={`${resolvedBotId}:${effectiveRootId}`}
                layout={layout}
                channelId={dm.channelId}
                rootId={effectiveRootId}
                agentName={bot.displayName}
                onValidated={setValidRootId}
            />
        );
    } else {
        body = (
            <AgentNewChat
                key={bot.id}
                layout={layout}
                composerLocation='CENTER'
                bot={bot}
                channelId={dm.channelId}
                emptyState={emptyState}
                context={context}
                initialError={initialSendError}
                onCreated={handleCreated}
            />
        );
    }

    const validatedRootId = dm.status === 'ready' && validRootId === effectiveRootId ? effectiveRootId : '';

    return (
        <ChatPane
            data-testid='embedded-agent-chat'
            aria-label={intl.formatMessage({defaultMessage: 'Chat with {name}'}, {name: bot.displayName})}
        >
            {!chrome?.hideTitleBar && (
                <AgentChatTitleBar
                    surface='embed'
                    heading={layout === 'page'}
                    bot={bot}
                    rootId={validatedRootId}
                    inThread={Boolean(effectiveRootId)}
                    bots={bots}
                    {...(onBotChange ? {onSwitchAgent: handleSwitchAgent} : {})}
                />
            )}
            <AgentChatDropZone
                testId='embedded-agent-chat-file-drop-zone'
                overlayType='center'
            >
                {/* eslint-disable-next-line agents/no-static-element-interactions -- isolate both composers from host shortcuts */}
                <ThreadIsolationBoundary
                    data-testid='embedded-agent-chat-thread-boundary'
                    onKeyDown={isolateThreadKeyboard}
                    onKeyUp={isolateThreadKeyboard}
                    onFocus={isolateThreadFocus}
                >
                    {body}
                </ThreadIsolationBoundary>
            </AgentChatDropZone>
        </ChatPane>
    );
};

// Definite height, no own scroll: the host ThreadViewer brings its own scroller.
const ChatPane = styled.section`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    overflow: hidden;
    color: var(--center-channel-color);
    background: var(--center-channel-bg);
`;

const ThreadIsolationBoundary = styled.div`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    overflow: hidden;
`;

const CenteredState = styled.div`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: var(--spacing-s);
    min-height: 0;
    padding: var(--spacing-xxxxl);
`;

export default EmbeddedAgentChat;
