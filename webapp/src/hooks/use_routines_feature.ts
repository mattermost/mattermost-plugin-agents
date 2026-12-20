// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect} from 'react';
import {useDispatch, useSelector} from 'react-redux';

import {fetchAndStoreBots} from '@/bots';
import {useAgentPermissions} from '@/components/agents/agent_access';
import {useIsLicensedFor} from '@/license';
import {getEnableRoutines} from '@/selectors';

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
 * Reads Enable Routines from the plugin redux slice (populated by GET /ai_bots
 * via `fetchAndStoreBots`). That fetch re-runs on `config_changed` and
 * `custom_mattermost-ai_bots_invalidate`, so toggling the setting hides the LHS
 * without a full page reload.
 */
export function useRoutinesFeature(): RoutinesFeatureState {
    const licensed = useIsLicensedFor('routines');
    const {canViewServices} = useAgentPermissions();
    const enabled = useSelector(getEnableRoutines);
    const dispatch = useDispatch();

    useEffect(() => {
        if (enabled === null) {
            fetchAndStoreBots(dispatch).catch(() => { /* best effort */ });
        }
    }, [enabled, dispatch]);

    const loading = enabled === null;
    const editorVisible = !loading && licensed && Boolean(enabled);

    return {
        loading,
        visible: editorVisible,
        productNavVisible: editorVisible,
        agentTabVisible: editorVisible && canViewServices,
    };
}
