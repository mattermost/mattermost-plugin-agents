// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';

import {getAgent, getProject, getServices} from '@/client';
import {ProjectReceived} from '@/redux';
import type {UserAgent} from '@/types/agents';
import type {Project} from '@/types/projects';

import ConfigureProjectAgent from './configure_project_agent';

jest.mock('@/client', () => ({
    getAgent: jest.fn(),
    getProject: jest.fn(),
    getServices: jest.fn(),
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    return {
        ...actual,
        useIntl: () => ({formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage}),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => <>{defaultMessage}</>,
    };
});

jest.mock('@/components/agents/agent_settings_modal', () => ({
    __esModule: true,
    default: ({show, agent, onClose, onSaved, onRestored}: {
        show: boolean;
        agent: UserAgent;
        onClose: () => void;
        onSaved: (agent: UserAgent) => void;
        onRestored: (agent: UserAgent) => void;
    }) => (show ? (
        <div role='dialog'>
            <span data-testid='editing-agent'>{agent.displayName}</span>
            <button
                type='button'
                onClick={() => onSaved({...agent, displayName: 'Renamed'})}
            >
                {'Save'}
            </button>
            <button
                type='button'
                onClick={() => onRestored(agent)}
            >
                {'Restore'}
            </button>
            <button
                type='button'
                onClick={onClose}
            >
                {'Close'}
            </button>
        </div>
    ) : null),
}));

const mockedGetAgent = getAgent as jest.MockedFunction<typeof getAgent>;
const mockedGetServices = getServices as jest.MockedFunction<typeof getServices>;
const mockedGetProject = getProject as jest.MockedFunction<typeof getProject>;

const project = (overrides: Partial<Project> = {}) => ({
    channel_id: 'channel_1',
    team_id: 'team_1',
    agent_id: 'agent_1',
    state: 'active',
    update_at: 10,
    can_manage_agent: true,
    ...overrides,
}) as Project;

function withoutManageFlag() {
    const p = project();
    delete p.can_manage_agent;
    return p;
}

const agent = {id: 'agent_1', displayName: 'Q4 agent', projectChannelID: 'channel_1'} as UserAgent;

function renderButton(p: Project) {
    const actions: Array<{type: string; project?: Project}> = [];
    const store = createStore((state = {}, action: {type: string; project?: Project}) => {
        actions.push(action);
        return state;
    });
    render(
        <Provider store={store}>
            <ConfigureProjectAgent project={p}/>
        </Provider>,
    );
    return {actions};
}

describe('ConfigureProjectAgent', () => {
    beforeEach(() => {
        jest.clearAllMocks();
        mockedGetAgent.mockResolvedValue(agent);
        mockedGetServices.mockResolvedValue([]);
        mockedGetProject.mockResolvedValue(project({update_at: 11}));
    });

    test.each([
        {name: 'the server says the viewer may not manage the agent', p: project({can_manage_agent: false})},
        {name: 'the server did not say', p: withoutManageFlag()},
        {name: 'the project ended', p: project({state: 'ended'})},
    ])('hidden when $name', ({p}) => {
        renderButton(p);
        expect(screen.queryByRole('button', {name: 'Configure agent'})).toBeNull();
    });

    test('opens the agent settings with services listed for this agent', async () => {
        renderButton(project());
        fireEvent.click(screen.getByRole('button', {name: 'Configure agent'}));

        expect((await screen.findByTestId('editing-agent')).textContent).toBe('Q4 agent');
        expect(mockedGetAgent).toHaveBeenCalledWith('agent_1');
        expect(mockedGetServices).toHaveBeenCalledWith('agent_1');
    });

    test('saving closes the settings and refreshes the project', async () => {
        const {actions} = renderButton(project());
        fireEvent.click(screen.getByRole('button', {name: 'Configure agent'}));
        fireEvent.click(await screen.findByRole('button', {name: 'Save'}));

        await waitFor(() => expect(actions.some((a) => a.type === ProjectReceived && a.project?.update_at === 11)).toBe(true));
        expect(mockedGetProject).toHaveBeenCalledWith('channel_1');
        expect(screen.queryByRole('dialog')).toBeNull();
    });

    test('restoring a version reloads the agent and the project and keeps the settings open', async () => {
        const {actions} = renderButton(project());
        fireEvent.click(screen.getByRole('button', {name: 'Configure agent'}));
        await screen.findByRole('dialog');
        mockedGetAgent.mockResolvedValue({...agent, displayName: 'Restored'});

        await act(async () => {
            fireEvent.click(screen.getByRole('button', {name: 'Restore'}));
        });

        await waitFor(() => expect(screen.getByTestId('editing-agent').textContent).toBe('Restored'));
        expect(actions.some((a) => a.type === ProjectReceived)).toBe(true);
    });

    test('a failed load says so and opens nothing', async () => {
        mockedGetAgent.mockRejectedValue(new Error('forbidden'));
        renderButton(project());
        fireEvent.click(screen.getByRole('button', {name: 'Configure agent'}));

        expect(await screen.findByText('Could not load the agent settings. Try again.')).not.toBeNull();
        expect(screen.queryByRole('dialog')).toBeNull();
    });
});
