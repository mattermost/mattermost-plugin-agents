// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useSyncExternalStore} from 'react';

// Posts whose generation the user stopped from the host composer's Stop. The post follows it the
// way it follows its own Stop (stopped notice, no more streamed text). A new generation or the end
// of one withdraws the request (withdrawComposerStop); a failed cancel reports a failure
// (failComposerStop) so the post resumes. Both collections are bounded.
const MAX_REQUESTS = 100;
const requests = new Set<string>();
const failures = new Map<string, number>();
const listeners = new Set<() => void>();

const notify = () => Array.from(listeners).forEach((listener) => listener());

export const requestComposerStop = (postId: string) => {
    requests.delete(postId);
    requests.add(postId);
    if (requests.size > MAX_REQUESTS) {
        requests.delete(requests.values().next().value as string);
    }
    notify();
};

export const withdrawComposerStop = (postId: string) => {
    if (requests.delete(postId)) {
        notify();
    }
};

// The cancel call failed: withdraw the request and tell the post to resume. Does nothing once the
// request is already gone (the generation ended or restarted meanwhile).
export const failComposerStop = (postId: string) => {
    if (!requests.delete(postId)) {
        return;
    }
    failures.set(postId, (failures.get(postId) ?? 0) + 1);
    if (failures.size > MAX_REQUESTS) {
        failures.delete(failures.keys().next().value as string);
    }
    notify();
};

const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
};

export const useComposerStopRequested = (postId: string): boolean => useSyncExternalStore(subscribe, () => requests.has(postId));

// How many cancels for this post have failed so far; a change means the post should resume.
export const useComposerStopFailures = (postId: string): number => useSyncExternalStore(subscribe, () => failures.get(postId) ?? 0);
