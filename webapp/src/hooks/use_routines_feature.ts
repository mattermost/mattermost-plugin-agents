// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect, useState} from 'react';

import {getAIBots} from '@/client';
import {useIsLicensedFor} from '@/license';

export type RoutinesFeatureState = {

    /** True until the plugin config read settles. */
    loading: boolean;

    /** Enterprise license + system-wide Enable Routines. */
    visible: boolean;
};

/**
 * Whether product UI should show Routines surfaces (agent-editor tab and LHS nav).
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

    return {
        loading,
        visible: !loading && licensed && enabled,
    };
}
