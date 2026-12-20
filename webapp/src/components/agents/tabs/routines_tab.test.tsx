// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, cleanup, fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import {
    cancelAgentRoutineRun,
    createAgentRoutine,
    deleteAgentRoutine,
    listAgentRoutines,
    runAgentRoutine,
    setAgentRoutineEnabled,
    updateAgentRoutine,
} from '@/client';
import {Routine} from '@/types';

import RoutinesTab from './routines_tab';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const formatMessage = (
        {defaultMessage}: {defaultMessage: string},
        values?: Record<string, string>,
    ) => {
        if (!values) {
            return defaultMessage;
        }
        return defaultMessage.replace(/\{(\w+)\}/g, (_, key: string) => values[key] ?? '');
    };
    const intl = {formatMessage};
    return {
        ...actual,
        useIntl: () => intl,
        FormattedMessage: ({
            defaultMessage,
            values,
        }: {
            defaultMessage: string;
            values?: Record<string, React.ReactNode>;
        }) => {
            if (!values) {
                return defaultMessage;
            }
            const parts = defaultMessage.split(/\{(\w+)\}/);
            return (
                <>
                    {parts.map((part, i) => (i % 2 === 0 ? part : (values[part] ?? `{${part}}`)))}
                </>
            );
        },
    };
});

jest.mock('react-redux', () => ({
    useSelector: (selector: (state: unknown) => unknown) => selector({
        entities: {
            users: {
                currentUserId: 'user_me',
                profiles: {
                    user_me: {
                        timezone: {
                            useAutomaticTimezone: 'false',
                            manualTimezone: 'UTC',
                        },
                    },
                },
            },
            preferences: {
                myPreferences: {

                    // Default Mattermost display: 12-hour clock.
                    'display_settings--use_military_time': {value: 'false'},
                },
            },
        },
    }),
}));

jest.mock('@/client', () => ({
    cancelAgentRoutineRun: jest.fn(),
    createAgentRoutine: jest.fn(),
    deleteAgentRoutine: jest.fn(),
    getAgentRoutineRunLog: jest.fn(),
    listAgentRoutines: jest.fn(),
    listAgentRoutineRuns: jest.fn(),
    runAgentRoutine: jest.fn(),
    setAgentRoutineEnabled: jest.fn(),
    updateAgentRoutine: jest.fn(),
}));

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children, title}: {children: React.ReactNode; title?: React.ReactNode}) => (
        <>
            {children}
            <div>{title}</div>
        </>
    ),
}));

const mockList = listAgentRoutines as jest.MockedFunction<typeof listAgentRoutines>;
const mockUpdate = updateAgentRoutine as jest.MockedFunction<typeof updateAgentRoutine>;
const mockCreate = createAgentRoutine as jest.MockedFunction<typeof createAgentRoutine>;
const mockRemove = deleteAgentRoutine as jest.MockedFunction<typeof deleteAgentRoutine>;
const mockSetEnabled = setAgentRoutineEnabled as jest.MockedFunction<typeof setAgentRoutineEnabled>;
const mockRunNow = runAgentRoutine as jest.MockedFunction<typeof runAgentRoutine>;
const mockCancelRun = cancelAgentRoutineRun as jest.MockedFunction<typeof cancelAgentRoutineRun>;

const AGENT = 'agent1';
const USER = 'user_me';

function makeRoutine(overrides: Partial<Routine> & Pick<Routine, 'id' | 'title'>): Routine {
    return {
        prompt: 'Do work',
        agent_id: AGENT,
        owner_user_id: USER,
        days_of_week: 62,
        time_of_day: '09:00',
        timezone: 'UTC',
        is_recurring: true,
        recurrence: 'weekdays',
        recurrence_interval: 1,
        month_week: 0,
        month_day: 0,
        month: 0,
        enabled: true,
        delivery_mode: 'dm',
        delivery_user_id: USER,
        skill_ids: [],
        next_run_at: 1000,
        last_run_at: 0,
        run_count: 0,
        last_status: '',
        create_at: 1,
        update_at: 10,
        delete_at: 0,
        ...overrides,
    };
}

function renderTab(agentId: string | undefined = AGENT) {
    return render(
        <IntlProvider locale='en'>
            <RoutinesTab agentId={agentId}/>
        </IntlProvider>,
    );
}

function editorDialog() {
    return screen.getByRole('dialog', {name: /routine/i});
}

function openRoutineMenu() {
    fireEvent.click(screen.getByRole('button', {name: 'Routine actions'}));
}

function chooseMenuItem(label: string) {
    openRoutineMenu();
    fireEvent.click(screen.getByRole('button', {name: label}));
}

