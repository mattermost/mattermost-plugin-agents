// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useSyncExternalStore} from 'react';

// Posts whose generation the user stopped from the host composer's Stop. The post follows it the
// way it follows its own Stop (stopped notice, no more streamed text); a failed cancel withdraws
// the request so the post resumes. Ids stay after a successful stop; the set is bounded.
const MAX_REQUESTS = 100;
const requests = new Set<string>();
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

const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
};

export const useComposerStopRequested = (postId: string): boolean => useSyncExternalStore(subscribe, () => requests.has(postId));
