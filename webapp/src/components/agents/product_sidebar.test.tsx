// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {IntlProvider} from 'react-intl';
import {Provider} from 'react-redux';
import {combineReducers, createStore} from 'redux';

import {archiveConversation, getAIBots, getAIThreads, getMySettingsAccess, renameConversation, savePreferences} from '@/client';
import {PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED} from '@/hooks/use_agent_sidebar_expanded';
import {useIsLicensedFor} from '@/license';
import manifest from '@/manifest';
import {aiThreads} from '@/redux';
import type {AIThread} from '@/types/ai_thread';

import AgentDMSidebarChats from './agent_dm_sidebar_chats';
import ProductSidebar from './product_sidebar';
import {AGENTS_ROUTE, buildChatPath} from './use_agents_route';

jest.mock('@/client', () => ({
    getAIThreads: jest.fn(),
    renameConversation: jest.fn(),
    getMySettingsAccess: jest.fn(),
    getAIBots: jest.fn(),
    archiveConversation: jest.fn(),
    savePreferences: jest.fn(() => Promise.resolve()),
    getProfilePictureUrl: (id: string) => `/api/v4/users/${id}/image`,
}));
jest.mock('@/bots', () => ({
    useBotlist: () => ({bots: mockBots}),
    fetchAndStoreBots: (dispatch: (action: unknown) => void) => mockFetchAndStoreBots(dispatch),
}));

const mockFetchAndStoreBots = jest.fn(async (dispatch: (action: unknown) => void) => {
    const res = await (getAIBots as jest.Mock)();
    dispatch({type: 'SET_ENABLE_ROUTINES', enableRoutines: Boolean(res?.enableRoutines)});
    return res?.bots ?? null;
});
jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
}));
jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => <>{children}</>,
}));

const alpha = {id: 'a', displayName: 'Alpha', dmChannelID: 'dm_a'};
let mockBots: Array<typeof alpha & {isCreator?: boolean; hasChats?: boolean}> = [alpha];

const mockGetAIThreads = getAIThreads as jest.Mock;
const mockRenameConversation = renameConversation as jest.Mock;
const mockArchiveConversation = archiveConversation as jest.Mock;
const mockSavePreferences = savePreferences as jest.Mock;

const thread = (id: string, title: string): AIThread => ({
    id,
    channel_id: 'dm_a',
    bot_id: 'a',
    root_post_id: `root_${id}`,
    title,
    turn_count: 1,
    update_at: Number(id),
});

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const real = actual.createIntl({locale: 'en', defaultLocale: 'en', onError: () => null});
    const intl = {
        formatMessage: (descriptor: {id?: string; defaultMessage: string}, values?: Record<string, string | number>) =>
            real.formatMessage({id: descriptor.id ?? descriptor.defaultMessage, ...descriptor}, values),
    };
    return {...actual, useIntl: () => intl};
});

// The plugin's real thread-list reducer, and the host's thread read and preference state.
const makeStore = (host: {
    collapsedThreads?: string;
    threads?: Record<string, {unread_replies: number}>;
    expandedBots?: string[];
    permissions?: string[];
} = {}) => {
    const initialPreferences = Object.fromEntries(
        (host.expandedBots ?? []).map((botId) => [
            `${PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED}--${botId}`,
            {user_id: 'me', category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED, name: botId, value: 'true'},
        ]),
    );
    const enableRoutines = (state: boolean | null = null, action: {type: string; enableRoutines?: boolean}) => {
        if (action.type === 'SET_ENABLE_ROUTINES') {
            return action.enableRoutines ?? null;
        }
        return state;
    };
    return createStore(combineReducers({
        [`plugins-${manifest.id}`]: combineReducers({aiThreads, enableRoutines}),
        entities: (state = {
            users: {currentUserId: 'me', profiles: {me: {id: 'me', roles: 'system_user'}}},
            roles: {roles: {system_user: {permissions: host.permissions ?? []}}},
            posts: {posts: {}},
            general: {config: {CollapsedThreads: host.collapsedThreads ?? 'always_on'}},
            preferences: {myPreferences: initialPreferences},
            threads: {threads: host.threads ?? {}},
        }, action: any) => {
            if (action.type === 'RECEIVED_PREFERENCES') {
                const next = {...state.preferences.myPreferences};
                for (const pref of action.data) {
                    next[`${pref.category}--${pref.name}`] = pref;
                }
                return {...state, preferences: {myPreferences: next}};
            }
            return state;
        },
    } as any));
};

