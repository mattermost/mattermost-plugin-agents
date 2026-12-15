// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Store, UnknownAction} from 'redux';

import {GlobalState} from '@mattermost/types/store';

import {getSelectedAgentId, resolveActiveBot, type LLMBot} from '@/bots';
import EmbeddedAgentChat from '@/components/agent_chat/embedded_agent_chat';
import manifest from '@/manifest';
import {pluginIDFromServerOrigin} from '@/utils/tool_names';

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

interface BotSelection {
    requirePluginMCP?: boolean;
    pluginId?: string;
}

export interface AgentsEmbedV1 {
    readonly version: 1;
    readonly EmbeddedAgentChat: React.ComponentType<EmbeddedAgentChatProps>;
    readonly getAvailableBots: (opts?: BotSelection) => AgentsEmbedBotSummary[];
    readonly getDefaultBotId: (opts?: BotSelection) => string | null;
}

declare global {
    interface Window {
        MattermostAgentsEmbed?: AgentsEmbedV1;
    }
}

type WebappStore = Store<GlobalState, UnknownAction>;

interface ActiveEmbedEntry {
    channelId: string;
    context: AgentsResourceRef;
}

// A DM channel is shared by every new chat with the same agent.
const activeEmbedContexts = new Map<HTMLElement, ActiveEmbedEntry>();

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

export const registerActiveEmbedContext = (composer: HTMLElement, channelId: string, context: AgentsResourceRef): (() => void) => {
    activeEmbedContexts.set(composer, {channelId, context});
    return () => {
        activeEmbedContexts.delete(composer);
    };
};

const getActiveEmbedContext = (channelId: string): AgentsResourceRef | null => {
    for (const [composer, entry] of activeEmbedContexts) {
        if (entry.channelId === channelId && composer.contains(document.activeElement)) {
            return entry.context;
        }
    }
    return null;
};

export const clearActiveEmbedContexts = (): void => {
    activeEmbedContexts.clear();
};

// The host hook supplies only a post, not the originating editor.
export const applyEmbedContextToPost = <T extends {channel_id?: string; root_id?: string; props?: Record<string, unknown>}>(post: T): {post: T & {props?: Record<string, unknown>}} => {
    if (!post || !post.channel_id || post.root_id || post.props?.[AGENTS_EMBED_CONTEXT_PROP]) {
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

const botSupportsPluginMCP = (bot: LLMBot): boolean => bot.supports_plugin_mcp === true;

const readStoreBots = (store: WebappStore, opts?: BotSelection): LLMBot[] => {
    const state = store.getState() as unknown as Record<string, {bots?: LLMBot[] | null} | undefined>;
    const bots = state[`plugins-${manifest.id}`]?.bots ?? [];
    if (!opts?.pluginId && !opts?.requirePluginMCP) {
        return bots;
    }
    return bots.filter((bot) => botSupportsPluginMCP(bot) && (
        !opts.pluginId || bot.autoEnableNewMCPTools ||
        bot.enabledMCPTools?.some((tool) => pluginIDFromServerOrigin(tool.server_origin) === opts.pluginId)
    ));
};

export const createAgentsEmbed = (store: WebappStore): AgentsEmbedV1 => {
    const getAvailableBots = (opts?: BotSelection): AgentsEmbedBotSummary[] => {
        return readStoreBots(store, opts).map((bot) => ({
            id: bot.id,
            username: bot.username,
            displayName: bot.displayName,
            supportsPluginMCP: botSupportsPluginMCP(bot),
        }));
    };

    const getDefaultBotId = (opts?: BotSelection): string | null => {
        const eligible = readStoreBots(store, opts);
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
