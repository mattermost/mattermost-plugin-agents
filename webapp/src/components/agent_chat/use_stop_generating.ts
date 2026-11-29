// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useCallback, useRef, useState} from 'react';

import {doStopGenerating} from '@/client';

import {requestComposerStop, withdrawComposerStop} from './composer_stop_requests';
import {useThreadGeneratingPostId} from './use_thread_generating';

// Stop state for one thread's composer. `generating` is true while the requester's agent is
// answering in the thread, and drops optimistically on stop. A failed cancel restores it and sets
// `failed`. Keyed by post id, so a thread change or a new generation starts clean, and the real end
// or cancel event (which removes the post from the tracked set) clears it for good.
export const useStopGenerating = (rootId: string, onStopped?: () => void) => {
    const postId = useThreadGeneratingPostId(rootId);
    const [stoppedPostId, setStoppedPostId] = useState('');
    const [failedPostId, setFailedPostId] = useState('');
    const inFlight = useRef(new Set<string>());

    const generating = Boolean(postId) && postId !== stoppedPostId;

    const stop = useCallback(() => {
        if (!postId || inFlight.current.has(postId)) {
            return;
        }
        inFlight.current.add(postId);
        setFailedPostId('');
        setStoppedPostId(postId);
        requestComposerStop(postId);
        onStopped?.();
        doStopGenerating(postId).catch(() => {
            withdrawComposerStop(postId);
            setStoppedPostId((current) => (current === postId ? '' : current));
            setFailedPostId(postId);
        }).finally(() => {
            inFlight.current.delete(postId);
        });
    }, [postId, onStopped]);

    return {generating, stop, failed: generating && failedPostId === postId};
};