const renderSidebar = (
    props: Partial<React.ComponentProps<typeof ProductSidebar>> = {},
    storeOpts: Parameters<typeof makeStore>[0] = {},
) => {
    const onSelectAll = jest.fn();
    const onSelectPrompts = jest.fn();
    const onSelectRoutines = jest.fn();
    const onSelectSettings = jest.fn();
    mockGetAIThreads.mockResolvedValue([]);
    render(
        <Provider store={makeStore(storeOpts)}>
            <ProductSidebar
                activeView='all'
                onSelectAll={onSelectAll}
                onSelectPrompts={onSelectPrompts}
                onSelectRoutines={onSelectRoutines}
                onSelectSettings={onSelectSettings}
                {...props}
            />
        </Provider>,
    );
    return {onSelectAll, onSelectPrompts, onSelectRoutines, onSelectSettings};
};

beforeEach(() => {
    (getMySettingsAccess as jest.Mock).mockResolvedValue({level: 'none', manageOthersAgents: false});
    (getAIBots as jest.Mock).mockResolvedValue({bots: [], enableRoutines: true});
    (useIsLicensedFor as jest.Mock).mockReturnValue(true);
});

describe('ProductSidebar', () => {
    test('exposes a labelled landmark with All agents and Skills nav rows', async () => {
        renderSidebar();
        expect(screen.getAllByRole('navigation', {name: 'Agents'})).toHaveLength(1);
        expect(screen.getByRole('button', {name: /All agents/})).toBeTruthy();
        expect(screen.getByRole('button', {name: /Skills/})).toBeTruthy();
        expect(screen.queryByRole('button', {name: /Routines/})).toBeNull();
    });

    test('rows invoke their handlers', async () => {
        const {onSelectAll, onSelectPrompts, onSelectRoutines} = renderSidebar(
            {activeView: 'prompts'},
            {permissions: ['manage_own_agent']},
        );
        fireEvent.click(screen.getByRole('button', {name: /Skills/}));
        fireEvent.click(screen.getByRole('button', {name: /All agents/}));
        fireEvent.click(await screen.findByRole('button', {name: /Routines/}));
        expect(onSelectPrompts).toHaveBeenCalledTimes(1);
        expect(onSelectAll).toHaveBeenCalledTimes(1);
        expect(onSelectRoutines).toHaveBeenCalledTimes(1);
    });

    test('shows Routines to agent managers when Enable Routines is on', async () => {
        (getAIBots as jest.Mock).mockResolvedValue({bots: [], enableRoutines: true});
        renderSidebar({}, {permissions: ['manage_own_agent']});
        expect(await screen.findByRole('button', {name: /Routines/})).toBeTruthy();
    });

    test('hides Routines when the system setting is off', async () => {
        (getAIBots as jest.Mock).mockResolvedValue({bots: [], enableRoutines: false});
        renderSidebar({}, {permissions: ['manage_own_agent']});
        await waitFor(() => expect(getAIBots).toHaveBeenCalled());
        await act(async () => {/* let the flag settle */});
        expect(screen.queryByRole('button', {name: /Routines/})).toBeNull();
    });

    test('shows Routines to users who cannot manage agents when Enable Routines is on', async () => {
        (getAIBots as jest.Mock).mockResolvedValue({bots: [], enableRoutines: true});
        renderSidebar({}, {permissions: []});
        expect(await screen.findByRole('button', {name: /Routines/})).toBeTruthy();
    });

    test('hides Routines immediately when Enable Routines flips off in the store', async () => {
        (getAIBots as jest.Mock).mockResolvedValue({bots: [], enableRoutines: true});
        const store = makeStore({permissions: ['manage_own_agent']});
        render(
            <Provider store={store}>
                <ProductSidebar
                    activeView='all'
                    onSelectAll={jest.fn()}
                    onSelectPrompts={jest.fn()}
                    onSelectRoutines={jest.fn()}
                    onSelectSettings={jest.fn()}
                />
            </Provider>,
        );
        expect(await screen.findByRole('button', {name: /Routines/})).toBeTruthy();

        await act(async () => {
            store.dispatch({type: 'SET_ENABLE_ROUTINES', enableRoutines: false});
        });
        expect(screen.queryByRole('button', {name: /Routines/})).toBeNull();
    });

    test('shows Settings to a user with write access', async () => {
        (getMySettingsAccess as jest.Mock).mockResolvedValue({level: 'write', manageOthersAgents: false});
        const {onSelectSettings} = renderSidebar();
        fireEvent.click(await screen.findByRole('button', {name: /Settings/}));
        expect(onSelectSettings).toHaveBeenCalledTimes(1);
    });

    test('hides Settings from a user without access, and when the lookup fails', async () => {
        (getMySettingsAccess as jest.Mock).mockRejectedValue(new Error('offline'));
        renderSidebar();
        await waitFor(() => expect(getMySettingsAccess).toHaveBeenCalled());
        await act(async () => {/* let the lookup settle */});
        expect(screen.queryByRole('button', {name: /Settings/})).toBeNull();
    });
});

