// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen, waitFor} from '@testing-library/react';

import {getAgentRoutineRunLog} from '@/client';
import {RoutineRun} from '@/types';

import RoutineRunLogModal from './routine_run_log_modal';

const formatMessage = ({defaultMessage}: {defaultMessage: string}, values?: Record<string, unknown>) => {
    if (!values) {
        return defaultMessage;
    }
    return defaultMessage.replace(/\{(\w+)\}/g, (_: string, key: string) => String(values[key] ?? ''));
};
const formatDate = (value: number) => `date:${value}`;

jest.mock('react-intl', () => ({
    useIntl: () => ({formatMessage, formatDate}),
    FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => <>{defaultMessage}</>,
}));

jest.mock('@/client', () => ({
    getAgentRoutineRunLog: jest.fn(),
}));

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => <>{children}</>,
}));

const mockGetLog = getAgentRoutineRunLog as jest.MockedFunction<typeof getAgentRoutineRunLog>;

const run: RoutineRun = {
    id: 'run_1',
    routine_id: 'routine_1',
    agent_id: 'agent_1',
    scheduled_for: 1000,
    started_at: 1000,
    finished_at: 2000,
    status: 'success',
    conversation_id: 'conv_1',
    create_at: 1000,
};

describe('RoutineRunLogModal', () => {
    beforeEach(() => {
        mockGetLog.mockReset();
    });

    test('renders conversation turn text from the run log API', async () => {
        mockGetLog.mockResolvedValue({
            run,
            conversation: {
                id: 'conv_1',
                user_id: 'user_1',
                bot_id: 'bot_1',
                channel_id: null,
                root_post_id: null,
                title: '',
                operation: 'routine',
                turns: [{
                    id: 'turn_1',
                    post_id: null,
                    role: 'assistant',
                    content: [{type: 'text', text: 'routine reply'}],
                    tokens_in: 0,
                    tokens_out: 0,
                    sequence: 1,
                    status: 'complete',
                }],
            },
        });

        render(
            <RoutineRunLogModal
                show={true}
                agentId='agent_1'
                routineId='routine_1'
                run={run}
                onClose={jest.fn()}
            />,
        );

        await waitFor(() => {
            expect(mockGetLog).toHaveBeenCalledWith('agent_1', 'routine_1', 'run_1');
        });
        expect(await screen.findByText('routine reply')).not.toBeNull();
        expect(screen.getByText(/Run log/)).not.toBeNull();
    });
});
