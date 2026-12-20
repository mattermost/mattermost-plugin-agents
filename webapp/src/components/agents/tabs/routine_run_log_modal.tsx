// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';

import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {getAgentRoutineRunLog} from '@/client';
import {AnimatedModalShell} from '@/components/animated_modal_shell';
import {RoutineRun, RoutineRunLog} from '@/types';
import {
    BlockTypeText,
    BlockTypeThinking,
    BlockTypeToolResult,
    BlockTypeToolUse,
    type ContentBlock,
    type Turn,
} from '@/types/conversation';

import {
    formatSkipReason,
    formatStatusLabel,
} from './routines_tab_model';
import RoutineStatusLabel from './routine_status_label';

type Props = {
    show: boolean;
    agentId: string;
    routineId: string;
    run: RoutineRun | null;
    onClose: () => void;
};

const MetaGrid = styled.dl`
    display: grid;
    grid-template-columns: auto 1fr;
    gap: var(--spacing-xs) var(--spacing-m);
    margin: 0 0 var(--spacing-l);
    font-size: var(--font-size-100);
`;

const MetaKey = styled.dt`
    margin: 0;
    color: rgba(var(--center-channel-color-rgb), 0.64);
`;

const MetaValue = styled.dd`
    margin: 0;
    min-width: 0;
    color: var(--center-channel-color);
`;

const TurnList = styled.ol`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-m);
    margin: 0;
    padding: 0;
    list-style: none;
`;

const TurnCard = styled.li`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
    padding: var(--spacing-s) 0;
    border-block-end: 1px solid rgba(var(--center-channel-color-rgb), 0.08);

    &:first-child {
        border-block-start: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
    }
`;

const TurnRole = styled.div`
    color: rgba(var(--center-channel-color-rgb), 0.64);
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-semibold);
    text-transform: uppercase;
    letter-spacing: 0.02em;
`;

const TurnBody = styled.div`
    color: var(--center-channel-color);
    font-size: var(--font-size-100);
    white-space: pre-wrap;
    word-break: break-word;
`;

const ToolLine = styled.div`
    color: rgba(var(--center-channel-color-rgb), 0.72);
    font-size: var(--font-size-75);
`;

const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

function formatRole(role: Turn['role'], formatMessage: ReturnType<typeof useIntl>['formatMessage']): string {
    switch (role) {
    case 'user':
        return formatMessage({defaultMessage: 'User'});
    case 'assistant':
        return formatMessage({defaultMessage: 'Agent'});
    case 'tool_result':
        return formatMessage({defaultMessage: 'Tool result'});
    default:
        return role;
    }
}

function summarizeBlocks(blocks: ContentBlock[], formatMessage: ReturnType<typeof useIntl>['formatMessage']): React.ReactNode {
    const parts: React.ReactNode[] = [];
    for (const block of blocks) {
        if (block.type === BlockTypeText && block.text) {
            parts.push(
                <TurnBody key={`text-${parts.length}`}>
                    {block.text}
                </TurnBody>,
            );
            continue;
        }
        if (block.type === BlockTypeThinking && block.text) {
            parts.push(
                <ToolLine key={`think-${parts.length}`}>
                    {formatMessage(
                        {defaultMessage: 'Thinking: {text}'},
                        {text: block.text},
                    )}
                </ToolLine>,
            );
            continue;
        }
        if (block.type === BlockTypeToolUse) {
            const name = block.title || block.name || formatMessage({defaultMessage: 'Tool'});
            const status = block.status ? ` (${block.status})` : '';
            parts.push(
                <ToolLine key={`tool-${parts.length}`}>
                    {formatMessage(
                        {defaultMessage: 'Tool: {name}{status}'},
                        {name, status},
                    )}
                </ToolLine>,
            );
            continue;
        }
        if (block.type === BlockTypeToolResult && block.content) {
            parts.push(
                <ToolLine key={`result-${parts.length}`}>
                    {block.content}
                </ToolLine>,
            );
        }
    }
    if (parts.length === 0) {
        return (
            <TurnBody>
                {formatMessage({defaultMessage: '(No content)'})}
            </TurnBody>
        );
    }
    return parts;
}

