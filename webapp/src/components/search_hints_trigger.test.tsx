// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen} from '@testing-library/react';

import SearchHints from './search_hints';

jest.mock('react-intl', () => ({
    ...jest.requireActual('react-intl'),
    FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
}));

jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
}));

jest.mock('@/client', () => ({
    getProfilePictureUrl: jest.fn(() => ''),
}));

jest.mock('@/bots', () => {
    const bot = {id: 'bot1', username: 'matty', displayName: 'Matty', lastIconUpdate: 0};
    return {
        useBotlist: () => ({bots: [bot], activeBot: bot, setActiveBot: jest.fn()}),
    };
});

// Goes through the real BotDropdown and DotMenu, which hand the trigger its open state as `$isActive`.
describe('SearchHints agent selector trigger', () => {
    test('reports itself as expanded once the menu is opened', () => {
        render(<SearchHints/>);

        const trigger = screen.getByRole('button', {name: 'Matty'});
        expect(trigger.getAttribute('aria-expanded')).toBe('false');

        fireEvent.click(trigger);

        // The open menu hides the trigger from the accessibility tree, so check the same element.
        expect(trigger.getAttribute('aria-expanded')).toBe('true');
    });
});
