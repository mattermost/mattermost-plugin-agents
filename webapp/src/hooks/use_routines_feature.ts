// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect, useState} from 'react';

import {getAIBots} from '@/client';
import {useIsLicensedFor} from '@/license';

export type RoutinesFeatureState = {

    /** True until the plugin config read settles. */
    loading: boolean;

    /**
     * Agent-editor Routines tab (PR1 admin).
     * Enterprise license + system-wide Enable Routines.
     */
    visible: boolean;

    /**
     * Product LHS / `/routines` nav (user-owned surface).
     * Locked false in PR1 until user-owned Routines ship in PR2.
     * Not a per-user “has ≥1 Routine” gate.
     */
    productNavVisible: boolean;
};

/**
 * Whether product UI should show Routines surfaces.
 *
 * - **Editor tab** (`visible`): license + system Enable Routines.
 * - **LHS nav** (`productNavVisible`): always omitted in PR1; PR2 will gate
 *   it the same way as `visible` once user-owned create/list exists.
 *
 * When the system setting is off, omit those surfaces entirely; APIs still reject
 * create/update and the scheduler no-ops while stored rows are kept.
 *
 * Reads Enable Routines from GET /ai_bots (any authenticated user), not
 * /admin/config (settings-write only), so agent managers without settings
 * access still see the gate correctly.
 */
export function useRoutinesFeature(): RoutinesFeatureState {
    const licensed = useIsLicensedFor('routines');
    const [enabled, setEnabled] = useState(false);
    const [loading, setLoading] = useState(true);

    useEffect(() => {
        let stale = false;
        setLoading(true);
        getAIBots().
            then((res) => {
                if (!stale) {
                    setEnabled(Boolean(res?.enableRoutines));
                }
            }).
            catch(() => {
                if (!stale) {
                    // Fail closed: hide surfaces when the flag cannot be read.
                    setEnabled(false);
                }
            }).
            finally(() => {
                if (!stale) {
                    setLoading(false);
                }
            });
        return () => {
            stale = true;
        };
    }, []);

    const editorVisible = !loading && licensed && enabled;

    return {
        loading,
        visible: editorVisible,

        // PR1: omit product nav until user-owned Routines (PR2).
        productNavVisible: false,
    };
}
