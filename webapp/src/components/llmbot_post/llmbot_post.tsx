// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';
import styled from 'styled-components';

import {GlobalState} from '@mattermost/types/store';

import {CancelIcon} from '@mattermost/compass-icons/components';

import {ErrorMessage} from '@mattermost/compass-ui/components/error-message';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';

import {doPostbackSummary, doRegenerate, doWaitCancel, doWaitCheckNow} from '@/client';
import {useIsLicensedFor} from '@/license';
import {isGenerativeUIEnabledForBot} from '@/selectors';
import {PluginWebSocketMessage} from '@/types';
import {useSelectNotAIPost} from '@/hooks';
import {useConversation, invalidateConversation} from '@/hooks/use_conversation';
import {PostMessagePreview} from '@/mm_webapp';
import {LLMBot} from '@/bots';
import manifest from '@/manifest';

import {isValidId} from '@/utils/ids';
import {displayNameFor, selectTeammateNameDisplay} from '@/utils/teammate_name';

import {ServerToolUse} from '@/types/conversation';

import {GenerativeUIActionsContext} from '../generative_ui/actions';
import {splitGenerativeUI} from '../generative_ui/split_message';
import {useGenerativeUIPostActions} from '../generative_ui/use_post_actions';
import HTMLArtifacts from '../html_artifacts/html_artifacts';
import {needsViewerDecision, selectDecisionToolCalls} from '../tool_decisions';
import {ToolApprovalStage, ToolCall, ToolCallPhase, ToolCallStatus} from '../tool_types';
import {Annotation} from '../citations/types';
import {AgentChatSurfaceContext} from '../agent_chat/agent_chat_surface_context';
import {clearPostStopState, stopGeneratingPost, useIsPostStopping} from '../agent_chat/use_thread_generating';

import {
    Round,
    buildRoundsFromTurns,
    computeRenderedRounds,
    deriveApprovalStageForPost,
    markUnfinishedToolsInterrupted,
} from './turn_content_utils';
import {deriveActivity} from './activity_items';
import {ControlsBarComponent} from './controls_bar';
import {getCopyableText} from './copyable_text';
import {extractPermalinkData} from './permalink_data';
import {FoldingText, useFoldingText} from './folding_text';
import {RoundView} from './round_view';
import {ThinkingDots} from './thinking_dots';
import ToolActivityDisplay from './tool_activity_display';
import {WaitStatusFooter, WaitToolContext} from './wait_status';
import {prefersReducedMotion} from './motion';
import {useSmoothText} from './use_smooth_text';

// Sentinel id for the in-progress streaming round; persisted rounds use turn ids.
const LIVE_ROUND_ID = 'live';

export type AgentProgressPhase =
    'checking_mcp' |
    'loading_conversation' |
    'preparing_request' |
    'connecting_provider';

export interface PostUpdateWebsocketMessage {
    post_id: string
    next?: string
    control?: string
    progress_phase?: AgentProgressPhase
    progress_seq?: number
    tool_call?: string
    tool_call_phase?: ToolCallPhase
    reasoning?: string
    annotations?: string
    server_tool?: string
}

const progressPhaseSequence: Record<string, number> = {
    checking_mcp: 1,
    loading_conversation: 2,
    preparing_request: 3,
    connecting_provider: 4,
};