describe('ProductSidebar "Your agents" section', () => {
    const makeHistory = (initial: string) => {
        const listeners = new Set<() => void>();
        const history = {
            location: {pathname: initial},
            push: jest.fn((path: string) => {
                history.location = {pathname: path};
                listeners.forEach((l) => l());
            }),
            listen: (l: () => void) => {
                listeners.add(l);
                return () => listeners.delete(l);
            },
        };
        return history;
    };

    const renderWithStore = (initialPath: string, store = makeStore()) => {
        const history = makeHistory(initialPath);
        window.WebappUtils = {browserHistory: history} as any;
        render(
            <IntlProvider
                locale='en'
                onError={() => null}
            >
                <Provider store={store}>
                    <ProductSidebar
                        activeView='all'
                        onSelectAll={jest.fn()}
                        onSelectPrompts={jest.fn()}
                        onSelectRoutines={jest.fn()}
                        onSelectSettings={jest.fn()}
                    />
                </Provider>
            </IntlProvider>,
        );
        return history;
    };

    afterEach(() => {
        delete window.WebappUtils;
        mockGetAIThreads.mockReset();
        mockRenameConversation.mockReset();
        mockArchiveConversation.mockReset();
        mockSavePreferences.mockClear();
        mockBots = [alpha];
    });

    test.each([
        {name: 'lists agents the user created or chats with, including chats outside the loaded page', path: AGENTS_ROUTE, listed: ['Alpha', 'Beta', 'Epsilon']},
        {name: 'also lists the agent whose chat is open', path: buildChatPath('d'), listed: ['Alpha', 'Beta', 'Delta', 'Epsilon']},
    ])('$name', async ({path, listed}) => {
        mockBots = [
            alpha,
            {id: 'b', displayName: 'Beta', dmChannelID: 'dm_b', isCreator: true},
            {id: 'c', displayName: 'Gamma', dmChannelID: 'dm_c'},
            {id: 'd', displayName: 'Delta', dmChannelID: 'dm_d'},
            {id: 'e', displayName: 'Epsilon', dmChannelID: 'dm_e', hasChats: true},
        ];
        mockGetAIThreads.mockResolvedValue([thread('1', 'Older')]);
        renderWithStore(path);
        await screen.findByRole('button', {name: 'Expand Alpha chats'});

        const section = screen.getByRole('region', {name: 'Your agents'});
        const newChatButtons = within(section).getAllByRole('button', {name: /^New chat with /});
        expect(newChatButtons.map((b) => b.getAttribute('aria-label'))).toEqual(listed.map((agent) => `New chat with ${agent}`));
    });

    test('an agent DM starts collapsed, exposes chevron and [+], and shares expand state with the Agents product sidebar', async () => {
        mockBots = [{id: 'a', displayName: 'Alpha', username: 'alpha', dmChannelID: ''}] as unknown as typeof mockBots;
        mockGetAIThreads.mockResolvedValue([thread('1', 'Older')]);
        const history = makeHistory(AGENTS_ROUTE);
        window.WebappUtils = {browserHistory: history} as any;
        const store = makeStore();
        const {unmount} = render(
            <IntlProvider
                locale='en'
                onError={() => null}
            >
                <Provider store={store}>
                    <AgentDMSidebarChats
                        channel={{id: 'dm_a', type: 'D', name: 'a__me'} as any}
                        currentTeamName='team1'
                        isCurrentChannel={false}
                    />
                </Provider>
            </IntlProvider>,
        );

        // Collapsed by default until expanded; [+] button is present.
        const expand = await screen.findByRole('button', {name: 'Expand Alpha chats'});
        expect(screen.queryByRole('button', {name: 'Older'})).toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'New chat with Alpha'}));
        expect(history.push).toHaveBeenCalledWith('/team1/messages/@alpha');

        // Expanding reveals the chats and persists the preference.
        fireEvent.click(expand);
        expect(screen.getByRole('button', {name: 'Older'})).toBeTruthy();
        expect(mockSavePreferences).toHaveBeenCalledWith('me', [{
            user_id: 'me',
            category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED,
            name: 'a',
            value: 'true',
        }]);

        // Switching to the Agents product sidebar keeps Alpha expanded from the same saved state.
        unmount();
        mockBots = [alpha];
        renderWithStore(AGENTS_ROUTE, store);
        expect(screen.getByRole('button', {name: 'Older'})).toBeTruthy();
        expect(screen.getByRole('button', {name: 'Collapse Alpha chats'})).toBeTruthy();
    });

    test('lists fetched threads and navigates on click', async () => {
        mockGetAIThreads.mockResolvedValue([thread('1', 'Older'), thread('2', 'Newest')]);
        const history = renderWithStore(buildChatPath('a', 'root_1'), makeStore({expandedBots: ['a']}));
        await screen.findByRole('button', {name: 'Newest'});
        expect(screen.getByRole('button', {name: 'Older'}).getAttribute('aria-current')).toBe('true');

        fireEvent.click(screen.getByRole('button', {name: 'Newest'}));
        expect(history.push).toHaveBeenCalledWith(buildChatPath('a', 'root_2'));

        fireEvent.click(screen.getByRole('button', {name: 'New chat with Alpha'}));
        expect(history.push).toHaveBeenCalledWith(buildChatPath('a'));
    });

    test('surfaces a fetch failure', async () => {
        mockGetAIThreads.mockRejectedValue(new Error('nope'));
        renderWithStore(AGENTS_ROUTE);
        expect((await screen.findByRole('alert')).textContent).toContain('Couldn\'t load your chats.');
    });

    test.each([
        {name: 'collapsed reply threads on: the host\'s unread thread shows the dot', collapsedThreads: 'always_on', path: AGENTS_ROUTE, dots: ['Older']},
        {name: 'the open chat never shows it', collapsedThreads: 'always_on', path: buildChatPath('a', 'root_1'), dots: []},
        {name: 'collapsed reply threads off: no dot (the host keeps no thread read state)', collapsedThreads: 'disabled', path: AGENTS_ROUTE, dots: []},
    ])('unread dot: $name', async ({collapsedThreads, path, dots}) => {
        mockGetAIThreads.mockResolvedValue([thread('1', 'Older'), thread('2', 'Newest')]);
        renderWithStore(path, makeStore({collapsedThreads, threads: {root_1: {unread_replies: 2}, root_2: {unread_replies: 0}}, expandedBots: ['a']}));
        await screen.findByRole('button', {name: 'Newest'});

        const unread = screen.queryAllByTestId('thread-unread').map((dot) => dot.closest('li')?.textContent ?? '');
        expect(unread).toHaveLength(dots.length);
        dots.forEach((title, i) => expect(unread[i]).toContain(title));
    });

    test.each([
        {name: 'a saved rename shows the new title', fails: false, shown: 'Renamed'},
        {name: 'a failed rename keeps the old title and says so', fails: true, shown: 'Older'},
    ])('$name', async ({fails, shown}) => {
        mockGetAIThreads.mockResolvedValue([thread('1', 'Older')]);
        if (fails) {
            mockRenameConversation.mockRejectedValue(new Error('nope'));
        } else {
            mockRenameConversation.mockResolvedValue(undefined); // eslint-disable-line no-undefined
        }
        renderWithStore(AGENTS_ROUTE, makeStore({expandedBots: ['a']}));
        await screen.findByRole('button', {name: 'Older'});

        fireEvent.click(screen.getByRole('button', {name: 'Actions for Older'}));
        fireEvent.click(await screen.findByText('Rename chat'));
        const input = await screen.findByLabelText('Chat name');
        fireEvent.change(input, {target: {value: 'Renamed'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        // The dialog hides the page from the accessibility tree while it is open.
        const list = screen.getByRole('list', {name: 'Alpha chats', hidden: true});
        await waitFor(() => expect(within(list).getByRole('button', {name: shown, hidden: true})).toBeTruthy());
        expect(mockRenameConversation).toHaveBeenCalledWith('1', 'Renamed');
        if (fails) {
            expect((await screen.findByRole('alert')).textContent).toBe('Couldn\'t rename this chat. Try again.');
        }
    });

    describe('archiving a chat', () => {
        const chatTitles = () => within(screen.getByRole('list', {name: 'Alpha chats', hidden: true})).
            queryAllByRole('button', {hidden: true}).
            map((b) => b.getAttribute('aria-label') ?? b.textContent).
            filter((name) => name === 'Open one' || name === 'Other');
        const archive = async (title: string) => {
            fireEvent.click(await screen.findByRole('button', {name: `Actions for ${title}`}));
            fireEvent.click(await screen.findByText('Archive chat'));
            fireEvent.click(await screen.findByRole('button', {name: 'Archive'}));
        };

        test.each([
            {name: 'the open chat: lands on a new chat with its agent', path: buildChatPath('a', 'root_2'), navigates: true},
            {name: 'another chat: stays on the open one', path: buildChatPath('a', 'root_1'), navigates: false},
        ])('$name, and the row leaves before the server answers', async ({path, navigates}) => {
            mockGetAIThreads.mockResolvedValue([thread('2', 'Open one'), thread('1', 'Other')]);
            let succeed!: () => void;
            mockArchiveConversation.mockReturnValue(new Promise<void>((resolve) => {
                succeed = resolve;
            }));
            const history = renderWithStore(path, makeStore({expandedBots: ['a']}));
            await screen.findByRole('button', {name: 'Open one'});

            await archive('Open one');
            await waitFor(() => expect(chatTitles()).toEqual(['Other']));
            expect(mockArchiveConversation).toHaveBeenCalledWith('2');
            expect(history.push).not.toHaveBeenCalled();

            succeed();
            await waitFor(() => expect(screen.queryByRole('button', {name: 'Archive'})).toBeNull());
            if (navigates) {
                expect(history.push).toHaveBeenCalledWith(buildChatPath('a'));
            } else {
                expect(history.push).not.toHaveBeenCalled();
            }
            expect(chatTitles()).toEqual(['Other']);
            expect(mockGetAIThreads).toHaveBeenCalledTimes(1);
        });

        test('a failed archive puts the row back where it was and shows an error', async () => {
            jest.spyOn(console, 'error').mockImplementation(() => null);
            mockGetAIThreads.mockResolvedValue([thread('2', 'Open one'), thread('1', 'Other')]);
            mockArchiveConversation.mockRejectedValue(new Error('server said no'));
            const history = renderWithStore(buildChatPath('a', 'root_2'), makeStore({expandedBots: ['a']}));
            await screen.findByRole('button', {name: 'Open one'});

            await archive('Open one');
            expect((await screen.findByRole('alert')).textContent).toBe('Couldn\'t archive this chat. Try again.');
            expect(chatTitles()).toEqual(['Open one', 'Other']);
            expect(history.push).not.toHaveBeenCalled();
            jest.restoreAllMocks();
        });
    });
});
