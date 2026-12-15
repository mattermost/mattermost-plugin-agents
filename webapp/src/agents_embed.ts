// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Store, UnknownAction} from 'redux';

import {GlobalState} from '@mattermost/types/store';

import {getSelectedAgentId, resolveActiveBot, type LLMBot} from '@/bots';
import EmbeddedAgentChat from '@/components/agent_chat/embedded_agent_chat';
import manifest from '@/manifest';

export const AGENTS_EMBED_EVENT = 'mattermost-ai:embed-changed';
export const AGENTS_EMBED_CONTEXT_PROP = 'agents_embed_context';

export interface AgentsEmbedBotSummary {
    id: string;
    username: string;
    displayName: string;
    supportsPluginMCP: boolean;
}

export interface AgentsResourceRef {
    pluginId: string;
    resourceType: string;
    resourceId: string;
    label?: string;
}

export interface AgentsEmbedContextProp {
    plugin_id: string;
    resource_type: string;
    resource_id: string;
    label?: string;
}

export interface EmbeddedAgentChatProps {
    layout: 'panel' | 'page';
    botId?: string;
    rootId?: string;
    context?: AgentsResourceRef;
    initialMessage?: string;
    chrome?: {
        hideTitleBar?: boolean;
    };
    emptyState?: {
        title?: string;
        subtitle?: string;
        prompts?: Array<{label: string; prompt: string}>;
    };
    onThreadCreated?: (info: {rootId: string; channelId: string; botId: string}) => void;
    onGeneratingChange?: (generating: boolean) => void;
    onBotChange?: (botId: string) => void;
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

interface ActiveEmbedEntry {
    token: symbol;
    channelId: string;
    context: AgentsResourceRef;
}

// Tracks mounted embedded new-chat views that carry a resource reference, keyed
// by registration token so overlapping mounts/unmounts (e.g. React StrictMode)
// never clobber each other.
const activeEmbedContexts: ActiveEmbedEntry[] = [];

export const toEmbedContextProp = (ref: AgentsResourceRef): AgentsEmbedContextProp => {
    const prop: AgentsEmbedContextProp = {
        plugin_id: ref.pluginId,
        resource_type: ref.resourceType,
        resource_id: ref.resourceId,
    };
    if (typeof ref.label === 'string') {
        prop.label = ref.label;
    }
    return prop;
};

export const registerActiveEmbedContext = (channelId: string, context: AgentsResourceRef): (() => void) => {
    const token = Symbol('agents-embed-context');
    activeEmbedContexts.push({token, channelId, context});
    return () => {
        const idx = activeEmbedContexts.findIndex((entry) => entry.token === token);
        if (idx !== -1) {
            activeEmbedContexts.splice(idx, 1);
        }
    };
};

export const getActiveEmbedContext = (channelId: string): AgentsResourceRef | null => {
    for (let i = activeEmbedContexts.length - 1; i >= 0; i--) {
        if (activeEmbedContexts[i].channelId === channelId) {
            return activeEmbedContexts[i].context;
        }
    }
    return null;
};

export const clearActiveEmbedContexts = (): void => {
    activeEmbedContexts.length = 0;
};

// messageWillBePosted hook: attaches agents_embed_context to root posts sent in
// the DM channel of a currently mounted embedded new-chat view.
export const applyEmbedContextToPost = <T extends {channel_id?: string; root_id?: string; props?: Record<string, unknown>}>(post: T): {post: T & {props?: Record<string, unknown>}} => {
    if (!post || !post.channel_id || post.root_id) {
        return {post};
    }
    const context = getActiveEmbedContext(post.channel_id);
    if (!context) {
        return {post};
    }
    return {
        post: {
            ...post,
            props: {
                ...post.props,
                [AGENTS_EMBED_CONTEXT_PROP]: toEmbedContextProp(context),
            },
        },
    };
};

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
