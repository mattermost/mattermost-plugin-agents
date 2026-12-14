// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo, useRef, useState} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';

import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import type {EmbeddedAgentChatProps} from '@/agents_embed';
import {useBotlist, type LLMBot} from '@/bots';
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
// hosts (e.g. Weave). Avoids AgentDMChannelView's channel-route and global RHS
// side effects, and uses CENTER composer location so focus and keyboard
// shortcuts do not collide with Mattermost's RHS.
const EmbeddedAgentChat = ({
    botId,
    rootId,
    layout,
    chrome,
    emptyState,
    onBotChange,
    onThreadCreated,
    onGeneratingChange,
    onBeforeSend,
}: EmbeddedAgentChatProps) => {
    const intl = useIntl();
    const {bots} = useBotlist();
    const bot = useMemo(() => bots?.find((b) => b.id === botId) ?? null, [bots, botId]);
    const dm = useAgentDMChannel(bot);
    const refreshThreads = useRefreshAgentThreads();
    const [validThread, setValidThread] = useState<{botId: string; rootId: string} | null>(null);

    useEffect(() => {
        setValidThread(null);
    }, [botId, rootId]);

    const handleValidated = useCallback((validatedRootId: string | null) => {
        setValidThread(validatedRootId ? {botId, rootId: validatedRootId} : null);
    }, [botId]);

    const onGeneratingChangeRef = useRef(onGeneratingChange);
    onGeneratingChangeRef.current = onGeneratingChange;
    const generating = useIsThreadGenerating(rootId ?? '');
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

    const handleCreated = useCallback((newRootId: string, createdChannelId?: string) => {
        refreshThreads();
        onThreadCreated?.({
            rootId: newRootId,
            channelId: createdChannelId || dm.channelId,
            botId,
        });
    }, [refreshThreads, onThreadCreated, dm.channelId, botId]);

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
    } else if (dm.status === 'loading') {
        body = <ChatSetupStatus/>;
    } else if (rootId) {
        body = (
            // eslint-disable-next-line agents/no-static-element-interactions -- keyboard/focus isolation boundary, not an interactive control
            <ThreadIsolationBoundary
                data-testid='embedded-agent-chat-thread-boundary'
                onKeyDown={isolateThreadKeyboard}
                onKeyUp={isolateThreadKeyboard}
                onFocus={isolateThreadFocus}
            >
                <AgentValidatedThread
                    key={`${botId}:${rootId}`}
                    layout={layout}
                    channelId={dm.channelId}
                    rootId={rootId}
                    agentName={bot.displayName}
                    onValidated={handleValidated}
                />
            </ThreadIsolationBoundary>
        );
    } else {
        body = (
            <AgentNewChat
                key={bot.id}
                layout={layout}
                composerLocation='CENTER'
                bot={bot}
                channelId={dm.channelId}
                hidePinnedSkills={chrome?.hidePinnedSkills}
                emptyState={emptyState}
                onBeforeSend={onBeforeSend}
                onCreated={handleCreated}
            />
        );
    }

    const validatedRootId = (
        dm.status === 'ready' &&
        rootId &&
        validThread?.botId === botId &&
        validThread.rootId === rootId
    ) ? rootId : '';

    return (
        <ChatPane
            data-testid='embedded-agent-chat'
            aria-label={intl.formatMessage({defaultMessage: 'Chat with {name}'}, {name: bot.displayName})}
        >
            {!chrome?.hideTitleBar && (
                <AgentChatTitleBar
                    surface='page'
                    heading={layout === 'page'}
                    bot={bot}
                    rootId={validatedRootId}
                    inThread={Boolean(rootId)}
                    bots={bots}
                    {...(onBotChange ? {onSwitchAgent: handleSwitchAgent} : {})}
                />
            )}
            <AgentChatDropZone
                testId='embedded-agent-chat-file-drop-zone'
                overlayType='center'
            >
                {body}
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
