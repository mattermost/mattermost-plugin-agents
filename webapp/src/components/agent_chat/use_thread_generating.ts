// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useCallback, useMemo, useSyncExternalStore} from 'react';
import {useSelector} from 'react-redux';

import {GlobalState} from '@mattermost/types/store';

import {doStopGenerating} from '@/client';
import type {PostUpdateWebsocketMessage} from '@/components/llmbot_post/llmbot_post';
import type {PluginWebSocketMessage} from '@/types';
import {isCurrentUsersAgentPost, isRequestedByCurrentUser} from '@/agent_posts';

// The current user's agent posts that are generating right now, from the same
// custom_mattermost-ai_postupdate events LLMBotPost follows: a start,
// continue, progress, reasoning, tool, annotation, or text chunk means generating;
// end or cancel means done. Recorded for the whole session, so a view that mounts
// mid-stream still knows. No post prop marks a generation in progress, so a
// page loaded mid-stream only learns of it from the next chunk.
// Each entry keeps the time of its latest event: an entry whose `end` never
// came (missed while disconnected, or the stream died) is dropped after
// STALE_GENERATING_MS without events, and on a websocket reconnect.
const generating = new Map<string, number>();

// Optimistic stop state keyed by postId -> monotonic stop token so the host
// composer's Stop and LLMBotPost share one source of truth.
let nextStopToken = 0;
const stopping = new Map<string, number>();
const failedStop = new Map<string, ReturnType<typeof setTimeout>>();

const FAILURE_NOTICE_MS = 5000;

// Long enough for a slow tool call or reasoning step between chunks.
export const STALE_GENERATING_MS = 10 * 60 * 1000;

export const MAX_TRACKED_POSTS = 100;

const listeners = new Set<() => void>();
let version = 0;

const notify = () => {
    version++;
    Array.from(listeners).forEach((listener) => listener());
};

const clearFailure = (postId: string): boolean => {
    const timer = failedStop.get(postId);
    if (!timer) {
        return false;
    }
    clearTimeout(timer);
    failedStop.delete(postId);
    return true;
};

export const clearPostStopState = (postId: string): boolean => {
    const hadStopping = stopping.delete(postId);
    const hadFailed = clearFailure(postId);
    if (hadStopping || hadFailed) {
        notify();
        return true;
    }
    return false;
};

const pruneStale = (now: number) => {
    let changed = false;
    for (const [postId, seen] of generating) {
        if (now - seen > STALE_GENERATING_MS) {
            generating.delete(postId);
            stopping.delete(postId);
            clearFailure(postId);
            changed = true;
        }
    }
    return changed;
};

const LIVE_CONTROLS = new Set([
    'start',
    'continue',
    'progress',
    'reasoning_summary',
    'reasoning_summary_done',
    'tool_call',
    'server_tool',
    'annotations',
]);
const RESTART_CONTROLS = new Set(['start', 'continue']);
const DONE_CONTROLS = new Set(['end', 'cancel']);

// Only the current user's agent posts are recorded, so a busy channel cannot crowd theirs out.
export const recordPostUpdate = (state: GlobalState, msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => {
    const postId = msg.data?.post_id;
    if (!postId) {
        return;
    }
    const now = Date.now();
    let changed = pruneStale(now);
    const control = msg.data.control ?? '';
    if (DONE_CONTROLS.has(control)) {
        if (generating.has(postId) || stopping.has(postId) || failedStop.has(postId)) {
            const removed = generating.delete(postId);
            const clearedStopping = stopping.delete(postId);
            const clearedFailed = clearFailure(postId);
            changed = removed || clearedStopping || clearedFailed || changed;
        }
    } else if (control === 'heartbeat') {
        // Refresh the stale timer only for already-tracked streams so approval-run heartbeats
        // (which cannot be canceled via /stop) do not add a post to `generating`.
        if (generating.has(postId)) {
            generating.set(postId, now);
        }
    } else if ((LIVE_CONTROLS.has(control) || typeof msg.data.next === 'string') && isCurrentUsersAgentPost(state, postId)) {
        if (RESTART_CONTROLS.has(control)) {
            const clearedStopping = stopping.delete(postId);
            const clearedFailed = clearFailure(postId);
            changed = clearedStopping || clearedFailed || changed;
        }
        changed = changed || !generating.has(postId);
        generating.delete(postId);
        generating.set(postId, now);
        if (generating.size > MAX_TRACKED_POSTS) {
            const oldest = generating.keys().next().value as string;
            generating.delete(oldest);
            stopping.delete(oldest);
            clearFailure(oldest);
        }
    }
    if (changed) {
        notify();
    }
};

// Forget every recorded generation: on a websocket reconnect the `end` of a stream may have been
// missed; a stream still running is recorded again by its next chunk.
export const clearGeneratingPosts = () => {
    const hadAny = generating.size > 0 || stopping.size > 0 || failedStop.size > 0;
    generating.clear();
    stopping.clear();
    failedStop.forEach((timer) => clearTimeout(timer));
    failedStop.clear();
    if (hadAny) {
        notify();
    }
};

// Optimistically marks `postId` as stopping and requests server cancellation. On 200 OK, drops
// `postId` from `generating` right away so an already-finished server stream never stays stuck.
// If the request fails while this stop token is still active, rolls back stopping and sets a
// transient failure flag. Resolves false only for that failure.
export const stopGeneratingPost = (postId: string): Promise<boolean> => {
    if (!postId || stopping.has(postId)) {
        return Promise.resolve(true);
    }
    nextStopToken += 1;
    const token = nextStopToken;
    stopping.set(postId, token);
    if (stopping.size > MAX_TRACKED_POSTS) {
        stopping.delete(stopping.keys().next().value as string);
    }
    clearFailure(postId);
    notify();

    return doStopGenerating(postId).then(() => {
        if (stopping.get(postId) === token && generating.delete(postId)) {
            notify();
        }
        return true;
    }).catch(() => {
        if (stopping.get(postId) !== token) {
            // Superseded (the run ended or restarted): not a failure of the current run.
            return true;
        }
        stopping.delete(postId);
        clearFailure(postId);
        const timer = setTimeout(() => {
            failedStop.delete(postId);
            notify();
        }, FAILURE_NOTICE_MS);
        failedStop.set(postId, timer);
        notify();
        return false;
    });
};

const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
};

