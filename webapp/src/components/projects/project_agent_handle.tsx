// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import styled from 'styled-components';
import {CheckIcon, ContentCopyIcon} from '@mattermost/compass-icons/components';

import {Icon} from '@mattermost/compass-ui/components/icon';
import {IconButton} from '@mattermost/compass-ui/components/icon-button';

import {VisuallyHidden} from '@/components/visually_hidden';
import {copyToClipboard} from '@/utils/clipboard';

// The @username people mention to reach the project agent, with a copy button.
const ProjectAgentHandle = ({username}: {username: string}) => {
    const intl = useIntl();
    const [copied, setCopied] = useState(false);
    const resetTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

    useEffect(() => () => {
        if (resetTimer.current) {
            clearTimeout(resetTimer.current);
        }
    }, []);

    if (!username) {
        return null;
    }
    const handle = `@${username}`;

    const copy = async () => {
        if (!await copyToClipboard(handle)) {
            return;
        }
        setCopied(true);
        if (resetTimer.current) {
            clearTimeout(resetTimer.current);
        }
        resetTimer.current = setTimeout(() => setCopied(false), 2000);
    };

    const copyLabel = copied ? intl.formatMessage({defaultMessage: 'Copied {handle}'}, {handle}) : intl.formatMessage({defaultMessage: 'Copy {handle}'}, {handle});

    return (
        <Row data-testid='project-agent-handle'>
            <Label>
                <FormattedMessage
                    defaultMessage='Mention {handle} to talk to the agent'
                    values={{handle: <Handle>{handle}</Handle>}}
                />
            </Label>
            <IconButton
                icon={<Icon glyph={copied ? <CheckIcon/> : <ContentCopyIcon/>}/>}
                size='x-small'
                onClick={copy}
                aria-label={copyLabel}
                title={copyLabel}
                data-testid='project-agent-handle-copy'
            />
            <VisuallyHidden
                role='status'
                aria-live='polite'
            >
                {copied ? intl.formatMessage({defaultMessage: 'Copied {handle} to the clipboard'}, {handle}) : ''}
            </VisuallyHidden>
        </Row>
    );
};

export default ProjectAgentHandle;

const Row = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-xxs, 4px);
    min-width: 0;
`;

const Label = styled.span`
    min-width: 0;
    overflow: hidden;
    color: rgba(var(--center-channel-color-rgb), 0.64);
    font-size: 12px;
    line-height: 16px;
    text-overflow: ellipsis;
    white-space: nowrap;
`;

const Handle = styled.span`
    color: var(--center-channel-color);
    font-weight: 600;
    user-select: all;
`;
