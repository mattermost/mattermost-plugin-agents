// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {BotsHandler} from './redux';
import {AVAILABILITY_REFRESH_DEBOUNCE_MS, SetDictationAvailability} from './dictation/availability';
import {LLMBot} from './bots';
import {ChannelAccessLevel, UserAccessLevel} from './components/system_console/bot';

// mm_webapp reads window.Components/ProductApi at module load, which are absent
// in jsdom. Stub it so importing the plugin entrypoint doesn't throw.
jest.mock('@/mm_webapp', () => ({
    AdvancedTextEditor: null,
    CreatePost: null,
    isRHSCompatable: () => false,
    PostMessagePreview: null,
    Timestamp: null,
    ThreadViewer: null,
    DatePicker: null,
    MenuItem: null,
    MenuSeparator: null,
    useWebSocketClient: () => null,
}));

// The production build runs babel-plugin-formatjs, which injects the message
// ids that `formatMessage({defaultMessage})` needs; jest transforms with ts-jest
// only, so resolve plain-string labels to their default message instead.
jest.mock('react-intl', () => ({
    ...jest.requireActual('react-intl'),
    createIntl: () => ({
        formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    }),
}));

// @/client is the real HTTP boundary; stub the calls initialize() makes.
const mockGetAIBots = jest.fn();
const mockSetSiteURL = jest.fn();
const mockGetAIThreads = jest.fn();
const mockGetDictationAvailability = jest.fn();
jest.mock('@/client', () => ({
    getAIBots: (...args: unknown[]) => mockGetAIBots(...args),
    getDictationAvailability: (...args: unknown[]) => mockGetDictationAvailability(...args),
    setSiteURL: (...args: unknown[]) => mockSetSiteURL(...args),
    getAIThreads: (...args: unknown[]) => mockGetAIThreads(...args),
    doReaction: jest.fn(),
    doRunSearch: jest.fn(),
    doThreadAnalysis: jest.fn(),
}));

function makeBot(id: string): LLMBot {
    return {
        id,
        displayName: id,
        username: id,
        lastIconUpdate: 0,
        dmChannelID: '',
        channelAccessLevel: ChannelAccessLevel.All,
        channelIDs: null,
        userAccessLevel: UserAccessLevel.All,
        userIDs: null,
        enabledMCPTools: null,
        autoEnableNewMCPTools: false,
    };
}

type WebSocketHandlers = Map<string, (msg: unknown) => void>;

// Only the registry members initialize() calls unconditionally, plus the
// channel-settings tab (its presence is what makes the bots cache load-bearing
// for a synchronous shouldRender).
function makeRegistry(websocketHandlers: WebSocketHandlers, extra: Record<string, unknown> = {}) {
    return {
        ...extra,
        registerReducer: jest.fn(),
        registerDesktopNotificationHook: jest.fn(),
        registerTranslations: jest.fn(),
        registerPostTypeComponent: jest.fn(),
        registerPostActionComponent: jest.fn(),
        registerAdminConsoleCustomSetting: jest.fn(),
        registerChannelSettingsTab: jest.fn(),
        registerGlobalComponent: jest.fn(),
        registerPostEditorActionComponent: jest.fn(),
        registerMessageWillBePostedHook: jest.fn(),
        registerWebSocketEventHandler: (event: string, handler: (msg: unknown) => void) => {
            websocketHandlers.set(event, handler);
        },
    };
}

function makeStore(dispatch: jest.Mock, siteURL = 'http://localhost:8065', state: Record<string, unknown> = {entities: {
    general: {config: {SiteURL: siteURL}},
    users: {currentUserId: ''},
    i18n: {locale: 'en'},
}}) {
    return {
        getState: () => state,
        dispatch,
        subscribe: jest.fn(),
    };
}

async function initializePlugin(siteURL?: string, extraRegistry: Record<string, unknown> = {}, state?: Record<string, unknown>) {
    const websocketHandlers: WebSocketHandlers = new Map();
    const dispatch = jest.fn();

    // The entrypoint self-registers on import, so the host hook must exist first.
    window.registerPlugin = jest.fn();

    // eslint-disable-next-line global-require
    const Plugin = require('./index').default;
    const registry = makeRegistry(websocketHandlers, extraRegistry);
    await new Plugin().initialize(registry, makeStore(dispatch, siteURL, state));

    return {websocketHandlers, dispatch, registry};
}

