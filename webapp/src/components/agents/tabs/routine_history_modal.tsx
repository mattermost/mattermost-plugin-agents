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
    gap: var(--spacing-s);
    margin: 0;
    padding: 0;
    list-style: none;
`;

const HistoryRow = styled.li`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxs);
    padding: var(--spacing-m);
    border: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
    border-radius: var(--radius-s);
`;

const HistoryMeta = styled.div`
    color: var(--center-channel-color-muted, rgba(var(--center-channel-color-rgb), 0.75));
    font-size: var(--font-size-75);
`;

const HistoryStatus = styled.div`
    font-weight: var(--font-weight-semibold);
`;

const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

const RoutineHistoryModal = ({show, agentId, routineId, routineTitle, onClose}: Props) => {
    const intl = useIntl();
    const mountedRef = useRef(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState<string | null>(null);
    const [runs, setRuns] = useState<RoutineRun[]>([]);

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
            setError(err.message || intl.formatMessage({defaultMessage: 'Failed to load run history'}));
            setLoading(false);
        });
        return () => {
            cancelled = true;
        };
    }, [show, agentId, routineId, intl]);

    let body: React.ReactNode = null;
    if (loading) {
        body = (
            <Centered>
                <Spinner size='large'/>
            </Centered>
        );
    } else if (!error && runs.length === 0) {
        body = (
            <EmptyState
                title={intl.formatMessage({defaultMessage: 'No runs yet'})}
                description={intl.formatMessage({defaultMessage: 'When this Routine fires, each attempt appears here with its status.'})}
                titleLevel={3}
            />
        );
    } else if (!error) {
        body = (
            <HistoryList>
                {runs.map((run) => (
                    <HistoryRow key={run.id}>
                        <HistoryStatus>
                            {formatStatusLabel(run.status, intl.formatMessage)}
                        </HistoryStatus>
                        <HistoryMeta>
                            {intl.formatDate(run.started_at, {
                                year: 'numeric',
                                month: 'short',
                                day: 'numeric',
                                hour: 'numeric',
                                minute: '2-digit',
                            })}
                            {run.skip_reason ? ` · ${formatSkipReason(run.skip_reason, intl.formatMessage)}` : ''}
                        </HistoryMeta>
                    </HistoryRow>
                ))}
            </HistoryList>
        );
    }

    return (
        <AnimatedModalShell
            show={show}
            zIndex='var(--z-confirm-modal)'
            onBackdropClick={onClose}
        >
            <Modal
                open={show}
                size='medium'
                title={intl.formatMessage(
                    {defaultMessage: 'Run history · {title}'},
                    {title: routineTitle || intl.formatMessage({defaultMessage: 'Untitled Routine'})},
                )}
                onClose={onClose}
                closeLabel={intl.formatMessage({defaultMessage: 'Close'})}
                footer={(
                    <Button
                        emphasis='tertiary'
                        onClick={onClose}
                    >
                        <FormattedMessage defaultMessage='Close'/>
                    </Button>
                )}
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

export default RoutineHistoryModal;
