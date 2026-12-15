// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {applyMiddleware, createStore, Middleware} from 'redux';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';

import {SkillsHandler, PinnedSkillIdsHandler, ShowSkillsModalHandler} from '@/redux';
import manifest from '@/manifest';
import {Skill} from '@/types';

import SkillsManagement, {PopoutSkillsManagement} from './skills_management';

jest.mock('@/mm_webapp', () => ({
    AdvancedTextEditor: null,
    CreatePost: null,
    isRHSCompatable: () => false,
    PostMessagePreview: null,
    Timestamp: null,
    ThreadViewer: null,
    DatePicker: null,
    MenuItem: null,
    MenuSeparator: null,
    useWebSocketClient: () => null,
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}, values?: Record<string, string>) => {
            return defaultMessage.replace(/\{(\w+)\}/g, (_m, k) => values?.[k] ?? '');
        },
    };
    return {
        ...actual,
        useIntl: () => intl,
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

jest.mock('@/license', () => ({
    ...jest.requireActual('@/license'),
    useIsLicensedFor: jest.fn(() => true),
}));

// @/client is the HTTP boundary. The fake keeps server-side state so the real
// redux thunks refetch and the UI reflects what the "server" holds.
let serverSkills: Skill[] = [];
let serverPins: string[] = [];
const mockGetSkills = jest.fn(async () => serverSkills.map((s) => ({...s})));
const mockGetSkillPins = jest.fn(async () => [...serverPins]);
const mockCreateSkill = jest.fn();
const mockUpdateSkill = jest.fn();
const mockDeleteSkill = jest.fn();
const mockSetSkillPin = jest.fn();
jest.mock('@/client', () => ({
    getSkills: () => mockGetSkills(),
    getSkillPins: () => mockGetSkillPins(),
    createSkill: (...a: unknown[]) => mockCreateSkill(...a),
    updateSkill: (...a: unknown[]) => mockUpdateSkill(...a),
    deleteSkill: (...a: unknown[]) => mockDeleteSkill(...a),
    setSkillPin: (...a: unknown[]) => mockSetSkillPin(...a),
}));

const ME = 'me';
const CONFIRM_TEXT = 'Are you sure you want to delete this skill? This action cannot be undone.';
const key = `plugins-${manifest.id}`;

function makeSkill(overrides: Partial<Skill>): Skill {
    return {
        id: 's',
        creator_id: ME,
        name: 'Skill',
        description: '',
        template: 'template',
        is_shared: false,
        created_at: 0,
        updated_at: 0,
        deleted_at: 0,
        ...overrides,
    };
}

const mine = makeSkill({id: 'mine', name: 'My Own Skill', description: 'Summarizes things', template: 'Summarize'});
const theirs = makeSkill({id: 'theirs', creator_id: 'other', name: 'Shared Admin Skill', description: 'Made by admin', template: 'Admin template', is_shared: true});

// The plugin reducer is registered by the host at runtime; mirror its
// handling of the real action types here.
const thunk: Middleware = (api) => (next) => (action: any) => (typeof action === 'function' ? action(api.dispatch, api.getState) : next(action));

function makeStore() {
    const initial = {
        [key]: {skills: null, pinnedSkillIds: null, showSkillsModal: false},
        entities: {users: {currentUserId: ME}},
    };
    const reducer = (state: any = initial, action: any) => {
        switch (action.type) {
        case SkillsHandler:
            return {...state, [key]: {...state[key], skills: action.skills}};
        case PinnedSkillIdsHandler:
            return {...state, [key]: {...state[key], pinnedSkillIds: action.pinnedSkillIds}};
        case ShowSkillsModalHandler:
            return {...state, [key]: {...state[key], showSkillsModal: action.show}};
        default:
            return state;
        }
    };
    return createStore(reducer, applyMiddleware(thunk));
}

async function renderOpen() {
    const store = makeStore();
    render(
        <Provider store={store}>
            <SkillsManagement/>
        </Provider>,
    );
    await act(async () => {
        store.dispatch({type: ShowSkillsModalHandler, show: true});
    });
    await screen.findByText(mine.name);
    return store;
}

const rowNames = () => screen.queryAllByRole('button', {name: /^Open skill /}).map((e) => e.getAttribute('aria-label'));

describe('SkillsManagement', () => {
    let consoleError: jest.SpyInstance;

    beforeEach(() => {
        serverSkills = [mine, theirs];
        serverPins = [];
        jest.clearAllMocks();
        consoleError = jest.spyOn(console, 'error').mockImplementation(jest.fn());
    });

    afterEach(() => {
        consoleError.mockRestore();
    });

    test.each([
        {name: 'renders the modal in a popout window', popout: true, shown: true},
        {name: 'renders nothing elsewhere, where the global copy renders it', popout: false, shown: false},
    ])('the root copy $name', async ({popout, shown}) => {
        window.WebappUtils = {popouts: {isPopoutWindow: () => popout}} as never;
        const store = makeStore();
        render(
            <Provider store={store}>
                <PopoutSkillsManagement/>
            </Provider>,
        );
        await act(async () => {
            store.dispatch({type: ShowSkillsModalHandler, show: true});
        });

        if (shown) {
            expect(await screen.findByText(mine.name)).not.toBeNull();
        } else {
            expect(screen.queryByText('All Skills')).toBeNull();
        }
        delete window.WebappUtils;
    });

    test('renders nothing until shown, then fetches and lists skills', async () => {
        const store = makeStore();
        render(
            <Provider store={store}>
                <SkillsManagement/>
            </Provider>,
        );
        expect(screen.queryByText('All Skills')).toBeNull();
        expect(mockGetSkills).not.toHaveBeenCalled();

        await act(async () => {
            store.dispatch({type: ShowSkillsModalHandler, show: true});
        });

        expect(await screen.findByText('My Own Skill')).not.toBeNull();
        expect(screen.getByText('Shared Admin Skill')).not.toBeNull();
        expect(screen.getByText('Summarizes things')).not.toBeNull();
        expect(mockGetSkills).toHaveBeenCalledTimes(1);
        expect(mockGetSkillPins).toHaveBeenCalledTimes(1);
    });

    test('tabs filter between all skills and the current user\'s skills', async () => {
        await renderOpen();
        expect(rowNames()).toHaveLength(2);

        fireEvent.click(screen.getByRole('tab', {name: 'Your Skills'}));
        expect(rowNames()).toEqual(['Open skill My Own Skill']);
        expect(screen.getByRole('tab', {name: 'Your Skills'}).getAttribute('aria-selected')).toBe('true');

        fireEvent.click(screen.getByRole('tab', {name: 'All Skills'}));
        expect(rowNames()).toHaveLength(2);
    });

    test.each([
        {query: 'own', expected: ['Open skill My Own Skill'], why: 'matches name case-insensitively'},
        {query: 'ADMIN', expected: ['Open skill Shared Admin Skill'], why: 'matches name or description'},
        {query: 'made by', expected: ['Open skill Shared Admin Skill'], why: 'matches description'},
        {query: 'zzz-nothing', expected: [], why: 'no match'},
    ])('search $why ($query)', async ({query, expected}) => {
        await renderOpen();
        fireEvent.change(screen.getByPlaceholderText('Search skills'), {target: {value: query}});
        expect(rowNames()).toEqual(expected);
        if (expected.length === 0) {
            expect(screen.getByText('No skills found')).not.toBeNull();
        }
    });

    test('unpinned skill shows Pin and pins', async () => {
        await renderOpen();
        const pin = screen.getAllByRole('button', {name: 'Pin skill'})[0];
        expect(pin.getAttribute('aria-pressed')).toBe('false');
        fireEvent.click(pin);
        await waitFor(() => expect(mockSetSkillPin).toHaveBeenCalledWith('mine', true));
        await waitFor(() => expect(mockGetSkillPins).toHaveBeenCalledTimes(2));
    });

    test('pinned skill shows Unpin and unpins', async () => {
        serverPins = ['mine'];
        await renderOpen();
        const unpin = await screen.findByRole('button', {name: 'Unpin skill'});
        expect(unpin.getAttribute('aria-pressed')).toBe('true');
        fireEvent.click(unpin);
        await waitFor(() => expect(mockSetSkillPin).toHaveBeenCalledWith('mine', false));
    });

    test('pin failure shows the error banner', async () => {
        mockSetSkillPin.mockRejectedValueOnce(new Error('boom'));
        await renderOpen();
        fireEvent.click(screen.getAllByRole('button', {name: 'Pin skill'})[0]);
        expect(await screen.findByText('Failed to update pin. Please try again.')).not.toBeNull();
    });

    test('create saves via API, refetches and returns to the list', async () => {
        mockCreateSkill.mockImplementation(async (data) => {
            serverSkills = [...serverSkills, makeSkill({id: 'new', ...data})];
        });
        await renderOpen();

        fireEvent.click(screen.getByRole('button', {name: 'Create new'}));
        expect(screen.getByText('New Skill')).not.toBeNull();
        expect(screen.queryByRole('tab', {name: 'All Skills'})).toBeNull();

        fireEvent.change(screen.getByPlaceholderText('Enter a title for your skill'), {target: {value: 'Brand New'}});
        fireEvent.change(screen.getByPlaceholderText('Enter the skill instructions'), {target: {value: 'Do it'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockCreateSkill).toHaveBeenCalledWith({
            name: 'Brand New',
            description: '',
            template: 'Do it',
            is_shared: false,
        }));
        expect(await screen.findByText('Brand New')).not.toBeNull();
        expect(screen.getByRole('tab', {name: 'All Skills'})).not.toBeNull();
    });

    test('create failure keeps the form open and shows the banner', async () => {
        mockCreateSkill.mockRejectedValueOnce(new Error('nope'));
        await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Create new'}));
        fireEvent.change(screen.getByPlaceholderText('Enter a title for your skill'), {target: {value: 'X'}});
        fireEvent.change(screen.getByPlaceholderText('Enter the skill instructions'), {target: {value: 'Y'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        expect(await screen.findByText('Failed to create skill. Please try again.')).not.toBeNull();
        expect(screen.getByPlaceholderText('Enter a title for your skill')).not.toBeNull();
    });

    test('edit opens the owner\'s skill, saves changes and returns to the list', async () => {
        mockUpdateSkill.mockImplementation(async (id, data) => {
            serverSkills = serverSkills.map((s) => (s.id === id ? {...s, ...data} : s));
        });
        await renderOpen();

        fireEvent.click(screen.getByRole('button', {name: 'Open skill My Own Skill'}));
        const title = screen.getByPlaceholderText('Enter a title for your skill') as HTMLInputElement;
        expect(title.value).toBe('My Own Skill');

        fireEvent.change(title, {target: {value: 'Renamed'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(mockUpdateSkill).toHaveBeenCalledWith('mine', expect.objectContaining({name: 'Renamed'})));
        expect(await screen.findByText('Renamed')).not.toBeNull();
        expect(screen.queryByText('My Own Skill')).toBeNull();
    });

    test('back from the form returns to the list without saving', async () => {
        await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Open skill My Own Skill'}));
        fireEvent.click(screen.getByRole('button', {name: 'Back to skills'}));
        expect(screen.getByRole('tab', {name: 'All Skills'})).not.toBeNull();
        expect(mockUpdateSkill).not.toHaveBeenCalled();
    });

    test('non-owner sees a read-only form with no save or delete', async () => {
        await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Open skill Shared Admin Skill'}));

        expect(screen.getByText('Admin template')).not.toBeNull();
        expect(screen.queryByPlaceholderText('Enter a title for your skill')).toBeNull();
        expect(screen.queryByRole('button', {name: 'Save'})).toBeNull();
        expect(screen.queryByRole('button', {name: 'Delete'})).toBeNull();
    });

    test('delete requires confirmation, then deletes and refetches', async () => {
        mockDeleteSkill.mockImplementation(async (id) => {
            serverSkills = serverSkills.filter((s) => s.id !== id);
        });
        await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Open skill My Own Skill'}));
        fireEvent.click(screen.getByRole('button', {name: 'Delete'}));

        expect(mockDeleteSkill).not.toHaveBeenCalled();
        expect(await screen.findByText(CONFIRM_TEXT)).not.toBeNull();

        // Cancel leaves the skill alone.
        fireEvent.click(screen.getByRole('button', {name: 'Cancel'}));
        expect(mockDeleteSkill).not.toHaveBeenCalled();
        await waitFor(() => expect(screen.queryByText(CONFIRM_TEXT)).toBeNull());

        fireEvent.click(screen.getByRole('button', {name: 'Delete'}));
        await screen.findByText(CONFIRM_TEXT);
        fireEvent.click(screen.getAllByRole('button', {name: 'Delete'}).pop()!);

        await waitFor(() => expect(mockDeleteSkill).toHaveBeenCalledWith('mine'));
        await waitFor(() => expect(screen.queryByText('My Own Skill')).toBeNull());
        expect(screen.getByText('Shared Admin Skill')).not.toBeNull();
    });

    test('delete failure shows the banner and closes the confirmation', async () => {
        mockDeleteSkill.mockRejectedValueOnce(new Error('fail'));
        await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Open skill My Own Skill'}));
        fireEvent.click(screen.getByRole('button', {name: 'Delete'}));
        await screen.findByText(CONFIRM_TEXT);
        fireEvent.click(screen.getAllByRole('button', {name: 'Delete'}).pop()!);

        expect(await screen.findByText('Failed to delete skill. Please try again.')).not.toBeNull();
        await waitFor(() => expect(screen.queryByText(CONFIRM_TEXT)).toBeNull());
    });

    test('closing the modal hides it and resets to the list view', async () => {
        const store = await renderOpen();
        fireEvent.click(screen.getByRole('button', {name: 'Open skill My Own Skill'}));
        fireEvent.click(screen.getByRole('button', {name: 'Close'}));
        expect((store.getState() as any)[key].showSkillsModal).toBe(false);
    });
});
