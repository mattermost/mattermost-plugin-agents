// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import styled from 'styled-components';

import {Spinner} from '@mattermost/compass-ui/components/spinner';

import RoutineStatusLabel from './routine_status_label';

type Props = {
    lastRunAt: number;
    lastStatus: string;
    lastSkipReason: string;
    nextRunAt: number;
};

const RunningInline = styled.span`
    display: inline-flex;
    align-items: center;
    gap: var(--spacing-xxs);
`;

/**
 * Row meta under the title: Last run / Next, or a left-aligned spinner + Running
 * while the Routine’s last status is actively running.
 */
const RoutineRowRunMeta = ({lastRunAt, lastStatus, lastSkipReason, nextRunAt}: Props) => {
    const intl = useIntl();
    const next = nextRunAt > 0 ?
        new Date(nextRunAt).toLocaleString() :
        intl.formatMessage({defaultMessage: '—'});

    if (lastStatus === 'running') {
        return (
            <>
                <RunningInline>
                    <Spinner
                        size='16'
                        aria-hidden={true}
                    />
                    <FormattedMessage defaultMessage='Running'/>
                </RunningInline>
                {' · '}
                <FormattedMessage
                    defaultMessage='Next: {next}'
                    values={{next}}
                />
            </>
        );
    }

    return (
        <FormattedMessage
            defaultMessage='Last run: {last} · Next: {next}'
            values={{
                last: lastRunAt > 0 ? (
                    <>
                        {new Date(lastRunAt).toLocaleString()}
                        {(lastStatus === 'failed' || lastStatus === 'skipped') && (
                            <>
                                {' · '}
                                <RoutineStatusLabel
                                    status={lastStatus}
                                    skipReason={lastSkipReason}
                                />
                            </>
                        )}
                    </>
                ) : intl.formatMessage({defaultMessage: 'Never'}),
                next,
            }}
        />
    );
};

export default RoutineRowRunMeta;
