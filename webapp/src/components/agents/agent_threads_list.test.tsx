// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen, waitFor, within} from '@testing-library/react';

import {IntlProvider} from 'react-intl';

import type {LLMBot} from '@/bots';
import type {AIThread} from '@/types/ai_thread';

import AgentThreadsList, {THREADS_PAGE_SIZE} from './agent_threads_list';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const real = actual.createIntl({locale: 'en', defaultLocale: 'en', onError: () => null});
    const intl = {
        formatMessage: (descriptor: {id?: string; defaultMessage: string}, values?: Record<string, string | number>) =>
            real.formatMessage({id: descriptor.id ?? descriptor.defaultMessage, ...descriptor}, values),
    };
    return {...actual, useIntl: () => intl};
});

jest.mock('@/client', () => ({
    getProfilePictureUrl: (id: string) => `/api/v4/users/${id}/image`,
}));

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => <>{children}</>,
}));

const bots = [
    {id: 'a', displayName: 'Alpha'},
    {id: 'b', displayName: 'Beta'},
] as LLMBot[];

const thread = (id: string, botId: string, title: string): AIThread => ({
    id,
    channel_id: `dm_${botId}`,
    bot_id: botId,
    root_post_id: `root_${id}`,
    title,
    turn_count: 1,
    update_at: 1,
});

const threadsByBot = {
    a: [thread('1', 'a', 'First chat'), thread('2', 'a', '   ')],
};

const manyThreads = (n: number) => Array.from({length: n}, (_, i) => thread(String(i + 1), 'a', `Chat ${i + 1}`));

const chatTitles = () => within(screen.getByRole('list', {name: 'Alpha chats'})).
    getAllByRole('button', {name: /^Chat \d+$/}).map((b) => b.textContent);

const renderList = (props: Partial<React.ComponentProps<typeof AgentThreadsList>> = {}) => renderListResult(props).handlers;

const renderListResult = (props: Partial<React.ComponentProps<typeof AgentThreadsList>> = {}) => {
    const handlers = {
        onSelectThread: jest.fn(),
        onNewChat: jest.fn(),
        onRetry: jest.fn(),
        startRename: jest.fn(),
        startArchive: jest.fn(),
    };
    const result = render(
        <IntlProvider
            locale='en'
            onError={() => null}
        >
            <AgentThreadsList
                bots={bots}
                threadsByBot={threadsByBot}
                loading={false}
                error={false}
                onSelectThread={handlers.onSelectThread}
                onNewChat={handlers.onNewChat}
                onRetry={handlers.onRetry}
                chatActions={{
                    startRename: handlers.startRename,
                    renameTarget: null,
                    submitRename: jest.fn(),
                    closeRename: jest.fn(),
                    startArchive: handlers.startArchive,
                    archiveTarget: null,
                    archiving: false,
                    archiveFailed: false,
                    confirmArchive: jest.fn(),
                    closeArchive: jest.fn(),
                }}
                {...props}
            />
        </IntlProvider>,
    );
    return {...result, handlers};
};

// Expands Alpha's chats after rendering when a test exercises the expanded chat list.
const expandAlpha = () => fireEvent.click(screen.getByRole('button', {name: 'Expand Alpha chats'}));

