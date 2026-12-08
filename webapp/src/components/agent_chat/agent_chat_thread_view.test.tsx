// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useContext} from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {act, fireEvent, render, screen} from '@testing-library/react';

import {AgentChatSurfaceContext} from './agent_chat_surface_context';
import AgentChatThreadView from './agent_chat_thread_view';
import {clearGeneratingPosts, recordPostUpdate} from './use_thread_generating';

const mockGetProfilesByIds = jest.fn();
const mockDoStopGenerating = jest.fn();
jest.mock('@/client', () => ({
    getProfilesByIds: (ids: string[]) => mockGetProfilesByIds(ids),
    doStopGenerating: (id: string) => mockDoStopGenerating(id),
}));

const mockThreadViewerProps = jest.fn();
jest.mock('@/mm_webapp', () => {
    const ReactActual = jest.requireActual<typeof import('react')>('react');
    return {
        ThreadViewer: (props: Record<string, unknown>) => {
            mockThreadViewerProps(props);
            const surface = useContext(AgentChatSurfaceContext);
            const onStop = props.onStop as (() => void) | undefined;
            return ReactActual.createElement('div', {'data-testid': 'thread-viewer', 'data-composer-stop': String(Boolean(surface.composerStop))},
                ReactActual.createElement('div', {'data-testid': 'comment-create'},
                    ReactActual.createElement('textarea', {'data-testid': 'textbox'})),
                onStop ? ReactActual.createElement('button', {'data-testid': 'host-stop', onClick: onStop}, 'stop') : ReactActual.createElement('button', {'data-testid': 'host-send'}, 'send'));
        },
    };
});

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}, values?: Record<string, string>) => (
            defaultMessage.replace(/\{(\w+)\}/g, (_m, k) => values?.[k] ?? '')
        ),
    };
    return {...actual, useIntl: () => intl};
});

const baseState = {
    entities: {
        users: {
            currentUserId: 'me',
            profiles: {
                me: {id: 'me', is_bot: false},
                bot1: {id: 'bot1', is_bot: true},
            },
        },
        posts: {
            posts: {
                root1: {id: 'root1', channel_id: 'ch1', user_id: 'me', root_id: ''},
                reply1: {id: 'reply1', channel_id: 'ch1', user_id: 'bot1', root_id: 'root1', props: {llm_requester_user_id: 'me'}},
            },
            postsInThread: {root1: ['reply1']},
        },
    },
};

const store = createStore(() => baseState);

const emitUpdate = (postId: string, control: string) => {
    recordPostUpdate(baseState as any, {data: {post_id: postId, control}} as any);
};

const renderView = (props: Partial<React.ComponentProps<typeof AgentChatThreadView>> = {}) => render(
    <Provider store={store}>
        <AgentChatThreadView
            rootId='root1'
            agentName='Matty'
            layout='panel'
            isThreadView={false}
            testId='thread-pane'
            {...props}
        />
    </Provider>,
);

