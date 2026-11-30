// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect} from 'react';
import {FormattedMessage, IntlShape} from 'react-intl';
import styled from 'styled-components';
import type {Store, UnknownAction} from 'redux';

import type {Channel, ChannelMembership} from '@mattermost/types/channels';
import type {GlobalState} from '@mattermost/types/store';

import {FlagOutlineIcon} from '@mattermost/compass-icons/components';

import {createProject, getChannelAsUser, getMyChannelMember} from '@/client';
import manifest from '@/manifest';
import {getProjectChannelsEnabled} from '@/selectors';
import {userHasTeamPermission} from '@/utils/permissions';

import {openProjectPane} from './pane/pane_state';
import ProjectChannelIcon from './project_channel_icon';
import {receiveProject} from './project_state';

type WebappStore = Store<GlobalState, UnknownAction>;

export type ProjectPrivacy = 'O' | 'P';

// The slice of the host's NewChannelFormState the project options read. While a project tile is
// selected, the host sets type to the option's own id, so privacy comes from the option.
export type ProjectFormState = {
    teamId: string;
    displayName: string;
    url: string;
    purpose: string;
};

type CreateResult =
    {status: 'created'; channel: Channel} |
    {status: 'error'; message: string};

export const NEW_CHANNEL_MODAL_ID = 'new_channel_modal';

const CREATE_CHANNEL_PERMISSION: Record<ProjectPrivacy, string> = {
    O: 'create_public_channel',
    P: 'create_private_channel',
};

// Whether the host publishes its new channel dialog for plugins to open with their own options.
export function canOpenNewChannelModal(): boolean {
    const modals = window.WebappUtils?.modals;
    return modals?.canOpenModalId?.(NEW_CHANNEL_MODAL_ID) === true && typeof modals.openModalById === 'function';
}

function isCurrentUserGuest(state: GlobalState): boolean {
    const user = state.entities.users.profiles[state.entities.users.currentUserId];
    return !user || (user.roles || '').split(/\s+/).includes('system_guest');
}

// Whether the current user may create a project of this privacy in the current team: project
// channels must be available, and the user must be a non-guest allowed to create that kind of
// channel. Anything unknown counts as not allowed. The server checks all of it again.
export function canCreateProject(state: GlobalState, privacy: ProjectPrivacy): boolean {
    if (!getProjectChannelsEnabled(state as never) || isCurrentUserGuest(state)) {
        return false;
    }
    const teamId = state.entities.teams.currentTeamId;
    return Boolean(teamId) && userHasTeamPermission(state, teamId, CREATE_CHANNEL_PERMISSION[privacy]);
}

export const canCreateAnyProject = (state: GlobalState) => canCreateProject(state, 'O') || canCreateProject(state, 'P');

// The action that opens the host's new channel dialog with only the project options.
export function newProjectModalAction(intl: IntlShape): UnknownAction {
    return window.WebappUtils!.modals!.openModalById!(NEW_CHANNEL_MODAL_ID, {
        channelTypePluginId: manifest.id,
        modalHeaderText: intl.formatMessage({defaultMessage: 'Create a new project'}),
        nameLabel: intl.formatMessage({defaultMessage: 'Project name'}),
        namePlaceholder: intl.formatMessage({defaultMessage: 'Enter a name for your new project'}),
        purposeLabel: intl.formatMessage({defaultMessage: 'Project purpose'}),
        purposeHelpText: intl.formatMessage({defaultMessage: 'What the project is for. Its agent starts from this to write a charter and set up a board or checklist.'}),
        categoryHelpText: intl.formatMessage({defaultMessage: 'Sets the default sidebar category for people when they join the project.'}),
    });
}

type ExtraProps = {
    formState?: Partial<ProjectFormState>;
    setCanCreate: (value: boolean) => void;
};

// The project's agent starts from the purpose, so a project needs one.
export const ProjectCreateExtra = ({formState, setCanCreate}: ExtraProps) => {
    const hasPurpose = Boolean(formState?.purpose?.trim());

    useEffect(() => {
        setCanCreate(hasPurpose);
    }, [setCanCreate, hasPurpose]);

    return (
        <Hint data-testid='project-create-purpose-hint'>
            <FormattedMessage defaultMessage='Describe what this project is for in its purpose. Its agent starts from that to write a charter and set up a board or checklist, whichever fits the work.'/>
        </Hint>
    );
};

const errorMessage = (error: unknown, fallback: string) => (error instanceof Error && error.message ? error.message : fallback);

