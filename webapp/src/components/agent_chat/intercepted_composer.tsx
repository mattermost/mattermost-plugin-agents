// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useState} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';
import SendOutlineIcon from '@mattermost/compass-icons/components/send-outline';

import {Icon} from '@mattermost/compass-ui/components/icon';
import {IconButton} from '@mattermost/compass-ui/components/icon-button';

interface InterceptedComposerProps {
    placeholder: string;
    disabled: boolean;
    onSend: (message: string) => Promise<boolean>;
}

// Lightweight unbound composer used when the embed host supplies onBeforeSend
// to intercept the first message (e.g., to bind a thread via /assistant/start)
// instead of letting the host AdvancedTextEditor post an unbound DM message.
const InterceptedComposer = ({placeholder, disabled, onSend}: InterceptedComposerProps) => {
    const intl = useIntl();
    const [message, setMessage] = useState('');

    const submit = useCallback(async () => {
        const trimmed = message.trim();
        if (!trimmed || disabled) {
            return;
        }
        const sent = await onSend(trimmed);
        if (sent) {
            setMessage('');
        }
    }, [message, disabled, onSend]);

    const handleSubmit = useCallback((e: React.FormEvent) => {
        e.preventDefault();
        submit();
    }, [submit]);

    const handleKeyDown = useCallback((e: React.KeyboardEvent<HTMLTextAreaElement>) => {
        if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
            e.preventDefault();
            submit();
        }
    }, [submit]);

    const canSend = Boolean(message.trim()) && !disabled;

    return (
        <ComposerForm
            onSubmit={handleSubmit}
            data-testid='agent-chat-intercepted-composer'
        >
            <ComposerInput
                rows={2}
                value={message}
                disabled={disabled}
                placeholder={placeholder}
                aria-label={placeholder}
                onChange={(e) => setMessage(e.target.value)}
                onKeyDown={handleKeyDown}
            />
            <ComposerActions>
                <IconButton
                    type='submit'
                    size='small'
                    disabled={!canSend}
                    icon={<Icon glyph={<SendOutlineIcon/>}/>}
                    aria-label={intl.formatMessage({defaultMessage: 'Send message'})}
                />
            </ComposerActions>
        </ComposerForm>
    );
};

const ComposerForm = styled.form`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
    width: 100%;
    padding: var(--spacing-s) var(--spacing-m);
    border: var(--border-default);
    border-radius: var(--radius-m);
    background: var(--center-channel-bg);

    &:focus-within {
        border-color: var(--button-bg);
    }
`;

const ComposerInput = styled.textarea`
    width: 100%;
    min-height: 44px;
    max-height: 160px;
    padding: 0;
    border: 0;
    resize: none;
    background: transparent;
    color: var(--center-channel-color);
    font-family: var(--font-family-body);
    font-size: var(--font-size-100);
    line-height: var(--line-height-200);

    &:focus {
        outline: none;
    }

    &::placeholder {
        color: rgba(var(--center-channel-color-rgb), 0.56);
    }
`;

const ComposerActions = styled.div`
    display: flex;
    align-items: center;
    justify-content: flex-end;
`;

export default InterceptedComposer;
