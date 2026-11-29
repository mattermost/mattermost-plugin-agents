// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';

import {SquareIcon} from '@mattermost/compass-icons/components';
import {WithTooltip} from '@mattermost/shared/components/tooltip';

interface StopGeneratingButtonProps {
    onStop: () => void;

    // Called once the button is on screen: the host composer supports the send slot.
    onShown?: () => void;
}

// Takes the place of the host's send button in the agent composer while the agent is answering.
// Styled to match the host send button (44x32, --radius-s, --button-bg); a plain button because the
// host's own class names are internal. Always enabled, whatever the draft holds.
const StopGeneratingButton = ({onStop, onShown}: StopGeneratingButtonProps) => {
    const intl = useIntl();

    useEffect(() => {
        onShown?.();
    }, [onShown]);

    const label = intl.formatMessage({defaultMessage: 'Stop generating'});

    return (
        <WithTooltip title={label}>
            <StopButton
                type='button'
                aria-label={label}
                data-testid='StopGeneratingButton'
                onClick={onStop}
            >
                <SquareIcon
                    size={18}
                    color='currentColor'
                />
            </StopButton>
        </WithTooltip>
    );
};

const StopButton = styled.button`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 44px;
    height: 32px;
    padding: 0;
    border: none;
    border-radius: var(--radius-s);
    background: var(--button-bg);
    color: var(--button-color);
    cursor: pointer;

    &:hover {
        background: color-mix(in srgb, var(--button-bg) 90%, black);
    }

    &:focus-visible {
        outline: 2px solid var(--button-bg);
        outline-offset: 2px;
    }
`;

export default StopGeneratingButton;
