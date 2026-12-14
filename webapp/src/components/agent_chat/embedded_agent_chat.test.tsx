// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';

import type {EmbeddedAgentChatProps} from '@/agents_embed';
import {BotsHandler, aiThreads} from '@/redux';
import manifest from '@/manifest';

import {lastAdvancedTextEditorProps} from '../../../tests/fake_advanced_text_editor';
import {usePinnedSkillsLayoutMock} from '../../../tests/pinned_skills_layout_mock';

import EmbeddedAgentChat from './embedded_agent_chat';
import {clearGeneratingPosts, recordPostUpdate} from './use_thread_generating';

const mockGetBotDirectChannel = jest.fn();
const mockGetPost = jest.fn();
const mockCreatePost = jest.fn();
const mockUpdateRead = jest.fn();
const mockGetChannel = jest.fn();
const mockGetChannelMember = jest.fn();
const mockGetRolesByNames = jest.fn();
const mockGetAIThreads = jest.fn();
const mockRenderCustomPrompt = jest.fn();

jest.mock('@/client', () => ({
    getBotDirectChannel: (...args: unknown[]) => mockGetBotDirectChannel(...args),
    getPost: (...args: unknown[]) => mockGetPost(...args),
    createPost: (...args: unknown[]) => mockCreatePost(...args),
    updateRead: (...args: unknown[]) => mockUpdateRead(...args),
    getProfilePictureUrl: (id: string) => `/users/${id}/image`,
    getConversation: jest.fn(() => new Promise(() => null)),
    renameConversation: jest.fn(),
    archiveConversation: jest.fn(),
    getAIBots: jest.fn(),
    getAIThreads: (...args: unknown[]) => mockGetAIThreads(...args),
    getUserMCPTools: jest.fn(() => Promise.resolve({servers: []})),
    getUserToolPreferences: jest.fn(() => Promise.resolve({disabled_servers: []})),
    renderCustomPrompt: (...args: unknown[]) => mockRenderCustomPrompt(...args),
    savePreferences: jest.fn(),
    Client4: {
        getChannel: (...args: unknown[]) => mockGetChannel(...args),
        getChannelMember: (...args: unknown[]) => mockGetChannelMember(...args),
        getRolesByNames: (...args: unknown[]) => mockGetRolesByNames(...args),
    },
}));

