// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';

import {BotsHandler, aiThreads} from '@/redux';
import {getAIThreads} from '@/client';
import manifest from '@/manifest';

import {NEW_CHAT_GREETINGS} from '../agent_chat/agent_new_chat';

import {fakeAdvancedTextEditorUploads, lastAdvancedTextEditorProps} from '../../../tests/fake_advanced_text_editor';

import AgentChatPage from './agent_chat_page';

const mockGetBotDirectChannel = jest.fn();
const mockGetPost = jest.fn();
const mockUpdateRead = jest.fn();
const mockGetChannel = jest.fn();
const mockGetChannelMember = jest.fn();
const mockGetRolesByNames = jest.fn();
const mockGetAgents = jest.fn();
const mockGetServices = jest.fn();

jest.mock('@/client', () => ({
    getBotDirectChannel: (...args: unknown[]) => mockGetBotDirectChannel(...args),
    getPost: (...args: unknown[]) => mockGetPost(...args),
    updateRead: (...args: unknown[]) => mockUpdateRead(...args),
    getProfilePictureUrl: (id: string) => `/users/${id}/image`,
    getAgents: (...args: unknown[]) => mockGetAgents(...args),
    getServices: (...args: unknown[]) => mockGetServices(...args),
    getConversation: jest.fn(() => new Promise(() => null)),
    renameConversation: jest.fn(),
    archiveConversation: jest.fn(),
    getAIBots: jest.fn(),
    getAIThreads: jest.fn(() => Promise.resolve([])),
    getUserMCPTools: jest.fn(() => Promise.resolve({servers: []})),
    getUserToolPreferences: jest.fn(() => Promise.resolve({disabled_servers: []})),
    savePreferences: jest.fn(),
    Client4: {
        getChannel: (...args: unknown[]) => mockGetChannel(...args),
        getChannelMember: (...args: unknown[]) => mockGetChannelMember(...args),
        getRolesByNames: (...args: unknown[]) => mockGetRolesByNames(...args),
    },
}));

const mockGetAIThreads = getAIThreads as jest.Mock;
const mockThreadViewerProps = jest.fn();
jest.mock('@/mm_webapp', () => {
    const ReactActual = jest.requireActual<typeof import('react')>('react');
    return {
        AdvancedTextEditor: jest.requireActual('../../../tests/fake_advanced_text_editor').FakeAdvancedTextEditor,
        ThreadViewer: (props: Record<string, unknown>) => {
            mockThreadViewerProps(props);
            return ReactActual.createElement('div', {'data-testid': 'thread-viewer'});
        },
    };
});

