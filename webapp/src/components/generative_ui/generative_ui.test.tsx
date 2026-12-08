// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen, within} from '@testing-library/react';
import {Provider} from 'react-redux';
import {IntlProvider} from 'react-intl';

import manifest from '@/manifest';

import {Annotation} from '../citations/types';
import PostText from '../post_text';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const real = actual.createIntl({locale: 'en', defaultLocale: 'en', onError: () => null});
    const intl = {
        formatMessage: (descriptor: {id?: string; defaultMessage: string}, values?: Record<string, string | number>) =>
            real.formatMessage({id: descriptor.id ?? descriptor.defaultMessage, ...descriptor}, values),
    };
    return {...actual, useIntl: () => intl};
});

jest.mock('../citations/citation_component', () => ({
    CitationComponent: () => <span data-testid='llm-citation'/>,
}));

const program = [
    'root = Stack([intro, stats, table, plan, link])',
    'intro = Text("Release is **on track**")',
    'stats = Stats([Stat("Open PRs", 6, "-3", "down"), Stat("Fixed", 41)])',
    'table = Table(["Service", "Status"], [["api", Tag("Healthy", "success")], ["search", Tag("Degraded", "warning")]])',
    'plan = Steps([Step("Code freeze", "done"), Step("Ship", "todo")])',
    'link = Link("Runbook", "https://example.com/runbook")',
].join('\n');

const message = `Two services need attention.\n\n\`\`\`openui-lang\n${program}\n\`\`\`\n\nLet me know if you want details.`;

const makeStore = (pluginState: Record<string, unknown>) => {
    const state = {
        entities: {
            general: {config: {SiteURL: 'http://localhost:8065'}},
            teams: {teams: {}},
            channels: {channels: {chan1: {id: 'chan1', team_id: 'team1', type: 'D'}}},
        },
        [`plugins-${manifest.id}`]: pluginState,
    };
    return {getState: () => state, subscribe: () => jest.fn(), dispatch: jest.fn()} as any;
};

const renderPost = (pluginState: Record<string, unknown>, allowGenerativeUI = true, annotations?: Annotation[], postMessage = message) => render(
    <Provider store={makeStore(pluginState)}>
        <IntlProvider locale='en'>
            <PostText
                message={postMessage}
                channelID='chan1'
                postID='post1'
                allowGenerativeUI={allowGenerativeUI}
                annotations={annotations}
            />
        </IntlProvider>
    </Provider>,
);

beforeAll(() => {
    (window as any).PostUtils = {
        formatText: (text: string) => text.replace(/!\[([^\]]*)\]\(([^)]+)\)/g, '<img src="$2" alt="$1">'),
        messageHtmlToComponent: (html: string) => <span>{html}</span>,
    };
});

describe('generative UI in agent posts', () => {
    it('renders an OpenUI Lang block as Mattermost components between the prose', () => {
        renderPost({});

        const block = screen.getByTestId('generative-ui-block');
        expect(screen.getByText('Two services need attention.')).toBeTruthy();
        expect(screen.getByText('Let me know if you want details.')).toBeTruthy();

        const table = within(block).getByRole('table');
        expect(within(table).getByRole('columnheader', {name: 'Service'})).toBeTruthy();
        expect(within(table).getByText('Degraded')).toBeTruthy();
        expect(within(block).getByText('Open PRs')).toBeTruthy();
        expect(within(block).getByText('41')).toBeTruthy();
        expect(within(block).getByText('Code freeze', {exact: false})).toBeTruthy();
        expect(within(block).queryByText('root = Stack', {exact: false})).toBeNull();
    });

    it.each([
        {name: 'plain text', linkPolicy: {kind: 'plain_text'}, clickable: false},
        {name: 'any domain', linkPolicy: {kind: 'any_domain'}, clickable: true},
        {name: 'allowlist containing the host', linkPolicy: {kind: 'allowlist', allowedDomains: [{host: 'example.com', wildcard: false}]}, clickable: true},
        {name: 'allowlist without the host', linkPolicy: {kind: 'allowlist', allowedDomains: [{host: 'other.com', wildcard: false}]}, clickable: false},
    ])('follows the $name link policy', ({linkPolicy, clickable}) => {
        renderPost({linkPolicy});
        if (clickable) {
            expect(screen.getByRole('link', {name: /Runbook/}).getAttribute('href')).toBe('https://example.com/runbook');
        } else {
            expect(screen.queryByRole('link', {name: /Runbook/})).toBeNull();
            expect(screen.getByText('Runbook (https://example.com/runbook)')).toBeTruthy();
        }
    });

    it('names each step status for screen readers and hides the decorative icon', () => {
        renderPost({});

        const [freeze, ship] = within(screen.getByTestId('generative-ui-block')).getAllByRole('listitem').filter((item) => item.textContent?.includes(':'));
        expect(freeze.textContent).toContain('Done: Code freeze');
        expect(ship.textContent).toContain('Not started: Ship');
        expect(freeze.querySelector('svg')?.closest('[aria-hidden="true"]')).not.toBeNull();
    });

    const citation = (endIndex: number): Annotation => ({type: 'url_citation', start_index: 0, end_index: endIndex, url: 'https://example.com/release', title: 'Release', index: 0});

    it.each([
        {name: 'inside the UI block', endIndex: message.indexOf('Release is **on track**') + 'Release is **on track**'.length},
        {name: 'right after its closing fence', endIndex: message.indexOf('```\n\nLet me know') + 3},
    ])('shows a citation that ends $name in the prose before the block', ({endIndex}) => {
        const {container} = renderPost({}, true, [citation(endIndex)]);

        const block = screen.getByTestId('generative-ui-block');
        expect(within(block).getByText('Release is **on track**')).toBeTruthy();
        expect(within(block).queryByTestId('llm-citation')).toBeNull();
        expect(screen.getByText('Let me know if you want details.')).toBeTruthy();
        expect(block.textContent).not.toContain('Let me know');
        expect(container.textContent).not.toContain('!!CITE');

        const [lead] = screen.getAllByTestId('posttext');
        expect(lead.textContent).toContain('Two services need attention.');
        expect(within(lead).getByTestId('llm-citation')).toBeTruthy();
    });

    it('keeps a citation in the prose it ends in', () => {
        renderPost({}, true, [citation(message.indexOf('want details.') + 'want details.'.length)]);

        const texts = screen.getAllByTestId('posttext');
        expect(within(texts[texts.length - 1]).getByTestId('llm-citation')).toBeTruthy();
        expect(within(texts[0]).queryByTestId('llm-citation')).toBeNull();
    });

    it('never renders images from generated Text, while post prose keeps them', () => {
        const withImages = 'See ![chart](https://example.com/prose.png)\n\n```openui-lang\nroot = Stack([t])\nt = Text("Pixel ![tracker](https://evil.example/p.png) here")\n```';
        renderPost({}, true, undefined, withImages); // eslint-disable-line no-undefined

        const block = screen.getByTestId('generative-ui-block');
        expect(block.textContent).toContain('Pixel tracker here');
        expect(block.innerHTML).not.toContain('evil.example');
        expect(screen.getAllByTestId('posttext')[0].textContent).toContain('<img src="https://example.com/prose.png"');
    });

    it('leaves the block as markdown when the post does not opt in', () => {
        renderPost({}, false);
        expect(screen.queryByTestId('generative-ui-block')).toBeNull();
        expect(screen.getByText(/```openui-lang/)).toBeTruthy();
    });
});
