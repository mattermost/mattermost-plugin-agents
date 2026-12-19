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
     * Product LHS / `/routines` nav for system/agent admins who manage agents.
     * Same license + Enable Routines gate as the editor tab, plus agent-manage
     * permission. User-owned Routines on this surface ship in PR2.
     */
    productNavVisible: boolean;
};

/**
 * Whether product UI should show Routines surfaces.
 *
 * - **Editor tab** (`visible`): license + system Enable Routines.
 * - **LHS nav** (`productNavVisible`): same, and only for people who can
 *   manage agents (system admin, manage_own_agent / manage_others_agent,
 *   or delegated agent managers).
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

        // Admin overview of agent Routines (not user-owned PR2).
        productNavVisible: editorVisible && canViewServices,
    };
}