// The editor itself is covered by agent_config_view.test.tsx; here only how the chat opens and closes it.
const mockConfigViewProps = jest.fn();
jest.mock('./agent_config_view', () => {
    const ReactActual = jest.requireActual<typeof import('react')>('react');
    return {
        __esModule: true,
        default: (props: {agent: {id: string}; onBack: () => void}) => {
            mockConfigViewProps(props);
            return ReactActual.createElement('div', null,
                `config for ${props.agent.id}`,
                ReactActual.createElement('button', {onClick: props.onBack}, 'Back'),
            );
        },
    };
});

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => children,
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}, values?: Record<string, string>) => (
            defaultMessage.replace(/\{(\w+)\}/g, (_m, k) => values?.[k] ?? '')
        ),
        formatNumber: (n: number, opts?: Intl.NumberFormatOptions) => new Intl.NumberFormat('en', opts).format(n),
    };
    return {
        ...actual,
        useIntl: () => intl,
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

const pluginKey = `plugins-${manifest.id}`;

const makeBot = (id: string, dmChannelID: string) => ({
    id,
    displayName: `Agent ${id}`,
    username: id,
    lastIconUpdate: 0,
    dmChannelID,
    channelAccessLevel: 0,
    channelIDs: [],
    userAccessLevel: 0,
    userIDs: [],
    enabledMCPTools: [],
    autoEnableNewMCPTools: false,
});

interface StateOptions {
    bots: ReturnType<typeof makeBot>[];
    systemPermissions?: string[];
    loadedChannels?: string[];
    currentTeamId?: string;
    teamMembers?: string[];
    posts?: Record<string, {id: string; channel_id: string; root_id: string; reply_count?: number}>;
}

// Minimal reducer covering only the slices and host action types the page touches.
const makeStore = ({bots, systemPermissions = [], loadedChannels = [], currentTeamId = 'team1', teamMembers = [], posts = {}}: StateOptions) => {
    const initial = {

        // The prompts and pins are loaded (none), so the new chat does not fetch them; this store has no thunk middleware.
        [pluginKey]: {bots, customPrompts: [], pinnedPromptIds: []},
        entities: {
            users: {currentUserId: 'me', profiles: {me: {id: 'me', roles: 'system_user'}}},
            teams: {currentTeamId, myMembers: Object.fromEntries(teamMembers.map((t) => [t, {team_id: t}]))},
            channels: {
                channels: Object.fromEntries(loadedChannels.map((c) => [c, {id: c}])),
                myMembers: Object.fromEntries(loadedChannels.map((c) => [c, {channel_id: c, roles: 'channel_user'}])),
            },
            roles: {roles: {channel_user: {name: 'channel_user'}, system_user: {name: 'system_user', permissions: systemPermissions}}},
            posts: {posts, postsInThread: {}},
            preferences: {myPreferences: {}},

            // The header gates some actions on the license.
            general: {config: {}, license: {}},
        },
    };
    const reducer = (state: any = initial, action: any) => {
        switch (action.type) {
        case BotsHandler:
            return {...state, [pluginKey]: {...state[pluginKey], bots: action.bots}};
        case 'RECEIVED_CHANNEL':
            return {...state, entities: {...state.entities, channels: {...state.entities.channels, channels: {...state.entities.channels.channels, [action.data.id]: action.data}}}};
        case 'RECEIVED_MY_CHANNEL_MEMBER':
            return {...state, entities: {...state.entities, channels: {...state.entities.channels, myMembers: {...state.entities.channels.myMembers, [action.data.channel_id]: action.data}}}};
        case 'TEST_RECEIVED_POST':
            return {...state, entities: {...state.entities, posts: {...state.entities.posts, posts: {...state.entities.posts.posts, [action.data.id]: action.data}}}};
        case 'RECEIVED_ROLES': {
            const roles = {...state.entities.roles.roles};
            action.data.forEach((r: {name: string}) => {
                roles[r.name] = r;
            });
            return {...state, entities: {...state.entities, roles: {roles}}};
        }
        default:
            return state;
        }
    };

    // The plugin's real thread-list reducer on top.
    const withThreads = (state: any, action: any) => {
        const next = reducer(state, action);
        const threads = aiThreads(next[pluginKey].aiThreads, action);
        return threads === next[pluginKey].aiThreads ? next : {...next, [pluginKey]: {...next[pluginKey], aiThreads: threads}};
    };
    return createStore(withThreads);
};

const deferred = <T, >() => {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
    });
    return {promise, resolve, reject};
};

const renderPage = (store: ReturnType<typeof makeStore>, props: Partial<React.ComponentProps<typeof AgentChatPage>> = {}) => {
    const toChat = jest.fn();
    const toAll = jest.fn();
    const all = {botId: 'bot1', toChat, toAll, ...props};
    const utils = render(
        <Provider store={store}>
            <AgentChatPage {...all}/>
        </Provider>,
    );
    const rerender = (next: Partial<React.ComponentProps<typeof AgentChatPage>>) => utils.rerender(
        <Provider store={store}>
            <AgentChatPage {...{...all, ...next}}/>
        </Provider>,
    );
    return {...utils, rerender, toChat, toAll};
};

const titles = NEW_CHAT_GREETINGS.map((g) => g.title.defaultMessage as string);

