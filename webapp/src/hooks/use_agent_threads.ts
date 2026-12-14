// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useCallback, useEffect, useMemo} from 'react';
import {useSelector, useStore} from 'react-redux';
import type {Dispatch, UnknownAction} from 'redux';

import {GlobalState} from '@mattermost/types/store';

import {isCurrentUsersAgentPost} from '@/agent_posts';
import {archiveConversation, getAIThreads, renameConversation} from '@/client';
import {fetchAndStoreBots, type LLMBot} from '@/bots';
import manifest from '@/manifest';
import {
    AIThreadsFailed,
    AIThreadsReceived,
    AIThreadsRequested,
    AIThreadRemoved,
    AIThreadTitleSet,
    initialAIThreadsState,
    type AIThreadsState,
} from '@/redux';
import type {AIThread} from '@/types/ai_thread';
import type {PluginWebSocketMessage} from '@/types';
import type {PostUpdateWebsocketMessage} from '@/components/llmbot_post/llmbot_post';

export type AgentThreadsByBot = Record<string, AIThread[]>;

interface ThreadsStore {
    dispatch: Dispatch<UnknownAction>;
    getState: () => unknown;
}

// Groups DM threads by bot, in the server's order (most recent turn first). Fails closed: a bot
// without a dmChannelID contributes no threads, and threads for unknown bots are dropped.
export function groupDMThreadsByBot(threads: AIThread[], bots: LLMBot[]): AgentThreadsByBot {
    const dmChannelByBot = new Map<string, string>();
    for (const bot of bots) {
        if (bot.dmChannelID) {
            dmChannelByBot.set(bot.id, bot.dmChannelID);
        }
    }

    const grouped: AgentThreadsByBot = {};
    for (const thread of threads) {
        const dmChannelID = dmChannelByBot.get(thread.bot_id);
        if (!dmChannelID || thread.channel_id !== dmChannelID || !thread.root_post_id) {
            continue;
        }
        (grouped[thread.bot_id] ??= []).push(thread);
    }
    return grouped;
}

const pluginState = (state: unknown): Record<string, any> | undefined => (state as Record<string, any> | undefined)?.[`plugins-${manifest.id}`];

export const selectAIThreadsState = (state: unknown): AIThreadsState => pluginState(state)?.aiThreads ?? initialAIThreadsState;

export const selectAIThreads = (state: unknown): AIThread[] | null => selectAIThreadsState(state).threads;

// A view loaded the list (or tried to), so keep it current.
const isInUse = (state: unknown) => {
    const {threads, loading, error} = selectAIThreadsState(state);
    return threads !== null || loading || error;
};

let lastRequestId = 0;
let inFlight: Promise<void> | null = null;
let refetchPending = false;

// Chats being archived stay out of fetched lists until the request settles.
const pendingArchives = new Set<string>();

async function requestAIThreads(dispatch: Dispatch<UnknownAction>): Promise<void> {
    const requestId = ++lastRequestId;
    dispatch({type: AIThreadsRequested, requestId});
    try {
        const threads = await getAIThreads();

        dispatch({type: AIThreadsReceived, requestId, threads: threads.filter((t: AIThread) => !pendingArchives.has(t.id))});
    } catch (e) {
        console.error('Failed to load AI threads:', e); // eslint-disable-line no-console
        dispatch({type: AIThreadsFailed, requestId});
    }
}

// The one fetch path for the thread list, one request at a time. A call while a request is in
// flight is not started (its response would supersede the one on its way, and a busy stream would
// keep discarding responses): it marks the list stale, and one refetch follows when the request
// settles, whether it succeeded or failed.
export function fetchAIThreads(dispatch: Dispatch<UnknownAction>): Promise<void> {
    if (inFlight) {
        refetchPending = true;
        return inFlight;
    }
    inFlight = requestAIThreads(dispatch).finally(() => {
        inFlight = null;
        if (refetchPending) {
            refetchPending = false;
            fetchAIThreads(dispatch);
        }
    });
    return inFlight;
}

// Fetches unless the list is loaded or loading: views that mount together share one request.
export function loadAIThreadsIfNeeded(store: ThreadsStore): Promise<void> {
    const {threads, loading} = selectAIThreadsState(store.getState());
    if (threads !== null || loading) {
        return Promise.resolve();
    }
    return fetchAIThreads(store.dispatch);
}

// Refetches a list that is in use, e.g. after a new chat was created.
export function refreshAIThreadsIfInUse(store: ThreadsStore): Promise<void> {
    if (!isInUse(store.getState())) {
        return Promise.resolve();
    }
    return fetchAIThreads(store.dispatch);
}

// After an archive the server already has, a fetch still in flight may predate it, so a refetch
// follows once that request settles.
function supersedeInFlightFetch(store: ThreadsStore) {
    if (selectAIThreadsState(store.getState()).loading) {
        fetchAIThreads(store.dispatch);
    }
}

// Shows a title the server already has; a fetch in flight cannot revert it.
function applyTitle(store: ThreadsStore, conversationId: string, title: string) {
    store.dispatch({type: AIThreadTitleSet, conversationId, title});
}

function applyRemoval(store: ThreadsStore, conversationId: string) {
    store.dispatch({type: AIThreadRemoved, conversationId});
    supersedeInFlightFetch(store);
}

