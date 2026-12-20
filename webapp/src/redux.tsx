// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {combineReducers, Dispatch, Store, UnknownAction} from 'redux';
import {GlobalState} from '@mattermost/types/store';

import {agentDMOpenChat} from './agent_dm_open_chat';
import {agentDMRawView} from './agent_dm_view';
import {makeCallsPostButtonClickedHandler} from './calls_button';
import {dictationAvailability} from './dictation/availability';
import {getSkills as fetchSkillsAPI, getSkillPins} from './client';
import {licenseAllows} from './license';
import manifest from './manifest';
import {Skill} from './types';
import type {AIThread} from './types/ai_thread';
import {LinkPolicy, PLAIN_TEXT_LINK_POLICY} from './utils/link_allowlist';

type WebappStore = Store<GlobalState, UnknownAction>

const CallsClickHandler = 'calls_post_button_clicked_handler';
export const BotsHandler = manifest.id + '_bots';
export const SkillsHandler = 'SET_SKILLS';
export const PinnedSkillIdsHandler = 'SET_PINNED_SKILL_IDS';
export const ShowSkillsModalHandler = 'SHOW_SKILLS_MODAL';
export const SetLinkPolicyHandler = 'SET_LINK_POLICY';

export async function setupRedux(registry: any, store: WebappStore) {
    const reducer = combineReducers({
        callsPostButtonClickedTranscription,
        bots,
        selectedPostId,
        rhsTab,
        aiThreads,
        linkPolicy,
        htmlArtifactsEnabled,
        scopedSessionsSupported,
        enableRoutines,
        skills,
        pinnedSkillIds,
        showSkillsModal,
        agentDMRawView,
        agentDMOpenChat,
        dictationAvailability,
    });
    registry.registerReducer(reducer);

    if (licenseAllows(store.getState(), 'meetings')) {
        store.dispatch({
            type: CallsClickHandler as any,
            handler: makeCallsPostButtonClickedHandler(store.dispatch, store.getState),
        });
    }

    // This is a workaround for a bug where the RHS was inaccessible to
    // users that where not system admins. This is unable to be fixed properly
    // because the Webapp does not export the AdvancedCreateComment directly.
    // #120 filed to remove this workaround.
    store.dispatch({
        type: 'RECEIVED_MY_CHANNEL_MEMBER' as any,
        data: {
            channel_id: undefined, // eslint-disable-line no-undefined
            roles: 'special_workaround',
        },
    });
    store.dispatch({
        type: 'RECEIVED_ROLE' as any,
        data: {
            name: 'special_workaround',
            permissions: ['create_post'],
        },
    });
}

function callsPostButtonClickedTranscription(state = false, action: any) {
    switch (action.type) {
    case CallsClickHandler:
        return action.handler || false;
    default:
        return state;
    }
}

function bots(state = null, action: any) {
    switch (action.type) {
    case BotsHandler:
        return action.bots;
    default:
        return state;
    }
}

function linkPolicy(state: LinkPolicy = PLAIN_TEXT_LINK_POLICY, action: any) {
    switch (action.type) {
    case SetLinkPolicyHandler:
        return action.linkPolicy ?? PLAIN_TEXT_LINK_POLICY;
    default:
        return state;
    }
}

function htmlArtifactsEnabled(state = false, action: any) {
    switch (action.type) {
    case 'SET_HTML_ARTIFACTS_ENABLED':
        return action.htmlArtifactsEnabled;
    default:
        return state;
    }
}

function scopedSessionsSupported(state: boolean | null = null, action: any) {
    switch (action.type) {
    case 'SET_SCOPED_SESSIONS_SUPPORTED':
        return action.scopedSessionsSupported;
    default:
        return state;
    }
}

// Null until GET /ai_bots has answered (config_changed / bots_invalidate refresh it).
function enableRoutines(state: boolean | null = null, action: any) {
    switch (action.type) {
    case 'SET_ENABLE_ROUTINES':
        return action.enableRoutines;
    default:
        return state;
    }
}