const RoutineRunLogModal = ({show, agentId, routineId, run, onClose}: Props) => {
    const intl = useIntl();
    const mountedRef = useRef(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState<string | null>(null);
    const [log, setLog] = useState<RoutineRunLog | null>(null);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    useEffect(() => {
        if (!show || !agentId || !routineId || !run?.id) {
            return () => { /* no-op */ };
        }
        let cancelled = false;
        setLoading(true);
        setError(null);
        setLog(null);
        getAgentRoutineRunLog(agentId, routineId, run.id).then((result) => {
            if (cancelled || !mountedRef.current) {
                return;
            }
            setLog(result);
            setLoading(false);
        }).catch((err: Error) => {
            if (cancelled || !mountedRef.current) {
                return;
            }
            setError(err.message || intl.formatMessage({defaultMessage: 'Failed to load run log'}));
            setLoading(false);
        });
        return () => {
            cancelled = true;
        };
    }, [show, agentId, routineId, run?.id, intl]);

    const displayRun = log?.run ?? run;
    let reason = '';
    if (displayRun?.skip_reason) {
        reason = formatSkipReason(displayRun.skip_reason, intl.formatMessage);
    }

    let body: React.ReactNode = null;
    if (loading) {
        body = (
            <Centered>
                <Spinner size='20'/>
            </Centered>
        );
    } else if (!error && displayRun) {
        const turns = log?.conversation?.turns ?? [];
        body = (
            <>
                <MetaGrid>
                    <MetaKey>
                        {intl.formatMessage({defaultMessage: 'Status'})}
                    </MetaKey>
                    <MetaValue>
                        <RoutineStatusLabel
                            status={displayRun.status}
                            skipReason={displayRun.skip_reason}
                        />
                    </MetaValue>
                    <MetaKey>
                        {intl.formatMessage({defaultMessage: 'Started'})}
                    </MetaKey>
                    <MetaValue>
                        {intl.formatDate(displayRun.started_at, {
                            year: 'numeric',
                            month: 'short',
                            day: 'numeric',
                            hour: 'numeric',
                            minute: '2-digit',
                            second: '2-digit',
                        })}
                    </MetaValue>
                    {displayRun.finished_at > 0 && (
                        <>
                            <MetaKey>
                                {intl.formatMessage({defaultMessage: 'Finished'})}
                            </MetaKey>
                            <MetaValue>
                                {intl.formatDate(displayRun.finished_at, {
                                    year: 'numeric',
                                    month: 'short',
                                    day: 'numeric',
                                    hour: 'numeric',
                                    minute: '2-digit',
                                    second: '2-digit',
                                })}
                            </MetaValue>
                        </>
                    )}
                    {reason && (
                        <>
                            <MetaKey>
                                {intl.formatMessage({defaultMessage: 'Reason'})}
                            </MetaKey>
                            <MetaValue>{reason}</MetaValue>
                        </>
                    )}
                </MetaGrid>
                {turns.length === 0 ? (
                    <EmptyState
                        title={intl.formatMessage({defaultMessage: 'No conversation log'})}
                        description={intl.formatMessage({
                            defaultMessage: 'This run did not record an agent conversation (for example a skip before the turn started).',
                        })}
                        titleLevel={3}
                    />
                ) : (
                    <TurnList>
                        {turns.map((turn) => (
                            <TurnCard key={turn.id}>
                                <TurnRole>
                                    {formatRole(turn.role, intl.formatMessage)}
                                </TurnRole>
                                {summarizeBlocks(turn.content, intl.formatMessage)}
                            </TurnCard>
                        ))}
                    </TurnList>
                )}
            </>
        );
    }

    let titleStatus = '';
    if (displayRun) {
        titleStatus = formatStatusLabel(displayRun.status, intl.formatMessage);
    }

    return (
        <AnimatedModalShell
            show={show}
            zIndex='calc(var(--z-confirm-modal) + 1)'
            onBackdropClick={onClose}
        >
            <Modal
                open={show}
                size='medium'
                title={intl.formatMessage(
                    {defaultMessage: 'Run log{status}'},
                    {status: titleStatus ? ` · ${titleStatus}` : ''},
                )}
                onClose={onClose}
                closeLabel={intl.formatMessage({defaultMessage: 'Close'})}
            >
                {error && (
                    <div role='alert'>
                        <SectionNotice
                            type='danger'
                            title={error}
                        />
                    </div>
                )}
                {body}
            </Modal>
        </AnimatedModalShell>
    );
};

export default RoutineRunLogModal;
