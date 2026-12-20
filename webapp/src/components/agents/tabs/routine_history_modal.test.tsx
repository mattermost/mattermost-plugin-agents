// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen} from '@testing-library/react';

import {listAgentRoutineRuns} from '@/client';
import {RoutineRun} from '@/types';

import RoutineHistoryModal from './routine_history_modal';

jest.mock('react-intl', () => {
    const formatMessage = ({defaultMessage}: {defaultMessage: string}, values?: Record<string, unknown>) => {
        if (!values) {
            return defaultMessage;
        }
        return defaultMessage.replace(/\{(\w+)\}/g, (_: string, key: string) => String(values[key] ?? ''));
    };
    const formatDate = (value: number) => `date:${value}`;
    return {
        useIntl: () => ({formatMessage, formatDate}),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => <>{defaultMessage}</>,
    };
});

jest.mock('@/client', () => ({
    listAgentRoutineRuns: jest.fn(),
    getAgentRoutineRunLog: jest.fn(),
}));

jest.mock('./routine_run_log_modal', () => ({
    __esModule: true,
    default: ({show, run}: {show: boolean; run: {id: string} | null}) => (
        show ? <div data-testid='routine-run-log'>{`log:${run?.id ?? ''}`}</div> : null
    ),
}));

const mockList = listAgentRoutineRuns as jest.MockedFunction<typeof listAgentRoutineRuns>;

function makeRun(overrides: Partial<RoutineRun> = {}): RoutineRun {
    return {
        id: 'run_1',
        routine_id: 'routine_1',
        agent_id: 'agent_1',
        scheduled_for: 1000,
        started_at: 1000,
        finished_at: 2000,
        status: 'skipped',
        skip_reason: 'agent_unavailable',
        conversation_id: 'conv_1',
        create_at: 1000,
        ...overrides,
    };
}

describe('RoutineHistoryModal', () => {
    beforeEach(() => {
        mockList.mockReset();
    });

    test('titles the modal Routine history with the routine subtitle and shows reason + View log', async () => {
        mockList.mockResolvedValue([makeRun()]);

        render(
            <RoutineHistoryModal
                show={true}
                agentId='agent_1'
                routineId='routine_1'
                routineTitle='Morning brief'
                onClose={jest.fn()}
            />,
        );

        expect(await screen.findByText('Routine history')).not.toBeNull();
        expect(screen.getByText('Morning brief')).not.toBeNull();
        expect(screen.getByText('Skipped')).not.toBeNull();
        expect(screen.getByText('Agent unavailable')).not.toBeNull();

        fireEvent.click(screen.getByRole('button', {name: 'View log'}));
        expect(await screen.findByTestId('routine-run-log')).not.toBeNull();
        expect(screen.getByTestId('routine-run-log').textContent).toBe('log:run_1');
    });

    test.each([
        {reason: 'canceled', label: 'Canceled'},
        {reason: 'interrupted', label: 'Interrupted by a server restart'},
    ])('shows a failed run with reason $reason in the reason column', async ({reason, label}) => {
        mockList.mockResolvedValue([makeRun({status: 'failed', skip_reason: reason})]);

        render(
            <RoutineHistoryModal
                show={true}
                agentId='agent_1'
                routineId='routine_1'
                routineTitle='Morning brief'
                onClose={jest.fn()}
            />,
        );

        expect(await screen.findByText('Failed')).not.toBeNull();
        expect(screen.getByText(label)).not.toBeNull();
    });
});
