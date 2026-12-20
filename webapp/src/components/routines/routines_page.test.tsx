// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {cleanup, fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {IntlProvider} from 'react-intl';
import {Provider} from 'react-redux';
import {createStore} from 'redux';

import {
    cancelAgentRoutineRun,
    createAgentRoutine,
    getAgents,
    listAgentRoutines,
} from '@/client';

import RoutinesPage, {
    ROUTINES_TAB_STORAGE_KEY,
    resolveRoutinesTab,
} from './routines_page';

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
    return {
        ...actual,
        useIntl: () => ({formatMessage}),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

const mockFeature: {
    loading: boolean;
    visible: boolean;
    productNavVisible: boolean;
    agentTabVisible: boolean;
} = {
    loading: false,
    visible: true,
    productNavVisible: true,
    agentTabVisible: true,
};

jest.mock('@/hooks/use_routines_feature', () => ({
    useRoutinesFeature: () => mockFeature,
}));

jest.mock('@/client', () => ({
    getAgents: jest.fn(),
    listAgentRoutines: jest.fn(),
    createAgentRoutine: jest.fn(),
    updateAgentRoutine: jest.fn(),
    deleteAgentRoutine: jest.fn(),
    setAgentRoutineEnabled: jest.fn(),
    runAgentRoutine: jest.fn(),
    cancelAgentRoutineRun: jest.fn(),
    listAgentRoutineRuns: jest.fn(),
    getAgentRoutineRunLog: jest.fn(),
    getProfilePictureUrl: (id: string) => `/users/${id}/image`,
    preflightAgentRoutine: jest.fn().mockResolvedValue({ready: true, issues: [], auto_run_tools: []}),
}));

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => <>{children}</>,
}));

const mockGetAgents = getAgents as jest.MockedFunction<typeof getAgents>;
const mockList = listAgentRoutines as jest.MockedFunction<typeof listAgentRoutines>;
const mockCreate = createAgentRoutine as jest.MockedFunction<typeof createAgentRoutine>;
const mockCancelRun = cancelAgentRoutineRun as jest.MockedFunction<typeof cancelAgentRoutineRun>;

const store = createStore(() => ({
    entities: {
        users: {
            currentUserId: 'user_me',
            profiles: {
                user_me: {
                    timezone: {useAutomaticTimezone: 'false', manualTimezone: 'UTC'},
                },
            },
        },
        preferences: {
            myPreferences: {
                'display_settings--use_military_time': {value: 'false'},
            },
        },
    },
}));

function renderPage() {
    return render(
        <Provider store={store}>
            <IntlProvider locale='en'>
                <RoutinesPage/>
            </IntlProvider>
        </Provider>,
    );
}

describe('resolveRoutinesTab', () => {
    test('defaults to the first available tab on first visit', () => {
        expect(resolveRoutinesTab(true, null)).toBe('agent');
        expect(resolveRoutinesTab(false, null)).toBe('my');
    });

    test('restores a stored tab when still available', () => {
        expect(resolveRoutinesTab(true, 'my')).toBe('my');
        expect(resolveRoutinesTab(true, 'agent')).toBe('agent');
        expect(resolveRoutinesTab(false, 'agent')).toBe('my');
    });
});