// Lets the floating fetch promises inside initialize()/the handlers settle.
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function fireWebSocketEvent(websocketHandlers: WebSocketHandlers, event: string, msg: unknown = {}) {
    const handler = websocketHandlers.get(event);
    if (!handler) {
        throw new Error(`no websocket handler registered for ${event}`);
    }
    handler(msg);
}

describe('client base URL', () => {
    beforeEach(() => {
        jest.resetModules();
        mockSetSiteURL.mockReset();
        window.basename = '/mattermost';
    });

    afterEach(() => {
        delete window.basename;
    });

    test('uses the loaded origin and basename instead of the configured SiteURL', async () => {
        await initializePlugin('https://configured.example.test/mattermost');

        expect(mockSetSiteURL).toHaveBeenCalledTimes(1);
        expect(mockSetSiteURL).toHaveBeenCalledWith(`${window.location.origin}/mattermost`);
    });
});

describe('bots cache websocket handlers', () => {
    beforeEach(() => {
        jest.resetModules();
        mockGetAIBots.mockReset();
    });

    test.each([
        ['config_changed'],
        ['custom_mattermost-ai_bots_invalidate'],
    ])('%s replaces the bots cache without a null window', async (event) => {
        const stale = [makeBot('stale')];
        const fresh = [makeBot('fresh')];
        mockGetAIBots.mockResolvedValue({bots: stale, searchEnabled: false, allowUnsafeLinks: false});

        const {websocketHandlers, dispatch} = await initializePlugin();
        await flush();
        dispatch.mockClear();

        mockGetAIBots.mockResolvedValue({bots: fresh, searchEnabled: false, allowUnsafeLinks: false});
        fireWebSocketEvent(websocketHandlers, event);
        await flush();

        // A `bots: null` dispatch would hide the channel-settings Agents tab
        // until some other surface refetched.
        expect(dispatch).not.toHaveBeenCalledWith(expect.objectContaining({type: BotsHandler, bots: null}));
        expect(dispatch).toHaveBeenCalledWith({type: BotsHandler, bots: fresh});
    });

    test('a failed refetch leaves the previous bots in place', async () => {
        mockGetAIBots.mockResolvedValue({bots: [makeBot('stale')], searchEnabled: false, allowUnsafeLinks: false});

        const {websocketHandlers, dispatch} = await initializePlugin();
        await flush();
        dispatch.mockClear();

        mockGetAIBots.mockRejectedValue(new Error('network'));
        fireWebSocketEvent(websocketHandlers, 'config_changed');
        await flush();

        expect(dispatch).not.toHaveBeenCalledWith(expect.objectContaining({type: BotsHandler}));
    });
});

