// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen, waitFor} from '@testing-library/react';

import SkillsDropdown from './skills_dropdown';

const mockDispatch = jest.fn();
const mockRenderSkill = jest.fn();
let mockPluginState: {skills: Array<{id: string; name: string}>; pinnedSkillIds: string[] | null} = {skills: [], pinnedSkillIds: null};

jest.mock('react-redux', () => ({
    useSelector: (selector: (state: unknown) => unknown) => selector({[`plugins-${jest.requireActual('@/manifest').default.id}`]: mockPluginState}),
    useDispatch: () => mockDispatch,
}));

jest.mock('react-intl', () => {
    const ReactActual = jest.requireActual<typeof import('react')>('react');
    return {
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => ReactActual.createElement(ReactActual.Fragment, null, defaultMessage),
    };
});

jest.mock('@/bots', () => ({
    useBotlist: () => ({bots: [], activeBot: null, setActiveBot: jest.fn()}),
}));

jest.mock('@/client', () => ({
    renderSkill: (...args: unknown[]) => mockRenderSkill(...args),
}));

jest.mock('@/redux', () => ({
    fetchSkills: () => ({type: 'FETCH_SKILLS'}),
    fetchPinnedSkillIds: () => ({type: 'FETCH_PINNED_SKILL_IDS'}),
    ShowSkillsModalHandler: 'SHOW_SKILLS_MODAL',
}));

jest.mock('@/components/bot_selector', () => ({
    DropdownBotSelector: () => null,
}));

const renderDropdown = (updateText = jest.fn()) => render(
    <SkillsDropdown
        draft={{}}
        getSelectedText={() => ({start: 0, end: 0})}
        updateText={updateText}
        channelId='channel-id'
        isRHS={false}
    />,
);

describe('SkillsDropdown', () => {
    beforeEach(() => {
        mockPluginState = {skills: [{id: 'skill-id', name: 'Summary'}], pinnedSkillIds: null};
    });

    test.each([
        {name: 'pinned skills come first, in their list order', pinned: ['c', 'a'], expected: ['Alpha', 'Gamma', 'Beta']},
        {name: 'without pins the list order is kept', pinned: [], expected: ['Alpha', 'Beta', 'Gamma']},
        {name: 'before the pins load the list order is kept', pinned: null, expected: ['Alpha', 'Beta', 'Gamma']},
    ])('$name', ({pinned, expected}) => {
        mockPluginState = {skills: [{id: 'a', name: 'Alpha'}, {id: 'b', name: 'Beta'}, {id: 'c', name: 'Gamma'}], pinnedSkillIds: pinned};
        renderDropdown();

        const names = screen.getAllByRole('menuitem').map((item) => item.textContent).filter((text) => text !== 'Manage skills');
        expect(names).toEqual(expected);
    });

    test('menu items are focusable and insert the rendered skill', async () => {
        mockRenderSkill.mockResolvedValue({rendered: 'Summarize this channel'});
        const updateText = jest.fn();
        render(
            <SkillsDropdown
                draft={{}}
                getSelectedText={() => ({start: 0, end: 0})}
                updateText={updateText}
                channelId='channel-id'
                isRHS={false}
            />,
        );

        const item = screen.getByRole('menuitem', {name: 'Summary'});
        item.focus();
        expect(document.activeElement).toBe(item);

        fireEvent.click(item);
        await waitFor(() => expect(updateText).toHaveBeenCalledWith('Summarize this channel'));
    });

    test('renders disabled empty state and Manage skills action', () => {
        mockPluginState = {skills: [], pinnedSkillIds: []};
        mockDispatch.mockClear();
        renderDropdown();

        const emptyItem = screen.getByRole('menuitem', {name: 'No skills yet'}) as HTMLButtonElement;
        expect(emptyItem.disabled).toBe(true);

        fireEvent.click(screen.getByRole('menuitem', {name: 'Manage skills'}));
        expect(mockDispatch).toHaveBeenCalledWith({type: 'SHOW_SKILLS_MODAL', show: true});
    });
});