describe('AgentChatPage', () => {
    beforeEach(() => {
        jest.clearAllMocks();
        mockGetAgents.mockResolvedValue({agents: []});
        mockGetServices.mockResolvedValue([]);
        mockUpdateRead.mockResolvedValue({});
        mockGetRolesByNames.mockResolvedValue([]);
    });

    test('fails closed for an agent the user cannot access', () => {
        const {toAll} = renderPage(makeStore({bots: [makeBot('other', 'dm-other')]}));
        expect(screen.getByText('This agent isn\'t available')).toBeTruthy();
        expect(screen.queryByTestId('host-advanced-text-editor')).toBeNull();
        expect(mockGetAgents).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole('button', {name: 'View all agents'}));
        expect(toAll).toHaveBeenCalled();
    });

    test('creates the DM channel, loads it into redux, then mounts the composer and navigates on submit', async () => {
        const store = makeStore({bots: [makeBot('bot1', '')]});
        mockGetBotDirectChannel.mockResolvedValue('dm1');
        mockGetChannel.mockResolvedValue({id: 'dm1'});
        mockGetChannelMember.mockResolvedValue({channel_id: 'dm1', roles: 'channel_user channel_admin'});
        mockGetRolesByNames.mockResolvedValue([{name: 'channel_admin'}]);

        const {toChat} = renderPage(store);
        expect(screen.queryByTestId('host-advanced-text-editor')).toBeNull();

        await screen.findByTestId('host-advanced-text-editor');
        expect(mockGetBotDirectChannel).toHaveBeenCalledWith('me', 'bot1');
        const state = store.getState() as any;
        expect(state[pluginKey].bots[0].dmChannelID).toBe('dm1');
        expect(state.entities.channels.channels.dm1).toBeTruthy();
        expect(state.entities.channels.myMembers.dm1).toBeTruthy();
        expect(mockGetRolesByNames).toHaveBeenCalledWith(['channel_admin']);
        expect(state.entities.roles.roles.channel_admin).toBeTruthy();

        // The host composer posts a root post (root_id '') in the agent's DM, which is what makes the agent answer.
        expect(lastAdvancedTextEditorProps()).toEqual(expect.objectContaining({channelId: 'dm1', rootId: ''}));
        await waitFor(() => expect(mockGetAIThreads).toHaveBeenCalled());
        const listLoads = mockGetAIThreads.mock.calls.length;
        act(() => {
            lastAdvancedTextEditorProps().afterSubmit?.({created: {id: 'new-root'}});
        });
        expect(toChat).toHaveBeenCalledWith('bot1', 'new-root');

        // The chat lists refetch to pick up the new chat.
        expect(mockGetAIThreads).toHaveBeenCalledTimes(listLoads + 1);
    });

    test('wraps the chat in the host FileDropZone when available (12.3+) without setting a duplicate-prone id', async () => {
        const originalWebappUtils = window.WebappUtils;
        const mockHostFileDropZone = jest.fn(({children, id, className, overlayType}: {children: React.ReactNode; id?: string; className?: string; overlayType?: string}) => (
            <div
                id={id}
                className={className}
                data-overlay-type={overlayType}
            >
                {children}
            </div>
        ));
        window.WebappUtils = {components: {FileDropZone: mockHostFileDropZone}} as any;

        try {
            mockGetBotDirectChannel.mockResolvedValue('dm1');
            mockGetChannel.mockResolvedValue({id: 'dm1'});
            mockGetChannelMember.mockResolvedValue({channel_id: 'dm1', roles: 'channel_user'});

            const {container} = renderPage(makeStore({bots: [makeBot('bot1', '')]}));
            await screen.findByTestId('host-advanced-text-editor');
            const zone = container.querySelector('.agent-chat-file-drop-zone');
            expect(zone).not.toBeNull();
            expect(zone?.getAttribute('data-overlay-type')).toBe('center');
            expect(zone?.getAttribute('id')).toBeNull();
        } finally {
            window.WebappUtils = originalWebappUtils;
        }
    });

    test('falls back to the legacy drop zone on servers prior to 12.3 without FileDropZone', async () => {
        const originalWebappUtils = window.WebappUtils;
        window.WebappUtils = {} as any;
        fakeAdvancedTextEditorUploads.length = 0;

        try {
            mockGetBotDirectChannel.mockResolvedValue('dm1');
            mockGetChannel.mockResolvedValue({id: 'dm1'});
            mockGetChannelMember.mockResolvedValue({channel_id: 'dm1', roles: 'channel_user'});
            renderPage(makeStore({bots: [makeBot('bot1', '')]}));
            const input = await screen.findByLabelText<HTMLInputElement>('Upload files');

            let handed: unknown = null;
            Object.defineProperty(input, 'files', {
                configurable: true,
                get: () => handed,
                set: (v) => {
                    handed = v;
                },
            });
            const file = new File(['hi'], 'notes.txt', {type: 'text/plain'});
            const dataTransfer = {types: ['Files'], files: [file], dropEffect: ''};
            await act(async () => {
                fireEvent.drop(screen.getByTestId('agent-chat-file-drop-zone'), {dataTransfer});
            });
            expect(fakeAdvancedTextEditorUploads).toEqual([[file]]);
        } finally {
            window.WebappUtils = originalWebappUtils;
        }
    });

    test('an open DM channel the bots list does not have yet is used as is, not created again', async () => {
        mockGetBotDirectChannel.mockRejectedValue(new Error('nope'));
        mockGetChannel.mockResolvedValue({id: 'dm1'});
        mockGetChannelMember.mockResolvedValue({channel_id: 'dm1', roles: 'channel_user'});
        renderPage(makeStore({bots: [makeBot('bot1', '')]}), {dmChannelId: 'dm1'});

        await screen.findByTestId('host-advanced-text-editor');
        expect(mockGetBotDirectChannel).not.toHaveBeenCalled();
        expect(lastAdvancedTextEditorProps()).toEqual(expect.objectContaining({channelId: 'dm1'}));
    });

    test('shows an error and no composer when the DM channel cannot be created', async () => {
        mockGetBotDirectChannel.mockRejectedValue(new Error('nope'));
        renderPage(makeStore({bots: [makeBot('bot1', '')]}));
        expect(await screen.findByText('Couldn\'t open this chat')).toBeTruthy();
        expect(screen.queryByTestId('host-advanced-text-editor')).toBeNull();
    });

    test('ignores a superseded DM channel response after switching agents', async () => {
        const store = makeStore({bots: [makeBot('bot1', ''), makeBot('bot2', 'dm2')], loadedChannels: ['dm2']});
        const pending = deferred<string>();
        mockGetBotDirectChannel.mockReturnValue(pending.promise);

        const {rerender} = renderPage(store);
        rerender({botId: 'bot2'});
        await screen.findByText('Message Agent bot2');

        await act(async () => {
            pending.resolve('dm1');
        });
        expect((store.getState() as any)[pluginKey].bots[0].dmChannelID).toBe('');
        expect(lastAdvancedTextEditorProps()).toEqual(expect.objectContaining({channelId: 'dm2'}));
    });

    test('keeps the greeting stable across re-renders', async () => {
        const random = jest.spyOn(Math, 'random').mockReturnValue(0.99);
        const store = makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']});
        const {rerender} = renderPage(store);

        await screen.findByTestId('host-advanced-text-editor');
        expect(screen.getByRole('heading', {level: 2}).textContent).toBe(titles[titles.length - 1]);

        random.mockReturnValue(0);
        rerender({});
        act(() => {
            store.dispatch({type: BotsHandler, bots: [{...makeBot('bot1', 'dm1'), displayName: 'Renamed'}]});
        });
        expect(screen.getByRole('heading', {level: 2}).textContent).toBe(titles[titles.length - 1]);
        random.mockRestore();
    });

    test.each([
        {name: 'root post in the agent DM', post: {id: 'r1', channel_id: 'dm1', root_id: ''}, valid: true},
        {name: 'post in another channel', post: {id: 'r1', channel_id: 'someone-else', root_id: ''}, valid: false},
        {name: 'reply rather than a root', post: {id: 'r1', channel_id: 'dm1', root_id: 'r0'}, valid: false},
    ])('thread validation: $name', async ({post, valid}) => {
        mockGetPost.mockResolvedValue(post);
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});

        if (valid) {
            expect(await screen.findByTestId('thread-viewer')).toBeTruthy();
            expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({rootPostId: 'r1', isThreadView: true}));
        } else {
            expect(await screen.findByText('This chat doesn\'t belong to this agent, or it no longer exists.')).toBeTruthy();
            expect(mockThreadViewerProps).not.toHaveBeenCalled();
            expect(mockUpdateRead).not.toHaveBeenCalled();
        }
    });

    test('fails closed when the root post cannot be loaded', async () => {
        const error = jest.spyOn(console, 'error').mockImplementation(() => null);
        mockGetPost.mockRejectedValue(new Error('403'));
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});
        expect(await screen.findByText('Something went wrong while loading this chat. Please try again later.')).toBeTruthy();
        expect(mockThreadViewerProps).not.toHaveBeenCalled();
        error.mockRestore();
    });

    test('uses the post already in the store without refetching', async () => {
        const store = makeStore({
            bots: [makeBot('bot1', 'dm1')],
            loadedChannels: ['dm1'],
            posts: {r1: {id: 'r1', channel_id: 'dm1', root_id: ''}},
        });
        renderPage(store, {rootId: 'r1'});
        expect(await screen.findByTestId('thread-viewer')).toBeTruthy();
        expect(mockGetPost).not.toHaveBeenCalled();
    });

    test('ignores a superseded root post response after switching threads', async () => {
        const first = deferred<unknown>();
        mockGetPost.mockImplementation((id: string) => (id === 'r1' ? first.promise : Promise.resolve({id, channel_id: 'dm1', root_id: ''})));
        const {rerender} = renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});

        rerender({rootId: 'r2'});
        await screen.findByTestId('thread-viewer');
        await act(async () => {
            first.resolve({id: 'r1', channel_id: 'elsewhere', root_id: ''});
        });
        expect(screen.getByTestId('thread-viewer')).toBeTruthy();
        expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({rootPostId: 'r2'}));
    });

    test.each([
        {name: 'current team', currentTeamId: 'team1', teamMembers: ['teamA'], expected: 'team1'},
        {name: 'first team fallback', currentTeamId: '', teamMembers: ['teamA', 'teamB'], expected: 'teamA'},
        {name: 'no team: skip', currentTeamId: '', teamMembers: [], expected: null},
    ])('updateRead on open and unmount: $name', async ({currentTeamId, teamMembers, expected}) => {
        mockGetPost.mockResolvedValue({id: 'r1', channel_id: 'dm1', root_id: '', reply_count: 1});
        const {unmount} = renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1'], currentTeamId, teamMembers}), {rootId: 'r1'});
        await screen.findByTestId('thread-viewer');

        if (expected === null) {
            unmount();
            expect(mockUpdateRead).not.toHaveBeenCalled();
            return;
        }
        expect(mockUpdateRead).toHaveBeenCalledTimes(1);
        expect(mockUpdateRead).toHaveBeenLastCalledWith('me', expected, 'r1', expect.any(Number));

        // Read now, not ahead of time: later replies stay unread in the host's thread state.
        expect(mockUpdateRead.mock.calls[0][3]).toBeLessThanOrEqual(Date.now());
        unmount();
        expect(mockUpdateRead).toHaveBeenCalledTimes(2);
    });

    test('a new thread is marked read when the agent\'s first reply arrives, not before', async () => {
        const store = makeStore({
            bots: [makeBot('bot1', 'dm1')],
            loadedChannels: ['dm1'],
            posts: {r1: {id: 'r1', channel_id: 'dm1', root_id: '', reply_count: 0}},
        });
        renderPage(store, {rootId: 'r1'});
        await screen.findByTestId('thread-viewer');

        // No membership exists yet, so marking now would 404 and leave the reply unread.
        expect(mockUpdateRead).not.toHaveBeenCalled();

        act(() => {
            store.dispatch({type: 'TEST_RECEIVED_POST', data: {id: 'r1', channel_id: 'dm1', root_id: '', reply_count: 1}});
        });
        expect(mockUpdateRead).toHaveBeenCalledTimes(1);
        expect(mockUpdateRead).toHaveBeenLastCalledWith('me', 'team1', 'r1', expect.any(Number));

        act(() => {
            store.dispatch({type: 'TEST_RECEIVED_POST', data: {id: 'r1', channel_id: 'dm1', root_id: '', reply_count: 2}});
        });
        expect(mockUpdateRead).toHaveBeenCalledTimes(2);
    });

    test.each([
        {name: 'missing thread membership is tolerated', message: 'User thread membership doesn\'t exist', warns: true},
        {name: 'other errors are logged', message: 'boom', warns: false},
    ])('updateRead failure: $name', async ({message, warns}) => {
        const warn = jest.spyOn(console, 'warn').mockImplementation(() => null);
        const error = jest.spyOn(console, 'error').mockImplementation(() => null);
        mockUpdateRead.mockRejectedValue(new Error(message));
        mockGetPost.mockResolvedValue({id: 'r1', channel_id: 'dm1', root_id: '', reply_count: 1});
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});
        await screen.findByTestId('thread-viewer');

        await waitFor(() => expect((warns ? warn : error)).toHaveBeenCalled());
        expect((warns ? error : warn)).not.toHaveBeenCalled();
        warn.mockRestore();
        error.mockRestore();
    });

    test('a chat that cannot be opened offers a new chat and All agents', async () => {
        mockGetPost.mockResolvedValue({id: 'r1', channel_id: 'elsewhere', root_id: ''});
        const {toChat, toAll} = renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});
        await screen.findByText('Couldn\'t open this chat');

        fireEvent.click(screen.getByRole('button', {name: 'Start a new chat'}));
        expect(toChat).toHaveBeenCalledWith('bot1');
        fireEvent.click(screen.getByRole('button', {name: 'View all agents'}));
        expect(toAll).toHaveBeenCalled();
    });

    const agent = (overrides: Record<string, unknown>) => ({id: 'agent1', botUserID: 'bot1', creatorID: 'someone', adminUserIDs: [], ...overrides});

    // Who may manage an agent is the server's rule (api.canManageAgent); the page follows its flag.
    test.each([
        {name: 'the server says the user may manage the agent', agents: [agent({canManage: true})], permissions: [], allowed: true},
        {name: 'the server says the user may not', agents: [agent({creatorID: 'me', canManage: false})], permissions: ['manage_others_agent'], allowed: false},
        {name: 'no flag (fail closed)', agents: [agent({creatorID: 'me'})], permissions: ['manage_others_agent'], allowed: false},
        {name: 'agent not in the list (fail closed)', agents: [agent({botUserID: 'other-bot', canManage: true})], permissions: ['manage_others_agent'], allowed: false},
        {name: 'agents lookup fails (fail closed)', agents: null, permissions: ['manage_others_agent'], allowed: false},
    ])('Agent settings menu item: $name', async ({agents, permissions, allowed}) => {
        const error = jest.spyOn(console, 'error').mockImplementation(() => null);
        if (agents) {
            mockGetAgents.mockResolvedValue({agents});
        } else {
            mockGetAgents.mockRejectedValue(new Error('403'));
        }
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1'], systemPermissions: permissions}));
        await screen.findByTestId('host-advanced-text-editor');
        await waitFor(() => expect(mockGetAgents).toHaveBeenCalled());

        // Let the lookup settle before reading the menu.
        await act(async () => {
            await Promise.resolve();
        });
        fireEvent.click(screen.getByRole('button', {name: 'Agent bot1 options'}));
        const items = screen.getAllByRole('menuitem').map((i) => i.textContent);
        expect(items.includes('Agent settings')).toBe(allowed);
        expect(items).toContain('View all agents');
        error.mockRestore();
    });

    test('Agent settings opens the agent editor in a modal over the chat, which stays mounted', async () => {
        mockGetAgents.mockResolvedValue({agents: [agent({creatorID: 'me', canManage: true})]});
        mockGetServices.mockResolvedValue([{id: 'svc1'}]);
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1'], systemPermissions: ['manage_own_agent']}));
        const composer = await screen.findByTestId('host-advanced-text-editor');
        await act(async () => {
            await Promise.resolve();
        });
        expect(screen.queryByText('config for agent1')).toBeNull();

        fireEvent.click(screen.getByRole('button', {name: 'Agent bot1 options'}));
        fireEvent.click(screen.getByRole('menuitem', {name: 'Agent settings'}));
        expect(await screen.findByText('config for agent1')).toBeTruthy();
        expect(mockConfigViewProps).toHaveBeenLastCalledWith(expect.objectContaining({mode: 'edit', services: [{id: 'svc1'}], renderFrame: expect.any(Function)}));

        // The chat is still there (hidden from assistive tech behind the modal), the same element.
        expect(screen.getByTestId('host-advanced-text-editor')).toBe(composer);

        fireEvent.click(screen.getByRole('button', {name: 'Back'}));
        await waitFor(() => expect(screen.queryByText('config for agent1')).toBeNull());
        expect(screen.getByTestId('host-advanced-text-editor')).toBe(composer);
    });

    test('the thread renders inside the chat wrapper that carries the bubble and width styles', async () => {
        mockGetPost.mockResolvedValue({id: 'r1', channel_id: 'dm1', root_id: ''});
        renderPage(makeStore({bots: [makeBot('bot1', 'dm1')], loadedChannels: ['dm1']}), {rootId: 'r1'});
        const viewer = await screen.findByTestId('thread-viewer');
        expect(screen.getByTestId('agent-chat-thread').contains(viewer)).toBe(true);
    });
});