describe('dictation', () => {
    const available = {enabled: true, available: true, provider: 'openai', model: 'gpt-live-transcribe', transport: 'webrtc'};
    const unlicensed = {enabled: true, available: false, provider: '', model: '', transport: 'webrtc', reason: 'license'};
    const afterDebounce = async () => {
        await new Promise((resolve) => setTimeout(resolve, AVAILABILITY_REFRESH_DEBOUNCE_MS + 50));
        await flush();
    };

    beforeEach(() => {
        jest.resetModules();
        mockGetAIBots.mockReset();
        mockGetAIBots.mockResolvedValue({bots: [], searchEnabled: false, allowUnsafeLinks: false});
        mockGetDictationAvailability.mockReset();
    });

    test('registers the dictation button in every message box', async () => {
        const {registry} = await initializePlugin();

        // eslint-disable-next-line global-require
        const DictationButton = require('./components/dictation/dictation_button').default;
        expect(registry.registerPostEditorActionComponent).toHaveBeenCalledWith(DictationButton);
    });

    test.each([
        ['config_changed'],
        ['custom_mattermost-ai_dictation_availability_changed'],
    ])('%s refreshes availability', async (event) => {
        const {websocketHandlers, dispatch} = await initializePlugin();
        mockGetDictationAvailability.mockResolvedValue(unlicensed);

        fireWebSocketEvent(websocketHandlers, event);
        await afterDebounce();

        expect(dispatch).toHaveBeenCalledWith({type: SetDictationAvailability, availability: unlicensed});
    });

    test('the session-ended event reaches the session it names', async () => {
        const {websocketHandlers} = await initializePlugin();

        // eslint-disable-next-line global-require
        const {onDictationSessionEnded} = require('./dictation/session_events');
        const listener = jest.fn();
        onDictationSessionEnded('session-1', listener);

        fireWebSocketEvent(websocketHandlers, 'custom_mattermost-ai_dictation_session_ended', {data: {session_id: 'session-1', reason: 'duration_limit'}});
        expect(listener).toHaveBeenCalledWith('duration_limit');
    });

    test('repeated availability-changed events from HA nodes refetch once', async () => {
        const {websocketHandlers, dispatch} = await initializePlugin();
        mockGetDictationAvailability.mockResolvedValue(unlicensed);

        for (let i = 0; i < 3; i++) {
            fireWebSocketEvent(websocketHandlers, 'custom_mattermost-ai_dictation_availability_changed');
        }
        await afterDebounce();

        expect(mockGetDictationAvailability).toHaveBeenCalledTimes(1);
        expect(dispatch).toHaveBeenCalledWith({type: SetDictationAvailability, availability: unlicensed});
    });

    test('a failed refresh hides the button instead of keeping a stale availability', async () => {
        const {websocketHandlers, dispatch} = await initializePlugin();
        mockGetDictationAvailability.mockResolvedValue(available);
        fireWebSocketEvent(websocketHandlers, 'custom_mattermost-ai_dictation_availability_changed');
        await afterDebounce();
        expect(dispatch).toHaveBeenCalledWith({type: SetDictationAvailability, availability: available});
        dispatch.mockClear();

        mockGetDictationAvailability.mockRejectedValue(new Error('network'));
        fireWebSocketEvent(websocketHandlers, 'custom_mattermost-ai_dictation_availability_changed');
        await afterDebounce();

        expect(dispatch).toHaveBeenCalledWith({type: SetDictationAvailability, availability: null});
    });
});

describe('agent DM channel view', () => {
    beforeEach(() => {
        jest.resetModules();
        mockGetAIBots.mockReset();
        mockGetAIBots.mockResolvedValue({bots: [], searchEnabled: false, allowUnsafeLinks: false});
    });

    test.each([
        ['registerSidebarChannelChildrenComponent, where its chats are listed', {registerChannelViewComponent: jest.fn()}],
        ['registerChannelViewComponent', {registerSidebarChannelChildrenComponent: jest.fn()}],
    ])('is not registered on a server without %s', async (_name, registry) => {
        await initializePlugin('http://localhost:8065', registry);

        expect(Object.values(registry).every((fn) => !fn.mock.calls.length)).toBe(true);
    });

    test('registers the agent DM view and its chats under the agent in the sidebar', async () => {
        const registerChannelViewComponent = jest.fn();
        const registerSidebarChannelChildrenComponent = jest.fn();
        await initializePlugin('http://localhost:8065', {registerChannelViewComponent, registerSidebarChannelChildrenComponent});

        // eslint-disable-next-line global-require
        const {isAgentDMChannel} = require('./agent_dm_view');
        // eslint-disable-next-line global-require
        const AgentDMChannelView = require('./components/agents/agent_dm_channel_view').default;
        // eslint-disable-next-line global-require
        const AgentDMSidebarChats = require('./components/agents/agent_dm_sidebar_chats').default;
        expect(registerChannelViewComponent).toHaveBeenCalledWith({matcher: isAgentDMChannel, component: AgentDMChannelView});
        expect(registerSidebarChannelChildrenComponent).toHaveBeenCalledWith({matcher: isAgentDMChannel, component: AgentDMSidebarChats});
    });
});

