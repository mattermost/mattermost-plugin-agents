// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {createRef} from 'react';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import {
    createAgentRoutine,
    deleteAgentRoutine,
    listAgentRoutines,
    setAgentRoutineEnabled,
    updateAgentRoutine,
} from '@/client';
import {Routine} from '@/types';

import RoutinesTab, {type RoutinesTabHandle} from './routines_tab';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
    return {
        ...actual,
        useIntl: () => intl,
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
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
        },
    }),
}));

jest.mock('@/client', () => ({
    createAgentRoutine: jest.fn(),
    deleteAgentRoutine: jest.fn(),
    listAgentRoutines: jest.fn(),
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

async function flushExpectingError(ref: React.RefObject<RoutinesTabHandle | null>, agentId: string, message: string) {
    let caught: unknown;
    await act(async () => {
        try {
            await ref.current!.flush(agentId);
        } catch (err) {
            caught = err;
        }
    });
    expect(caught).toEqual(expect.objectContaining({message}));
}

function renderTab(agentId: string = AGENT) {
    const ref = createRef<RoutinesTabHandle>();
    render(
        <IntlProvider locale='en'>
            <RoutinesTab
                ref={ref}
                agentId={agentId}
                onDirtyChange={jest.fn()}
            />
        </IntlProvider>,
    );
    return ref;
}

describe('RoutinesTab', () => {
    beforeEach(() => {
        jest.clearAllMocks();
        mockCreate.mockResolvedValue(makeRoutine({id: 'created1', title: 'Created'}));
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

    test('enable is list Switch only; create persists disabled without form Enabled', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', enabled: true})]);
        mockCreate.mockResolvedValue(makeRoutine({id: 'created1', title: 'Draft', enabled: false}));
        const ref = renderTab();

        await screen.findByText('Morning');
        expect(screen.getAllByRole('switch')).toHaveLength(1);

        fireEvent.click(screen.getByRole('button', {name: 'Add Routine'}));
        expect(screen.queryByRole('checkbox', {name: 'Enabled'})).toBeNull();
        expect(screen.getByRole('checkbox', {name: 'Recurring'})).not.toBeNull();

        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'Draft'}});
        fireEvent.change(screen.getByLabelText('Instructions'), {target: {value: 'Do it'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));

        await act(async () => {
            await ref.current!.flush(AGENT);
        });

        expect(mockCreate).toHaveBeenCalledWith(
            AGENT,
            expect.objectContaining({title: 'Draft', enabled: false}),
        );
        expect(mockSetEnabled).not.toHaveBeenCalled();
    });

    test('edit, Back, then flush persists the title change (sticky Save path)', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning'})]);
        const ref = renderTab();

        await screen.findByText('Morning');
        fireEvent.click(screen.getByRole('button', {name: 'Edit'}));
        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'Evening'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));

        await waitFor(() => expect(screen.getByText('Evening')).not.toBeNull());
        await act(async () => {
            await ref.current!.flush(AGENT);
        });

        expect(mockUpdate).toHaveBeenCalledWith(
            AGENT,
            'r1',
            expect.objectContaining({title: 'Evening', updated_at: 10}),
        );
    });

    test('list mutations stay locked while flush is in flight', async () => {
        mockList.mockResolvedValue([makeRoutine({id: 'r1', title: 'Morning', enabled: true})]);

        let resolveUpdate!: (value: Routine) => void;
        const pendingUpdate = new Promise<Routine>((resolve) => {
            resolveUpdate = resolve;
        });
        mockUpdate.mockReturnValueOnce(pendingUpdate);

        const ref = renderTab();
        await screen.findByText('Morning');

        fireEvent.click(screen.getByRole('button', {name: 'Edit'}));
        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'Evening'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));
        await waitFor(() => expect(screen.getByText('Evening')).not.toBeNull());

        let flushDone = false;
        let flushPromise!: Promise<void>;
        await act(async () => {
            flushPromise = ref.current!.flush(AGENT).then(() => {
                flushDone = true;
            });
        });

        await waitFor(() => expect(mockUpdate).toHaveBeenCalled());
        await waitFor(() => {
            expect((screen.getByRole('button', {name: 'Edit'}) as HTMLButtonElement).disabled).toBe(true);
        });
        expect(flushDone).toBe(false);

        const enableSwitch = screen.getByRole('switch', {name: 'Enabled'});
        expect((enableSwitch as HTMLButtonElement).disabled).toBe(true);
        expect((screen.getByRole('button', {name: 'Add Routine'}) as HTMLButtonElement).disabled).toBe(true);
        expect((screen.getByRole('button', {name: 'Delete'}) as HTMLButtonElement).disabled).toBe(true);

        fireEvent.click(enableSwitch);
        fireEvent.click(screen.getByRole('button', {name: 'Edit'}));
        fireEvent.click(screen.getByRole('button', {name: 'Add Routine'}));

        expect(enableSwitch).toHaveProperty('checked', true);
        expect(screen.queryByLabelText('Title')).toBeNull();
        expect(screen.getByText('Evening')).not.toBeNull();
        expect(screen.queryByText('Untitled Routine')).toBeNull();

        await act(async () => {
            resolveUpdate(makeRoutine({
                id: 'r1',
                title: 'Evening',
                enabled: true,
                update_at: 11,
            }));
            await flushPromise;
        });
        expect(flushDone).toBe(true);
        expect((screen.getByRole('button', {name: 'Edit'}) as HTMLButtonElement).disabled).toBe(false);
    });

    test('setEnabled response advances updatedAt before a later flush failure', async () => {
        mockList.mockResolvedValue([
            makeRoutine({id: 'r1', title: 'First', enabled: true}),
            makeRoutine({id: 'r2', title: 'Second', enabled: true}),
        ]);
        mockSetEnabled.mockResolvedValueOnce(
            makeRoutine({id: 'r1', title: 'First', enabled: false, update_at: 77, next_run_at: 0}),
        );
        mockUpdate.mockRejectedValueOnce(new Error('r2 failed'));

        const ref = renderTab();
        await screen.findByText('First');

        const toggles = screen.getAllByRole('switch');
        fireEvent.click(toggles[0]);

        fireEvent.click(screen.getAllByRole('button', {name: 'Edit'})[1]);
        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'Second edited'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));

        await flushExpectingError(ref, AGENT, 'r2 failed');
        expect(mockSetEnabled).toHaveBeenCalledWith(AGENT, 'r1', false);

        // After setEnabled advanced r1's version to 77, a later edit must send that CAS token.
        fireEvent.click(screen.getAllByRole('button', {name: 'Edit'})[0]);
        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'First edited'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));
        await waitFor(() => expect(screen.getByText('First edited')).not.toBeNull());

        mockUpdate.mockClear();
        mockUpdate.mockImplementation(async (_agentId, id, input) =>
            makeRoutine({id, title: input.title, prompt: input.prompt, update_at: 99}),
        );
        mockSetEnabled.mockClear();

        await act(async () => {
            await ref.current!.flush(AGENT);
        });

        // r2 still needs the title update; r1 enable is already reconciled after setEnabled.
        expect(mockUpdate).toHaveBeenCalledWith(
            AGENT,
            'r2',
            expect.objectContaining({title: 'Second edited', updated_at: 10}),
        );
        expect(mockUpdate).toHaveBeenCalledWith(
            AGENT,
            'r1',
            expect.objectContaining({title: 'First edited', updated_at: 77}),
        );
        expect(mockSetEnabled).not.toHaveBeenCalled();
    });

    test('failed flush while reload is in flight clears loading and keeps the draft', async () => {
        let resolveList!: (value: Routine[]) => void;
        const pendingList = new Promise<Routine[]>((resolve) => {
            resolveList = resolve;
        });

        // First list call (initial reload) hangs; later flush create fails.
        mockList.mockReturnValueOnce(pendingList);
        mockCreate.mockRejectedValueOnce(new Error('network'));

        const ref = createRef<RoutinesTabHandle>();
        const dirty = jest.fn();
        const {rerender} = render(
            <IntlProvider locale='en'>
                <RoutinesTab
                    ref={ref}
                    agentId={''}
                    onDirtyChange={dirty}
                />
            </IntlProvider>,
        );

        fireEvent.click(screen.getByRole('button', {name: 'Add Routine'}));
        fireEvent.change(screen.getByLabelText('Title'), {target: {value: 'Draft'}});
        fireEvent.change(screen.getByLabelText('Instructions'), {target: {value: 'Go'}});
        fireEvent.click(screen.getByRole('button', {name: 'Back to Routines list'}));
        await waitFor(() => expect(screen.getByText('Draft')).not.toBeNull());

        // Empty string is create-mode (no list); switching to a real id starts reload.
        rerender(
            <IntlProvider locale='en'>
                <RoutinesTab
                    ref={ref}
                    agentId={AGENT}
                    onDirtyChange={dirty}
                />
            </IntlProvider>,
        );
        await waitFor(() => expect(mockList).toHaveBeenCalledTimes(1));
        expect(screen.getByRole('status', {name: 'Loading'})).not.toBeNull();

        await flushExpectingError(ref, AGENT, 'network');

        // Save errors are owned by AgentConfigView; the tab must not stack a second notice.
        expect(screen.queryByText('Failed to save Routines. Please try again.')).toBeNull();
        expect(screen.queryByRole('status', {name: 'Loading'})).toBeNull();
        expect(screen.getByText('Draft')).not.toBeNull();

        // Late reload response must not wipe the draft.
        await act(async () => {
            resolveList([makeRoutine({id: 'r1', title: 'Server row'})]);
        });
        expect(screen.queryByText('Server row')).toBeNull();
        expect(screen.getByText('Draft')).not.toBeNull();
    });
});
