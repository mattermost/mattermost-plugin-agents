// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen} from '@testing-library/react';

import {copyToClipboard} from '@/utils/clipboard';

import ProjectAgentHandle from './project_agent_handle';

jest.mock('@/utils/clipboard', () => ({
    copyToClipboard: jest.fn(),
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const real = actual.createIntl({locale: 'en', defaultLocale: 'en', onError: () => null});
    return {
        ...actual,
        useIntl: () => ({
            formatMessage: (descriptor: {defaultMessage: string}, values?: Record<string, string>) => real.formatMessage({id: descriptor.defaultMessage, ...descriptor}, values),
        }),
        FormattedMessage: ({defaultMessage, values}: {defaultMessage: string; values?: Record<string, React.ReactNode>}) => (
            <>
                {defaultMessage.split(/(\{\w+\})/).map((part, i) => {
                    const key = part.match(/^\{(\w+)\}$/)?.[1];

                    // eslint-disable-next-line react/no-array-index-key -- static split of a fixed message
                    return <React.Fragment key={i}>{key && values ? values[key] : part}</React.Fragment>;
                })}
            </>
        ),
    };
});

const mockedCopy = copyToClipboard as jest.MockedFunction<typeof copyToClipboard>;

describe('ProjectAgentHandle', () => {
    beforeEach(() => {
        mockedCopy.mockReset();
    });

    test('shows the mention handle', () => {
        render(<ProjectAgentHandle username='q4-agent'/>);
        expect(screen.getByTestId('project-agent-handle').textContent).toContain('Mention @q4-agent to talk to the agent');
    });

    test('renders nothing without a username', () => {
        const {container} = render(<ProjectAgentHandle username=''/>);
        expect(container.textContent).toBe('');
    });

    test.each([
        {name: 'a successful copy is announced', copied: true, label: 'Copied @q4-agent', status: 'Copied @q4-agent to the clipboard'},
        {name: 'a failed copy announces nothing', copied: false, label: 'Copy @q4-agent', status: ''},
    ])('$name', async ({copied, label, status}) => {
        mockedCopy.mockResolvedValue(copied);
        render(<ProjectAgentHandle username='q4-agent'/>);

        await act(async () => {
            fireEvent.click(screen.getByRole('button', {name: 'Copy @q4-agent'}));
        });

        expect(mockedCopy).toHaveBeenCalledWith('@q4-agent');
        expect(screen.getByRole('button', {name: label})).not.toBeNull();
        expect(screen.getByRole('status').textContent).toBe(status);
    });
});
