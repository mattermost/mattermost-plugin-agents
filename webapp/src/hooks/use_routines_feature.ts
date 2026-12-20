// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect, useState} from 'react';

import {getAIBots} from '@/client';
import {useAgentPermissions} from '@/components/agents/agent_access';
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
     * Product LHS / `/routines` nav. License + Enable Routines for everyone
     * (My routines tab). When off, omit the nav item entirely.
     */
    productNavVisible: boolean;

    /**
     * Agent routines tab on the product Routines page — only for people who
     * can manage agents. CRUD for that tab lives on the page, not the LHS.
     */
    agentTabVisible: boolean;
};

/**
 * Whether product UI should show Routines surfaces.
 *
 * - **Editor tab** (`visible`): license + system Enable Routines.
 * - **LHS nav** (`productNavVisible`): same gate for everyone (opens the
 *   tabbed Routines page).
 * - **Agent routines tab** (`agentTabVisible`): nav gate plus agent-manage
 *   permission.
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
    const {canViewServices} = useAgentPermissions();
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
        productNavVisible: editorVisible,
        agentTabVisible: editorVisible && canViewServices,
    };
}
