// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import styled from 'styled-components';

import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {listAgentRoutineRuns} from '@/client';
import {AnimatedModalShell} from '@/components/animated_modal_shell';
import {RoutineRun} from '@/types';

import {
    formatSkipReason,
    formatStatusLabel,
} from './routines_tab_model';
import RoutineRunLogModal from './routine_run_log_modal';

type Props = {
    show: boolean;
    agentId: string;
    routineId: string;
    routineTitle: string;
    onClose: () => void;
};

const HistoryList = styled.ul`
    display: flex;
    flex-direction: column;
    margin: 0;
    padding: 0;
    list-style: none;
`;

/** Columns: when, status, reason, View log. Top border on first; bottom on every row. */
const HistoryRow = styled.li`
    display: grid;
    grid-template-columns: minmax(9rem, 1.2fr) minmax(5rem, 0.7fr) minmax(0, 1.6fr) auto;
    align-items: center;
    gap: var(--spacing-m);
    padding: var(--spacing-m) 0;
    border-block-end: 1px solid rgba(var(--center-channel-color-rgb), 0.08);

    &:first-child {
        border-block-start: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
    }
`;

const HistoryWhen = styled.div`
    min-width: 0;
    color: var(--center-channel-color);
    font-size: var(--font-size-100);
`;

const HistoryStatus = styled.div`
    min-width: 0;
    color: var(--center-channel-color);
    font-size: var(--font-size-100);
    font-weight: var(--font-weight-semibold);
`;

const HistoryReason = styled.div`
    min-width: 0;
    color: rgba(var(--center-channel-color-rgb), 0.72);
    font-size: var(--font-size-100);
    overflow-wrap: anywhere;
`;

const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

const RoutineHistoryModal = ({show, agentId, routineId, routineTitle, onClose}: Props) => {
    const {formatMessage, formatDate} = useIntl();
    const mountedRef = useRef(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState<string | null>(null);
    const [runs, setRuns] = useState<RoutineRun[]>([]);
    const [logRun, setLogRun] = useState<RoutineRun | null>(null);

    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
        };
    }, []);

    useEffect(() => {
        if (!show || !agentId || !routineId) {
            return () => { /* no-op */ };
        }
        let cancelled = false;
        setLoading(true);
        setError(null);
        setLogRun(null);
        listAgentRoutineRuns(agentId, routineId).then((list) => {
            if (cancelled || !mountedRef.current) {
                return;
            }
            setRuns(list);
            setLoading(false);
        }).catch((err: Error) => {
            if (cancelled || !mountedRef.current) {
                return;
            }
            setError(err.message || formatMessage({defaultMessage: 'Failed to load run history'}));
            setLoading(false);
        });
        return () => {
            cancelled = true;
        };
    }, [show, agentId, routineId, formatMessage]);

    const untitled = formatMessage({defaultMessage: 'Untitled Routine'});
    const subtitle = routineTitle || untitled;

    let body: React.ReactNode = null;
    if (loading) {
        body = (
            <Centered>
                <Spinner size='20'/>
            </Centered>
        );
    } else if (!error && runs.length === 0) {
        body = (
            <EmptyState
                title={formatMessage({defaultMessage: 'No runs yet'})}
                description={formatMessage({defaultMessage: 'When this Routine fires, each attempt appears here with its status.'})}
                titleLevel={3}
            />
        );
    } else if (!error) {
        body = (
            <HistoryList>
                {runs.map((run) => {
                    let reason = '';
                    if (run.skip_reason && (run.status === 'failed' || run.status === 'skipped')) {
                        reason = formatSkipReason(run.skip_reason, formatMessage);
                    }
                    return (
                        <HistoryRow key={run.id}>
                            <HistoryWhen>
                                {formatDate(run.started_at, {
                                    year: 'numeric',
                                    month: 'short',
                                    day: 'numeric',
                                    hour: 'numeric',
                                    minute: '2-digit',
                                })}
                            </HistoryWhen>
                            <HistoryStatus>
                                {formatStatusLabel(run.status, formatMessage)}
                            </HistoryStatus>
                            <HistoryReason>
                                {reason}
                            </HistoryReason>
                            <Button
                                type='button'
                                size='small'
                                emphasis='quaternary'
                                onClick={() => setLogRun(run)}
                            >
                                <FormattedMessage defaultMessage='View log'/>
                            </Button>
                        </HistoryRow>
                    );
                })}
            </HistoryList>
        );
    }

    return (
        <>
            <AnimatedModalShell
                show={show}
                zIndex='var(--z-confirm-modal)'
                onBackdropClick={onClose}
            >
                <Modal
                    open={show}
                    size='medium'
                    title={formatMessage({defaultMessage: 'Routine history'})}
                    subtitle={subtitle}
                    onClose={onClose}
                    closeLabel={formatMessage({defaultMessage: 'Close'})}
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
            {logRun && (
                <RoutineRunLogModal
                    show={Boolean(logRun)}
                    agentId={agentId}
                    routineId={routineId}
                    run={logRun}
                    onClose={() => setLogRun(null)}
                />
            )}
        </>
    );
};

export default RoutineHistoryModal;
