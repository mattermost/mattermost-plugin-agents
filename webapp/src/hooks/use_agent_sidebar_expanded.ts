// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useCallback, useMemo} from 'react';
import {useDispatch, useSelector} from 'react-redux';

import type {PreferenceType} from '@mattermost/types/preferences';
import type {GlobalState} from '@mattermost/types/store';

import {savePreferences} from '@/client';

// User preference storing whether each agent's chat list is expanded in the sidebar
// (both the Agents product sidebar and the agent's DM item in the Channels sidebar).
// Name is the bot user id (26 chars); value is 'true' or 'false'. Unset defaults to collapsed.
export const PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED = 'agent_sidebar_expanded';

const PREFERENCE_PREFIX = `${PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED}--`;

export const isAgentSidebarExpanded = (state: any, botId: string): boolean => {
    return state?.entities?.preferences?.myPreferences?.[`${PREFERENCE_PREFIX}${botId}`]?.value === 'true';
};

export function useAgentSidebarExpanded() {
    const dispatch = useDispatch();
    const currentUserId = useSelector<GlobalState, string>((state) => state.entities?.users?.currentUserId ?? '');
    const myPreferences = useSelector<GlobalState, Record<string, PreferenceType | undefined> | undefined>(
        (state) => state.entities?.preferences?.myPreferences,
    );

    const expandedBots = useMemo<Readonly<Record<string, boolean>>>(() => {
        const result: Record<string, boolean> = {};
        if (!myPreferences) {
            return result;
        }
        for (const [key, pref] of Object.entries(myPreferences)) {
            if (key.startsWith(PREFERENCE_PREFIX) && pref?.value === 'true') {
                result[key.slice(PREFERENCE_PREFIX.length)] = true;
            }
        }
        return result;
    }, [myPreferences]);

    const setExpanded = useCallback((botId: string, expanded: boolean) => {
        if (!botId || !currentUserId) {
            return;
        }
        const preference: PreferenceType = {
            user_id: currentUserId,
            category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED,
            name: botId,
            value: expanded ? 'true' : 'false',
        };
        dispatch({type: 'RECEIVED_PREFERENCES', data: [preference]});
        savePreferences(currentUserId, [preference]).catch(() => { /* best effort */ });
    }, [currentUserId, dispatch]);

    return {expandedBots, setExpanded};
}
