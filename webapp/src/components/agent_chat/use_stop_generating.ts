// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useCallback, useEffect, useRef, useState} from 'react';

import {doStopGenerating} from '@/client';

import {failComposerStop, requestComposerStop} from './composer_stop_requests';
import {useThreadGeneratingPostId} from './use_thread_generating';

const FAILURE_NOTICE_MS = 5000;

// Stop state for one thread's composer. `generating` is true while the requester's agent is
// answering in the thread, and drops optimistically on stop. A failed cancel restores it and sets
// `failed`. Keyed by post id, so a thread change or a new generation starts clean, and the real end
// or cancel event (which removes the post from the tracked set) clears it for good.
export const useStopGenerating = (rootId: string, onStopped?: () => void) => {
    const postId = useThreadGeneratingPostId(rootId);
    const [stoppedPostId, setStoppedPostId] = useState('');
    const [failedPostId, setFailedPostId] = useState('');
    const inFlight = useRef(new Set<string>());

    // Counts finished runs. A regenerate reuses the post id, so a cancel from the run that ended
    // (still pending, or failing late) must not block or disturb the next run's Stop.
    const epoch = useRef(0);

    // The post left the generating set (its end or cancel event): a later generation of the same
    // post, such as a regenerate, starts clean.
    useEffect(() => {
        if (!postId) {
            epoch.current += 1;
            inFlight.current.clear();
            setStoppedPostId('');
            setFailedPostId('');
        }
    }, [postId]);

    // The failure notice goes away on its own.
    useEffect(() => {
        const timer = failedPostId ? setTimeout(() => setFailedPostId(''), FAILURE_NOTICE_MS) : 0;
        return () => clearTimeout(timer);
    }, [failedPostId]);

    const generating = Boolean(postId) && postId !== stoppedPostId;

    const stop = useCallback(() => {
        if (!postId || inFlight.current.has(postId)) {
            return;
        }
        const runEpoch = epoch.current;
        inFlight.current.add(postId);
        setFailedPostId('');
        setStoppedPostId(postId);
        requestComposerStop(postId);
        onStopped?.();
        doStopGenerating(postId).catch(() => {
            if (runEpoch !== epoch.current) {
                return;
            }
            failComposerStop(postId);
            setStoppedPostId((current) => (current === postId ? '' : current));
            setFailedPostId(postId);
        }).finally(() => {
            if (runEpoch === epoch.current) {
                inFlight.current.delete(postId);
            }
        });
    }, [postId, onStopped]);

    return {generating, stop, failed: generating && failedPostId === postId};
};
