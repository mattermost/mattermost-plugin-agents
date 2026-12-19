// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect, useState} from 'react';

import {getPluginConfig} from '@/client';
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
 */
export function useRoutinesFeature(): RoutinesFeatureState {
    const licensed = useIsLicensedFor('routines');
    const [enabled, setEnabled] = useState(false);
    const [loading, setLoading] = useState(true);

    useEffect(() => {
        let stale = false;
        setLoading(true);
        getPluginConfig().
            then((cfg) => {
                if (!stale) {
                    setEnabled(Boolean(cfg.enableRoutines));
                }
            }).
            catch(() => {
                if (!stale) {
                    // Fail closed: hide surfaces when config cannot be read.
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
