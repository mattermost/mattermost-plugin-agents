// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {GlobalState} from '@mattermost/types/store';

import manifest from './manifest';
import {Skill} from './types';
import {LinkPolicy, PLAIN_TEXT_LINK_POLICY} from './utils/link_allowlist';

// Both start null (unloaded); the selectors below default them to shared empty arrays.
interface PluginState {
    skills: Skill[] | null;
    pinnedSkillIds: string[] | null;
    showSkillsModal: boolean;
    linkPolicy: LinkPolicy;
    htmlArtifactsEnabled?: boolean;
    scopedSessionsSupported?: boolean | null;
    enableRoutines?: boolean | null;
}

type AppState = GlobalState & {
    [key: `plugins-${string}`]: PluginState;
};

// Stable references so useSelector doesn't re-render on every store update while unloaded.
const EMPTY_SKILLS: readonly Skill[] = Object.freeze([]);
const EMPTY_PINNED_SKILL_IDS: readonly string[] = Object.freeze([]);

export const getSkills = (state: AppState): readonly Skill[] =>
    state[`plugins-${manifest.id}`]?.skills ?? EMPTY_SKILLS;

export const getPinnedSkillIds = (state: AppState): readonly string[] =>
    state[`plugins-${manifest.id}`]?.pinnedSkillIds ?? EMPTY_PINNED_SKILL_IDS;

// Whether the skills and the pins have been fetched at least once (a failed fetch leaves them unloaded).
export const isSkillsLoaded = (state: AppState): boolean =>
    Boolean(state[`plugins-${manifest.id}`]?.skills);

export const isPinnedSkillIdsLoaded = (state: AppState): boolean =>
    Boolean(state[`plugins-${manifest.id}`]?.pinnedSkillIds);

export const getShowSkillsModal = (state: AppState): boolean =>
    state[`plugins-${manifest.id}`]?.showSkillsModal ?? false;

export const getLinkPolicy = (state: AppState): LinkPolicy =>
    state[`plugins-${manifest.id}`]?.linkPolicy ?? PLAIN_TEXT_LINK_POLICY;

export const getHTMLArtifactsEnabled = (state: AppState): boolean =>
    Boolean(state[`plugins-${manifest.id}`]?.htmlArtifactsEnabled);

// Null until /ai_bots has answered.
export const getScopedSessionsSupported = (state: AppState): boolean | null =>
    state[`plugins-${manifest.id}`]?.scopedSessionsSupported ?? null;

// Null until /ai_bots has answered. Refreshed on config_changed.
export const getEnableRoutines = (state: AppState): boolean | null =>
    state[`plugins-${manifest.id}`]?.enableRoutines ?? null;
