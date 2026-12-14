// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useState} from 'react';
import {useIntl} from 'react-intl';
import {useStore} from 'react-redux';
import styled from 'styled-components';

import {GlobalState} from '@mattermost/types/store';
import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {getPost} from '@/client';
import {useMarkAgentThreadRead} from '@/hooks/use_agent_thread_read';

import AgentChatThreadView, {isThreadViewerAvailable} from './agent_chat_thread_view';
import type {AgentNewChatLayout} from './agent_new_chat';

type ThreadCheck = 'loading' | 'valid' | 'invalid' | 'error';

export interface AgentValidatedThreadProps {
    channelId: string;
    rootId: string;
    agentName: string;
    layout: AgentNewChatLayout;
    testId?: string;
    onNewChat?: () => void;
    toAll?: () => void;
    onValidated?: (rootId: string | null) => void;
}

// Renders one thread, but only after confirming the root post is a root post in
// this agent's DM channel. Fails closed on mismatch and on lookup errors.
const AgentValidatedThread = ({
    channelId,
    rootId,
    agentName,
    layout,
    testId = 'agent-chat-thread',
    onNewChat,
    toAll,
    onValidated,
}: AgentValidatedThreadProps) => {
    const intl = useIntl();
    const store = useStore<GlobalState>();
    const [check, setCheck] = useState<ThreadCheck>('loading');
    const [fetchedReplyCount, setFetchedReplyCount] = useState(0);

    useEffect(() => {
        let current = true;
        const isRootInChannel = (post: {channel_id: string; root_id?: string}) => post.channel_id === channelId && !post.root_id;

        // After a submit the host has already put the new post in the store.
        const cached = store.getState().entities.posts.posts[rootId];
        setFetchedReplyCount(0);
        if (cached) {
            setCheck(isRootInChannel(cached) ? 'valid' : 'invalid');
        } else {
            setCheck('loading');
            getPost(rootId).then((post) => {
                if (current) {
                    setFetchedReplyCount(post.reply_count ?? 0);
                    setCheck(isRootInChannel(post) ? 'valid' : 'invalid');
                }
            }).catch((error: unknown) => {
                if (current) {
                    console.error('Failed to load agent thread root post:', error); // eslint-disable-line no-console
                    setCheck('error');
                }
            });
        }
        return () => {
            current = false;
        };
    }, [channelId, rootId, store]);

    useEffect(() => {
        onValidated?.(check === 'valid' ? rootId : null);
    }, [check, rootId, onValidated]);

    useMarkAgentThreadRead(rootId, check === 'valid', fetchedReplyCount);

    if (check === 'loading') {
        return (
            <CenteredState>
                <Spinner size='20'/>
            </CenteredState>
        );
    }

    if (check !== 'valid' || !isThreadViewerAvailable) {
        return (
            <CenteredState>
                <EmptyState
                    title={intl.formatMessage({defaultMessage: 'Couldn\'t open this chat'})}
                    description={check === 'invalid' ? intl.formatMessage({defaultMessage: 'This chat doesn\'t belong to this agent, or it no longer exists.'}) : intl.formatMessage({defaultMessage: 'Something went wrong while loading this chat. Please try again later.'})}
                    {...(onNewChat ? {action: {children: intl.formatMessage({defaultMessage: 'Start a new chat'}), onClick: onNewChat}} : {})}
                />
                {toAll && (
                    <Button
                        emphasis='tertiary'
                        size='small'
                        onClick={toAll}
                    >
                        {intl.formatMessage({defaultMessage: 'View all agents'})}
                    </Button>
                )}
            </CenteredState>
        );
    }

    return (
        <AgentChatThreadView
            layout={layout}
            testId={testId}
            rootId={rootId}
            agentName={agentName}
            isThreadView={true}
        />
    );
};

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

export default AgentValidatedThread;