// Puts the new channel and the creator's membership in the store, as the host's own create
// action does, so the host can switch to the channel right away.
async function recordCreatedChannel(store: WebappStore, channel: Channel) {
    store.dispatch({type: 'RECEIVED_CHANNEL', data: channel});
    if (store.getState().entities.channels.myMembers[channel.id]) {
        return;
    }
    let member: ChannelMembership;
    try {
        member = await getMyChannelMember(channel.id);
    } catch {
        const now = Date.now();
        member = {
            channel_id: channel.id,
            user_id: store.getState().entities.users.currentUserId,
            roles: 'channel_user channel_admin',
            scheme_admin: true,
            scheme_user: true,
            scheme_guest: false,
            last_viewed_at: 0,
            msg_count: 0,
            mention_count: 0,
            mention_count_root: 0,
            msg_count_root: 0,
            urgent_mention_count: 0,
            notify_props: {},
            last_update_at: now,
        } as ChannelMembership;
    }
    store.dispatch({type: 'RECEIVED_MY_CHANNEL_MEMBER', data: member});
}

// One of the Public Project and Private Project tiles. The server creates the channel, the agent
// and the setup thread in one request, and undoes all of it, the channel included, when any step
// fails. showInModal false keeps the tile out of the regular new channel dialog, for hosts that
// open the dialog with only the project tiles; the key is left out otherwise, because older hosts
// read an option with an unknown key as positional arguments.
export function makeProjectChannelTypeOption(store: WebappStore, intl: IntlShape, privacy: ProjectPrivacy, showInModal: boolean) {
    const onCreate = async (formState: ProjectFormState): Promise<CreateResult> => {
        if (!formState.teamId) {
            return {status: 'error', message: intl.formatMessage({defaultMessage: 'Select a team before creating a project.'})};
        }
        const purpose = formState.purpose?.trim() ?? '';
        if (!purpose) {
            return {status: 'error', message: intl.formatMessage({defaultMessage: 'Describe what the project is for in its purpose.'})};
        }

        let project;
        try {
            project = await createProject({
                team_id: formState.teamId,
                name: formState.url,
                display_name: formState.displayName,
                purpose,
                private: privacy === 'P',
            });
        } catch (error) {
            return {status: 'error', message: errorMessage(error, intl.formatMessage({defaultMessage: 'Could not create the project.'}))};
        }
        store.dispatch(receiveProject(project));
        store.dispatch(openProjectPane(project.channel_id, 'setup'));

        let channel: Channel;
        try {
            channel = await getChannelAsUser(project.channel_id);
        } catch {
            return {
                status: 'error',
                message: intl.formatMessage({defaultMessage: 'The project was created, but it could not be opened. Find it in the channel sidebar.'}),
            };
        }
        await recordCreatedChannel(store, channel);
        return {status: 'created', channel};
    };

    const isPublic = privacy === 'O';
    return {
        label: isPublic ? <FormattedMessage defaultMessage='Public Project'/> : <FormattedMessage defaultMessage='Private Project'/>,
        description: isPublic ? <FormattedMessage defaultMessage='Anyone can join'/> : <FormattedMessage defaultMessage='Only invited members'/>,
        icon: <ProjectChannelIcon locked={!isPublic}/>,
        createButtonText: <FormattedMessage defaultMessage='Create project'/>,
        isAvailable: (state: GlobalState) => canCreateProject(state, privacy),
        extraContent: ProjectCreateExtra,
        onCreate,
        ...(showInModal ? {} : {showInNewChannelModal: false}),
    };
}

type MenuRegistry = {
    registerSidebarBrowseOrAddChannelMenuAction: (action: {text: React.ReactNode; action: () => void; icon: React.ReactNode; placement?: string}) => string;
    unregisterComponent?: (id: string) => void;
};

// Shows "Create new project" in the sidebar's + menu, under "Create new channel", while the
// current user can create a project. The host has no visibility rule for these items, so the item
// is registered and removed as that changes. The host's register and unregister calls dispatch to
// the store synchronously, which runs this subscriber again before they return, so a nested call
// only marks the state as changed and the outer call settles it.
export function syncCreateProjectMenuItem(registry: MenuRegistry, store: WebappStore, intl: IntlShape): () => void {
    let menuId: string | null = null;
    let syncing = false;
    let changed = false;

    const reconcile = () => {
        const show = canCreateAnyProject(store.getState());
        if (show && menuId === null) {
            menuId = registry.registerSidebarBrowseOrAddChannelMenuAction({
                text: intl.formatMessage({defaultMessage: 'Create new project'}),
                action: () => store.dispatch(newProjectModalAction(intl)),
                icon: <FlagOutlineIcon size={18}/>,
                placement: 'afterCreateChannel',
            });
        } else if (!show && menuId !== null && typeof registry.unregisterComponent === 'function') {
            const id = menuId;
            menuId = null;
            registry.unregisterComponent(id);
        }
    };

    const sync = () => {
        if (syncing) {
            changed = true;
            return;
        }
        syncing = true;
        try {
            do {
                changed = false;
                reconcile();
            } while (changed);
        } finally {
            syncing = false;
        }
    };

    const unsubscribe = store.subscribe(sync);
    sync();
    return unsubscribe;
}

const Hint = styled.p`
    margin: var(--spacing-m, 12px) 0 0;
    color: rgba(var(--center-channel-color-rgb), 0.72);
    font-size: 12px;
    line-height: 16px;
`;
