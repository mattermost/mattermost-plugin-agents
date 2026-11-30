// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen} from '@testing-library/react';
import {combineReducers, createStore} from 'redux';

import {createProject, getChannelAsUser, getMyChannelMember} from '@/client';
import manifest from '@/manifest';
import {pluginReducer} from '@/redux';
import {getProject} from '@/selectors';
import type {Project} from '@/types/projects';

import {
    ProjectCreateExtra,
    canCreateProject,
    canOpenNewChannelModal,
    makeProjectChannelTypeOption,
    newProjectModalAction,
    syncCreateProjectMenuItem,
} from './create_project_option';
import {getProjectPaneTab, isProjectPaneOpen} from './pane/pane_state';

jest.mock('@/client', () => ({
    createProject: jest.fn(),
    getChannelAsUser: jest.fn(),
    getMyChannelMember: jest.fn(),
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    return {
        ...actual,
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => <>{defaultMessage}</>,
    };
});

const intl = {formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage} as never;

const form = {teamId: 'team1', displayName: 'Q4 login revamp', url: 'q4-login-revamp', purpose: 'Ship the new login'};

const project = {channel_id: 'newchannel', team_id: 'team1', state: 'active', update_at: 1} as Project;
const channel = {id: 'newchannel', team_id: 'team1', name: form.url, display_name: form.displayName, type: 'O'};

type StateOptions = {
    enabled?: boolean;
    systemRoles?: string;
    teamRoles?: string;
    teamId?: string;
    member?: boolean;
};

function makeEntities({systemRoles = 'system_user', teamRoles = 'team_user', teamId = 'team1', member = false}: StateOptions) {
    return {
        users: {currentUserId: 'me', profiles: {me: {id: 'me', roles: systemRoles}}},
        teams: {currentTeamId: teamId, myMembers: {team1: {team_id: 'team1', user_id: 'me', roles: teamRoles}}},
        roles: {roles: {
            system_user: {name: 'system_user', permissions: []},
            system_guest: {name: 'system_guest', permissions: ['create_public_channel', 'create_private_channel']},
            team_user: {name: 'team_user', permissions: ['create_public_channel', 'create_private_channel']},
            team_public_only: {name: 'team_public_only', permissions: ['create_public_channel']},
        }},
        channels: {myMembers: member ? {newchannel: {channel_id: 'newchannel', user_id: 'me'}} : {}, channels: {}},
    };
}

function makeStore(options: StateOptions = {}) {
    const actions: Array<{type: string; data?: unknown}> = [];
    const entities = makeEntities(options);
    const store = createStore(combineReducers({
        entities: (state: typeof entities = entities, action: {type: string; data?: unknown}) => {
            actions.push(action);
            return state;
        },
        ['plugins-' + manifest.id]: pluginReducer,
    }));
    store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: options.enabled ?? true});
    return {store, actions};
}

beforeEach(() => {
    jest.resetAllMocks();
    (createProject as jest.Mock).mockResolvedValue(project);
    (getChannelAsUser as jest.Mock).mockResolvedValue(channel);
    (getMyChannelMember as jest.Mock).mockResolvedValue({channel_id: 'newchannel', user_id: 'me', roles: 'channel_user channel_admin'});
    delete window.WebappUtils;
});

describe('Project tiles', () => {
    test.each([
        {privacy: 'O' as const, label: 'Public Project', description: 'Anyone can join', icon: 'project-public-tile-icon'},
        {privacy: 'P' as const, label: 'Private Project', description: 'Only invited members', icon: 'project-private-tile-icon'},
    ])('the $label tile', ({privacy, label, description, icon}) => {
        const option = makeProjectChannelTypeOption(makeStore().store as never, intl, privacy, false);

        render(<><span>{option.label}</span><span>{option.description}</span>{option.icon}</>);
        expect(screen.getByText(label)).not.toBeNull();
        expect(screen.getByText(description)).not.toBeNull();
        expect(screen.getByTestId(icon)).not.toBeNull();
        expect(option.showInNewChannelModal).toBe(false);
    });

    test('tiles for the regular dialog leave showInNewChannelModal out, so older hosts read them', () => {
        const option = makeProjectChannelTypeOption(makeStore().store as never, intl, 'O', true);

        expect(Object.keys(option)).not.toContain('showInNewChannelModal');
    });

    test.each([
        {name: 'a member who may create both kinds of channel', options: {}, publicTile: true, privateTile: true},
        {name: 'a member who may create only public channels', options: {teamRoles: 'team_public_only'}, publicTile: true, privateTile: false},
        {name: 'a member without channel creation rights', options: {teamRoles: ''}, publicTile: false, privateTile: false},
        {name: 'a guest, whatever their roles grant', options: {systemRoles: 'system_guest'}, publicTile: false, privateTile: false},
        {name: 'anyone while project channels are off', options: {enabled: false}, publicTile: false, privateTile: false},
        {name: 'anyone with no team selected', options: {teamId: ''}, publicTile: false, privateTile: false},
    ])('availability for $name', ({options, publicTile, privateTile}) => {
        const state = makeStore(options).store.getState() as never;

        expect(makeProjectChannelTypeOption(makeStore(options).store as never, intl, 'O', false).isAvailable(state)).toBe(publicTile);
        expect(canCreateProject(state, 'P')).toBe(privateTile);
    });
});

