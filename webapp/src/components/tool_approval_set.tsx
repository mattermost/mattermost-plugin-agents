// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo, useRef, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';

import {Button} from '@mattermost/compass-ui/components/button';
import {ErrorMessage} from '@mattermost/compass-ui/components/error-message';

import {doToolCall, doToolResult} from '@/client';
import {invalidateConversation} from '@/hooks/use_conversation';

import {ToolAnswer, ToolApprovalStage, ToolCall, ToolCallStatus} from './tool_types';
import {isInterruptedAutoApprovalRound, selectDecisionToolCalls} from './tool_decisions';
import {renderToolCall} from './tool_renderers/registry';

// Styled components
const ToolCallsContainer = styled.div`
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-bottom: 12px;
	margin-top: 8px;
`;

const StatusBar = styled.div`
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 8px 12px;
    margin-top: 8px;
    background: rgba(var(--center-channel-color-rgb), 0.04);
    border-radius: 4px;
    font-size: 12px;
`;

const BatchButtonContainer = styled.div`
    display: flex;
    gap: 8px;
`;

const ShareReviewNotice = styled.div`
    padding: var(--spacing-xs) var(--spacing-m);
    border-radius: 4px;
    background: rgba(var(--away-indicator-rgb), 0.08);
    border: 1px solid rgba(var(--away-indicator-rgb), 0.24);
    font-size: 12px;
    line-height: 16px;
`;

// Tool call interfaces
interface ToolApprovalSetProps {
    postID: string;
    conversationID?: string;
    toolCalls: ToolCall[];
    approvalStage: ToolApprovalStage;
    canApprove: boolean;
    canExpand: boolean;
}

// Define a type for tool decisions
type ToolDecision = {
    [toolId: string]: boolean; // true = approved, false = rejected
};

// Only onlookers get redacted calls; ownership can still be loading for the
// requester, so canApprove alone does not identify one. Judged per call: a
// shared result elsewhere in the batch says nothing about this one. Live
// calls carry an empty result even when redacted, so only a non-empty
// result counts as a visible payload.
function isRedactedCall(call: ToolCall): boolean {
    return call.arguments == null && !call.result;
}