describe('RoutinesPage', () => {
    beforeEach(() => {
        cleanup();
        jest.resetAllMocks();
        sessionStorage.clear();
        mockFeature.loading = false;
        mockFeature.agentTabVisible = true;
        mockGetAgents.mockResolvedValue({
            agents: [{
                id: 'agent1',
                name: 'alpha',
                displayName: 'Alpha',
                botUserID: 'bot-alpha',
                canManage: true,
            } as any],
        });
        mockList.mockResolvedValue([]);
        mockCreate.mockResolvedValue({
            id: 'r1',
            title: 'Morning',
            agent_id: 'agent1',
            update_at: 10,
        } as any);
    });

    afterEach(() => {
        cleanup();
        sessionStorage.clear();
    });

    test('shows Agent routines and My routines tabs for managers', async () => {
        renderPage();
        expect(screen.getByRole('tab', {name: 'Agent routines'})).not.toBeNull();
        expect(screen.getByRole('tab', {name: 'My routines'})).not.toBeNull();
        await screen.findByText('No agent Routines yet');
        expect(mockGetAgents).toHaveBeenCalled();
    });

    test('puts Add agent routine in the page header as primary', async () => {
        renderPage();
        await screen.findByText('No agent Routines yet');
        const add = await screen.findByRole('button', {name: 'Add agent routine'});
        expect(add).not.toBeNull();
        expect((add as HTMLButtonElement).disabled).toBe(false);
        fireEvent.click(add);
        expect(await screen.findByRole('dialog', {name: 'New agent routine'})).not.toBeNull();
    });

    test('shows the selected agent avatar in the create modal Agent field', async () => {
        renderPage();
        await screen.findByText('No agent Routines yet');
        fireEvent.click(await screen.findByRole('button', {name: 'Add agent routine'}));
        const dialog = await screen.findByRole('dialog', {name: 'New agent routine'});
        const avatar = dialog.querySelector('img[src="/users/bot-alpha/image"]');
        expect(avatar).not.toBeNull();
        expect(screen.getByRole('combobox', {name: 'Agent'})).not.toBeNull();
    });

    test('first visit lands on Agent routines when visible', async () => {
        renderPage();
        await screen.findByText('No agent Routines yet');
        expect(screen.getByRole('tab', {name: 'Agent routines'}).getAttribute('aria-selected')).toBe('true');
    });

    test('remembers the last selected tab for later visits in the session', async () => {
        const {unmount} = renderPage();
        await screen.findByText('No agent Routines yet');
        fireEvent.click(screen.getByRole('tab', {name: 'My routines'}));
        expect(screen.getByText('No personal Routines yet')).not.toBeNull();
        expect(sessionStorage.getItem(ROUTINES_TAB_STORAGE_KEY)).toBe('my');
        unmount();

        renderPage();
        await screen.findByText('No personal Routines yet');
        expect(screen.getByRole('tab', {name: 'My routines'}).getAttribute('aria-selected')).toBe('true');
    });

    test('My routines tab shows personal empty state', async () => {
        renderPage();
        await screen.findByRole('tab', {name: 'My routines'});
        fireEvent.click(screen.getByRole('tab', {name: 'My routines'}));
        expect(screen.getByText('No personal Routines yet')).not.toBeNull();
    });

    test('hides Agent routines tab when the user cannot manage agents', async () => {
        mockFeature.agentTabVisible = false;
        renderPage();
        expect(screen.queryByRole('tab', {name: 'Agent routines'})).toBeNull();
        expect(screen.getByText('No personal Routines yet')).not.toBeNull();
        expect(mockGetAgents).not.toHaveBeenCalled();
    });

    test('lists cross-agent routines on the Agent routines tab', async () => {
        mockList.mockResolvedValue([{
            id: 'r1',
            title: 'Daily Update',
            prompt: 'p',
            agent_id: 'agent1',
            owner_user_id: 'user_me',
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
            delivery_user_id: 'user_me',
            skill_ids: [],
            next_run_at: 1000,
            last_run_at: 0,
            run_count: 0,
            last_status: '',
            create_at: 1,
            update_at: 10,
            delete_at: 0,
        } as any]);
        renderPage();
        await screen.findByText('Daily Update');
        expect(screen.getByText(/Alpha/)).not.toBeNull();
    });

    test('Cancel run on a running agent routine cancels it for that agent', async () => {
        const running = {
            id: 'r1',
            title: 'Daily Update',
            prompt: 'p',
            agent_id: 'agent1',
            owner_user_id: 'user_me',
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
            delivery_user_id: 'user_me',
            skill_ids: [],
            next_run_at: 1000,
            last_run_at: 500,
            run_count: 1,
            last_status: 'running',
            create_at: 1,
            update_at: 10,
            delete_at: 0,
        } as any;
        mockList.mockResolvedValue([running]);
        mockCancelRun.mockResolvedValue({...running, last_status: 'failed', last_skip_reason: 'canceled', update_at: 20});

        renderPage();
        await screen.findByText('Daily Update');
        expect(screen.getByText(/Running/)).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Cancel run'}));
        const dialog = await screen.findByRole('dialog', {name: 'Cancel this run?'});
        fireEvent.click(within(dialog).getByRole('button', {name: 'Cancel run'}));

        await waitFor(() => expect(mockCancelRun).toHaveBeenCalledWith('agent1', 'r1'));
        await waitFor(() => expect(screen.queryByRole('button', {name: 'Cancel run'})).toBeNull());
        expect(screen.queryByText(/Running/)).toBeNull();
    });
});
