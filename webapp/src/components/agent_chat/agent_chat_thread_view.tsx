// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useMemo, useRef} from 'react';
import {useIntl} from 'react-intl';
import styled, {keyframes} from 'styled-components';

import {ThreadViewer as UnstyledThreadViewer} from '@/mm_webapp';
import {noMotionWhenReduced} from '@/components/llmbot_post/motion';

import JumpToLatest from './jump_to_latest';
import {useIsThreadGenerating, useThreadStopState} from './use_thread_generating';
import {useThreadProfiles} from './use_thread_profiles';
import {useThreadScroll} from './use_thread_scroll';
import {AGENT_CHAT_SURFACE, AgentChatSurfaceContext} from './agent_chat_surface_context';
import {CHAT_CONTENT_MAX_WIDTH, hostThreadChatStyles} from './agent_chat_host_styles';
import type {AgentNewChatLayout} from './agent_new_chat';

interface AgentChatThreadViewProps {
    rootId: string;
    agentName: string;

    // 'page': the product view's centered 800px column. 'panel': fills the RHS.
    layout: AgentNewChatLayout;

    // Passed through to the host ThreadViewer.
    isThreadView: boolean;
    testId?: string;
    viewerTestId?: string;
}

// The host renders a post's time as a permalink to the post, which in a chat only reloads the view
// the user is in. Its tooltip (the full date) stays; the click does nothing.
const TIME_PERMALINK_SELECTOR = 'a.post__permalink';
const blockTimePermalink = (e: React.MouseEvent) => {
    if ((e.target as Element).closest?.(TIME_PERMALINK_SELECTOR)) {
        e.preventDefault();
        e.stopPropagation();
    }
};

export const isThreadViewerAvailable = Boolean(UnstyledThreadViewer);

// One agent thread as a chat: the host ThreadViewer renders the posts (as
// bubbles, through hostThreadChatStyles) and its own reply composer under
// them, placed in the chat's column.
const AgentChatThreadView = ({rootId, agentName, layout, isThreadView, testId, viewerTestId}: AgentChatThreadViewProps) => {
    const intl = useIntl();
    const viewerRef = useRef<HTMLDivElement>(null);
    const {scrolledUp, scrollToBottom, bottomInset} = useThreadScroll(viewerRef);
    const generating = useIsThreadGenerating(rootId);
    const {canStop, stop, failed: stopFailed} = useThreadStopState(rootId);

    // Posts drop their own Stop only while the composer actually offers one: after a reload or
    // reconnect mid-stream nothing is tracked as generating yet, and the post's Stop is then the
    // only one. (While a stop is in flight, LLMBotPost already hides its Stop via isStopping.)
    const composerStop = Boolean(window.WebappUtils?.editor?.supportsAgentComposerStop) && canStop;
    const surface = useMemo(() => ({...AGENT_CHAT_SURFACE, composerStop}), [composerStop]);

    // The host reply composer's @mention list needs the posters' profiles.
    useThreadProfiles(rootId);

    if (!ThreadViewer) {
        return null;
    }

    return (
        <AgentChatSurfaceContext.Provider value={surface}>
            <ThreadPane
                $layout={layout}
                data-testid={testId}
            >
                <ViewerArea
                    ref={viewerRef}
                    onClickCapture={blockTimePermalink}
                >
                    <ThreadViewer
                        data-testid={viewerTestId}
                        rootPostId={rootId}
                        isThreadView={isThreadView}
                        useRelativeTimestamp={false}
                        inputPlaceholder={agentName ? intl.formatMessage({defaultMessage: 'Reply to {name}'}, {name: agentName}) : intl.formatMessage({defaultMessage: 'Reply…'})}

                        // Host agent mode, forwarded to the reply composer. Older servers ignore these props.
                        agentMode={true}
                        {...(canStop ? {onStop: stop} : {})}
                    />
                    {stopFailed && (
                        <StopError
                            role='alert'
                            $bottomInset={bottomInset}
                            $scrolledUp={scrolledUp}
                            data-testid='stop-generating-error'
                        >
                            {intl.formatMessage({defaultMessage: 'Could not stop the response. Try again.'})}
                        </StopError>
                    )}
                    <JumpToLatest
                        visible={scrolledUp}
                        responding={generating}
                        agentName={agentName}
                        bottomInset={bottomInset}
                        onClick={scrollToBottom}
                    />
                </ViewerArea>
            </ThreadPane>
        </AgentChatSurfaceContext.Provider>
    );
};

const fadeIn = keyframes`
    from { opacity: 0; }
    to { opacity: 1; }
`;

const ThreadViewer = UnstyledThreadViewer && styled(UnstyledThreadViewer)`
    height: 100%;
`;

const StopError = styled.div<{$bottomInset: number; $scrolledUp: boolean}>`
    position: absolute;
    z-index: 10;
    right: var(--spacing-m);
    bottom: calc(${({$bottomInset}) => $bottomInset}px + ${({$scrolledUp}) => ($scrolledUp ? '56px' : 'var(--spacing-m)')});
    padding: var(--spacing-xs) var(--spacing-s);
    border-radius: var(--radius-s);
    background: var(--error-text);
    color: var(--button-color);
    font-size: var(--font-size-75);
`;

const ThreadPane = styled.div<{$layout: AgentNewChatLayout}>`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-height: 0;
    overflow: hidden;
    animation: ${fadeIn} var(--duration-moderate) var(--ease-entrance);

    ${noMotionWhenReduced}

    ${({$layout}) => hostThreadChatStyles($layout === 'page' ? {columnMaxWidth: CHAT_CONTENT_MAX_WIDTH} : {})}
`;

// Definite height, no own scroll: the host ThreadViewer brings its own scroller, and its reply
// composer under it.
const ViewerArea = styled.div`
    position: relative;
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-height: 0;
`;

export default AgentChatThreadView;
