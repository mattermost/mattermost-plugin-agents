// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {createStore} from 'redux';

import {LLMBot} from '@/bots';
import {ChannelAccessLevel, UserAccessLevel} from '@/components/system_console/bot';
import manifest from '@/manifest';

import {
    AGENTS_EMBED_CONTEXT_PROP,
    AGENTS_EMBED_EVENT,
    applyEmbedContextToPost,
    clearActiveEmbedContexts,
    createAgentsEmbed,
    registerActiveEmbedContext,
    toEmbedContextProp,
} from './agents_embed';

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

jest.mock('@/client', () => ({
    getAIBots: jest.fn(),
    savePreferences: jest.fn(),
}));

const pluginKey = `plugins-${manifest.id}`;

function makeBot(id: string, overrides: Partial<LLMBot> = {}): LLMBot {
    return {
        id,
        displayName: `Agent ${id}`,
        username: `agent-${id}`,
        lastIconUpdate: 0,
        dmChannelID: `dm-${id}`,
        channelAccessLevel: ChannelAccessLevel.All,
        channelIDs: null,
        userAccessLevel: UserAccessLevel.All,
        userIDs: null,
        enabledMCPTools: null,
        autoEnableNewMCPTools: false,
        ...overrides,
    };
}

function makeStore(bots: LLMBot[] | null, selectedAgentId = '') {
    const myPreferences: Record<string, {value: string}> = {};
    if (selectedAgentId) {
        myPreferences['agents--selected_agent'] = {value: selectedAgentId};
    }
    return createStore(() => ({
        [pluginKey]: {bots},
        entities: {
            users: {currentUserId: 'me'},
            preferences: {myPreferences},
        },
    })) as any;
}

