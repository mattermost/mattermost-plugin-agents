// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Store, UnknownAction} from 'redux';

import {GlobalState} from '@mattermost/types/store';

import {getSelectedAgentId, resolveActiveBot, type LLMBot} from '@/bots';
import EmbeddedAgentChat from '@/components/agent_chat/embedded_agent_chat';
import manifest from '@/manifest';

export const AGENTS_EMBED_EVENT = 'mattermost-ai:embed-changed';

export interface AgentsEmbedBotSummary {
    id: string;
    username: string;
    displayName: string;
    supportsPluginMCP: boolean;
}

export interface EmbeddedAgentChatProps {
    botId: string;
    rootId?: string;
    layout: 'panel' | 'page';
    chrome?: {
        hideTitleBar?: boolean;
        hidePinnedSkills?: boolean;
    };
    emptyState?: {
        title?: string;
        subtitle?: string;
        prompts?: Array<{label: string; prompt: string}>;
    };
    onBotChange?: (botId: string) => void;
    onThreadCreated?: (info: {rootId: string; channelId: string; botId: string}) => void;
    onGeneratingChange?: (generating: boolean) => void;

    // When provided on an unbound chat (no rootId), intercepts the first send
    // so Weave can call /assistant/start and return the bound rootId instead
    // of posting an unbound DM message.
    onBeforeSend?: (message: string, botId: string) => Promise<{rootId: string; channelId: string} | null>;
}

export interface AgentsEmbedV1 {
    readonly version: 1;
    readonly EmbeddedAgentChat: React.ComponentType<EmbeddedAgentChatProps>;
    readonly getAvailableBots: () => AgentsEmbedBotSummary[];
    readonly getDefaultBotId: (opts?: {requirePluginMCP?: boolean}) => string | null;
}

declare global {
    interface Window {
        MattermostAgentsEmbed?: AgentsEmbedV1;
    }
}

type WebappStore = Store<GlobalState, UnknownAction>;

const botSupportsPluginMCP = (bot: LLMBot): boolean => {
    if (typeof bot.supports_plugin_mcp === 'boolean') {
        return bot.supports_plugin_mcp;
    }
    return bot.useServiceAccountAuth !== true;
};

const readStoreBots = (store: WebappStore): LLMBot[] => {
    const state = store.getState() as unknown as Record<string, {bots?: LLMBot[] | null} | undefined>;
    const bots = state[`plugins-${manifest.id}`]?.bots;
    return Array.isArray(bots) ? bots : [];
};

export const createAgentsEmbed = (store: WebappStore): AgentsEmbedV1 => {
    const getAvailableBots = (): AgentsEmbedBotSummary[] => {
        return readStoreBots(store).map((bot) => ({
            id: bot.id,
            username: bot.username,
            displayName: bot.displayName,
            supportsPluginMCP: botSupportsPluginMCP(bot),
        }));
    };

    const getDefaultBotId = (opts?: {requirePluginMCP?: boolean}): string | null => {
        const bots = readStoreBots(store);
        const eligible = opts?.requirePluginMCP ? bots.filter(botSupportsPluginMCP) : bots;
        if (eligible.length === 0) {
            return null;
        }
        const selectedAgentId = getSelectedAgentId(store.getState());
        return resolveActiveBot(eligible, selectedAgentId)?.id ?? null;
    };

    return Object.freeze({
        version: 1 as const,
        EmbeddedAgentChat,
        getAvailableBots,
        getDefaultBotId,
    });
};