const mockThreadViewerProps = jest.fn();
const mockThreadComposerKeyDown = jest.fn();
jest.mock('@/mm_webapp', () => {
    const ReactActual = jest.requireActual<typeof React>('react');
    return {
        AdvancedTextEditor: jest.requireActual('../../../tests/fake_advanced_text_editor').FakeAdvancedTextEditor,
        ThreadViewer: (props: Record<string, unknown>) => {
            mockThreadViewerProps(props);
            return ReactActual.createElement(
                'div',
                {'data-testid': 'thread-viewer'},
                ReactActual.createElement('textarea', {
                    'data-testid': 'thread-viewer-composer',
                    onKeyDown: mockThreadComposerKeyDown,
                }),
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

const makeBot = (id: string, dmChannelID = `dm-${id}`) => ({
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

const makePrompt = (id: string) => ({
    id,
    name: `Skill ${id}`,
    description: '',
    template: '',
    creator_id: 'me',
    is_shared: false,
    created_at: 0,
    updated_at: 0,
    deleted_at: 0,
});

interface StateOptions {
    bots: ReturnType<typeof makeBot>[];
    loadedChannels?: string[];
    posts?: Record<string, {id: string; channel_id: string; root_id: string; user_id?: string; reply_count?: number; props?: Record<string, unknown>}>;
    customPrompts?: ReturnType<typeof makePrompt>[];
    pinnedPromptIds?: string[];
}

const makeStore = ({
    bots,
    loadedChannels = ['dm-bot1'],
    posts = {},
    customPrompts = [],
    pinnedPromptIds = [],
}: StateOptions) => {
    const dispatchedActions: Array<{type: string}> = [];
    const initial = {
        [pluginKey]: {bots, customPrompts, pinnedPromptIds},
        entities: {
            users: {currentUserId: 'me', profiles: {me: {id: 'me', roles: 'system_user'}}},
            teams: {currentTeamId: 'team1', myMembers: {team1: {team_id: 'team1'}}},
            channels: {
                channels: Object.fromEntries(loadedChannels.map((c) => [c, {id: c}])),
                myMembers: Object.fromEntries(loadedChannels.map((c) => [c, {channel_id: c, roles: 'channel_user'}])),
            },
            roles: {roles: {channel_user: {name: 'channel_user'}, system_user: {name: 'system_user', permissions: []}}},
            posts: {posts, postsInThread: {}},
            preferences: {myPreferences: {}},
            general: {config: {}, license: {}},
        },
    };
    const reducer = (state: any = initial, action: any) => {
        dispatchedActions.push(action);
        switch (action.type) {
        case BotsHandler:
            return {...state, [pluginKey]: {...state[pluginKey], bots: action.bots}};
        case 'RECEIVED_CHANNEL':
            return {...state, entities: {...state.entities, channels: {...state.entities.channels, channels: {...state.entities.channels.channels, [action.data.id]: action.data}}}};
        case 'RECEIVED_MY_CHANNEL_MEMBER':
            return {...state, entities: {...state.entities, channels: {...state.entities.channels, myMembers: {...state.entities.channels.myMembers, [action.data.channel_id]: action.data}}}};
        default:
            return state;
        }
    };
    const withThreads = (state: any, action: any) => {
        const next = reducer(state, action);
        const threads = aiThreads(next[pluginKey].aiThreads, action);
        return threads === next[pluginKey].aiThreads ? next : {...next, [pluginKey]: {...next[pluginKey], aiThreads: threads}};
    };
    const store = createStore(withThreads);
    return {store, dispatchedActions};
};

const renderEmbed = (
    store: ReturnType<typeof makeStore>['store'],
    props: Partial<EmbeddedAgentChatProps> = {},
) => {
    const merged: EmbeddedAgentChatProps = {
        botId: 'bot1',
        layout: 'panel',
        ...props,
    };
    const utils = render(
        <Provider store={store}>
            <EmbeddedAgentChat {...merged}/>
        </Provider>,
    );
    const rerender = (next: Partial<EmbeddedAgentChatProps>) => utils.rerender(
        <Provider store={store}>
            <EmbeddedAgentChat {...{...merged, ...next}}/>
        </Provider>,
    );
    return {...utils, rerender};
};

describe('EmbeddedAgentChat', () => {
    usePinnedSkillsLayoutMock();

    beforeEach(() => {
        jest.clearAllMocks();
        clearGeneratingPosts();
        mockGetAIThreads.mockResolvedValue([]);
        mockUpdateRead.mockResolvedValue({});
        mockGetRolesByNames.mockResolvedValue([]);
    });

    test('renders unbound panel chat using CENTER composer location (no RHS collision) and reports onThreadCreated', async () => {
        const {store, dispatchedActions} = makeStore({bots: [makeBot('bot1')]});
        const onThreadCreated = jest.fn();
        const pushSpy = jest.fn();
        const originalWebappUtils = window.WebappUtils;
        window.WebappUtils = {browserHistory: {push: pushSpy}} as any;

        try {
            renderEmbed(store, {layout: 'panel', onThreadCreated});
            await screen.findByTestId('host-advanced-text-editor');

            // Embedded panel must NOT claim RHS_COMMENT so focus/shortcuts don't collide with Mattermost RHS.
            expect(lastAdvancedTextEditorProps()).toEqual(expect.objectContaining({
                location: 'CENTER',
                channelId: 'dm-bot1',
                rootId: '',
                agentMode: true,
            }));

            act(() => {
                lastAdvancedTextEditorProps().afterSubmit?.({created: {id: 'root-123'}});
            });

            expect(onThreadCreated).toHaveBeenCalledWith({
                rootId: 'root-123',
                channelId: 'dm-bot1',
                botId: 'bot1',
            });

            // No URL navigation and no AgentDMChannelView / global RHS side effects.
            expect(pushSpy).not.toHaveBeenCalled();
            expect(dispatchedActions.some((a) => a.type === 'SET_AGENT_DM_OPEN_CHAT')).toBe(false);
        } finally {
            window.WebappUtils = originalWebappUtils;
        }
    });

    test('renders bound thread with AgentChatThreadView (isThreadView: true) when rootId is provided', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1')],
            posts: {r1: {id: 'r1', channel_id: 'dm-bot1', root_id: ''}},
        });

        renderEmbed(store, {rootId: 'r1', layout: 'panel'});
        expect(await screen.findByTestId('thread-viewer')).toBeTruthy();
        expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({
            rootPostId: 'r1',
            isThreadView: true,
        }));
    });

    test('fails closed when botId is not accessible', () => {
        const {store} = makeStore({bots: [makeBot('other')]});
        renderEmbed(store, {botId: 'missing'});

        expect(screen.getByText('This agent isn\'t available')).toBeTruthy();
        expect(screen.queryByRole('button', {name: 'View all agents'})).toBeNull();
    });

    test('intercepts first send via onBeforeSend on unbound chat instead of posting directly', async () => {
        const {store} = makeStore({bots: [makeBot('bot1')]});
        const onBeforeSend = jest.fn().mockResolvedValue({rootId: 'bound-root', channelId: 'dm-bot1'});
        const onThreadCreated = jest.fn();

        renderEmbed(store, {onBeforeSend, onThreadCreated});
        const input = await screen.findByLabelText('Message Agent bot1');

        // Host AdvancedTextEditor is not mounted when onBeforeSend intercepts the first send.
        expect(screen.queryByTestId('host-advanced-text-editor')).toBeNull();

        fireEvent.change(input, {target: {value: 'Build a daily standup automation'}});
        fireEvent.keyDown(input, {key: 'Enter', shiftKey: false});

        await waitFor(() => expect(onBeforeSend).toHaveBeenCalledWith('Build a daily standup automation', 'bot1'));
        expect(mockCreatePost).not.toHaveBeenCalled();
        expect(onThreadCreated).toHaveBeenCalledWith({
            rootId: 'bound-root',
            channelId: 'dm-bot1',
            botId: 'bot1',
        });
    });

    test('keeps draft and does not call onThreadCreated when onBeforeSend returns null', async () => {
        const {store} = makeStore({bots: [makeBot('bot1')]});
        const onBeforeSend = jest.fn().mockResolvedValue(null);
        const onThreadCreated = jest.fn();

        renderEmbed(store, {onBeforeSend, onThreadCreated});
        const input = await screen.findByLabelText<HTMLTextAreaElement>('Message Agent bot1');

        fireEvent.change(input, {target: {value: 'Draft text'}});
        fireEvent.click(screen.getByRole('button', {name: 'Send message'}));

        await waitFor(() => expect(onBeforeSend).toHaveBeenCalledWith('Draft text', 'bot1'));
        expect(onThreadCreated).not.toHaveBeenCalled();
        expect(input.value).toBe('Draft text');
        expect(screen.queryByRole('alert')).toBeNull();
    });

    test('shows error alert and preserves draft when onBeforeSend rejects', async () => {
        const consoleError = jest.spyOn(console, 'error').mockImplementation(() => null);
        const {store} = makeStore({bots: [makeBot('bot1')]});
        const onBeforeSend = jest.fn().mockRejectedValue(new Error('network'));
        const onThreadCreated = jest.fn();

        try {
            renderEmbed(store, {onBeforeSend, onThreadCreated});
            const input = await screen.findByLabelText<HTMLTextAreaElement>('Message Agent bot1');

            fireEvent.change(input, {target: {value: 'Keep my prompt'}});
            fireEvent.click(screen.getByRole('button', {name: 'Send message'}));

            expect(await screen.findByRole('alert')).toBeTruthy();
            expect(onThreadCreated).not.toHaveBeenCalled();
            expect(input.value).toBe('Keep my prompt');
        } finally {
            consoleError.mockRestore();
        }
    });

    test('supports custom emptyState title, subtitle, and starter prompts with onBeforeSend', async () => {
        const {store} = makeStore({bots: [makeBot('bot1')]});
        const onBeforeSend = jest.fn().mockResolvedValue({rootId: 'starter-root', channelId: 'dm-bot1'});
        const onThreadCreated = jest.fn();

        renderEmbed(store, {
            emptyState: {
                title: 'Automation Assistant',
                subtitle: 'Describe what you want to automate.',
                prompts: [
                    {label: 'Daily digest', prompt: 'Summarize channel messages every morning'},
                ],
            },
            onBeforeSend,
            onThreadCreated,
        });

        await screen.findByTestId('agent-chat-starter-prompts');
        expect(screen.getByRole('heading', {level: 2}).textContent).toBe('Automation Assistant');
        expect(screen.getByText('Describe what you want to automate.')).toBeTruthy();

        fireEvent.click(screen.getByRole('button', {name: 'Daily digest'}));

        await waitFor(() => expect(onBeforeSend).toHaveBeenCalledWith('Summarize channel messages every morning', 'bot1'));
        expect(onThreadCreated).toHaveBeenCalledWith({
            rootId: 'starter-root',
            channelId: 'dm-bot1',
            botId: 'bot1',
        });
    });

    test('respects chrome.hideTitleBar and chrome.hidePinnedSkills', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1'), makeBot('bot2', 'dm-bot2')],
            customPrompts: [makePrompt('p1')],
            pinnedPromptIds: ['p1'],
        });

        const {rerender} = renderEmbed(store, {
            chrome: {hideTitleBar: true, hidePinnedSkills: true},
            onBotChange: jest.fn(),
        });
        await screen.findByTestId('host-advanced-text-editor');

        expect(screen.queryByTestId('agent-chat-menu-button')).toBeNull();
        expect(screen.queryByTestId('agent-chat-pinned-skills')).toBeNull();

        rerender({
            chrome: {hideTitleBar: false, hidePinnedSkills: false},
            onBotChange: jest.fn(),
        });
        expect(screen.getByTestId('agent-chat-menu-button')).toBeTruthy();
        expect(screen.getByTestId('agent-chat-pinned-skills')).toBeTruthy();
        expect(mockGetAIThreads).not.toHaveBeenCalled();
    });

    test('renders static non-interactive title when onBotChange is omitted or only 1 bot exists, and avoids h1 in panel layout', async () => {
        const {store: multiBotStore} = makeStore({
            bots: [makeBot('bot1'), makeBot('bot2', 'dm-bot2')],
        });

        // Omitted onBotChange -> static non-h1 label in panel layout, no menu button, no getAIThreads call.
        const {rerender, unmount} = renderEmbed(multiBotStore, {layout: 'panel'});
        await screen.findByTestId('host-advanced-text-editor');

        const panelStaticTitle = screen.getByTestId('agent-chat-static-title');
        expect(panelStaticTitle.tagName).toBe('SPAN');
        expect(panelStaticTitle.textContent).toBe('Agent bot1');
        expect(screen.queryByTestId('agent-chat-menu-button')).toBeNull();
        expect(screen.queryByRole('heading', {level: 1})).toBeNull();
        expect(mockGetAIThreads).not.toHaveBeenCalled();

        // Page layout uses h1 for the static title.
        rerender({layout: 'page'});
        const pageStaticTitle = screen.getByRole('heading', {level: 1, name: 'Agent bot1'});
        expect(pageStaticTitle.getAttribute('data-testid')).toBe('agent-chat-static-title');
        unmount();

        // Single bot even with onBotChange -> still static label (cannot switch to another bot).
        const {store: singleBotStore} = makeStore({bots: [makeBot('bot1')]});
        renderEmbed(singleBotStore, {layout: 'panel', onBotChange: jest.fn()});
        await screen.findByTestId('host-advanced-text-editor');

        expect(screen.getByTestId('agent-chat-static-title').tagName).toBe('SPAN');
        expect(screen.queryByTestId('agent-chat-menu-button')).toBeNull();
        expect(screen.queryByRole('heading', {level: 1})).toBeNull();
    });

    test('calls onBotChange when switching agents from the title bar', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1'), makeBot('bot2', 'dm-bot2')],
        });
        const onBotChange = jest.fn();

        renderEmbed(store, {onBotChange});
        await screen.findByTestId('host-advanced-text-editor');

        // Panel layout with menu button still avoids rendering an h1 landmark.
        expect(screen.queryByRole('heading', {level: 1})).toBeNull();

        fireEvent.click(screen.getByTestId('agent-chat-menu-button'));
        fireEvent.click(screen.getByRole('menuitem', {name: 'Switch agent'}));
        fireEvent.click(screen.getByRole('menuitem', {name: 'Agent bot2'}));

        expect(onBotChange).toHaveBeenCalledWith('bot2');
    });

    test('starter prompt posts directly via createPost when onBeforeSend is omitted', async () => {
        const {store} = makeStore({bots: [makeBot('bot1')]});
        mockCreatePost.mockResolvedValue({id: 'direct-root'});
        const onThreadCreated = jest.fn();

        renderEmbed(store, {
            emptyState: {
                prompts: [{label: 'Quick check', prompt: 'Check today\'s alerts'}],
            },
            onThreadCreated,
        });

        await screen.findByTestId('agent-chat-starter-prompts');
        fireEvent.click(screen.getByRole('button', {name: 'Quick check'}));

        await waitFor(() => expect(mockCreatePost).toHaveBeenCalledWith({
            channel_id: 'dm-bot1',
            message: 'Check today\'s alerts',
            root_id: '',
        }));
        expect(onThreadCreated).toHaveBeenCalledWith({
            rootId: 'direct-root',
            channelId: 'dm-bot1',
            botId: 'bot1',
        });
    });

    test('starter prompt shows error alert when onBeforeSend resolves with empty rootId', async () => {
        const {store} = makeStore({bots: [makeBot('bot1')]});
        const onBeforeSend = jest.fn().mockResolvedValue({rootId: '', channelId: ''});
        const onThreadCreated = jest.fn();

        renderEmbed(store, {
            emptyState: {
                prompts: [{label: 'Empty bind', prompt: 'Try empty bind'}],
            },
            onBeforeSend,
            onThreadCreated,
        });

        await screen.findByTestId('agent-chat-starter-prompts');
        fireEvent.click(screen.getByRole('button', {name: 'Empty bind'}));

        expect(await screen.findByRole('alert')).toBeTruthy();
        expect(onBeforeSend).toHaveBeenCalledWith('Try empty bind', 'bot1');
        expect(onThreadCreated).not.toHaveBeenCalled();
    });

    test('isolates bound-thread composer keyboard shortcuts and focus from ancestor hosts', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1')],
            posts: {r1: {id: 'r1', channel_id: 'dm-bot1', root_id: ''}},
        });
        const ancestorKeyDown = jest.fn();
        const ancestorKeyUp = jest.fn();
        const ancestorFocus = jest.fn();

        render(
            // eslint-disable-next-line agents/no-static-element-interactions -- test ancestor listener for propagation check
            <div
                onKeyDown={ancestorKeyDown}
                onKeyUp={ancestorKeyUp}
                onFocus={ancestorFocus}
            >
                <Provider store={store}>
                    <EmbeddedAgentChat
                        botId='bot1'
                        rootId='r1'
                        layout='panel'
                    />
                </Provider>
            </div>,
        );

        const composer = await screen.findByTestId('thread-viewer-composer');
        fireEvent.focus(composer);
        fireEvent.keyDown(composer, {key: 'Backspace'});
        fireEvent.keyUp(composer, {key: 'Backspace'});
        fireEvent.keyDown(composer, {key: 'Delete'});
        fireEvent.keyDown(composer, {key: 'a'});

        expect(mockThreadComposerKeyDown).toHaveBeenCalledTimes(3);
        expect(ancestorKeyDown).not.toHaveBeenCalled();
        expect(ancestorKeyUp).not.toHaveBeenCalled();
        expect(ancestorFocus).not.toHaveBeenCalled();
    });

    test('clears validated thread state when transitioning bound to unbound or switching botId while bound', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1', 'dm-bot1'), makeBot('bot2', 'dm-bot2')],
            loadedChannels: ['dm-bot1', 'dm-bot2'],
            posts: {
                r1: {id: 'r1', channel_id: 'dm-bot1', root_id: ''},
            },
        });

        const {rerender} = render(
            <Provider store={store}>
                <EmbeddedAgentChat
                    botId='bot1'
                    rootId='r1'
                    layout='panel'
                />
            </Provider>,
        );
        expect(await screen.findByTestId('thread-viewer')).toBeTruthy();
        expect(await screen.findByTestId('agent-chat-agent-name')).toBeTruthy();

        // Switching botId while bound to bot1's rootId must not keep r1 valid for bot2.
        rerender(
            <Provider store={store}>
                <EmbeddedAgentChat
                    botId='bot2'
                    rootId='r1'
                    layout='panel'
                />
            </Provider>,
        );
        expect(screen.queryByTestId('agent-chat-agent-name')).toBeNull();
        expect(await screen.findByText('Couldn\'t open this chat')).toBeTruthy();
        expect(screen.queryByTestId('thread-viewer')).toBeNull();

        // Transitioning back to bot1 and then unbound returns to the new-chat composer cleanly.
        rerender(
            <Provider store={store}>
                <EmbeddedAgentChat
                    botId='bot1'
                    rootId='r1'
                    layout='panel'
                />
            </Provider>,
        );
        expect(await screen.findByTestId('thread-viewer')).toBeTruthy();

        rerender(
            <Provider store={store}>
                <EmbeddedAgentChat
                    botId='bot1'
                    layout='panel'
                />
            </Provider>,
        );
        expect(await screen.findByTestId('host-advanced-text-editor')).toBeTruthy();
        expect(screen.queryByTestId('agent-chat-agent-name')).toBeNull();
    });

    test('wires onGeneratingChange to useIsThreadGenerating(rootId) with exact call counts', async () => {
        const {store} = makeStore({
            bots: [makeBot('bot1')],
            posts: {
                r1: {id: 'r1', channel_id: 'dm-bot1', root_id: '', user_id: 'me'},
                reply1: {id: 'reply1', channel_id: 'dm-bot1', root_id: 'r1', user_id: 'bot1', props: {llm_requester_user_id: 'me'}},
            },
        });
        const onGeneratingChange = jest.fn();

        const {unmount} = renderEmbed(store, {rootId: 'r1', onGeneratingChange});
        await screen.findByTestId('thread-viewer');
        expect(onGeneratingChange).toHaveBeenCalledTimes(1);
        expect(onGeneratingChange).toHaveBeenNthCalledWith(1, false);

        act(() => {
            recordPostUpdate(store.getState() as any, {data: {post_id: 'reply1', control: 'start'}} as any);
        });
        expect(onGeneratingChange).toHaveBeenCalledTimes(2);
        expect(onGeneratingChange).toHaveBeenNthCalledWith(2, true);

        act(() => {
            recordPostUpdate(store.getState() as any, {data: {post_id: 'reply1', control: 'end'}} as any);
        });
        expect(onGeneratingChange).toHaveBeenCalledTimes(3);
        expect(onGeneratingChange).toHaveBeenNthCalledWith(3, false);

        // Unmounting while generating resets the host callback to false exactly once.
        act(() => {
            recordPostUpdate(store.getState() as any, {data: {post_id: 'reply1', control: 'start'}} as any);
        });
        expect(onGeneratingChange).toHaveBeenCalledTimes(4);
        expect(onGeneratingChange).toHaveBeenNthCalledWith(4, true);

        unmount();
        expect(onGeneratingChange).toHaveBeenCalledTimes(5);
        expect(onGeneratingChange).toHaveBeenNthCalledWith(5, false);
    });
});
