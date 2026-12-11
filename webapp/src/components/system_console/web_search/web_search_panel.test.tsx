// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import WebSearchPanel, {WebSearchConfig} from './web_search_panel';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    return {
        ...actual,
        useIntl: () => ({
            formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
        }),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
    useLicenseLevelName: jest.fn(() => () => 'Enterprise'),
    requiredLevelFor: jest.fn(() => 2),
}));

const enabledConfig: WebSearchConfig = {
    enabled: true,
    provider: 'brave',
    brave: {apiKey: '', resultLimit: 5, apiURL: ''},
    searxng: {baseURL: '', resultLimit: 5},
    tinyfish: {apiKey: '', resultLimit: 5},
    domainDenylist: [],
};

describe('WebSearchPanel license gating', () => {
    const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};

    beforeEach(() => {
        useIsLicensedFor.mockReturnValue(true);
    });

    test('allows enabling at Enterprise', () => {
        const onChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={{...enabledConfig, enabled: false}}
                    onChange={onChange}
                />
            </IntlProvider>,
        );

        const trueRadio = screen.getAllByDisplayValue('true')[0] as HTMLInputElement;
        expect(trueRadio.disabled).toBe(false);
        fireEvent.click(trueRadio);
        expect(onChange).toHaveBeenCalledWith(expect.objectContaining({enabled: true}));
    });

    test('keeps current values visible and disables enabling below Enterprise', () => {
        useIsLicensedFor.mockReturnValue(false);
        const onChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={enabledConfig}
                    onChange={onChange}
                />
            </IntlProvider>,
        );

        expect(screen.getByText('Enable Web Search')).not.toBeNull();
        expect(screen.getByText('Enterprise')).not.toBeNull();
        const trueRadio = screen.getAllByDisplayValue('true')[0] as HTMLInputElement;
        expect(trueRadio.disabled).toBe(true);
        const falseRadio = screen.getAllByDisplayValue('false')[0] as HTMLInputElement;
        expect(falseRadio.disabled).toBe(false);
        fireEvent.click(falseRadio);
        expect(onChange).toHaveBeenCalledWith(expect.objectContaining({enabled: false}));
    });
});

describe('WebSearchPanel provider', () => {
    const unsupportedMessage = 'Google Custom Search is no longer supported. Choose another provider.';

    test.each([
        {provider: 'google', shown: true},
        {provider: 'brave', shown: false},
        {provider: 'searxng', shown: false},
        {provider: 'tinyfish', shown: false},
    ])('unsupported provider message for $provider shown: $shown', ({provider, shown}) => {
        render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={{...enabledConfig, provider}}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );

        expect(screen.queryByText(unsupportedMessage) !== null).toBe(shown);
    });
});

describe('WebSearchPanel TinyFish settings', () => {
    test('shows TinyFish key and limit only when TinyFish is selected', () => {
        const {rerender} = render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={enabledConfig}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );
        expect(screen.queryByText('TinyFish API Key')).toBeNull();

        rerender(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={{...enabledConfig, provider: 'tinyfish'}}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );
        expect(screen.getByText('TinyFish API Key')).not.toBeNull();
        expect(screen.getByText('TinyFish Result Limit')).not.toBeNull();
        expect(screen.queryByText('Brave API Key')).toBeNull();
    });

    test('edits write to the tinyfish section and keep the other providers', () => {
        const onChange = jest.fn();
        const value = {...enabledConfig, provider: 'tinyfish', tinyfish: {apiKey: 'old', resultLimit: 5}};
        const {container} = render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={value}
                    onChange={onChange}
                />
            </IntlProvider>,
        );

        const keyInput = container.querySelector('input[type="password"]') as HTMLInputElement;
        fireEvent.change(keyInput, {target: {value: 'tf-new-key'}});
        expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tinyfish: {apiKey: 'tf-new-key', resultLimit: 5},
            brave: enabledConfig.brave,
            searxng: enabledConfig.searxng,
        }));

        const limitInput = container.querySelector('input[type="number"]') as HTMLInputElement;
        fireEvent.change(limitInput, {target: {value: '8'}});
        expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tinyfish: {apiKey: 'old', resultLimit: 8},
        }));

        fireEvent.change(limitInput, {target: {value: '50'}});
        expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tinyfish: {apiKey: 'old', resultLimit: 10},
        }));

        fireEvent.change(limitInput, {target: {value: '0'}});
        expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tinyfish: {apiKey: 'old', resultLimit: 1},
        }));
    });

    test('shows the default limit for the zero-valued config the server sends', () => {
        const value = {...enabledConfig, provider: 'tinyfish', tinyfish: {apiKey: '', resultLimit: 0}};
        const {container} = render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={value}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );

        const limitInput = container.querySelector('input[type="number"]') as HTMLInputElement;
        expect(limitInput.value).toBe('5');
    });

    test('fills TinyFish defaults when a stored config predates the provider', () => {
        const legacy = {...enabledConfig, provider: 'tinyfish'} as Partial<WebSearchConfig>;
        delete legacy.tinyfish;
        const {container} = render(
            <IntlProvider locale='en'>
                <WebSearchPanel
                    value={legacy as WebSearchConfig}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );

        const limitInput = container.querySelector('input[type="number"]') as HTMLInputElement;
        expect(limitInput.value).toBe('5');
    });
});
