// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {act, renderHook} from '@testing-library/react';
import type {PreferenceType} from '@mattermost/types/preferences';

import {
    PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED,
    isAgentSidebarExpanded,
    useAgentSidebarExpanded,
} from './use_agent_sidebar_expanded';

const mockSavePreferences: jest.Mock<Promise<void>, unknown[]> = jest.fn(() => Promise.resolve());
jest.mock('@/client', () => ({
    savePreferences: (...args: unknown[]) => mockSavePreferences(...args),
}));

const makeStore = (initialPrefs: Record<string, PreferenceType> = {}, currentUserId = 'me') => createStore(
    (state: any, action: any) => {
        if (action.type === 'RECEIVED_PREFERENCES') {
            const next = {...state.entities.preferences.myPreferences};
            for (const pref of action.data as PreferenceType[]) {
                next[`${pref.category}--${pref.name}`] = pref;
            }
            return {
                ...state,
                entities: {
                    ...state.entities,
                    preferences: {myPreferences: next},
                },
            };
        }
        return state;
    },
    {
        entities: {
            users: {currentUserId},
            preferences: {myPreferences: initialPrefs},
        },
    } as any,
);

const wrapperFor = (store: ReturnType<typeof makeStore>) =>
    ({children}: {children: React.ReactNode}) => <Provider store={store}>{children}</Provider>;

beforeEach(() => {
    jest.clearAllMocks();
});

describe('useAgentSidebarExpanded', () => {
    test('defaults to collapsed when no previous preference is set', () => {
        const store = makeStore();
        const {result} = renderHook(() => useAgentSidebarExpanded(), {wrapper: wrapperFor(store)});

        expect(result.current.expandedBots).toEqual({});
        expect(isAgentSidebarExpanded(store.getState(), 'bot1')).toBe(false);
    });

    test.each([
        {value: 'true', expected: true},
        {value: 'false', expected: false},
    ])('reads saved preference value "$value"', ({value, expected}) => {
        const key = `${PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED}--bot1`;
        const store = makeStore({
            [key]: {user_id: 'me', category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED, name: 'bot1', value},
        });
        const {result} = renderHook(() => useAgentSidebarExpanded(), {wrapper: wrapperFor(store)});

        expect(Boolean(result.current.expandedBots.bot1)).toBe(expected);
        expect(isAgentSidebarExpanded(store.getState(), 'bot1')).toBe(expected);
    });

    test('persists expand and collapse and keeps multiple consumers in sync', () => {
        const store = makeStore();
        const wrapper = wrapperFor(store);
        const first = renderHook(() => useAgentSidebarExpanded(), {wrapper});
        const second = renderHook(() => useAgentSidebarExpanded(), {wrapper});

        act(() => first.result.current.setExpanded('bot1', true));
        expect(first.result.current.expandedBots.bot1).toBe(true);
        expect(second.result.current.expandedBots.bot1).toBe(true);
        expect(mockSavePreferences).toHaveBeenLastCalledWith('me', [{
            user_id: 'me',
            category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED,
            name: 'bot1',
            value: 'true',
        }]);

        act(() => second.result.current.setExpanded('bot1', false));
        expect(Boolean(first.result.current.expandedBots.bot1)).toBe(false);
        expect(Boolean(second.result.current.expandedBots.bot1)).toBe(false);
        expect(mockSavePreferences).toHaveBeenLastCalledWith('me', [{
            user_id: 'me',
            category: PREFERENCE_CATEGORY_AGENT_SIDEBAR_EXPANDED,
            name: 'bot1',
            value: 'false',
        }]);
    });

    test('ignores updates when currentUserId or botId is missing', () => {
        const store = makeStore({}, '');
        const {result} = renderHook(() => useAgentSidebarExpanded(), {wrapper: wrapperFor(store)});

        act(() => result.current.setExpanded('bot1', true));
        act(() => result.current.setExpanded('', true));
        expect(mockSavePreferences).not.toHaveBeenCalled();
    });
});