interface LLMBotPostProps {
    post: any;
    websocketRegister?: (postID: string, listenerID: string, handler: (msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => void) => void;
    websocketUnregister?: (postID: string, listenerID: string) => void;
}

// With no websocket event for this long, a generation the component believes
// is running is treated as stalled (e.g. the server restarted mid-stream).
export const STALE_STREAM_TIMEOUT_MS = 60000;

type InterruptReason = 'shutdown' | 'lost';

function parseInterruptReason(value: unknown): InterruptReason | null {
    return value === 'shutdown' || value === 'lost' ? value : null;
}

export const LLMBotPost = (props: LLMBotPostProps) => {
    const intl = useIntl();
    const selectPost = useSelectNotAIPost();

    // Anti-impersonation: plugin props are trusted only on posts authored by a
    // known agent bot, since any user can set props on their own posts.
    const authorIsAgentBot = useSelector<GlobalState & Record<string, unknown>, boolean>((state) => {
        const pluginState = state['plugins-' + manifest.id] as {bots?: LLMBot[] | null} | undefined;
        const bots = pluginState?.bots;
        return Boolean(bots?.some((bot) => bot.id === props.post.user_id));
    });

    // Post props are free-form JSON; a conversation_id that is not a
    // well-formed id is treated as absent so no request is built from it and
    // the component falls back to its no-conversation rendering path.
    const rawConversationId: unknown = props.post.props?.conversation_id;
    const conversationId: string | undefined = authorIsAgentBot && isValidId(rawConversationId) ? rawConversationId : undefined; // eslint-disable-line no-undefined
    const {conversation, loading: conversationLoading, error: conversationError} = useConversation(conversationId);

    // Invalidation empties the cache until the refetch lands. Who the requester
    // is does not change, so keep answering from the last copy meanwhile.
    const lastConversationRef = useRef(conversation);
    if (conversation) {
        lastConversationRef.current = conversation;
    }
    const knownConversation = conversation ?? (lastConversationRef.current?.id === conversationId ? lastConversationRef.current : null);

    const currentUserId = useSelector<GlobalState, string>((state) => state.entities.users.currentUserId);
    const requesterIsCurrentUser = Boolean(knownConversation && knownConversation.user_id === currentUserId);

    const channel = useSelector<GlobalState, {type?: string} | undefined>(
        (state) => state.entities.channels.channels[props.post.channel_id],
    );
    const isDM = channel?.type === 'D';
    const allowGenerativeUI = useSelector((state: GlobalState) => isGenerativeUIEnabledForBot(state, props.post.user_id));
    const rootPost = useSelector<GlobalState, any>((state) => state.entities.posts.posts[props.post.root_id]);

    const interruptReason = authorIsAgentBot ? parseInterruptReason(props.post.props?.llm_interrupted) : null;

    const [message, setMessage] = useState(props.post.message);
    const [generatingState, setGenerating] = useState(false);
    const [streamEventCount, setStreamEventCount] = useState(0);
    const [streamStale, setStreamStale] = useState(false);
    const [toolCalls, setToolCalls] = useState<ToolCall[]>([]);
    const [annotations, setAnnotations] = useState<Annotation[]>([]);
    const [serverTools, setServerTools] = useState<ServerToolUse[]>([]);
    const [precontent, setPrecontent] = useState(props.post.message === '');
    const [progressPhase, setProgressPhase] = useState<AgentProgressPhase | null>(null);
    const [error, setError] = useState('');
    const progressSequenceRef = useRef(0);
    const progressCompleteRef = useRef(props.post.message !== '');
    const reasoningSeenRef = useRef(false);

    // Stopping state is shared with the host composer's Stop button via use_thread_generating.
    // Needs a ref because of the useEffect closure.
    const isStopping = useIsPostStopping(props.post.id);
    const stoppedRef = useRef(isStopping);
    stoppedRef.current = isStopping;

    const [reasoningSummary, setReasoningSummary] = useState('');
    const [isReasoningLoading, setIsReasoningLoading] = useState(false);

    const {isAgentChat, composerStop} = useContext(AgentChatSurfaceContext);

    const [expandedReasoning, setExpandedReasoning] = useState<Record<string, boolean>>({});

    const [activityExpanded, setActivityExpanded] = useState(false);

    // Rounds completed during this stream, before turns land via refetch.
    const [liveRounds, setLiveRounds] = useState<Round[]>([]);

    const [pendingRefetch, setPendingRefetch] = useState(false);

    // Stop and cancel arrive before the server finalizes the turn and sends
    // end; until then the live round is newer than any cached snapshot.
    const [awaitingEnd, setAwaitingEnd] = useState(false);

    // Suppresses persistedRounds while regenerating so the prior generation
    // doesn't render alongside the new stream.
    const [regenerating, setRegenerating] = useState(false);
    const regeneratingRef = useRef(regenerating);
    regeneratingRef.current = regenerating;

    // The server cleared llm_interrupted only once a new generation starts, so
    // a local regenerate hides the notice right away.
    const interrupted = interruptReason !== null && !regenerating;

    // An interrupted post is not generating, whatever the local stream state says.
    const generating = generatingState && !interrupted;

    // Streamed text is revealed at a steady pace where the surface asks for
    // it. A stop, cancel or error shows what arrived at once.
    const [revealCut, setRevealCut] = useState(false);
    const smoothReveal = isAgentChat && !prefersReducedMotion();
    const revealed = useSmoothText(message, {
        enabled: smoothReveal,
        streaming: generating && !isStopping,
        flushImmediately: revealCut || isStopping || error !== '',
    });
    const shownMessage = revealed.text;

    // A settled turn means the end was missed (e.g. a dropped socket); the
    // persisted turn is then authoritative.
    const postTurns = conversation?.turns.filter((turn) => turn.post_id === props.post.id) ?? [];
    const postTurnSettled = postTurns.length > 0 && postTurns.every((turn) => turn.status !== 'streaming');
    const liveStreamOpen = generating || ((awaitingEnd || isStopping) && !postTurnSettled);

    // Lets the WebSocket handler snapshot the live round without re-subscribing.
    const liveRef = useRef({message, toolCalls, reasoningSummary, annotations, serverTools});
    liveRef.current = {message, toolCalls, reasoningSummary, annotations, serverTools};

    // Snapshots are cumulative; assignedActivityIds is global, roundActivityIds is the current round.
    const assignedActivityIds = useRef<Set<string>>(new Set());
    const roundActivityIds = useRef<Set<string>>(new Set());

    // The `next` payload is cumulative since the server's last builder reset (a
    // resolved tool_call), NOT since the last live round split. Track how much
    // of it is already frozen into liveRounds so only the remainder renders.
    const frozenTextLenRef = useRef(0);

    const resetActivityTracking = () => {
        assignedActivityIds.current = new Set();
        roundActivityIds.current = new Set();
        frozenTextLenRef.current = 0;
    };

    // Sync message from post.message changes (e.g. after post update). While a
    // live stream is running, periodic heartbeat flushes edit the post with a
    // snapshot that lags the websocket text, so don't let them rewind it.
    useEffect(() => {
        if (generating) {
            return;
        }
        if (props.post.message !== '' && props.post.message !== message) {
            progressCompleteRef.current = true;
            setProgressPhase(null);
            setMessage(props.post.message);
            setPrecontent(false);
        }
    }, [props.post.message]);

    const persistedRounds: Round[] = useMemo(() => {
        if (!conversation) {
            return [];
        }

        // A still-streaming turn is shown from its persisted snapshot until live
        // events resume; then the live round replaces it.
        return buildRoundsFromTurns(conversation, props.post.id, {includeStreaming: !liveStreamOpen});
    }, [conversation, props.post.id, liveStreamOpen]);

    // Keep prior rounds visible during the refetch window after invalidate.
    const lastPersistedRef = useRef<Round[]>([]);
    useEffect(() => {
        if (conversation) {
            lastPersistedRef.current = persistedRounds;
        }
    }, [conversation, persistedRounds]);
    const stablePersisted = conversation ? persistedRounds : lastPersistedRef.current;

    // Once the refetch lands, clear local state for completed rounds so we
    // don't double-render. useLayoutEffect prevents a duplicated frame.
    useLayoutEffect(() => {
        if (!pendingRefetch || !conversation) {
            return;
        }

        setLiveRounds((prev: Round[]) => (prev.length === 0 ? prev : []));
        setToolCalls((prev: ToolCall[]) => (prev.length === 0 ? prev : []));
        setAnnotations((prev: Annotation[]) => (prev.length === 0 ? prev : []));
        setServerTools((prev: ServerToolUse[]) => (prev.length === 0 ? prev : []));
        setMessage((prev: string) => (prev === '' ? prev : ''));
        setReasoningSummary((prev: string) => (prev === '' ? prev : ''));
        setIsReasoningLoading(false);
        regeneratingRef.current = false;
        setRegenerating(false);
        setPendingRefetch(false);
        resetActivityTracking();
    }, [conversation, pendingRefetch]);

    useEffect(() => {
        if (!props.websocketRegister || !props.websocketUnregister) {
            return undefined; // eslint-disable-line no-undefined
        }

        const listenerID = Math.random().toString(36).substring(7);

        props.websocketRegister(props.post.id, listenerID, (msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => {
            const data = msg.data;

            if (data.post_id !== props.post.id) {
                return;
            }

            setStreamEventCount((count) => count + 1);

            if (data.control === 'progress') {
                const phase = data.progress_phase;
                if (!phase || progressCompleteRef.current) {
                    return;
                }
                const expectedSequence = progressPhaseSequence[phase];
                if (typeof expectedSequence !== 'number' || data.progress_seq !== expectedSequence || expectedSequence <= progressSequenceRef.current) {
                    return;
                }
                progressSequenceRef.current = expectedSequence;
                setProgressPhase(phase);
                return;
            }

            if (data.control === 'reasoning_summary' && data.reasoning) {
                if (stoppedRef.current) {
                    return;
                }
                progressCompleteRef.current = true;
                reasoningSeenRef.current = true;
                setProgressPhase(null);
                setGenerating(true);

                // RoundView renders reasoning before activity or text, so split
                // when either slot is already filled — the same rule
                // splitTurnIntoRounds applies to persisted turns, keeping the
                // live rendering from reflowing after the refetch.
                const live = liveRef.current;
                if (live.serverTools.length > 0 || live.message !== '') {
                    setLiveRounds((prev) => [
                        ...prev,
                        {
                            id: `live-${prev.length}-${Date.now()}`,
                            text: live.message,
                            toolCalls: live.toolCalls,
                            reasoning: {summary: live.reasoningSummary, signature: ''},
                            annotations: live.annotations,
                            serverTools: live.serverTools,
                        },
                    ]);
                    frozenTextLenRef.current += live.message.length;
                    setMessage('');
                    setToolCalls([]);
                    setReasoningSummary('');
                    setAnnotations([]);
                    setServerTools([]);
                    roundActivityIds.current = new Set();
                }

                // Reasoning is substantive stream output even if start was missed.
                setReasoningSummary(data.reasoning);
                setIsReasoningLoading(true);
                setPrecontent(false);
                return;
            }

            if (data.control === 'reasoning_summary_done' && data.reasoning) {
                if (stoppedRef.current) {
                    return;
                }
                progressCompleteRef.current = true;
                reasoningSeenRef.current = true;
                setProgressPhase(null);
                setGenerating(true);
                setReasoningSummary(data.reasoning);
                setIsReasoningLoading(false);
                setPrecontent(false);
                return;
            }

            if (data.control === 'tool_call' && data.tool_call) {
                if (stoppedRef.current) {
                    return;
                }
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(true);
                try {
                    const parsedToolCalls = JSON.parse(data.tool_call) as ToolCall[];
                    if (data.tool_call_phase === 'resolved') {
                        const live = liveRef.current;
                        setLiveRounds((prev) => [
                            ...prev,
                            {
                                id: `live-${prev.length}-${Date.now()}`,
                                text: live.message,
                                toolCalls: parsedToolCalls,
                                reasoning: {summary: live.reasoningSummary, signature: ''},
                                annotations: live.annotations,
                                serverTools: live.serverTools,
                            },
                        ]);
                        setMessage('');
                        setToolCalls([]);
                        setReasoningSummary('');
                        setIsReasoningLoading(false);
                        setAnnotations([]);
                        setServerTools([]);
                        resetActivityTracking();
                    } else {
                        setToolCalls(parsedToolCalls);
                    }
                    setPrecontent(false);
                } catch {
                    setError('Error parsing tool call data');
                }
                return;
            }

            if (data.control === 'annotations' && data.annotations) {
                if (stoppedRef.current) {
                    return;
                }
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(true);
                try {
                    const parsedAnnotations = JSON.parse(data.annotations);
                    setAnnotations(parsedAnnotations);
                    setPrecontent(false);
                } catch {
                    setError('Error parsing annotation data');
                }
                return;
            }

            if (data.control === 'server_tool' && data.server_tool) {
                if (stoppedRef.current) {
                    return;
                }
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(true);

                try {
                    const parsed: unknown = JSON.parse(data.server_tool);
                    if (!Array.isArray(parsed)) {
                        throw new Error('server_tool payload is not an array');
                    }
                    const parsedServerTools = parsed as ServerToolUse[];
                    const fresh = parsedServerTools.filter(
                        (use) => use.id !== '' && !assignedActivityIds.current.has(use.id),
                    );

                    // RoundView renders activity above text, so a new invocation after text starts a new round.
                    // A retroactive one ran before that text and joins its round instead.
                    if (fresh.some((use) => !use.retroactive) && liveRef.current.message !== '') {
                        const live = liveRef.current;
                        setLiveRounds((prev) => [
                            ...prev,
                            {
                                id: `live-${prev.length}-${Date.now()}`,
                                text: live.message,
                                toolCalls: [],
                                reasoning: {summary: live.reasoningSummary, signature: ''},
                                annotations: live.annotations,
                                serverTools: live.serverTools,
                            },
                        ]);
                        frozenTextLenRef.current += live.message.length;
                        setMessage('');
                        setReasoningSummary('');
                        setIsReasoningLoading(false);
                        setAnnotations([]);
                        roundActivityIds.current = new Set();
                    }

                    for (const use of fresh) {
                        assignedActivityIds.current.add(use.id);
                        roundActivityIds.current.add(use.id);
                    }

                    // The cumulative snapshot may carry newer status for
                    // invocations frozen into earlier rounds; update them in
                    // place so their spinners resolve without a refetch.
                    const frozenById = new Map(
                        parsedServerTools.
                            filter((use) => use.id !== '' && assignedActivityIds.current.has(use.id) && !roundActivityIds.current.has(use.id)).
                            map((use) => [use.id, use]),
                    );
                    if (frozenById.size > 0) {
                        setLiveRounds((prev) => prev.map((round) => (
                            round.serverTools.some((use) => frozenById.has(use.id)) ? {
                                ...round,
                                serverTools: round.serverTools.map((use) => frozenById.get(use.id) ?? use),
                            } : round
                        )));
                    }

                    setServerTools(parsedServerTools.filter((use) => roundActivityIds.current.has(use.id)));
                    setPrecontent(false);
                } catch {
                    setError(intl.formatMessage({defaultMessage: 'Error parsing server tool data'}));
                }
                return;
            }

            if (typeof data.next === 'string' && !stoppedRef.current) {
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(true);
                setPrecontent(false);
                setMessage(data.next.slice(frozenTextLenRef.current));
                return;
            }

            if (data.control === 'end') {
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(false);
                setError('');
                setPrecontent(false);
                stoppedRef.current = false;
                clearPostStopState(props.post.id);
                setIsReasoningLoading(false);
                setAwaitingEnd(false);
                setPendingRefetch(true);
                regeneratingRef.current = false;
                if (conversationId) {
                    invalidateConversation(conversationId);
                }
                return;
            }

            if (data.control === 'cancel') {
                setRevealCut(true);
                progressCompleteRef.current = true;
                setProgressPhase(null);
                setGenerating(false);
                setPrecontent(false);
                stoppedRef.current = false;
                clearPostStopState(props.post.id);
                setIsReasoningLoading(false);
                setAwaitingEnd(true);

                // A stopped regenerate keeps hiding the prior generation until
                // the end refetch clears regenerating.
                return;
            }

            if (data.control === 'start') {
                if (reasoningSeenRef.current && !regeneratingRef.current) {
                    return;
                }
                reasoningSeenRef.current = false;
                setError('');
                setRevealCut(false);
                setGenerating(true);
                setAwaitingEnd(false);
                setPrecontent(true);
                stoppedRef.current = false;
                clearPostStopState(props.post.id);
                setReasoningSummary('');
                setIsReasoningLoading(false);
                setToolCalls([]);
                setAnnotations([]);
                setServerTools([]);
                setLiveRounds([]);
                resetActivityTracking();
                if (!message) {
                    setMessage('');
                }
                return;
            }

            if (data.control === 'continue') {
                reasoningSeenRef.current = false;
                frozenTextLenRef.current = 0;

                // Tool-approval resume: prior round comes from refetched
                // persistedRounds, so reset all local state.
                setRevealCut(false);
                setGenerating(true);
                setAwaitingEnd(false);
                setPrecontent(true);
                stoppedRef.current = false;
                clearPostStopState(props.post.id);
                setMessage('');
                setReasoningSummary('');
                setIsReasoningLoading(false);
                setAnnotations([]);
                setToolCalls([]);
                setServerTools([]);
                setLiveRounds([]);
                if (conversationId) {
                    invalidateConversation(conversationId);
                }
            }
        });

        return () => {
            if (props.websocketUnregister) {
                props.websocketUnregister(props.post.id, listenerID);
            }
        };
    }, [props.post.id, conversationId]);

    // Citations past the revealed text wait until it gets there.
    const shownAnnotations = useMemo(
        () => (shownMessage === message ? annotations : annotations.filter((annotation) => annotation.end_index <= shownMessage.length)),
        [shownMessage, message, annotations],
    );

    const currentRound: Round | null = useMemo(() => {
        const hasContent = shownMessage !== '' ||
            toolCalls.length > 0 ||
            reasoningSummary !== '' ||
            shownAnnotations.length > 0 ||
            serverTools.length > 0;
        if (!hasContent) {
            return null;
        }
        return {
            id: LIVE_ROUND_ID,
            text: shownMessage,
            toolCalls,
            reasoning: {summary: reasoningSummary, signature: ''},
            annotations: shownAnnotations,
            serverTools,
        };
    }, [shownMessage, toolCalls, reasoningSummary, shownAnnotations, serverTools]);

    const renderedRounds = useMemo(() => {
        const rounds = computeRenderedRounds({
            regenerating,
            hasConversation: Boolean(conversationId),
            persistedRounds: stablePersisted,
            liveRounds,
            generating: liveStreamOpen,
            pendingRefetch,
            currentRound,
        });
        return interrupted ? markUnfinishedToolsInterrupted(rounds) : rounds;
    }, [regenerating, conversationId, stablePersisted, liveRounds, liveStreamOpen, pendingRefetch, currentRound, interrupted]);

    const regnerate = () => {
        setStreamEventCount((count) => count + 1);
        progressCompleteRef.current = false;
        progressSequenceRef.current = 0;
        reasoningSeenRef.current = false;
        setRevealCut(false);
        setMessage('');
        setGenerating(false);
        setAwaitingEnd(false);
        setPrecontent(true);
        clearPostStopState(props.post.id);
        setReasoningSummary('');
        setIsReasoningLoading(false);
        setAnnotations([]);
        setToolCalls([]);
        setServerTools([]);
        setLiveRounds([]);
        resetActivityTracking();
        setError('');
        regeneratingRef.current = true;
        setRegenerating(true);

        // Restore the post instead of leaving it blank when the server
        // refuses. A conflict means a stream still owns the post (e.g. this
        // client stopped receiving its events), so offer Stop again.
        doRegenerate(props.post.id).catch((e) => {
            const stillGenerating = e?.status_code === 409;
            regeneratingRef.current = false;
            setRegenerating(false);
            setPrecontent(false);
            setMessage(props.post.message);
            setGenerating(stillGenerating);
            setError(stillGenerating ? intl.formatMessage({defaultMessage: 'This response is still being generated. Stop it before regenerating.'}) : intl.formatMessage({defaultMessage: 'Could not regenerate this response.'}));
            if (conversationId) {
                invalidateConversation(conversationId);
            }
        });
    };

    const stopGenerating = () => {
        stoppedRef.current = true;
        setGenerating(false);
        setAwaitingEnd(true);
        setIsReasoningLoading(false);
        stopGeneratingPost(props.post.id).then((ok) => {
            // The cancel failed and the run is still going: offer Stop again.
            if (!ok) {
                stoppedRef.current = false;
                setGenerating(true);
                setAwaitingEnd(false);
            }
        });
    };

    const postSummary = async () => {
        const result = await doPostbackSummary(props.post.id);
        selectPost(result.rootid, result.channelid);
    };

    const isThreadSummaryPost = (props.post.props?.referenced_thread && props.post.props?.referenced_thread !== '');
    const isNoShowRegen = (props.post.props?.no_regen && props.post.props?.no_regen !== '');
    const isTranscriptionResult = rootPost?.props?.referenced_transcript_post_id && rootPost?.props?.referenced_transcript_post_id !== '';

    let permalinkView = null;
    if (PostMessagePreview) { // Ignore permalink if version does not export PostMessagePreview
        const permalinkData = extractPermalinkData(props.post);
        if (permalinkData !== null) {
            permalinkView = (
                <PostMessagePreview
                    data-testid='llm-bot-permalink'
                    metadata={permalinkData}
                />
            );
        }
    }

    const isGenerationInProgress = (generating || (isReasoningLoading && !interrupted)) && !isStopping;

    let precontentMessage = intl.formatMessage({defaultMessage: 'Working...'});
    switch (progressPhase) {
    case 'checking_mcp':
        precontentMessage = intl.formatMessage({defaultMessage: 'Checking MCP connections and tools...'});
        break;
    case 'loading_conversation':
        precontentMessage = intl.formatMessage({defaultMessage: 'Loading conversation context...'});
        break;
    case 'preparing_request':
        precontentMessage = intl.formatMessage({defaultMessage: 'Preparing request...'});
        break;
    case 'connecting_provider':
        precontentMessage = intl.formatMessage({defaultMessage: 'Connecting to provider...'});
        break;
    }

    // A persisted turn still marked streaming; see the staleness check below.
    // While a refetch is in flight (or failed) the last loaded copy answers,
    // so Stop and the stale timer keep tracking that turn.
    const turnStillStreaming = Boolean(knownConversation?.turns.some((turn) => turn.post_id === props.post.id && turn.status === 'streaming'));

    // A remounted post knows of a live stream only from its persisted turn
    // once the cached start event is gone; Stop must still be offered then.
    const liveStreamFromTurn = turnStillStreaming && !interrupted && !streamStale;

    // The interrupted notice carries its own Regenerate action.
    const showRegenerate = isDM && !isGenerationInProgress && !liveStreamFromTurn && !interrupted && requesterIsCurrentUser && !isNoShowRegen;
    const meetingsLicensed = useIsLicensedFor('meetings');

    // The server authorizes postback by DM membership, not conversation ownership.
    const showPostbackButton = meetingsLicensed && !isGenerationInProgress && isDM && isTranscriptionResult;

    // Approved tool runs are not a stream the Stop endpoint can cancel.
    const approvalRunActive = Boolean(knownConversation?.turns.some((turn) => turn.post_id === props.post.id && turn.status === 'streaming' && turn.content.some((block) => block.type === 'tool_use' && block.status === 'accepted')));

    // Where the host composer owns Stop (or a stop is already in flight), the post omits its own.
    const showStopGeneratingButton = !isStopping && !composerStop && (isGenerationInProgress || (liveStreamFromTurn && !approvalRunActive)) && requesterIsCurrentUser;
    const hasContent = renderedRounds.length > 0;

    // Only the anchor round gets a real approval stage: the latest persisted
    // round when nothing live follows it, or a live round with calls awaiting
    // the requester (so its approval card shows before the refetch lands).
    const persistedAnchorStage: ToolApprovalStage = conversation ? deriveApprovalStageForPost(conversation, props.post.id) : 'done';
    const lastRenderedIdx = renderedRounds.length - 1;
    const lastRendered = lastRenderedIdx >= 0 ? renderedRounds[lastRenderedIdx] : null;
    const isPersistedAnchor = lastRenderedIdx >= 0 && lastRenderedIdx === stablePersisted.length - 1;

    // Until the conversation loads the viewer may be the requester, so a live
    // pending call stays out of the activity line instead of folding in and back out.
    const mayBeRequester = requesterIsCurrentUser || (Boolean(conversationId) && !knownConversation && !conversationError);
    const livePendingForRequester = lastRendered?.id === LIVE_ROUND_ID &&
        selectDecisionToolCalls(lastRendered.toolCalls, 'call', mayBeRequester).length > 0;
    const anchorRound: Round | null = (isPersistedAnchor || livePendingForRequester) ? lastRendered : null;
    const anchorRoundId = anchorRound?.id ?? null;

    // Call-stage even while generating: a dropped End would otherwise hide
    // Accept after finalizeTurn has already persisted the pending turn.
    const anchorStage: ToolApprovalStage = livePendingForRequester ? 'call' : persistedAnchorStage;

    const toggleReasoning = useCallback((roundId: string, collapsed: boolean) => {
        setExpandedReasoning((prev) => ({...prev, [roundId]: !collapsed}));
    }, []);

    // A round the viewer owes a decision on stays out of the activity area so
    // its approval card renders in full. Onlookers owe none, so it folds in.
    const awaitingDecision = anchorRound !== null &&
        needsViewerDecision(anchorRound.toolCalls, anchorStage, mayBeRequester);
    const pendingDecisionRoundId = awaitingDecision ? anchorRound.id : undefined; // eslint-disable-line no-undefined

    // Onlookers owe no decision, but should see that the requester does instead
    // of an empty post. Tool calls reach them redacted; only statuses are used.
    const requesterUserId = knownConversation?.user_id;
    const isOnlooker = Boolean(requesterUserId) && requesterUserId !== currentUserId;
    const isLivePending = lastRendered?.id === LIVE_ROUND_ID &&
        selectDecisionToolCalls(lastRendered.toolCalls, 'call', true).length > 0;
    let onlookerWaitRound: Round | null = null;
    let onlookerWaitStage: ToolApprovalStage = 'done';
    if (isLivePending) {
        onlookerWaitRound = lastRendered;
        onlookerWaitStage = 'call';
    } else if (isPersistedAnchor) {
        onlookerWaitRound = lastRendered;
        onlookerWaitStage = persistedAnchorStage;
    }
    const awaitingRequester = isOnlooker && !isGenerationInProgress && onlookerWaitRound !== null &&
        needsViewerDecision(onlookerWaitRound.toolCalls, onlookerWaitStage, true);
    const requesterUsername = useSelector<GlobalState, string | undefined>(
        (state) => (requesterUserId ? state.entities.users.profiles?.[requesterUserId]?.username : undefined), // eslint-disable-line no-undefined
    );

    // A pending wait_for_async_work pause on this post, surfaced by the
    // conversation API while the bot is sleeping on the wait tool.
    const activeWait = knownConversation?.active_wait;
    const waitForThisPost = activeWait && activeWait.post_id === props.post.id ? activeWait : null;
    const waitIsOwner = waitForThisPost != null && waitForThisPost.requester_user_id === currentUserId;
    const [waitCancelled, setWaitCancelled] = useState(false);
    const [waitBusy, setWaitBusy] = useState(false);

    // A fresh wait on this post (new resume time) clears a prior cancel/busy.
    const waitResumeAt = waitForThisPost?.resume_at;
    useEffect(() => {
        setWaitCancelled(false);
        setWaitBusy(false);
    }, [waitResumeAt]);

    const botDisplayName = useSelector<GlobalState, string | undefined>((state) => {
        const profile = state.entities.users.profiles?.[props.post.user_id];
        return profile ? displayNameFor(profile, selectTeammateNameDisplay(state)) : undefined; // eslint-disable-line no-undefined
    });

    const handleWaitCheckNow = useCallback(async () => {
        setWaitBusy(true);
        try {
            await doWaitCheckNow(props.post.id);
        } catch {
            // Re-enable the controls so a transient failure can be retried; a
            // wait that already resolved reconciles via the refetch below.
            setWaitBusy(false);
        }
        if (conversationId) {
            invalidateConversation(conversationId);
        }
    }, [props.post.id, conversationId]);

    const handleWaitCancel = useCallback(async () => {
        setWaitBusy(true);
        try {
            await doWaitCancel(props.post.id);
            setWaitCancelled(true);
        } catch {
            // Re-enable the controls so a transient failure can be retried; a
            // wait that already resolved reconciles via the refetch below.
            setWaitBusy(false);
        }
        if (conversationId) {
            invalidateConversation(conversationId);
        }
    }, [props.post.id, conversationId]);

    // Provided to the wait tool's row so it can show "waiting" vs "waited Nm".
    const waitToolState = useMemo(
        () => ({active: waitForThisPost !== null && !waitCancelled}),
        [waitForThisPost, waitCancelled],
    );

    // A question to the requester is answered, not approved.
    const awaitingAnswer = awaitingRequester && onlookerWaitRound !== null && onlookerWaitStage === 'call' &&
        onlookerWaitRound.toolCalls.some((call) => Boolean(call.user_interaction) && call.status === ToolCallStatus.Pending);
    let awaitingRequesterMessage: string;
    if (awaitingAnswer) {
        awaitingRequesterMessage = requesterUsername ? intl.formatMessage(
            {defaultMessage: 'Waiting for an answer from @{username}'},
            {username: requesterUsername},
        ) : intl.formatMessage({defaultMessage: 'Waiting for an answer from the requester'});
    } else {
        awaitingRequesterMessage = requesterUsername ? intl.formatMessage(
            {defaultMessage: 'Waiting for @{username} to approve tool use'},
            {username: requesterUsername},
        ) : intl.formatMessage({defaultMessage: 'Waiting for the requester to approve tool use'});
    }

    // Only the requester can stop, so the requester is who stopped it.
    // A regenerate leaves the prior run's marker on the post until it finishes.
    const generationStopped = (isStopping || (props.post.props?.generation_stopped === true && !regenerating)) && !isGenerationInProgress && !interrupted;
    const requesterDisplayName = useSelector<GlobalState, string | undefined>((state) => {
        const profile = requesterUserId ? state.entities.users.profiles?.[requesterUserId] : undefined; // eslint-disable-line no-undefined
        return profile ? displayNameFor(profile, selectTeammateNameDisplay(state)) : undefined; // eslint-disable-line no-undefined
    });
    let generationStoppedMessage: string;
    if (requesterIsCurrentUser) {
        generationStoppedMessage = intl.formatMessage({defaultMessage: 'You stopped generating this response.'});
    } else if (requesterDisplayName) {
        generationStoppedMessage = intl.formatMessage(
            {defaultMessage: '{name} stopped generating this response.'},
            {name: requesterDisplayName},
        );
    } else {
        generationStoppedMessage = intl.formatMessage({defaultMessage: 'The requester stopped generating this response.'});
    }

    const reasoningLoadingRoundId = isReasoningLoading ? LIVE_ROUND_ID : undefined; // eslint-disable-line no-undefined
    const activity = useMemo(
        () => deriveActivity(renderedRounds, {pendingDecisionRoundId, reasoningLoadingRoundId, live: isGenerationInProgress}),
        [renderedRounds, pendingDecisionRoundId, reasoningLoadingRoundId, isGenerationInProgress],
    );

    // Answer text that turns out to be narration folds away instead of
    // vanishing. Expanded, the round just moves into the stack in place.
    const answerText = activity.answerRounds.map((round) => round.text).filter((text) => text !== '').join('\n\n');

    // Copy needs a finished answer with text; a tool-only post has nothing to copy.
    const answerMarkdown = useMemo(() => getCopyableText(activity.answerRounds), [activity.answerRounds]);
    const showCopy = isAgentChat && hasContent && !isGenerationInProgress && answerMarkdown !== '';
    const showControlsBar = ((showRegenerate || showPostbackButton || showCopy) && hasContent) || showStopGeneratingButton;
    const foldingText = useFoldingText(answerText, activity.items.length > 0 && !activityExpanded);

    // An onlooker's waiting round keeps its real stage so its cards can show
    // what the requester owes; onlookers never get decision controls.
    const onlookerWaitRoundId = awaitingRequester ? onlookerWaitRound?.id ?? null : null;
    const roundApprovalStage = useCallback((roundId: string): ToolApprovalStage => {
        if (roundId === anchorRoundId) {
            return anchorStage;
        }
        if (roundId === onlookerWaitRoundId) {
            return onlookerWaitStage;
        }
        return 'done';
    }, [anchorRoundId, anchorStage, onlookerWaitRoundId, onlookerWaitStage]);

    const generativeUIActions = useGenerativeUIPostActions({
        post: props.post,
        conversation: knownConversation,
        currentUserId,
        generating: isGenerationInProgress || regenerating,
    });

    // Block indexes run across the reply's rounds, the way the server counts them.
    const uiBlockOffsets = useMemo(() => {
        const offsets = new Map<string, number>();
        if (!allowGenerativeUI) {
            return offsets;
        }
        let count = 0;
        for (const round of renderedRounds) {
            offsets.set(round.id, count);
            count += splitGenerativeUI(round.text).filter((segment) => segment.type === 'ui').length;
        }
        return offsets;
    }, [allowGenerativeUI, renderedRounds]);

    const renderRound = useCallback((round: Round) => {
        const isLiveRound = round.id === LIVE_ROUND_ID;
        return (
            <RoundView
                key={round.id}
                round={round}
                postID={props.post.id}
                conversationID={conversationId}
                channelID={props.post.channel_id}
                approvalStage={roundApprovalStage(round.id)}
                canApprove={requesterIsCurrentUser}
                canExpand={requesterIsCurrentUser}
                showCursor={generating && !isStopping && isLiveRound && !precontent}
                reasoningLoading={isLiveRound && isReasoningLoading && !isStopping}
                reasoningCollapsed={!expandedReasoning[round.id]}
                onToggleReasoning={toggleReasoning}
                reveal={isLiveRound && smoothReveal}
                allowGenerativeUI={allowGenerativeUI}
                uiBlockOffset={uiBlockOffsets.get(round.id) ?? 0}
            />
        );
    }, [
        isStopping,
        smoothReveal,
        allowGenerativeUI,
        uiBlockOffsets,
        props.post.id,
        props.post.channel_id,
        conversationId,
        roundApprovalStage,
        requesterIsCurrentUser,
        generating,
        precontent,
        isReasoningLoading,
        expandedReasoning,
        toggleReasoning,
    ]);

    // Tool-only posts leave post.message empty, so precontent stays true on
    // remount. Hide Working... once rounds exist, except while generation is
    // actually resuming (continue/start still set precontent on purpose).
    const showWorkingStatus = !interrupted && !generationStopped && (
        (precontent && (generating || renderedRounds.length === 0)) ||
        (conversationLoading && !generating && renderedRounds.length === 0)
    );

    // Staleness: the component believes a generation is running but no stream
    // event has arrived for a while. Every event (and the end of the
    // generation) restarts or cancels the timer.
    // An empty message with persisted rounds is a tool-only post (finished, or
    // waiting on the requester's approval), not a stalled generation.
    // A persisted turn still marked streaming means generation is unfinished
    // even though the post may already show partial text. A refetch that
    // lands with the turn complete clears this; the timer restarts whenever
    // the conversation is refetched, so a failed refetch still ends in the
    // stale notice.
    const staleRefetchedRef = useRef(false);
    useEffect(() => {
        staleRefetchedRef.current = false;
    }, [streamEventCount]);

    // A post that mounts after its end event was already sent never hears it,
    // so a cached turn still marked streaming may predate the finish. Refetch
    // once on mount instead of waiting out the stale timer.
    const mountRefetchedRef = useRef(false);
    useEffect(() => {
        if (mountRefetchedRef.current || !turnStillStreaming || isGenerationInProgress || !conversationId) {
            return;
        }
        mountRefetchedRef.current = true;
        invalidateConversation(conversationId);
    }, [turnStillStreaming, isGenerationInProgress, conversationId]);
    const believesGenerating = !interrupted && (isGenerationInProgress || turnStillStreaming || (precontent && message === '' && renderedRounds.length === 0));
    const awaitingUserDecision = awaitingDecision;
    useEffect(() => {
        setStreamStale(false);
        if (!believesGenerating || awaitingUserDecision) {
            return undefined; // eslint-disable-line no-undefined
        }
        const timer = setTimeout(() => {
            // The cached conversation may predate the stream finishing while
            // this post was unmounted; refetch once before calling it stalled.
            if (turnStillStreaming && !isGenerationInProgress && !staleRefetchedRef.current && conversationId) {
                staleRefetchedRef.current = true;
                invalidateConversation(conversationId);
                return;
            }
            setStreamStale(true);
        }, STALE_STREAM_TIMEOUT_MS);
        return () => clearTimeout(timer);
    }, [believesGenerating, awaitingUserDecision, streamEventCount, turnStillStreaming, isGenerationInProgress, conversationId, conversation]);

    const canRegenerateFromNotice = requesterIsCurrentUser && !isNoShowRegen;
    let interruptedNotice: React.ReactNode = null;
    if (interrupted) {
        interruptedNotice = (
            <InterruptedNotice
                data-testid='llm-bot-post-interrupted'
                type='warning'
                title={interruptReason === 'lost' ? (
                    <FormattedMessage defaultMessage='This response was interrupted because the server went down unexpectedly.'/>
                ) : (
                    <FormattedMessage defaultMessage='This response was interrupted because the Agents plugin was restarted or updated.'/>
                )}
                primaryButtonLabel={canRegenerateFromNotice ? <FormattedMessage defaultMessage='Regenerate'/> : undefined} // eslint-disable-line no-undefined
                onPrimaryAction={canRegenerateFromNotice ? regnerate : undefined} // eslint-disable-line no-undefined
            />
        );
    } else if (streamStale) {
        interruptedNotice = (
            <InterruptedNotice
                data-testid='llm-bot-post-stale'
                type='hint'
                title={<FormattedMessage defaultMessage='This response seems to have stopped. The server may have restarted.'/>}
                primaryButtonLabel={canRegenerateFromNotice ? <FormattedMessage defaultMessage='Regenerate'/> : undefined} // eslint-disable-line no-undefined
                onPrimaryAction={canRegenerateFromNotice ? regnerate : undefined} // eslint-disable-line no-undefined
            />
        );
    }

    // The dots stand in for the Working... status while nothing has arrived,
    // never alongside it (or any other activity UI).
    const thinkingActive = isAgentChat && !awaitingRequester && !error &&
        (isGenerationInProgress || (regenerating && !pendingRefetch)) && renderedRounds.length === 0;
    const showWorking = showWorkingStatus && !thinkingActive;
    const agentName = useSelector<GlobalState, string | undefined>((state) => {
        const profile = props.post.user_id ? state.entities.users.profiles?.[props.post.user_id] : undefined; // eslint-disable-line no-undefined
        return profile ? displayNameFor(profile, selectTeammateNameDisplay(state)) : undefined; // eslint-disable-line no-undefined
    });

    let statusMessage: string | undefined;
    if (awaitingRequester) {
        statusMessage = awaitingRequesterMessage;
    } else if (showWorking) {
        statusMessage = precontentMessage;
    }

    return (
        <GenerativeUIActionsContext.Provider value={allowGenerativeUI ? generativeUIActions : null}>
            <WaitToolContext.Provider value={waitToolState}>
                <div
                    data-testid='llm-bot-post'
                    data-bubble-hug={isAgentChat ? '' : undefined} // eslint-disable-line no-undefined
                >
                    {error && <ErrorMessage message={error}/>}
                    {conversationError && !generating && (
                        <ErrorMessage message={<FormattedMessage defaultMessage='Failed to load conversation data'/>}/>
                    )}
                    {isThreadSummaryPost && permalinkView &&
                    <>
                        {permalinkView}
                    </>
                    }
                    {(showWorking || awaitingRequester || activity.items.length > 0) && (
                        <ToolActivityDisplay
                            activity={activity}
                            expanded={activityExpanded}
                            onToggleExpanded={setActivityExpanded}
                            inProgress={isGenerationInProgress || awaitingDecision || awaitingRequester}
                            working={isGenerationInProgress || progressPhase !== null}
                            statusMessage={statusMessage}
                            statusWaiting={awaitingRequester}
                            renderRound={renderRound}
                        />
                    )}
                    {foldingText !== null && (
                        <FoldingText
                            text={foldingText}
                            channelID={props.post.channel_id}
                            postID={props.post.id}
                        />
                    )}
                    {isAgentChat && (
                        <ThinkingDots
                            active={thinkingActive}
                            agentName={agentName}
                        />
                    )}
                    <AnswerArea $afterActivity={activity.items.length > 0}>
                        {activity.answerRounds.map(renderRound)}
                    </AnswerArea>
                    {waitForThisPost && (
                        <WaitStatusFooter
                            resumeAt={waitForThisPost.resume_at}
                            isOwner={waitIsOwner}
                            requesterUsername={requesterUsername}
                            botDisplayName={botDisplayName}
                            resolution={waitCancelled ? 'cancelled' : 'pending'}
                            busy={waitBusy}
                            onCheckNow={handleWaitCheckNow}
                            onCancel={handleWaitCancel}
                        />
                    )}
                    {generationStopped && (
                        <GenerationStoppedNotice data-testid='llm-bot-generation-stopped'>
                            <GenerationStoppedIcon
                                size={14}
                                aria-hidden={true}
                            />
                            {generationStoppedMessage}
                        </GenerationStoppedNotice>
                    )}
                    <HTMLArtifacts
                        postId={props.post.id}
                        files={props.post.metadata?.files}
                    />
                    {interruptedNotice}
                    { showPostbackButton &&
                    <PostSummaryHelpMessage
                        data-testid='llm-bot-post-summary-help'
                        type='hint'
                        title={<FormattedMessage defaultMessage='Would you like to post this summary to the original call thread? You can also ask Agents to make changes.'/>}
                    />
                    }
                    { showControlsBar &&
                    <ControlsBarComponent
                        showStopGeneratingButton={showStopGeneratingButton}
                        showPostbackButton={showPostbackButton}
                        showRegenerate={showRegenerate}
                        copyText={showCopy ? answerMarkdown : null}
                        belowBubble={isAgentChat}
                        createAt={props.post.create_at}
                        onStopGenerating={stopGenerating}
                        onPostSummary={postSummary}
                        onRegenerate={regnerate}
                    />
                    }
                </div>
            </WaitToolContext.Provider>
        </GenerativeUIActionsContext.Provider>
    );
};

// Same gap as between stacked rounds, so a round moving from here into the
// expanded activity stack stays where it is.
const AnswerArea = styled.div<{$afterActivity: boolean}>`
    &:not(:empty) {
        margin-top: ${(props) => (props.$afterActivity ? '8px' : '0')};
    }
`;

const GenerationStoppedNotice = styled.div`
    display: flex;
    align-items: start;
    gap: 4px;
    margin-top: 8px;
    font-size: 12px;
    line-height: 16px;
    color: rgba(var(--center-channel-color-rgb), 0.64);
`;

// Lines the 14px icon up with the first line of 16px text when the notice wraps.
const GenerationStoppedIcon = styled(CancelIcon)`
    flex-shrink: 0;
    margin-top: 1px;
`;

const PostSummaryHelpMessage = styled(SectionNotice)`
    margin-top: 16px;
`;

const InterruptedNotice = styled(SectionNotice)`
    margin-top: var(--spacing-xs);
`;