describe('createAgentsEmbed', () => {
    test('exposes the frozen v1 contract and event constant', () => {
        expect(AGENTS_EMBED_EVENT).toBe('mattermost-ai:embed-changed');

        const embed = createAgentsEmbed(makeStore([]));
        expect(Object.isFrozen(embed)).toBe(true);
        expect(embed.version).toBe(1);
        expect(typeof embed.EmbeddedAgentChat).toBe('function');
        expect(typeof embed.getAvailableBots).toBe('function');
        expect(typeof embed.getDefaultBotId).toBe('function');
    });

    test('reads bots dynamically from the store without rebuilding the embed object', () => {
        let currentBots: LLMBot[] | null = null;
        const store = {
            getState: () => ({
                [pluginKey]: {bots: currentBots},
                entities: {
                    users: {currentUserId: 'me'},
                    preferences: {myPreferences: {}},
                },
            }),
        } as any;

        const embed = createAgentsEmbed(store);
        expect(embed.getAvailableBots()).toEqual([]);
        expect(embed.getDefaultBotId()).toBeNull();

        currentBots = [makeBot('bot1', {supports_plugin_mcp: true})];
        expect(embed.getAvailableBots()).toEqual([
            {id: 'bot1', username: 'agent-bot1', displayName: 'Agent bot1', supportsPluginMCP: true},
        ]);
        expect(embed.getDefaultBotId({requirePluginMCP: true})).toBe('bot1');
    });

    describe('getAvailableBots', () => {
        test('returns an empty list when bots have not loaded', () => {
            const embed = createAgentsEmbed(makeStore(null));
            expect(embed.getAvailableBots()).toEqual([]);
        });

        test('maps bot summaries and defaults supportsPluginMCP safely when server omits supports_plugin_mcp', () => {
            const bots = [
                makeBot('explicit-true', {supports_plugin_mcp: true}),
                makeBot('explicit-false', {supports_plugin_mcp: false}),
                makeBot('legacy-regular'),
                makeBot('legacy-sa', {useServiceAccountAuth: true}),
                makeBot('explicit-override', {useServiceAccountAuth: true, supports_plugin_mcp: true}),
            ];
            const embed = createAgentsEmbed(makeStore(bots));

            expect(embed.getAvailableBots()).toEqual([
                {id: 'explicit-true', username: 'agent-explicit-true', displayName: 'Agent explicit-true', supportsPluginMCP: true},
                {id: 'explicit-false', username: 'agent-explicit-false', displayName: 'Agent explicit-false', supportsPluginMCP: false},
                {id: 'legacy-regular', username: 'agent-legacy-regular', displayName: 'Agent legacy-regular', supportsPluginMCP: false},
                {id: 'legacy-sa', username: 'agent-legacy-sa', displayName: 'Agent legacy-sa', supportsPluginMCP: false},
                {id: 'explicit-override', username: 'agent-explicit-override', displayName: 'Agent explicit-override', supportsPluginMCP: true},
            ]);
        });
    });

    test('filters the picker and default by the requesting plugin origin', () => {
        const embed = createAgentsEmbed(makeStore([
            makeBot('playbooks', {
                supports_plugin_mcp: true,
                enabledMCPTools: [{server_origin: 'plugin://playbooks', tool_name: 'list'}],
            }),
            makeBot('weave', {
                supports_plugin_mcp: true,
                enabledMCPTools: [{server_origin: 'plugin://weave', tool_name: 'edit'}],
            }),
            makeBot('all', {supports_plugin_mcp: true, autoEnableNewMCPTools: true}),
            makeBot('disabled', {supports_plugin_mcp: false, autoEnableNewMCPTools: true}),
        ], 'playbooks'));

        expect(embed.getAvailableBots({pluginId: 'weave'}).map((bot) => bot.id)).toEqual(['weave', 'all']);
        expect(embed.getDefaultBotId({pluginId: 'weave'})).toBe('weave');
        expect(embed.getDefaultBotId({pluginId: 'playbooks'})).toBe('playbooks');
    });

    describe('getDefaultBotId', () => {
        test('returns null when no bots exist', () => {
            expect(createAgentsEmbed(makeStore(null)).getDefaultBotId()).toBeNull();
            expect(createAgentsEmbed(makeStore([])).getDefaultBotId()).toBeNull();
        });

        test('prefers user last-selected bot, then system default, then first accessible bot', () => {
            const bots = [
                makeBot('first'),
                makeBot('def', {isDefault: true}),
                makeBot('chosen'),
            ];

            expect(createAgentsEmbed(makeStore(bots, 'chosen')).getDefaultBotId()).toBe('chosen');
            expect(createAgentsEmbed(makeStore(bots, 'missing')).getDefaultBotId()).toBe('def');
            expect(createAgentsEmbed(makeStore(bots, '')).getDefaultBotId()).toBe('def');
            expect(createAgentsEmbed(makeStore([makeBot('first'), makeBot('second')], '')).getDefaultBotId()).toBe('first');
        });

        test('filters to plugin-MCP-capable bots when requirePluginMCP is true', () => {
            const saSelected = makeBot('sa-bot', {supports_plugin_mcp: false});
            const defaultNoMcp = makeBot('no-mcp-default', {isDefault: true, useServiceAccountAuth: true});
            const eligible = makeBot('eligible', {supports_plugin_mcp: true});
            const bots = [saSelected, defaultNoMcp, eligible];

            const embed = createAgentsEmbed(makeStore(bots, 'sa-bot'));
            expect(embed.getDefaultBotId()).toBe('sa-bot');
            expect(embed.getDefaultBotId({requirePluginMCP: false})).toBe('sa-bot');
            expect(embed.getDefaultBotId({requirePluginMCP: true})).toBe('eligible');
        });

        test('returns null when requirePluginMCP is true and no bots support plugin MCP', () => {
            const bots = [
                makeBot('sa1', {useServiceAccountAuth: true}),
                makeBot('sa2', {supports_plugin_mcp: false}),
            ];
            expect(createAgentsEmbed(makeStore(bots, 'sa1')).getDefaultBotId({requirePluginMCP: true})).toBeNull();
        });
    });
});