describe('agent thread list websocket handlers', () => {
    beforeEach(() => {
        jest.resetModules();
        mockGetAIThreads.mockReset();
        mockGetAIThreads.mockResolvedValue([]);
        mockGetAIBots.mockResolvedValue({bots: [], searchEnabled: false, allowUnsafeLinks: false});
    });

    afterEach(() => {
        jest.useRealTimers();
    });

    test('a chunk of a reply streaming into an unlisted chat refetches the list', async () => {
        const state = {
            entities: {
                general: {config: {SiteURL: 'http://localhost:8065'}},
                users: {currentUserId: 'me'},
                i18n: {locale: 'en'},
                posts: {posts: {reply: {id: 'reply', root_id: 'root', channel_id: 'dm', user_id: 'bot', props: {llm_requester_user_id: 'me'}}}},
            },
            'plugins-mattermost-ai': {aiThreads: {threads: [], loading: false, error: false, requestId: 0}, bots: []},
        };
        const {websocketHandlers} = await initializePlugin('http://localhost:8065', {}, state);
        await flush();

        jest.useFakeTimers();
        fireWebSocketEvent(websocketHandlers, 'custom_mattermost-ai_postupdate', {data: {post_id: 'reply', control: 'continue', next: 'x'}});
        await jest.advanceTimersByTimeAsync(1000);

        expect(mockGetAIThreads).toHaveBeenCalledTimes(1);
    });
});