const ToolApprovalSet: React.FC<ToolApprovalSetProps> = (props) => {
    const {formatMessage} = useIntl();

    // Track which tools are currently being processed
    const [isSubmitting, setIsSubmitting] = useState(false);
    const [error, setError] = useState('');

    // Track collapsed state for each tool
    const [collapsedTools, setCollapsedTools] = useState<string[]>([]);
    const [toolDecisions, setToolDecisions] = useState<ToolDecision>({});
    const submitInFlightRef = useRef(false);
    const toolDecisionsRef = useRef<ToolDecision>({});

    // Structured answers for accepted user-interaction tools, keyed by tool
    // call ID. Sent as tool_answers alongside accepted_tool_ids.
    const toolAnswersRef = useRef<Record<string, ToolAnswer>>({});

    const isCallStage = props.approvalStage === 'call';
    const isResultStage = props.approvalStage === 'result';
    const isInterruptedAutoRound = isInterruptedAutoApprovalRound(props.toolCalls, props.approvalStage);

    // Onlookers get redacted calls without arguments or results.
    const showArguments = props.toolCalls.some((call) => call.arguments != null);
    const showResults = props.toolCalls.some((call) => call.result != null);

    // Approval is per pending tool. Earlier auto-approved tools in the same
    // response should not suppress controls for later manual ones.
    const effectiveCanApprove = props.canApprove;

    const decisionToolCalls = useMemo(
        () => selectDecisionToolCalls(props.toolCalls, props.approvalStage, effectiveCanApprove),
        [props.toolCalls, props.approvalStage, effectiveCanApprove],
    );

    // Calls the requester still owes a decision on, flagged for onlookers
    // so a pending card reads as waiting rather than running.
    const awaitingRequesterIDSet = useMemo(() => {
        if (props.canApprove) {
            return new Set<string>();
        }
        const awaiting = isInterruptedAutoRound ?
            props.toolCalls.filter((call) => call.status === ToolCallStatus.Pending) :
            selectDecisionToolCalls(props.toolCalls, props.approvalStage, true);
        return new Set(awaiting.filter(isRedactedCall).map((call) => call.id));
    }, [props.toolCalls, props.approvalStage, props.canApprove, isInterruptedAutoRound]);

    const decisionToolIDSet = useMemo(() => {
        return new Set(decisionToolCalls.map((call) => call.id));
    }, [decisionToolCalls]);

    const shareReview = useMemo(() => {
        const reviewed = isResultStage ? decisionToolCalls.filter((call) => call.audience_review) : [];
        const names = new Map<string, string>();
        for (const call of reviewed) {
            for (const channel of call.source_channels ?? []) {
                const name = channel.display_name || channel.name;
                if (name) {
                    names.set(channel.id, name);
                }
            }
        }
        return {active: reviewed.length > 0, channelNames: [...names.values()]};
    }, [isResultStage, decisionToolCalls]);

    useEffect(() => {
        setToolDecisions({});
        setIsSubmitting(false);
        setError('');
        submitInFlightRef.current = false;
        toolDecisionsRef.current = {};
        toolAnswersRef.current = {};
    }, [props.toolCalls, props.approvalStage]);

    const submitDecisions = useCallback(async (approvedToolIDs: string[]) => {
        if (submitInFlightRef.current) {
            return;
        }

        submitInFlightRef.current = true;
        setIsSubmitting(true);
        try {
            if (isCallStage) {
                const answers: Record<string, ToolAnswer> = {};
                for (const id of approvedToolIDs) {
                    if (toolAnswersRef.current[id]) {
                        answers[id] = toolAnswersRef.current[id];
                    }
                }
                await doToolCall(props.postID, approvedToolIDs, answers);
            } else {
                await doToolResult(props.postID, approvedToolIDs);
            }

            // The channel path for Accept does not stream a follow-up (that
            // happens on Share). Force a refetch so the UI transitions from
            // 'call' to 'result' stage without waiting for a WebSocket event.
            if (props.conversationID) {
                invalidateConversation(props.conversationID);
            }
            setIsSubmitting(false);
        } catch (err) {
            setError(formatMessage({
                id: 'ai.tool_call.submit_failed',
                defaultMessage: 'Failed to submit tool decisions',
            }));
            setIsSubmitting(false);
        } finally {
            submitInFlightRef.current = false;
        }
    }, [isCallStage, props.postID, props.conversationID]);

    const handleToolDecision = useCallback((toolID: string, approved: boolean) => {
        if (!effectiveCanApprove || isSubmitting || submitInFlightRef.current || !decisionToolIDSet.has(toolID)) {
            return;
        }

        const updatedDecisions = {
            ...toolDecisionsRef.current,
            [toolID]: approved,
        };
        toolDecisionsRef.current = updatedDecisions;
        setToolDecisions(updatedDecisions);

        const hasUndecided = decisionToolCalls.some((tool) => {
            return !Object.hasOwn(updatedDecisions, tool.id);
        });

        if (hasUndecided) {
            return;
        }

        const approvedToolIDs = decisionToolCalls.
            filter((tool) => {
                return updatedDecisions[tool.id];
            }).
            map((tool) => tool.id);

        submitDecisions(approvedToolIDs);
    }, [effectiveCanApprove, isSubmitting, decisionToolIDSet, decisionToolCalls, submitDecisions]);

    const handleQuestionAnswer = useCallback((toolID: string, selections: string[], custom: string) => {
        const answer: ToolAnswer = custom ? {selected: selections, custom} : {selected: selections};
        toolAnswersRef.current = {
            ...toolAnswersRef.current,
            [toolID]: answer,
        };
        handleToolDecision(toolID, true);
    }, [handleToolDecision]);

    const handleBatchDecision = useCallback((approved: boolean) => {
        if (!effectiveCanApprove || isSubmitting || submitInFlightRef.current) {
            return;
        }

        const updatedDecisions = {...toolDecisionsRef.current};
        for (const tool of decisionToolCalls) {
            // Questions cannot be batch-decided: an answer (or explicit skip)
            // is required per question.
            if (isCallStage && tool.user_interaction) {
                continue;
            }
            updatedDecisions[tool.id] = approved;
        }
        toolDecisionsRef.current = updatedDecisions;
        setToolDecisions(updatedDecisions);

        // Submitting marks every undecided tool as rejected server-side, so
        // wait for the remaining questions to be answered or skipped first.
        const hasUndecided = decisionToolCalls.some((tool) => {
            return !Object.hasOwn(updatedDecisions, tool.id);
        });
        if (hasUndecided) {
            return;
        }

        const approvedToolIDs = decisionToolCalls.
            filter((tool) => {
                return updatedDecisions[tool.id];
            }).
            map((tool) => tool.id);

        submitDecisions(approvedToolIDs);
    }, [effectiveCanApprove, isSubmitting, isCallStage, decisionToolCalls, submitDecisions]);

    const toggleCollapse = (toolID: string) => {
        setCollapsedTools((prev) =>
            (prev.includes(toolID) ? prev.filter((id) => id !== toolID) : [...prev, toolID]),
        );
    };

    if (props.toolCalls.length === 0) {
        return null;
    }

    if (error) {
        return <ErrorMessage message={error}/>;
    }

    // The "N tools need decisions" bar and batch buttons only make sense for
    // approval-type decisions; questions are self-describing cards that must
    // be answered (or skipped) individually.
    const approvalDecisionCalls = decisionToolCalls.filter((call) => !call.user_interaction);
    const undecidedApprovalCount = approvalDecisionCalls.filter((call) => !Object.hasOwn(toolDecisions, call.id)).length;

    // Helper to compute if a tool should be collapsed
    const isToolCollapsed = (tool: ToolCall) => {
        const needsDecision = decisionToolIDSet.has(tool.id);

        // Auto-approved tools are collapsed by default unless they still need
        // a result-stage share decision, where the requester needs to inspect
        // the output before choosing Share or Keep private. Click still toggles.
        if (tool.status === ToolCallStatus.AutoApproved && !needsDecision) {
            return !collapsedTools.includes(tool.id);
        }

        // Pending tools (call stage) expand by default so users see what
        // they are being asked to approve. Executed tools in the result
        // stage also expand so the output is visible during the share
        // decision. Otherwise collapse.
        // Redacted calls have nothing to expand into.
        const defaultExpanded = !isRedactedCall(tool) && (isCallStage ?
            tool.status === ToolCallStatus.Pending :
            isResultStage && (tool.status === ToolCallStatus.Success ||
                tool.status === ToolCallStatus.Error ||
                (tool.status === ToolCallStatus.AutoApproved && needsDecision)));

        // Check if user has toggled this tool
        const isCollapsed = collapsedTools.includes(tool.id);

        // If default is expanded, being in the list means user collapsed it
        // If default is collapsed, being in the list means user expanded it
        return defaultExpanded ? isCollapsed : !isCollapsed;
    };

    return (
        <ToolCallsContainer>
            {shareReview.active && (
                <ShareReviewNotice data-testid='share-review-notice'>
                    {shareReview.channelNames.length > 0 ? (
                        <FormattedMessage
                            id='ai.tool_call.share_review_named'
                            defaultMessage='These results include content from {channels}. Members of this channel may not have access. Review them before you share.'
                            values={{channels: shareReview.channelNames.join(', ')}}
                        />
                    ) : (
                        <FormattedMessage
                            id='ai.tool_call.share_review_unnamed'
                            defaultMessage='The agent could not confirm that members of this channel can read every source of these results. Review them before you share.'
                        />
                    )}
                </ShareReviewNotice>
            )}
            {props.toolCalls.map((tool) => {
                const isDecisionCall = decisionToolIDSet.has(tool.id);

                // In a mixed approval batch, policy-approved calls stay
                // hidden until the user's decisions let the server run them.
                // Live calls and interrupted all-auto rounds remain visible.
                if (tool.status === ToolCallStatus.Pending &&
                    tool.would_auto_execute &&
                    isCallStage &&
                    !isInterruptedAutoRound) {
                    return null;
                }

                // The registry routes each call to its rich card or
                // QuestionCard, falling back to the generic ToolCard.
                return (
                    <React.Fragment key={tool.id}>
                        {renderToolCall({
                            tool,
                            isCollapsed: isToolCollapsed(tool),
                            isProcessing: (isDecisionCall || isInterruptedAutoRound) && isSubmitting,
                            localDecision: isDecisionCall ? toolDecisions[tool.id] : undefined, // eslint-disable-line no-undefined
                            onToggleCollapse: () => toggleCollapse(tool.id),
                            onApprove: isDecisionCall ? () => handleToolDecision(tool.id, true) : undefined, // eslint-disable-line no-undefined
                            onReject: isDecisionCall ? () => handleToolDecision(tool.id, false) : undefined, // eslint-disable-line no-undefined
                            canExpand: props.canExpand,
                            showArguments,
                            showResults,
                            approvalStage: props.approvalStage,
                            isAutoApproved: tool.status === ToolCallStatus.AutoApproved,
                            awaitingRequester: awaitingRequesterIDSet.has(tool.id),
                            canAnswer: isDecisionCall && isCallStage,
                            onAnswer: isDecisionCall ? (selections, custom) => handleQuestionAnswer(tool.id, selections, custom) : undefined, // eslint-disable-line no-undefined
                            onSkip: isDecisionCall ? () => handleToolDecision(tool.id, false) : undefined, // eslint-disable-line no-undefined
                        })}
                    </React.Fragment>
                );
            })}

            {/* Only show status bar for multiple approval decisions */}
            {approvalDecisionCalls.length > 1 && isSubmitting && (
                <StatusBar>
                    <div>
                        <FormattedMessage
                            id='ai.tool_call.submitting'
                            defaultMessage='Submitting...'
                        />
                    </div>
                </StatusBar>
            )}

            {approvalDecisionCalls.length > 1 && undecidedApprovalCount > 0 && !isSubmitting && (
                <StatusBar>
                    <div>
                        <FormattedMessage
                            id='ai.tool_call.pending_decisions'
                            defaultMessage='{count, plural, =0 {All tools decided} one {# tool needs a decision} other {# tools need decisions}}'
                            values={{count: undecidedApprovalCount}}
                        />
                    </div>
                    <BatchButtonContainer>
                        <Button
                            emphasis='tertiary'
                            size='x-small'
                            onClick={() => handleBatchDecision(true)}
                        >
                            {isResultStage ? (
                                <FormattedMessage
                                    id='ai.tool_call.share_all'
                                    defaultMessage='Share all'
                                />
                            ) : (
                                <FormattedMessage
                                    id='ai.tool_call.accept_all'
                                    defaultMessage='Accept all'
                                />
                            )}
                        </Button>
                        <Button
                            emphasis={isResultStage && shareReview.active ? 'primary' : 'tertiary'}
                            size='x-small'
                            onClick={() => handleBatchDecision(false)}
                        >
                            {isResultStage ? (
                                <FormattedMessage
                                    id='ai.tool_call.keep_all_private'
                                    defaultMessage='Keep all private'
                                />
                            ) : (
                                <FormattedMessage
                                    id='ai.tool_call.reject_all'
                                    defaultMessage='Reject all'
                                />
                            )}
                        </Button>
                    </BatchButtonContainer>
                </StatusBar>
            )}

            {isInterruptedAutoRound && effectiveCanApprove && (
                <StatusBar>
                    {isSubmitting ? (
                        <div>
                            <FormattedMessage
                                id='ai.tool_call.submitting'
                                defaultMessage='Submitting...'
                            />
                        </div>
                    ) : (
                        <Button
                            emphasis='tertiary'
                            size='x-small'
                            onClick={() => submitDecisions([])}
                        >
                            <FormattedMessage
                                id='ai.tool_call.run_tools'
                                defaultMessage='Run tools'
                            />
                        </Button>
                    )}
                </StatusBar>
            )}
        </ToolCallsContainer>
    );
};

export default ToolApprovalSet;