describe('applyEmbedContextToPost', () => {
    const composer = document.createElement('textarea');
    beforeEach(() => {
        clearActiveEmbedContexts();
        document.body.append(composer);
        composer.focus();
    });

    afterEach(() => {
        composer.remove();
        clearActiveEmbedContexts();
    });

    test('serializes AgentsResourceRef with snake_case keys and omits undefined label', () => {
        expect(toEmbedContextProp({
            pluginId: 'playbooks',
            resourceType: 'playbook_run',
            resourceId: 'run-123',
            label: 'Outage 123',
        })).toEqual({
            plugin_id: 'playbooks',
            resource_type: 'playbook_run',
            resource_id: 'run-123',
            label: 'Outage 123',
        });

        expect(toEmbedContextProp({
            pluginId: 'playbooks',
            resourceType: 'playbook_run',
            resourceId: 'run-123',
        })).toEqual({
            plugin_id: 'playbooks',
            resource_type: 'playbook_run',
            resource_id: 'run-123',
        });
    });

    test('attaches agents_embed_context only to root posts in the registered DM channel', () => {
        const unregister = registerActiveEmbedContext(composer, 'dm-bot1', {
            pluginId: 'com.mattermost.weave',
            resourceType: 'automation_draft',
            resourceId: 'draft-42',
            label: 'Daily standup',
        });

        // Root post in active embed DM channel -> prop attached, existing props preserved.
        const rootPost = {channel_id: 'dm-bot1', root_id: '', message: 'hello', props: {existing: true}};
        const rootResult = applyEmbedContextToPost(rootPost);
        expect(rootResult.post.props).toEqual({
            existing: true,
            [AGENTS_EMBED_CONTEXT_PROP]: {
                plugin_id: 'com.mattermost.weave',
                resource_type: 'automation_draft',
                resource_id: 'draft-42',
                label: 'Daily standup',
            },
        });

        // Reply in active embed DM channel -> unchanged.
        const replyPost = {channel_id: 'dm-bot1', root_id: 'root-1', message: 'follow-up', props: {existing: true}};
        expect(applyEmbedContextToPost(replyPost).post).toBe(replyPost);

        // Root post in another channel -> unchanged.
        const otherChannelPost = {channel_id: 'dm-other', root_id: '', message: 'hello'};
        expect(applyEmbedContextToPost(otherChannelPost).post).toBe(otherChannelPost);

        // After unregistering -> unchanged.
        unregister();
        expect(applyEmbedContextToPost(rootPost).post).toBe(rootPost);
    });

    test('uses the focused composer, not mount order, for two resources in one DM', () => {
        const other = document.createElement('textarea');
        document.body.append(other);
        const unregisterA = registerActiveEmbedContext(composer, 'dm-bot1', {
            pluginId: 'weave',
            resourceType: 'automation_draft',
            resourceId: 'draft-a',
        });
        const unregisterB = registerActiveEmbedContext(other, 'dm-bot1', {
            pluginId: 'weave',
            resourceType: 'automation_draft',
            resourceId: 'draft-b',
        });

        const post = {channel_id: 'dm-bot1', root_id: '', message: 'hi'};
        const first = applyEmbedContextToPost(post).post;
        expect(first.props?.[AGENTS_EMBED_CONTEXT_PROP]).toMatchObject({resource_id: 'draft-a'});
        composer.blur();
        expect(applyEmbedContextToPost(post).post).toBe(post);
        other.focus();
        expect(applyEmbedContextToPost(first).post).toBe(first);
        unregisterA();
        const result = applyEmbedContextToPost({channel_id: 'dm-bot1', root_id: '', message: 'hi'});
        expect(result.post.props?.[AGENTS_EMBED_CONTEXT_PROP]).toEqual({
            plugin_id: 'weave',
            resource_type: 'automation_draft',
            resource_id: 'draft-b',
        });

        unregisterB();
        other.remove();
        const afterAll = {channel_id: 'dm-bot1', root_id: '', message: 'hi'};
        expect(applyEmbedContextToPost(afterAll).post).toBe(afterAll);
    });
});