describe('AgentChatThreadView', () => {
    const originalWebappUtils = window.WebappUtils;

    beforeEach(() => {
        jest.clearAllMocks();
        clearGeneratingPosts();
        mockDoStopGenerating.mockResolvedValue({});
        window.WebappUtils = {editor: {supportsAgentComposerStop: true}} as any;
    });

    afterEach(() => {
        window.WebappUtils = originalWebappUtils;
        clearGeneratingPosts();
    });

    const addScroller = (scrollTop: number) => {
        const pane = screen.getByTestId('thread-pane');
        const scroller = document.createElement('div');
        scroller.id = 'threadViewerScrollContainer';
        Object.defineProperty(scroller, 'scrollHeight', {configurable: true, value: 1000});
        Object.defineProperty(scroller, 'clientHeight', {configurable: true, value: 400});
        Object.defineProperty(scroller, 'scrollTop', {configurable: true, writable: true, value: scrollTop});
        scroller.scrollTo = jest.fn();
        pane.querySelector('[data-testid="thread-viewer"]')!.parentElement!.appendChild(scroller);
        return scroller;
    };

    test('blocks post-time permalink clicks inside the chat so they do not reload the page', () => {
        renderView();
        const pane = screen.getByTestId('thread-pane');
        const link = document.createElement('a');
        link.className = 'post__permalink';
        link.href = '/team/pl/post1';
        pane.querySelector('[data-testid="thread-viewer"]')!.appendChild(link);

        const event = new MouseEvent('click', {bubbles: true, cancelable: true});
        link.dispatchEvent(event);
        expect(event.defaultPrevented).toBe(true);
    });

    test('shows the jump-to-latest pill with responding state when scrolled up, scrolls on click, and hides at bottom', async () => {
        act(() => emitUpdate('reply1', 'start'));
        renderView();
        const scroller = addScroller(0);
        const pill = () => screen.getByTestId('jump-to-latest');

        await act(async () => {
            fireEvent.scroll(scroller);
        });
        expect(pill().getAttribute('data-visible')).toBe('true');
        expect(pill().querySelector('button')?.getAttribute('data-responding')).toBe('true');

        act(() => emitUpdate('reply1', 'end'));
        expect(pill().getAttribute('data-visible')).toBe('true');
        const button = screen.getByRole('button', {name: 'Scroll to the latest message'});
        expect(button.getAttribute('data-responding')).toBe('false');

        fireEvent.click(button);
        expect(scroller.scrollTo).toHaveBeenCalledWith({top: 1000, behavior: 'smooth'});

        scroller.scrollTop = 600;
        await act(async () => {
            fireEvent.scroll(scroller);
        });
        expect(pill().getAttribute('data-visible')).toBe('false');
    });

    test.each([
        {layout: 'page' as const, isThreadView: true, agentName: 'Matty', placeholder: 'Reply to Matty'},
        {layout: 'panel' as const, isThreadView: false, agentName: '', placeholder: 'Reply…'},
    ])('$layout: the host thread viewer renders the thread and its own reply composer', ({layout, isThreadView, agentName, placeholder}) => {
        renderView({layout, isThreadView, agentName});

        expect(screen.getByTestId('thread-pane').contains(screen.getByTestId('thread-viewer'))).toBe(true);
        expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({
            rootPostId: 'root1',
            isThreadView,
            inputPlaceholder: placeholder,
            agentMode: true,
        }));
    });

    test('loads the profiles of thread posters the store lacks, for the host composer\'s @mention list', async () => {
        mockGetProfilesByIds.mockResolvedValue([{id: 'bot1', username: 'matty'}]);
        const actions: Array<{type: string; data?: unknown}> = [];
        const threadStore = createStore((state: any = {
            entities: {
                users: {currentUserId: 'me', profiles: {me: {id: 'me'}}},
                posts: {posts: {root1: {id: 'root1', user_id: 'me'}, reply1: {id: 'reply1', user_id: 'bot1'}}, postsInThread: {root1: ['reply1']}},
            },
        }, action: {type: string; data?: unknown}) => {
            actions.push(action);
            return state;
        });
        render(
            <Provider store={threadStore}>
                <AgentChatThreadView
                    rootId='root1'
                    agentName='Matty'
                    layout='panel'
                    isThreadView={false}
                />
            </Provider>,
        );
        await act(async () => {
            await Promise.resolve();
        });
        expect(mockGetProfilesByIds).toHaveBeenCalledWith(['bot1']);
        expect(actions).toContainEqual({type: 'RECEIVED_PROFILES', data: [{id: 'bot1', username: 'matty'}]});
    });

    describe('host-owned stop generating', () => {
        test('exposes composerStop in context only while the host composer offers Stop', () => {
            const first = renderView();

            // Host supports it, but nothing is tracked as generating (e.g. just after a reload): the
            // post keeps its own Stop.
            expect(screen.getByTestId('thread-viewer').getAttribute('data-composer-stop')).toBe('false');

            act(() => emitUpdate('reply1', 'start'));
            expect(screen.getByTestId('thread-viewer').getAttribute('data-composer-stop')).toBe('true');
            first.unmount();

            // A host without the capability never hides the post's Stop.
            window.WebappUtils = {} as any;
            renderView();
            act(() => emitUpdate('reply1', 'start'));
            expect(screen.getByTestId('thread-viewer').getAttribute('data-composer-stop')).toBe('false');
        });

        test('passes onStop while generating and cancels once on click', async () => {
            renderView();
            expect(screen.getByTestId('host-send')).toBeTruthy();

            act(() => emitUpdate('reply1', 'start'));
            const stop = screen.getByTestId('host-stop');

            await act(async () => {
                fireEvent.click(stop);
            });

            expect(mockDoStopGenerating).toHaveBeenCalledTimes(1);
            expect(mockDoStopGenerating).toHaveBeenCalledWith('reply1');
            expect(screen.getByTestId('host-send')).toBeTruthy();
        });

        test('a regenerate of the same post gets a working onStop even if an earlier cancel fails late', async () => {
            let rejectFirst: (e: Error) => void = jest.fn();
            mockDoStopGenerating.mockReturnValueOnce(new Promise((_resolve, reject) => {
                rejectFirst = reject;
            }));

            renderView();
            act(() => emitUpdate('reply1', 'start'));
            await act(async () => {
                fireEvent.click(screen.getByTestId('host-stop'));
            });
            expect(mockDoStopGenerating).toHaveBeenCalledTimes(1);

            act(() => emitUpdate('reply1', 'cancel'));
            act(() => emitUpdate('reply1', 'start'));

            await act(async () => {
                fireEvent.click(screen.getByTestId('host-stop'));
            });
            expect(mockDoStopGenerating).toHaveBeenCalledTimes(2);

            await act(async () => {
                rejectFirst(new Error('late'));
            });
            expect(screen.queryByTestId('stop-generating-error')).toBeNull();
            expect(screen.queryByTestId('host-stop')).toBeNull();
        });

        test('a failed cancel restores onStop and shows an error', async () => {
            mockDoStopGenerating.mockRejectedValueOnce(new Error('boom'));
            renderView();

            act(() => emitUpdate('reply1', 'start'));
            await act(async () => {
                fireEvent.click(screen.getByTestId('host-stop'));
            });

            expect(screen.getByTestId('host-stop')).toBeTruthy();
            expect(screen.getByTestId('stop-generating-error')).toBeTruthy();
        });
    });
});
