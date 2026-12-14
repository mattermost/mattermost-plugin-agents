// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {createStore} from 'redux';

import {LLMBot} from '@/bots';
import {ChannelAccessLevel, UserAccessLevel} from '@/components/system_console/bot';
import manifest from '@/manifest';

import {AGENTS_EMBED_EVENT, createAgentsEmbed} from './agents_embed';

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
                {id: 'legacy-regular', username: 'agent-legacy-regular', displayName: 'Agent legacy-regular', supportsPluginMCP: true},
                {id: 'legacy-sa', username: 'agent-legacy-sa', displayName: 'Agent legacy-sa', supportsPluginMCP: false},
                {id: 'explicit-override', username: 'agent-explicit-override', displayName: 'Agent explicit-override', supportsPluginMCP: true},
            ]);
        });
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