describe('Creating a project', () => {
    test.each([
        {privacy: 'O' as const, wantPrivate: false},
        {privacy: 'P' as const, wantPrivate: true},
    ])('creates a project with private=$wantPrivate on the server, stores the channel and opens the pane on Setup', async ({privacy, wantPrivate}) => {
        const {store, actions} = makeStore();
        const option = makeProjectChannelTypeOption(store as never, intl, privacy, false);

        const result = await option.onCreate({...form, purpose: '  Ship the new login  '});

        expect(createProject).toHaveBeenCalledWith({team_id: 'team1', name: 'q4-login-revamp', display_name: 'Q4 login revamp', purpose: 'Ship the new login', private: wantPrivate});
        expect(result).toEqual({status: 'created', channel});
        expect(actions).toContainEqual({type: 'RECEIVED_CHANNEL', data: channel});
        expect(actions).toContainEqual({type: 'RECEIVED_MY_CHANNEL_MEMBER', data: expect.objectContaining({channel_id: 'newchannel', user_id: 'me'})});
        expect(getProject(store.getState() as never, 'newchannel')).toEqual(project);
        expect(isProjectPaneOpen(store.getState() as never, 'newchannel')).toBe(true);
        expect(getProjectPaneTab(store.getState() as never, 'newchannel')).toBe('setup');
    });

    test('keeps a membership the store already has', async () => {
        const {store, actions} = makeStore({member: true});

        await makeProjectChannelTypeOption(store as never, intl, 'O', false).onCreate(form);

        expect(getMyChannelMember).not.toHaveBeenCalled();
        expect(actions.some((a) => a.type === 'RECEIVED_MY_CHANNEL_MEMBER')).toBe(false);
    });

    test('records the creator as a channel admin when the membership cannot be read', async () => {
        (getMyChannelMember as jest.Mock).mockRejectedValue(new Error('not yet'));
        const {store, actions} = makeStore();

        await makeProjectChannelTypeOption(store as never, intl, 'P', false).onCreate(form);

        expect(actions).toContainEqual({type: 'RECEIVED_MY_CHANNEL_MEMBER', data: expect.objectContaining({channel_id: 'newchannel', user_id: 'me', scheme_admin: true})});
    });

    test.each([
        {name: 'without a purpose', form: {...form, purpose: '   '}, message: 'Describe what the project is for in its purpose.'},
        {name: 'without a team', form: {...form, teamId: ''}, message: 'Select a team before creating a project.'},
    ])('refuses $name and creates nothing', async ({form: formState, message}) => {
        const option = makeProjectChannelTypeOption(makeStore().store as never, intl, 'O', false);

        await expect(option.onCreate(formState)).resolves.toEqual({status: 'error', message});
        expect(createProject).not.toHaveBeenCalled();
    });

    test('shows the server\'s reason when the project cannot be created', async () => {
        (createProject as jest.Mock).mockRejectedValue(new Error('A channel with that name already exists.'));
        const {store} = makeStore();

        const result = await makeProjectChannelTypeOption(store as never, intl, 'O', false).onCreate(form);

        expect(result).toEqual({status: 'error', message: 'A channel with that name already exists.'});
        expect(getProject(store.getState() as never, 'newchannel')).toBeUndefined();
        expect(getChannelAsUser).not.toHaveBeenCalled();
    });

    test.each([
        {name: 'holds Create back until the project has a purpose', purpose: '', want: false},
        {name: 'holds Create back for a purpose of only spaces', purpose: '   ', want: false},
        {name: 'lets Create through once the purpose is written', purpose: 'Ship the new login', want: true},
    ])('$name', ({purpose, want}) => {
        const setCanCreate = jest.fn();
        render(
            <ProjectCreateExtra
                formState={{...form, purpose}}
                setCanCreate={setCanCreate}
            />,
        );

        expect(setCanCreate).toHaveBeenLastCalledWith(want);
        expect(screen.getByTestId('project-create-purpose-hint').textContent).toContain('purpose');
    });
});