describe('window.MattermostAgentsEmbed lifecycle', () => {
    beforeEach(() => {
        jest.resetModules();
        mockGetAIBots.mockReset();
        mockGetAIBots.mockResolvedValue({bots: [], searchEnabled: false, allowUnsafeLinks: false});
        delete window.MattermostAgentsEmbed;
    });

    afterEach(() => {
        delete window.MattermostAgentsEmbed;
    });

    test('publishes frozen v1 embed on initialize, removes it on uninitialize, and dispatches embed-changed on both', async () => {
        const events: Event[] = [];
        const listener = (event: Event) => events.push(event);
        window.addEventListener('mattermost-ai:embed-changed', listener);

        try {
            window.registerPlugin = jest.fn();

            // eslint-disable-next-line global-require
            const Plugin = require('./index').default;
            const plugin = new Plugin();
            const state = {
                entities: {
                    general: {config: {SiteURL: 'http://localhost:8065'}},
                    users: {currentUserId: 'me'},
                    preferences: {myPreferences: {}},
                    i18n: {locale: 'en'},
                },
                'plugins-mattermost-ai': {
                    bots: [{...makeBot('bot1'), supports_plugin_mcp: true}],
                },
            };

            await plugin.initialize(makeRegistry(new Map()), makeStore(jest.fn(), 'http://localhost:8065', state));

            expect(window.MattermostAgentsEmbed).toBeDefined();
            expect(Object.isFrozen(window.MattermostAgentsEmbed)).toBe(true);
            expect(window.MattermostAgentsEmbed?.version).toBe(1);
            expect(window.MattermostAgentsEmbed?.getAvailableBots()).toEqual([
                {id: 'bot1', username: 'bot1', displayName: 'bot1', supportsPluginMCP: true},
            ]);
            expect(window.MattermostAgentsEmbed?.getDefaultBotId({requirePluginMCP: true})).toBe('bot1');
            expect(events).toHaveLength(1);

            plugin.uninitialize();

            expect(window.MattermostAgentsEmbed).toBeUndefined();
            expect(events).toHaveLength(2);
        } finally {
            window.removeEventListener('mattermost-ai:embed-changed', listener);
        }
    });

    test('warms bots without optional registry APIs, publishes embed once, fires embed-changed on bots change, and unsubscribes on uninitialize', async () => {
        const events: Event[] = [];
        const listener = (event: Event) => events.push(event);
        window.addEventListener('mattermost-ai:embed-changed', listener);

        try {
            window.registerPlugin = jest.fn();

            // eslint-disable-next-line global-require
            const Plugin = require('./index').default;
            // eslint-disable-next-line global-require
            const {AGENTS_EMBED_CONTEXT_PROP, applyEmbedContextToPost, registerActiveEmbedContext} = require('./agents_embed');
            const plugin = new Plugin();

            let currentState: Record<string, unknown> = {
                entities: {
                    general: {config: {SiteURL: 'http://localhost:8065'}},
                    users: {currentUserId: 'me'},
                    preferences: {myPreferences: {}},
                    i18n: {locale: 'en'},
                },
                'plugins-mattermost-ai': {
                    bots: null,
                },
            };
            const listeners = new Set<() => void>();
            const unsubscribeSpy = jest.fn();
            const store = {
                getState: () => currentState,
                dispatch: jest.fn(),
                subscribe: jest.fn((fn: () => void) => {
                    listeners.add(fn);
                    return () => {
                        unsubscribeSpy();
                        listeners.delete(fn);
                    };
                }),
            };
            const notifyStore = () => listeners.forEach((fn) => fn());

            // Registry without optional channel-settings or DM channel view APIs.
            const registry = makeRegistry(new Map());
            delete (registry as Record<string, unknown>).registerChannelSettingsTab;

            await plugin.initialize(registry, store as any);

            // Cold initialize always warms bots regardless of optional registry APIs,
            // and registers the messageWillBePosted hook for embed context.
            expect(mockGetAIBots).toHaveBeenCalledTimes(1);
            expect(registry.registerMessageWillBePostedHook).toHaveBeenCalledWith(applyEmbedContextToPost);

            const initialEmbed = window.MattermostAgentsEmbed;
            expect(initialEmbed).toBeDefined();
            expect(Object.isFrozen(initialEmbed)).toBe(true);
            expect(initialEmbed?.getAvailableBots()).toEqual([]);
            expect(initialEmbed?.getDefaultBotId()).toBeNull();
            expect(events).toHaveLength(1);

            // Unrelated store update (same bots reference) does not fire embed-changed.
            currentState = {...currentState};
            notifyStore();
            expect(window.MattermostAgentsEmbed).toBe(initialEmbed);
            expect(events).toHaveLength(1);

            // Bots arrive in store -> keeps the same frozen object reference, reads updated
            // bots dynamically, and dispatches embed-changed.
            currentState = {
                ...currentState,
                'plugins-mattermost-ai': {
                    bots: [{...makeBot('bot1'), supports_plugin_mcp: true}],
                },
            };
            notifyStore();

            expect(window.MattermostAgentsEmbed).toBe(initialEmbed);
            expect(window.MattermostAgentsEmbed?.getAvailableBots()).toEqual([
                {id: 'bot1', username: 'bot1', displayName: 'bot1', supportsPluginMCP: true},
            ]);
            expect(window.MattermostAgentsEmbed?.getDefaultBotId({requirePluginMCP: true})).toBe('bot1');
            expect(events).toHaveLength(2);

            // Active embed context is cleared on uninitialize.
            const composer = document.createElement('textarea');
            document.body.append(composer);
            composer.focus();
            registerActiveEmbedContext(composer, 'dm-bot1', {
                pluginId: 'weave',
                resourceType: 'automation_draft',
                resourceId: 'draft-1',
            });
            const beforeUninit = applyEmbedContextToPost({channel_id: 'dm-bot1', root_id: '', message: 'hi'});
            expect(beforeUninit.post.props?.[AGENTS_EMBED_CONTEXT_PROP]).toBeDefined();

            // Uninitialize unsubscribes cleanly; later store updates do not fire events.
            plugin.uninitialize();
            expect(unsubscribeSpy).toHaveBeenCalledTimes(1);
            expect(listeners.size).toBe(0);
            expect(window.MattermostAgentsEmbed).toBeUndefined();
            expect(events).toHaveLength(3);

            const afterUninitPost = {channel_id: 'dm-bot1', root_id: '', message: 'hi'};
            expect(applyEmbedContextToPost(afterUninitPost).post).toBe(afterUninitPost);
            composer.remove();

            currentState = {
                ...currentState,
                'plugins-mattermost-ai': {
                    bots: [{...makeBot('bot2'), supports_plugin_mcp: true}],
                },
            };
            notifyStore();
            expect(window.MattermostAgentsEmbed).toBeUndefined();
            expect(events).toHaveLength(3);
        } finally {
            window.removeEventListener('mattermost-ai:embed-changed', listener);
        }
    });
});