// The RHS's list view when no thread is open: the new-chat tab or the chat history. It lives here,
// not in the RHS body, because the header title (rendered by the host) shows the Back button and
// the tools button according to it. Showing a list view (showRHSList) also closes the open thread.
export type RHSTab = 'new' | 'threads';

export function rhsTab(state: RHSTab = 'new', action: any): RHSTab {
    switch (action.type) {
    case 'AI_RHS_SET_TAB':
        return action.tab === 'threads' ? 'threads' : 'new';
    default:
        return state;
    }
}

// The current user's AI threads (GET /ai_threads), shared by every view that lists them: the
// Agents sidebar, the chat name menus, Find agents and the RHS history. Only hooks/use_agent_threads
// fetches it; views read it through its selectors.
export const AIThreadsRequested = 'AI_THREADS_REQUESTED';
export const AIThreadsReceived = 'AI_THREADS_RECEIVED';
export const AIThreadsFailed = 'AI_THREADS_FAILED';
export const AIThreadTitleSet = 'AI_THREAD_TITLE_SET';

// An archive takes the chat out of the list at once; a failed archive puts it back.
export const AIThreadRemoved = 'AI_THREAD_REMOVED';

export interface AIThreadsState {

    // null until the first successful load.
    threads: AIThread[] | null;
    loading: boolean;
    error: boolean;

    // The latest request: the response of a superseded one is dropped.
    requestId: number;

    // Titles set while that request was in flight, which its response may predate.
    titles: Record<string, string>;
}

export const initialAIThreadsState: AIThreadsState = {
    threads: null,
    loading: false,
    error: false,
    requestId: 0,
    titles: {},
};

export function aiThreads(state: AIThreadsState = initialAIThreadsState, action: any): AIThreadsState {
    switch (action.type) {
    case AIThreadsRequested:
        return {...state, loading: true, requestId: action.requestId, titles: {}};
    case AIThreadsReceived:
        if (action.requestId !== state.requestId) {
            return state;
        }
        return {
            ...state,
            threads: (Array.isArray(action.threads) ? action.threads as AIThread[] : []).map((t) => (t.id in state.titles ? {...t, title: state.titles[t.id]} : t)),
            loading: false,
            error: false,
            titles: {},
        };
    case AIThreadsFailed:
        if (action.requestId !== state.requestId) {
            return state;
        }
        return {...state, loading: false, error: true, titles: {}};
    case AIThreadTitleSet:
        return {
            ...state,
            threads: state.threads?.map((t) => (t.id === action.conversationId ? {...t, title: action.title} : t)) ?? null,
            titles: state.loading ? {...state.titles, [action.conversationId]: action.title} : state.titles,
        };
    case AIThreadRemoved:
        return {...state, threads: state.threads?.filter((t) => t.id !== action.conversationId) ?? null};
    default:
        return state;
    }
}

export function selectedPostId(state = '', action: any) {
    switch (action.type) {
    case 'SELECT_AI_POST':
        return action.postId;
    case 'AI_RHS_SET_TAB':
        return '';
    default:
        return state;
    }
}

function skills(state: Skill[] | null = null, action: any) {
    switch (action.type) {
    case SkillsHandler:
        return action.skills;
    default:
        return state;
    }
}

function pinnedSkillIds(state: string[] | null = null, action: any) {
    switch (action.type) {
    case PinnedSkillIdsHandler:
        return action.pinnedSkillIds;
    default:
        return state;
    }
}

function showSkillsModal(state = false, action: any) {
    switch (action.type) {
    case ShowSkillsModalHandler:
        return action.show;
    default:
        return state;
    }
}

export function fetchSkills() {
    return async (dispatch: Dispatch) => {
        try {
            const list = await fetchSkillsAPI();
            dispatch({type: SkillsHandler, skills: list});
        } catch (e) {
            console.error('Failed to fetch skills:', e); // eslint-disable-line no-console
        }
    };
}

export function fetchPinnedSkillIds() {
    return async (dispatch: Dispatch) => {
        try {
            const ids = await getSkillPins();
            dispatch({type: PinnedSkillIdsHandler, pinnedSkillIds: ids});
        } catch (e) {
            console.error('Failed to fetch pinned skill IDs:', e); // eslint-disable-line no-console
        }
    };
}