describe('AgentThreadsList', () => {
    test('agents with chats start collapsed by default and expand to show them', () => {
        renderList();
        expect(screen.queryByRole('list', {name: 'Alpha chats'})).toBeNull();
        expect(screen.getByRole('button', {name: 'Expand Alpha chats'}).getAttribute('aria-expanded')).toBe('false');

        expandAlpha();
        expect(screen.getByRole('button', {name: 'Collapse Alpha chats'}).getAttribute('aria-expanded')).toBe('true');
        const list = screen.getByRole('list', {name: 'Alpha chats'});
        const items = within(list).getAllByRole('button', {name: /^(First chat|New chat)$/});
        expect(items.map((b) => b.textContent)).toEqual(['First chat', 'New chat']);
        expect(screen.queryByRole('list', {name: 'Beta chats'})).toBeNull();
    });

    test.each([
        {name: 'with chats starts collapsed and has collapse/expand chevron and [+] button', botList: [bots[0]], hasChats: true},
        {name: 'without chats has [+] button, no chevron and no empty-state row', botList: [bots[1]], hasChats: false},
    ])('hostAgentRow: an agent $name', ({botList, hasChats}) => {
        const agent = botList[0];
        const h = renderList({bots: botList, hostAgentRow: true});

        // No section heading or agent row button (the host renders the agent DM row).
        expect(screen.queryByRole('heading', {name: 'Your agents'})).toBeNull();
        expect(screen.queryByRole('region', {name: 'Your agents'})).toBeNull();
        expect(screen.queryByRole('button', {name: new RegExp(`^${agent.displayName}$`)})).toBeNull();

        // [+] new-chat button is always present.
        fireEvent.click(screen.getByRole('button', {name: `New chat with ${agent.displayName}`}));
        expect(h.onNewChat).toHaveBeenCalledWith(agent.id);

        if (hasChats) {
            expect(screen.queryByRole('list', {name: `${agent.displayName} chats`})).toBeNull();
            fireEvent.click(screen.getByRole('button', {name: `Expand ${agent.displayName} chats`}));
            expect(screen.getByRole('list', {name: `${agent.displayName} chats`})).toBeTruthy();
            fireEvent.click(screen.getByRole('button', {name: 'First chat'}));
            expect(h.onSelectThread).toHaveBeenCalledWith(agent.id, 'root_1');
            fireEvent.click(screen.getByRole('button', {name: `Collapse ${agent.displayName} chats`}));
            expect(screen.queryByRole('list', {name: `${agent.displayName} chats`})).toBeNull();
        } else {
            expect(screen.queryByRole('button', {name: /^(Collapse|Expand) /})).toBeNull();
            expect(screen.queryByText('No chats yet')).toBeNull();
        }
    });

    test('hostAgentRow hides loading and error status while collapsed, and shows them when expanded', () => {
        const {rerender} = renderListResult({bots: [bots[0]], threadsByBot: {}, loading: true, hostAgentRow: true, expandedBots: {}});
        expect(screen.queryByRole('status')).toBeNull();

        rerender(
            <IntlProvider
                locale='en'
                onError={() => null}
            >
                <AgentThreadsList
                    bots={[bots[0]]}
                    threadsByBot={{}}
                    loading={true}
                    error={false}
                    onSelectThread={jest.fn()}
                    onNewChat={jest.fn()}
                    onRetry={jest.fn()}
                    chatActions={{
                        startRename: jest.fn(),
                        renameTarget: null,
                        submitRename: jest.fn(),
                        closeRename: jest.fn(),
                        startArchive: jest.fn(),
                        archiveTarget: null,
                        archiving: false,
                        archiveFailed: false,
                        confirmArchive: jest.fn(),
                        closeArchive: jest.fn(),
                    }}
                    expandedBots={{a: true}}
                    hostAgentRow={true}
                />
            </IntlProvider>,
        );
        expect(screen.getByRole('status').textContent).toContain('Loading');
    });

    test('respects controlled expandedBots and calls onSetExpanded on toggle', () => {
        const onSetExpanded = jest.fn();
        renderList({expandedBots: {a: true}, onSetExpanded});

        expect(screen.getByRole('list', {name: 'Alpha chats'})).toBeTruthy();
        fireEvent.click(screen.getByRole('button', {name: 'Collapse Alpha chats'}));
        expect(onSetExpanded).toHaveBeenCalledWith('a', false);
    });

    test('expands and collapses an agent group', () => {
        renderList();
        expect(screen.queryByRole('list', {name: 'Alpha chats'})).toBeNull();
        expandAlpha();
        expect(screen.getByRole('list', {name: 'Alpha chats'})).toBeTruthy();
        fireEvent.click(screen.getByRole('button', {name: 'Collapse Alpha chats'}));
        expect(screen.queryByRole('list', {name: 'Alpha chats'})).toBeNull();
    });

    test('only agents with threads have an expand/collapse chevron', () => {
        renderList();
        expect(screen.queryByRole('button', {name: /^(Expand|Collapse) Beta chats$/})).toBeNull();
        expect(screen.getByRole('button', {name: 'Expand Alpha chats'})).not.toBeNull();
    });

    const clickCases: Array<{name: string; act: () => void; expected: (h: ReturnType<typeof renderList>) => void}> = [
        {
            name: 'thread row opens that thread',
            act: () => {
                expandAlpha();
                fireEvent.click(screen.getByRole('button', {name: 'First chat'}));
            },
            expected: (h) => expect(h.onSelectThread).toHaveBeenCalledWith('a', 'root_1'),
        },
        {
            name: 'agent with threads opens its most recent thread',
            act: () => fireEvent.click(screen.getByRole('button', {name: /^Alpha$/})),
            expected: (h) => expect(h.onSelectThread).toHaveBeenCalledWith('a', 'root_1'),
        },
        {
            name: 'agent without threads opens new chat',
            act: () => fireEvent.click(screen.getByRole('button', {name: /^Beta$/})),
            expected: (h) => expect(h.onNewChat).toHaveBeenCalledWith('b'),
        },
        {
            name: '[+] starts a new chat',
            act: () => fireEvent.click(screen.getByRole('button', {name: 'New chat with Alpha'})),
            expected: (h) => expect(h.onNewChat).toHaveBeenCalledWith('a'),
        },
    ];
    test.each(clickCases)('$name', ({act: run, expected}) => {
        const handlers = renderList();
        run();
        expected(handlers);
    });

    test('highlights only the active thread', () => {
        renderList({activeBotId: 'a', activeRootId: 'root_1', expandedBots: {a: true}});
        expect(screen.getByRole('button', {name: 'First chat'}).getAttribute('aria-current')).toBe('true');
        expect(screen.getByRole('button', {name: 'New chat'}).getAttribute('aria-current')).toBeNull();
    });

    test('same root id under another agent is not highlighted', () => {
        renderList({activeBotId: 'b', activeRootId: 'root_1', expandedBots: {a: true}});
        expect(screen.getByRole('button', {name: 'First chat'}).getAttribute('aria-current')).toBeNull();
    });

    test('shows a visible error with retry', () => {
        const handlers = renderList({error: true, threadsByBot: {}});
        expect(screen.getByRole('alert').textContent).toContain('Couldn\'t load your chats.');
        fireEvent.click(screen.getByRole('button', {name: 'Try again'}));
        expect(handlers.onRetry).toHaveBeenCalledTimes(1);
    });

    test('shows a loading status', () => {
        renderList({loading: true, threadsByBot: {}});
        expect(screen.getByRole('status').textContent).toContain('Loading');
    });

    test('shows the agent avatar in the row', () => {
        renderList();
        const imgs = Array.from(document.querySelectorAll('img')).map((i) => i.getAttribute('src'));
        expect(imgs).toEqual(expect.arrayContaining(['/api/v4/users/a/image', '/api/v4/users/b/image']));
    });

    describe('thread limit and Show more / Show less', () => {
        const limitCases = [
            {count: 3, shown: 3, more: false},
            {count: THREADS_PAGE_SIZE, shown: THREADS_PAGE_SIZE, more: false},
            {count: THREADS_PAGE_SIZE + 1, shown: THREADS_PAGE_SIZE, more: true},
            {count: 25, shown: THREADS_PAGE_SIZE, more: true},
        ];
        test.each(limitCases)('$count threads shows $shown, Show more=$more', ({count, shown, more}) => {
            renderList({threadsByBot: {a: manyThreads(count)}});
            expandAlpha();
            expect(chatTitles()).toHaveLength(shown);
            expect(Boolean(screen.queryByRole('button', {name: 'Show more Alpha chats'}))).toBe(more);
        });

        test('Show more reveals every chat at once, then the button stays at the end of the list as Show less', () => {
            renderList({threadsByBot: {a: manyThreads(25)}});
            expandAlpha();
            expect(screen.getByRole('button', {name: 'Show more Alpha chats'}).textContent).toBe('Show more');
            fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
            expect(chatTitles()).toHaveLength(25);
            expect(screen.queryByRole('button', {name: 'Show more Alpha chats'})).toBeNull();

            const less = screen.getByRole('button', {name: 'Show less Alpha chats'});
            expect(less.textContent).toBe('Show less');

            // It is the last item of that agent's list.
            const list = document.getElementById('agent-threads-a') as HTMLElement;
            expect(list.lastElementChild?.contains(less)).toBe(true);
        });

        test('Show less folds the list back to one page and offers Show more again', async () => {
            renderList({threadsByBot: {a: manyThreads(25)}});
            expandAlpha();
            fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
            fireEvent.click(screen.getByRole('button', {name: 'Show less Alpha chats'}));

            // The extra rows fold away over the quick duration first, then the list drops them.
            expect(chatTitles()).toHaveLength(25);
            await waitFor(() => expect(chatTitles()).toHaveLength(THREADS_PAGE_SIZE));
            expect(screen.getByRole('button', {name: 'Show more Alpha chats'})).toBeTruthy();
            expect(screen.queryByRole('button', {name: 'Show less Alpha chats'})).toBeNull();
        });

        test('Show more right after Show less is not undone when the fold would have ended', () => {
            jest.useFakeTimers();
            try {
                renderList({threadsByBot: {a: manyThreads(25)}});
                expandAlpha();
                fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
                fireEvent.click(screen.getByRole('button', {name: 'Show less Alpha chats'}));

                // Collapsing and expanding mid-fold offers Show more again right away.
                fireEvent.click(screen.getByRole('button', {name: 'Collapse Alpha chats'}));
                expandAlpha();
                fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
                expect(chatTitles()).toHaveLength(25);

                act(() => {
                    jest.advanceTimersByTime(1000);
                });
                expect(chatTitles()).toHaveLength(25);
                expect(screen.getByRole('button', {name: 'Show less Alpha chats'})).toBeTruthy();
            } finally {
                jest.useRealTimers();
            }
        });

        test('Show less is immediate under reduced motion', () => {
            const original = window.matchMedia;
            window.matchMedia = ((query: string) => ({matches: query.includes('reduce'), media: query, addEventListener: jest.fn(), removeEventListener: jest.fn()})) as unknown as typeof window.matchMedia;
            try {
                renderList({threadsByBot: {a: manyThreads(25)}});
                expandAlpha();
                fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
                fireEvent.click(screen.getByRole('button', {name: 'Show less Alpha chats'}));
                expect(chatTitles()).toHaveLength(THREADS_PAGE_SIZE);
            } finally {
                window.matchMedia = original;
            }
        });

        test.each([
            {name: 'a short list that was never expanded', count: 3},
            {name: 'a list of exactly one page', count: THREADS_PAGE_SIZE},
        ])('$name has no Show less', ({count}) => {
            renderList({threadsByBot: {a: manyThreads(count)}});
            expandAlpha();
            expect(screen.queryByRole('button', {name: /Show (more|less) Alpha chats/})).toBeNull();
        });

        // The open chat is listed beyond the limit without the user having expanded anything.
        test('a pinned active chat does not make Show less appear', () => {
            renderList({threadsByBot: {a: manyThreads(THREADS_PAGE_SIZE + 4)}, activeBotId: 'a', activeRootId: `root_${THREADS_PAGE_SIZE + 4}`});
            expandAlpha();
            expect(chatTitles()).toHaveLength(THREADS_PAGE_SIZE + 1);
            expect(screen.queryByRole('button', {name: 'Show less Alpha chats'})).toBeNull();
        });

        test('the active thread beyond the limit stays visible, in order', () => {
            renderList({threadsByBot: {a: manyThreads(25)}, activeBotId: 'a', activeRootId: 'root_18'});
            expandAlpha();
            const titles = chatTitles();
            expect(titles).toHaveLength(THREADS_PAGE_SIZE + 1);
            expect(titles[THREADS_PAGE_SIZE]).toBe('Chat 18');
            expect(screen.getByRole('button', {name: 'Chat 18'}).getAttribute('aria-current')).toBe('true');
        });

        test('collapsing an agent resets its expansion', () => {
            renderList({threadsByBot: {a: manyThreads(25)}});
            expandAlpha();
            fireEvent.click(screen.getByRole('button', {name: 'Show more Alpha chats'}));
            fireEvent.click(screen.getByRole('button', {name: 'Collapse Alpha chats'}));
            expandAlpha();
            expect(chatTitles()).toHaveLength(THREADS_PAGE_SIZE);
        });
    });

    test('Rename chat starts the rename of that chat', async () => {
        const h = renderList();
        expandAlpha();
        fireEvent.click(screen.getByRole('button', {name: 'Actions for First chat'}));
        fireEvent.click(await screen.findByText('Rename chat'));

        expect(h.startRename).toHaveBeenCalledWith({conversationId: '1', title: 'First chat'});
    });

    test.each([
        {name: 'a titled chat', row: 'First chat', id: '1', title: 'First chat'},
        {name: 'a placeholder "New chat" row', row: 'New chat', id: '2', title: '   '},
    ])('Archive chat starts archiving $name', async ({row, id, title}) => {
        const h = renderList();
        expandAlpha();
        fireEvent.click(screen.getByRole('button', {name: `Actions for ${row}`}));
        fireEvent.click(await screen.findByText('Archive chat'));

        expect(h.startArchive).toHaveBeenCalledTimes(1);
        expect(h.startArchive.mock.calls[0][0]).toEqual({conversationId: id, title});

        // Not the open chat: nothing to leave.
        expect(h.startArchive.mock.calls[0][1]).toBeFalsy();
    });

    test('archiving the open chat lands on a new chat with its agent', async () => {
        const h = renderList({activeBotId: 'a', activeRootId: 'root_1'});
        expandAlpha();
        fireEvent.click(screen.getByRole('button', {name: 'Actions for First chat'}));
        fireEvent.click(await screen.findByText('Archive chat'));

        expect(h.startArchive).toHaveBeenCalledWith({conversationId: '1', title: 'First chat'}, expect.any(Function));
        h.startArchive.mock.calls[0][1]();
        expect(h.onNewChat).toHaveBeenCalledWith('a');
    });

    test('clicking a collapsed agent row opens it and expands its chats', () => {
        const h = renderList();
        expect(screen.getByRole('button', {name: 'Expand Alpha chats'})).not.toBeNull();

        fireEvent.click(screen.getByRole('button', {name: 'Alpha'}));
        expect(h.onSelectThread).toHaveBeenCalled();
        expect(screen.getByRole('button', {name: 'Collapse Alpha chats'})).not.toBeNull();
    });

    test.each([
        {name: 'a chat whose agent is answering', generating: ['root_1'], activeRootId: '', expected: 1},
        {name: 'the chat that is open too', generating: ['root_1'], activeRootId: 'root_1', expected: 1},
        {name: 'a chat that is idle does not', generating: [], activeRootId: '', expected: 0},
        {name: 'every answering chat', generating: ['root_1', 'root_2'], activeRootId: '', expected: 2},
    ])('generating indicator: $name', ({generating, activeRootId, expected}) => {
        renderList({generatingRoots: new Set(generating), activeBotId: 'a', activeRootId, expandedBots: {a: true}});

        expect(screen.queryAllByTestId('thread-generating')).toHaveLength(expected);
    });

    test.each([
        {name: 'a chat with replies the user has not read', unread: ['root_1'], generating: [], expectedUnread: 1, expectedGenerating: 0},
        {name: 'a chat that is answering shows the wave, not the dot', unread: ['root_1'], generating: ['root_1'], expectedUnread: 0, expectedGenerating: 1},
        {name: 'no unread chats', unread: [], generating: [], expectedUnread: 0, expectedGenerating: 0},
    ])('unread indicator: $name', ({unread, generating, expectedUnread, expectedGenerating}) => {
        renderList({unreadRoots: new Set(unread), generatingRoots: new Set(generating), activeBotId: 'a', activeRootId: '', expandedBots: {a: true}});

        expect(screen.queryAllByTestId('thread-unread')).toHaveLength(expectedUnread);
        expect(screen.queryAllByTestId('thread-generating')).toHaveLength(expectedGenerating);
    });

    test('an unread chat is announced to screen readers', () => {
        renderList({unreadRoots: new Set(['root_1']), activeBotId: 'a', activeRootId: '', expandedBots: {a: true}});

        expect(screen.getAllByText('The agent has replied')).toHaveLength(1);
    });
});