// Renames a chat; the list shows the new title once the server has it. A failed rename rejects.
export async function renameAIThread(store: ThreadsStore, conversationId: string, title: string): Promise<void> {
    await renameConversation(conversationId, title);
    applyTitle(store, conversationId, title);
}

// Archives a chat, taking it out of the list right away. A failed archive rejects after reloading
// the list, since the server may have archived it before the request failed.
export async function archiveAIThread(store: ThreadsStore, conversationId: string): Promise<void> {
    pendingArchives.add(conversationId);
    store.dispatch({type: AIThreadRemoved, conversationId});
    try {
        await archiveConversation(conversationId);
    } catch (e) {
        pendingArchives.delete(conversationId);
        fetchAIThreads(store.dispatch);
        throw e;
    }
    pendingArchives.delete(conversationId);
    applyRemoval(store, conversationId);
}

// Refetches after a burst of events settles, so a busy stream of replies costs one request.
export const THREADS_REFRESH_DEBOUNCE_MS = 1000;

export interface AgentThreadsSync {

    // custom_mattermost-ai_postupdate.
    handlePostUpdate: (msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => void;

    // custom_mattermost-ai_conversation_updated: a rename, a generated title, or an archive.
    handleConversationUpdated: (data: {conversation_id?: string; title?: string; archived?: boolean}) => void;

    // The websocket reconnected, so events may have been missed.
    handleReconnect: () => void;
}

// Keeps the stored thread list current from websocket events; index.tsx creates one for the
// plugin's lifetime. A list no view has loaded is never fetched.
export function createAgentThreadsSync(store: {dispatch: Dispatch<UnknownAction>; getState: () => GlobalState}): AgentThreadsSync {
    let timer: ReturnType<typeof setTimeout> | null = null;

    // Threads already refetched for because a reply started in them while unlisted, so a
    // stream's chunks, or a thread the list never returns, cost one request.
    const fetchedForRoots = new Set<string>();

    const scheduleRefresh = () => {
        if (timer !== null) {
            clearTimeout(timer);
        }
        timer = setTimeout(() => {
            timer = null;
            refreshAIThreadsIfInUse(store);
        }, THREADS_REFRESH_DEBOUNCE_MS);
    };

    return {
        handlePostUpdate: (msg) => {
            // postupdate events reach every member of the channel, so only the current user's
            // own agent chats count.
            const state = store.getState();
            const postId = msg.data?.post_id;
            if (!postId || !isInUse(state) || !isCurrentUsersAgentPost(state, postId)) {
                return;
            }

            // A finished turn moves its chat to the top.
            const control = msg.data.control;
            if (control === 'end') {
                scheduleRefresh();
                return;
            }
            if (control === 'cancel') {
                return;
            }

            // A reply streaming in a chat the list does not have yet: fetch it. The server creates
            // a new chat's conversation while handling its first message, so the refetch made when
            // the chat was sent can come back without it. A list still loading counts as not having it.
            const post = state.entities.posts.posts[postId];
            const rootId = post.root_id || post.id;
            const threads = selectAIThreads(state);
            if (!threads?.some((t) => t.root_post_id === rootId) && !fetchedForRoots.has(rootId)) {
                fetchedForRoots.add(rootId);
                scheduleRefresh();

                // The bot list's hasChats is a snapshot; a new chat has to reach it too.
                fetchAndStoreBots(store.dispatch).catch(() => { /* best effort */ });
            }
        },
        handleConversationUpdated: (data) => {
            const conversationId = data?.conversation_id;
            if (!conversationId) {
                return;
            }

            // Archived here or in another window: a reply in it restores it, and the finished
            // turn's refetch brings it back.
            if (data.archived === true) {
                applyRemoval(store, conversationId);
                return;
            }
            if (typeof data.title !== 'string') {
                return;
            }
            applyTitle(store, conversationId, data.title);

            // A chat the list does not have yet: fetch it.
            const threads = selectAIThreads(store.getState());
            if (threads && !threads.some((t) => t.id === conversationId)) {
                scheduleRefresh();
            }
        },
        handleReconnect: () => {
            if (isInUse(store.getState())) {
                scheduleRefresh();
            }
        },
    };
}

// The list views' data: the stored thread list (loaded on first use) grouped by agent.
export function useAgentThreads(bots: LLMBot[] | null) {
    const store = useStore<GlobalState>();
    const {threads, loading, error} = useSelector<GlobalState, AIThreadsState>(selectAIThreadsState);
    const shouldLoad = bots === null || bots.length > 0;

    useEffect(() => {
        if (shouldLoad) {
            loadAIThreadsIfNeeded(store);
        }
    }, [store, shouldLoad]);

    const refresh = useCallback(() => fetchAIThreads(store.dispatch), [store]);

    const threadsByBot = useMemo<AgentThreadsByBot>(() => {
        if (!threads || !bots) {
            return {};
        }
        return groupDMThreadsByBot(threads, bots);
    }, [threads, bots]);

    return {
        threads,
        threadsByBot,

        // Loading until the first response, even before the request starts.
        loading: shouldLoad && (loading || (threads === null && !error)),
        error,
        refresh,
    };
}

// For a view that just created a chat: the list picks it up (its title follows over the websocket).
export function useRefreshAgentThreads() {
    const store = useStore<GlobalState>();
    return useCallback(() => {
        refreshAIThreadsIfInUse(store);
    }, [store]);
}
