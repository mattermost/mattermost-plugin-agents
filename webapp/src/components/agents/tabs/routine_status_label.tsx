// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';
import {AlertCircleOutlineIcon, AlertOutlineIcon} from '@mattermost/compass-icons/components';

import {WithTooltip} from '@mattermost/shared/components/tooltip';

import {
    formatSkipReason,
    formatStatusLabel,
    isCanceledRun,
} from './routines_tab_model';

type Props = {
    status: string;
    skipReason?: string;
};

const StatusInline = styled.span`
    display: inline-flex;
    align-items: center;
    gap: var(--spacing-xxs);
`;

const ReasonTrigger = styled.button<{$tone: 'error' | 'warning'}>`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    margin: 0;
    padding: 0;
    border: none;
    background: transparent;
    color: ${({$tone}) => ($tone === 'error' ? 'var(--error-text)' : 'var(--away-indicator)')};
    cursor: help;
    line-height: 0;

    &:focus-visible {
        outline: 2px solid var(--button-bg);
        outline-offset: 2px;
        border-radius: var(--radius-s);
    }
`;

/**
 * Status text with an alert/warning icon when a skip or failure reason is set.
 * The reason lives in the icon tooltip instead of inline copy.
 */
const RoutineStatusLabel = ({status, skipReason}: Props) => {
    const intl = useIntl();
    if (isCanceledRun(status, skipReason)) {
        return <StatusInline>{intl.formatMessage({defaultMessage: 'Canceled'})}</StatusInline>;
    }
    const label = formatStatusLabel(status, intl.formatMessage);
    const reason = skipReason ? formatSkipReason(skipReason, intl.formatMessage) : '';
    const showReasonIcon = Boolean(reason) && (status === 'failed' || status === 'skipped');
    const tone = status === 'failed' ? 'error' : 'warning';
    const Glyph = status === 'failed' ? AlertCircleOutlineIcon : AlertOutlineIcon;

    return (
        <StatusInline>
            {label}
            {showReasonIcon && (
                <WithTooltip title={reason}>
                    <ReasonTrigger
                        type='button'
                        $tone={tone}
                        aria-label={reason}
                    >
                        <Glyph size={12}/>
                    </ReasonTrigger>
                </WithTooltip>
            )}
        </StatusInline>
    );
};

export default RoutineStatusLabel;