describe('RoutinesTab', () => {
    beforeEach(() => {
        cleanup();

        // resetAllMocks clears Once queues left by prior tests; clearAllMocks does not.
        jest.resetAllMocks();
        mockList.mockResolvedValue([]);
        mockCreate.mockResolvedValue(makeRoutine({id: 'created1', title: 'Created', enabled: false}));
        mockRemove.mockResolvedValue();
        mockSetEnabled.mockImplementation(async (_agentId, id, enabled) =>
            makeRoutine({id, title: 'Saved', enabled, update_at: 30}),
        );
        mockUpdate.mockImplementation(async (_agentId, id, input) =>
            makeRoutine({
                id,
                title: input.title,
                prompt: input.prompt,
                update_at: (input.updated_at ?? 10) + 1,
            }),
        );
    });

    afterEach(() => {
        cleanup();
    });

    test('Add routine is disabled until the agent has an id', async () => {
        mockList.mockResolvedValue([]);
        let missingAgentId: string | undefined;
        render(
            <IntlProvider locale='en'>
                <RoutinesTab agentId={missingAgentId}/>
            </IntlProvider>,
        );

        await screen.findByText('No Routines yet');
        expect(screen.getByText('Save the agent first, then add Routines from this tab.')).not.toBeNull();
        expect((screen.getByRole('button', {name: 'Add routine'}) as HTMLButtonElement).disabled).toBe(true);
        expect(mockList).not.toHaveBeenCalled();
    });

    test('skipped status shows reason on the alert icon tooltip', async () => {
        mockList.mockResolvedValue([makeRoutine({
            id: 'r1',
            title: 'Morning',
            enabled: true,
            last_run_at: 1_700_000_000_000,
            last_status: 'skipped',
            last_skip_reason: 'agent_unavailable',
        })]);
        renderTab();

        await screen.findByText('Morning');
        expect(screen.getByText('Skipped')).not.toBeNull();
        expect(screen.getByText('Agent unavailable')).not.toBeNull();
        expect(screen.queryByText(/Skipped · Agent unavailable/)).toBeNull();
    });

    test('successful last run omits Succeeded from the row meta', async () => {
        mockList.mockResolvedValue([makeRoutine({
            id: 'r1',
            title: 'Morning',
            enabled: true,
            last_run_at: 1_700_000_000_000,
            last_status: 'success',
        })]);
        renderTab();

        await screen.findByText('Morning');
        expect(screen.getByText(/Last run:/)).not.toBeNull();
        expect(screen.queryByText('Succeeded')).toBeNull();
    });

    test('running status replaces Last run with a spinner and Running label', async () => {
        mockList.mockResolvedValue([makeRoutine({
            id: 'r1',
            title: 'Morning',
            enabled: true,
            last_run_at: 1_700_000_000_000,
            last_status: 'running',
            next_run_at: 1_700_000_100_000,
        })]);
        renderTab();

        await screen.findByText('Morning');
        expect(screen.getByText(/Running/)).not.toBeNull();
        expect(screen.queryByText(/Last run:/)).toBeNull();
        expect(screen.getByText(/Next:/)).not.toBeNull();
    });

    test('enable is list Switch only; modal Save creates disabled without form Enabled', async () => {
        mockList.mockImplementation(async () => {
            if (mockCreate.mock.calls.length > 0) {
                return [
                    makeRoutine({id: 'r1', title: 'Morning', enabled: true}),
                    makeRoutine({id: 'created1', title: 'Draft', enabled: false}),
                ];
            }
            return [makeRoutine({id: 'r1', title: 'Morning', enabled: true})];
        });
        renderTab();

        await screen.findByText('Morning');
        expect(screen.getByText('Weekdays at 9:00 AM UTC')).not.toBeNull();
        expect(screen.getAllByRole('switch')).toHaveLength(1);

        fireEvent.click(screen.getByRole('button', {name: 'Add routine'}));
        const dialog = editorDialog();
        expect(within(dialog).queryByRole('checkbox', {name: 'Enabled'})).toBeNull();
        expect(within(dialog).getByLabelText('Repeat')).not.toBeNull();

        // Footer stays mounted so modal height does not jump; Save disabled until dirty.
        expect((within(dialog).getByRole('button', {name: 'Save'}) as HTMLButtonElement).disabled).toBe(true);
        expect((within(dialog).getByRole('button', {name: 'Cancel'}) as HTMLButtonElement).disabled).toBe(false);

        fireEvent.change(within(dialog).getByLabelText('Title'), {target: {value: 'Draft'}});
        fireEvent.change(within(dialog).getByLabelText('Instructions'), {target: {value: 'Do it'}});
        await waitFor(() => {
            expect((within(dialog).getByRole('button', {name: 'Save'}) as HTMLButtonElement).disabled).toBe(false);
        });
        fireEvent.click(within(dialog).getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockCreate).toHaveBeenCalledWith(
            AGENT,
            expect.objectContaining({title: 'Draft', enabled: false}),
        ));
        expect(mockSetEnabled).not.toHaveBeenCalled();
        await waitFor(() => expect(screen.queryByRole('dialog', {name: /routine/i})).toBeNull());
        await screen.findByText('Draft');
    });

    test('clicking the list row opens the edit modal', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning'})]);
        renderTab();

        await screen.findByText('Morning');
        fireEvent.click(screen.getByText('Morning'));
        expect(editorDialog()).not.toBeNull();
        expect(within(editorDialog()).getByDisplayValue('Morning')).not.toBeNull();
    });

    test('enable Switch does not open the edit modal', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', enabled: true})]);
        renderTab();

        await screen.findByText('Morning');
        fireEvent.click(screen.getByRole('switch', {name: 'Enabled'}));
        await waitFor(() => expect(mockSetEnabled).toHaveBeenCalledWith(AGENT, 'r1', false));
        expect(screen.queryByRole('dialog', {name: /routine/i})).toBeNull();
    });

    test('edit modal Save persists the title change', async () => {
        mockList.mockImplementation(async () => {
            if (mockUpdate.mock.calls.length > 0) {
                return [makeRoutine({id: 'r1', title: 'Evening', update_at: 11})];
            }
            return [makeRoutine({id: 'r1', title: 'Morning'})];
        });
        renderTab();

        await screen.findByText('Morning');
        chooseMenuItem('Edit');
        const dialog = await screen.findByRole('dialog', {name: /Edit routine/});
        expect(within(dialog).getByText('Morning')).not.toBeNull();
        fireEvent.change(within(dialog).getByLabelText('Title'), {target: {value: 'Evening'}});
        fireEvent.click(within(dialog).getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockUpdate).toHaveBeenCalledWith(
            AGENT,
            'r1',
            expect.objectContaining({title: 'Evening', updated_at: 10}),
        ));
        await waitFor(() => expect(screen.queryByRole('dialog', {name: /routine/i})).toBeNull());
        await screen.findByText('Evening');
    });

    test('list mutations stay locked while modal Save is in flight', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', enabled: true})]);

        let resolveUpdate!: (value: Routine) => void;
        const pendingUpdate = new Promise<Routine>((resolve) => {
            resolveUpdate = resolve;
        });
        mockUpdate.mockReturnValueOnce(pendingUpdate);

        renderTab();
        await screen.findByText('Morning');

        chooseMenuItem('Edit');
        const dialog = editorDialog();
        fireEvent.change(within(dialog).getByLabelText('Title'), {target: {value: 'Evening'}});
        fireEvent.click(within(dialog).getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockUpdate).toHaveBeenCalled());
        await waitFor(() => {
            expect((screen.getByRole('button', {name: 'Routine actions'}) as HTMLButtonElement).disabled).toBe(true);
        });
        expect((screen.getByRole('switch', {name: 'Enabled'}) as HTMLButtonElement).disabled).toBe(true);
        expect((screen.getByRole('button', {name: 'Add routine'}) as HTMLButtonElement).disabled).toBe(true);

        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Evening', enabled: true, update_at: 11})]);
        await act(async () => {
            resolveUpdate(makeRoutine({id: 'r1', title: 'Evening', enabled: true, update_at: 11}));
        });

        await waitFor(() => expect(screen.queryByRole('dialog', {name: /routine/i})).toBeNull());
        await waitFor(() => {
            expect((screen.getByRole('button', {name: 'Routine actions'}) as HTMLButtonElement).disabled).toBe(false);
        });
    });

    test('setEnabled response advances updatedAt for a later edit Save', async () => {
        // Persistent list mock — React Strict Mode remounts and would burn Once stubs.
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'First', enabled: true})]);
        mockSetEnabled.mockResolvedValue(
            makeRoutine({id: 'r1', title: 'First', enabled: false, update_at: 77, next_run_at: 0}),
        );

        renderTab();
        await screen.findByText('First');

        fireEvent.click(screen.getByRole('switch', {name: 'Enabled'}));
        await waitFor(() => expect(mockSetEnabled).toHaveBeenCalledWith(AGENT, 'r1', false));

        chooseMenuItem('Edit');
        const dialog = editorDialog();
        fireEvent.change(within(dialog).getByLabelText('Title'), {target: {value: 'First edited'}});
        fireEvent.click(within(dialog).getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockUpdate).toHaveBeenCalledWith(
            AGENT,
            'r1',
            expect.objectContaining({title: 'First edited', updated_at: 77}),
        ));
    });

    test('modal Save failure keeps the dialog open with an error', async () => {
        mockList.mockResolvedValue([]);
        mockCreate.mockRejectedValue(new Error('network'));
        renderTab();

        await screen.findByText('No Routines yet');
        fireEvent.click(screen.getByRole('button', {name: 'Add routine'}));
        const dialog = await screen.findByRole('dialog', {name: 'New routine'});
        fireEvent.change(within(dialog).getByLabelText('Title'), {target: {value: 'Draft'}});
        fireEvent.change(within(dialog).getByLabelText('Instructions'), {target: {value: 'Go'}});
        fireEvent.click(within(dialog).getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(within(dialog).getByText('network')).not.toBeNull());
        expect(screen.getByRole('dialog', {name: 'New routine'})).not.toBeNull();
        expect(within(dialog).getByLabelText('Title')).toHaveProperty('value', 'Draft');
    });

    test('Run Routine now calls the run API and refreshes the row', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', enabled: true, next_run_at: 100})]);
        mockRunNow.mockResolvedValue(makeRoutine({
            id: 'r1',
            title: 'Morning',
            enabled: true,
            last_status: 'running',
            last_run_at: 200,
            next_run_at: 300,
            update_at: 40,
        }));

        renderTab();
        await screen.findByText('Morning');
        chooseMenuItem('Run Routine now');

        await waitFor(() => expect(mockRunNow).toHaveBeenCalledWith(AGENT, 'r1'));
        await waitFor(() => expect(screen.getByText(/Running/)).not.toBeNull());
        expect(screen.queryByText(/Last run:/)).toBeNull();
    });

    test('Run Routine now requires the Routine to be enabled', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Draft', enabled: false})]);
        renderTab();
        await screen.findByText('Draft');
        chooseMenuItem('Run Routine now');

        await waitFor(() => expect(screen.getByText('Enable the Routine before running it.')).not.toBeNull());
        expect(mockRunNow).not.toHaveBeenCalled();
    });

    test('idle rows have no Cancel run action', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', last_status: 'success', last_run_at: 100})]);
        renderTab();
        await screen.findByText('Morning');
        expect(screen.queryByRole('button', {name: 'Cancel run'})).toBeNull();
    });

    test.each([
        {
            name: 'confirming cancels the run and shows Canceled on the row',
            confirm: true,
            result: 'canceled' as const,
            expectText: /Canceled/,
        },
        {
            name: 'a run that already finished shows a stable error',
            confirm: true,
            result: 'conflict' as const,
            expectText: /This run already finished\./,
        },
        {
            name: 'Keep running dismisses without canceling',
            confirm: false,
            result: 'canceled' as const,
            expectText: /Running/,
        },
    ])('$name', async ({confirm, result, expectText}) => {
        mockList.mockResolvedValue([makeRoutine({
            id: 'r1',
            title: 'Morning',
            last_status: 'running',
            last_run_at: 1_700_000_000_000,
        })]);
        if (result === 'canceled') {
            mockCancelRun.mockResolvedValue(makeRoutine({
                id: 'r1',
                title: 'Morning',
                last_status: 'failed',
                last_skip_reason: 'canceled',
                last_run_at: 1_700_000_000_000,
                update_at: 50,
            }));
        } else {
            mockCancelRun.mockRejectedValue(Object.assign(new Error('routine is not running'), {status_code: 409}));
        }

        renderTab();
        await screen.findByText('Morning');
        fireEvent.click(screen.getByRole('button', {name: 'Cancel run'}));

        const dialog = await screen.findByRole('dialog', {name: 'Cancel this run?'});
        if (confirm) {
            fireEvent.click(within(dialog).getByRole('button', {name: 'Cancel run'}));
            await waitFor(() => expect(mockCancelRun).toHaveBeenCalledWith(AGENT, 'r1'));
        } else {
            fireEvent.click(within(dialog).getByRole('button', {name: 'Keep running'}));
        }

        await waitFor(() => expect(screen.getByText(expectText)).not.toBeNull());
        if (!confirm) {
            expect(mockCancelRun).not.toHaveBeenCalled();
            return;
        }
        if (result === 'canceled') {
            expect(screen.getByText(/Last run:/)).not.toBeNull();
            await waitFor(() => expect(screen.queryByRole('button', {name: 'Cancel run'})).toBeNull());
            expect(screen.queryByText('Failed')).toBeNull();
        }
    });
});