describe('Create new project menu item', () => {
    const withModals = (canOpen: boolean) => {
        const openModalById = (id: string, props: Record<string, unknown>) => ({type: 'MODAL_OPEN', id, props});
        window.WebappUtils = {modals: {canOpenModalId: (id: string) => canOpen && id === 'new_channel_modal', openModalById}} as never;
    };

    test.each([
        {name: 'the host publishes the dialog', setup: () => withModals(true), want: true},
        {name: 'the host has the API but not this dialog', setup: () => withModals(false), want: false},
        {name: 'the host has no published dialogs', setup: () => null, want: false},
    ])('the dedicated dialog is used when $name', ({setup, want}) => {
        setup();
        expect(canOpenNewChannelModal()).toBe(want);
    });

    test('opens the host dialog with only this plugin\'s tiles and project wording', () => {
        withModals(true);

        expect(newProjectModalAction(intl)).toEqual({
            type: 'MODAL_OPEN',
            id: 'new_channel_modal',
            props: {
                channelTypePluginId: manifest.id,
                modalHeaderText: 'Create a new project',
                nameLabel: 'Project name',
                namePlaceholder: 'Enter a name for your new project',
                purposeLabel: 'Project purpose',
                purposeHelpText: 'What the project is for. Its agent starts from this to write a charter and set up a board or checklist.',
                categoryHelpText: 'Sets the default sidebar category for people when they join the project.',
            },
        });
    });

    test('registers and removes the item exactly once when the host dispatches during register and unregister', () => {
        withModals(true);
        const {store} = makeStore({enabled: false});
        const notify = () => store.dispatch({type: 'HOST_SIDE_EFFECT'});
        const registry = {
            registerSidebarBrowseOrAddChannelMenuAction: jest.fn(() => {
                notify();
                return 'menu1';
            }),
            unregisterComponent: jest.fn(() => {
                notify();
            }),
        };

        const unsubscribe = syncCreateProjectMenuItem(registry, store as never, intl);

        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: true});
        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: true});
        expect(registry.registerSidebarBrowseOrAddChannelMenuAction).toHaveBeenCalledTimes(1);
        expect(registry.unregisterComponent).not.toHaveBeenCalled();

        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: false});
        expect(registry.unregisterComponent).toHaveBeenCalledTimes(1);
        expect(registry.unregisterComponent).toHaveBeenCalledWith('menu1');

        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: true});
        expect(registry.registerSidebarBrowseOrAddChannelMenuAction).toHaveBeenCalledTimes(2);
        unsubscribe();
    });

    test('settles on the latest state when it changes during a register call', () => {
        withModals(true);
        const {store} = makeStore({enabled: true});
        const registry = {
            registerSidebarBrowseOrAddChannelMenuAction: jest.fn(() => {
                store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: false});
                return 'menu1';
            }),
            unregisterComponent: jest.fn(),
        };

        syncCreateProjectMenuItem(registry, store as never, intl);

        expect(registry.registerSidebarBrowseOrAddChannelMenuAction).toHaveBeenCalledTimes(1);
        expect(registry.unregisterComponent).toHaveBeenCalledTimes(1);
        expect(registry.unregisterComponent).toHaveBeenCalledWith('menu1');
    });

    test('is listed under Create new channel only while the user can create a project', () => {
        withModals(true);
        const {store} = makeStore({enabled: false});
        const registry = {registerSidebarBrowseOrAddChannelMenuAction: jest.fn(() => 'menu1'), unregisterComponent: jest.fn()};

        const unsubscribe = syncCreateProjectMenuItem(registry, store as never, intl);
        expect(registry.registerSidebarBrowseOrAddChannelMenuAction).not.toHaveBeenCalled();

        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: true});
        expect(registry.registerSidebarBrowseOrAddChannelMenuAction).toHaveBeenCalledTimes(1);
        const item = (registry.registerSidebarBrowseOrAddChannelMenuAction.mock.calls[0] as unknown as [{text: string; placement: string; action: () => void}])[0];
        expect(item.text).toBe('Create new project');
        expect(item.placement).toBe('afterCreateChannel');

        const dispatched = jest.spyOn(store, 'dispatch');
        item.action();
        expect(dispatched).toHaveBeenCalledWith(expect.objectContaining({type: 'MODAL_OPEN', id: 'new_channel_modal'}));

        store.dispatch({type: 'SET_PROJECT_CHANNELS_ENABLED', projectChannelsEnabled: false});
        expect(registry.unregisterComponent).toHaveBeenCalledWith('menu1');
        unsubscribe();
    });
});