const getVersion = () => version;

interface PostLike {
    id: string;
    channel_id: string;
    root_id?: string;
    user_id: string;
    props?: Record<string, unknown>;
}

// The sorted, comma-joined root post ids of the requester's own generating posts. One string, so
// an unchanged set does not re-render on every state change. The requester's only: the stop
// endpoint is theirs, as LLMBotPost shows its Stop to the requester.
const rootsKey = (state: GlobalState): string => {
    if (generating.size === 0) {
        return '';
    }
    const posts = (state.entities?.posts?.posts ?? {}) as Record<string, PostLike | undefined>;
    const roots = new Set<string>();
    generating.forEach((_seen, postId) => {
        const post = posts[postId];
        if (post && isRequestedByCurrentUser(state, post)) {
            roots.add(post.root_id || post.id);
        }
    });
    return Array.from(roots).sort().join(',');
};

// The root post ids of the current user's chats with an agent generating right now, across every
// channel. A post leaves the set when its `end` or `cancel` event arrives.
export const useGeneratingThreadRoots = (): ReadonlySet<string> => {
    // Re-renders on every recorded change; the new inline selector then reads the changed map.
    useSyncExternalStore(subscribe, getVersion);
    const key = useSelector<GlobalState, string>((state) => rootsKey(state));
    return useMemo(() => new Set(key ? key.split(',') : []), [key]);
};

// Whether the current user's agent is generating in the thread rooted at rootId. A new chat (no
// root yet) never is.
export const useIsThreadGenerating = (rootId: string): boolean => {
    const roots = useGeneratingThreadRoots();
    return Boolean(rootId) && roots.has(rootId);
};

// The id of the requester's most recently updated generating post (not already stopping) in the
// thread rooted at rootId, or '' when none: the post the stop endpoint takes.
export const useThreadGeneratingPostId = (rootId: string): string => {
    useSyncExternalStore(subscribe, getVersion);
    return useSelector<GlobalState, string>((state) => {
        if (!rootId || generating.size === 0) {
            return '';
        }
        const posts = (state.entities?.posts?.posts ?? {}) as Record<string, PostLike | undefined>;
        let found = '';
        generating.forEach((_seen, postId) => {
            if (stopping.has(postId)) {
                return;
            }
            const post = posts[postId];
            if (post && (post.root_id || post.id) === rootId && isRequestedByCurrentUser(state, post)) {
                found = postId;
            }
        });
        return found;
    });
};

export const useIsPostStopping = (postId: string): boolean => {
    return useSyncExternalStore(subscribe, () => stopping.has(postId));
};

export const useThreadStopState = (rootId: string) => {
    const postId = useThreadGeneratingPostId(rootId);
    const hasFailed = useSyncExternalStore(subscribe, () => Boolean(postId) && failedStop.has(postId));
    const canStop = Boolean(postId);

    const stop = useCallback(() => {
        if (!postId) {
            return;
        }
        stopGeneratingPost(postId);
    }, [postId]);

    return {
        canStop,
        stop,
        failed: canStop && hasFailed,
    };
};
