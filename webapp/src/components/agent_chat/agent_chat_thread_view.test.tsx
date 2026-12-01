// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {act, fireEvent, render, screen} from '@testing-library/react';

import AgentChatThreadView from './agent_chat_thread_view';
import {AGENT_HIDDEN_COMPOSER_CONTROLS} from './host_composer_controls';

const mockGetProfilesByIds = jest.fn();
const mockDoStopGenerating = jest.fn();
jest.mock('@/client', () => ({
    getProfilesByIds: (ids: string[]) => mockGetProfilesByIds(ids),
    doStopGenerating: (id: string) => mockDoStopGenerating(id),
}));

jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children}: {children: React.ReactNode}) => children,
}));

const mockThreadViewerProps = jest.fn();
const mockHostKeyDown = jest.fn();
jest.mock('@/mm_webapp', () => {
    const ReactActual = jest.requireActual<typeof import('react')>('react');
    return {
        ThreadViewer: (props: Record<string, unknown>) => {
            mockThreadViewerProps(props);
            const renderSend = props.renderSendButton as (b: React.ReactNode) => React.ReactNode;
            const {AgentChatSurfaceContext} = jest.requireActual('./agent_chat_surface_context');
            const surface = ReactActual.useContext(AgentChatSurfaceContext) as {composerStop?: boolean};
            return ReactActual.createElement('div', {'data-testid': 'thread-viewer', 'data-composer-stop': String(Boolean(surface.composerStop))},
                ReactActual.createElement('div', {'data-testid': 'comment-create'},
                    ReactActual.createElement('textarea', {'data-testid': 'textbox', onKeyDown: mockHostKeyDown})),
                renderSend(ReactActual.createElement('button', {'data-testid': 'host-send'}, 'send')));
        },
    };
});

let mockGenerating = false;
let mockPostId = '';
jest.mock('./use_thread_generating', () => ({
    useIsThreadGenerating: () => mockGenerating,
    useThreadGeneratingPostId: () => mockPostId,
}));

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}, values?: Record<string, string>) => (
            defaultMessage.replace(/\{(\w+)\}/g, (_m, k) => values?.[k] ?? '')
        ),
    };
    return {...actual, useIntl: () => intl};
});

const store = createStore(() => ({entities: {users: {currentUserId: 'me'}}}));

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
    beforeEach(() => {
        jest.clearAllMocks();
        mockGenerating = false;
        mockPostId = '';
        mockDoStopGenerating.mockResolvedValue({});
    });

    // The host's scroll container does not exist in the mocked ThreadViewer: render one by hand.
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
    const pill = () => screen.getByTestId('jump-to-latest');

    test.each([
        {name: 'scrolled up while the agent answers', generating: true, scrollTop: 0, visible: 'true', responding: 'true'},
        {name: 'scrolled up with nothing generating', generating: false, scrollTop: 0, visible: 'true', responding: 'false'},
        {name: 'at the bottom while the agent answers', generating: true, scrollTop: 600, visible: 'false', responding: 'true'},
    ])('jump button: $name', async ({generating, scrollTop, visible, responding}) => {
        mockGenerating = generating;
        renderView();
        const scroller = addScroller(scrollTop);

        await act(async () => {
            fireEvent.scroll(scroller);
        });

        expect(pill().getAttribute('data-visible')).toBe(visible);
        expect(pill().querySelector('button')?.getAttribute('data-responding')).toBe(responding);
    });

    test('the jump button turns from the wave into a plain arrow when the reply finishes, scrolls down, and hides at the bottom', async () => {
        mockGenerating = true;
        const {rerender} = renderView();
        const scroller = addScroller(0);
        await act(async () => {
            fireEvent.scroll(scroller);
        });
        expect(pill().getAttribute('data-visible')).toBe('true');
        expect(pill().querySelector('button')?.getAttribute('data-responding')).toBe('true');

        // The reply finishes while the user is still scrolled up.
        mockGenerating = false;
        rerender(
            <Provider store={store}>
                <AgentChatThreadView
                    rootId='root1'
                    agentName='Matty'
                    layout='panel'
                    isThreadView={false}
                    testId='thread-pane'
                />
            </Provider>,
        );
        expect(pill().getAttribute('data-visible')).toBe('true');
        const button = screen.getByRole('button', {name: 'Scroll to the latest message'});
        expect(button.getAttribute('data-responding')).toBe('false');

        fireEvent.click(button);
        expect(scroller.scrollTo).toHaveBeenCalledWith({top: 1000, behavior: 'smooth'});

        // Back at the bottom: gone.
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
        expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({rootPostId: 'root1', isThreadView, inputPlaceholder: placeholder, agentMode: true, hiddenControls: AGENT_HIDDEN_COMPOSER_CONTROLS}));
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
    describe('stop generating', () => {
        const generatingNow = () => {
            mockGenerating = true;
            mockPostId = 'reply1';
        };

        test('passes agentMode and a renderSendButton to the host', () => {
            renderView();
            expect(mockThreadViewerProps).toHaveBeenLastCalledWith(expect.objectContaining({agentMode: true, renderSendButton: expect.any(Function)}));
        });

        test('idle: the host send button renders and Stop does not', () => {
            renderView();
            expect(screen.getByTestId('host-send')).toBeTruthy();
            expect(screen.queryByTestId('StopGeneratingButton')).toBeNull();
        });

        test('generating: Stop replaces send, and clicking it cancels the generating post and refocuses the textbox', async () => {
            generatingNow();
            renderView();
            expect(screen.queryByTestId('host-send')).toBeNull();
            const stop = screen.getByTestId('StopGeneratingButton');
            expect(stop.getAttribute('aria-label')).toBe('Stop generating');

            await act(async () => {
                fireEvent.click(stop);
                fireEvent.click(stop);
            });

            expect(mockDoStopGenerating).toHaveBeenCalledTimes(1);
            expect(mockDoStopGenerating).toHaveBeenCalledWith('reply1');
            expect(document.activeElement).toBe(screen.getByTestId('textbox'));

            // Optimistic: send is back before the cancel event arrives.
            expect(screen.getByTestId('host-send')).toBeTruthy();
        });

        test('a regenerate of the same post gets a working Stop, whatever became of the earlier cancel', async () => {
            generatingNow();
            let rejectFirst: (e: Error) => void = jest.fn();
            mockDoStopGenerating.mockReturnValueOnce(new Promise((_resolve, reject) => {
                rejectFirst = reject;
            }));
            const view = () => (
                <Provider store={store}>
                    <AgentChatThreadView
                        rootId='root1'
                        agentName='Matty'
                        layout='panel'
                        isThreadView={false}
                        testId='thread-pane'
                    />
                </Provider>
            );
            const {rerender} = render(view());
            await act(async () => {
                fireEvent.click(screen.getByTestId('StopGeneratingButton'));
            });
            expect(mockDoStopGenerating).toHaveBeenCalledTimes(1);

            // The run ends (cancel event) while the first request is still pending, then the same
            // post generates again.
            mockGenerating = false;
            mockPostId = '';
            rerender(view());
            generatingNow();
            rerender(view());

            await act(async () => {
                fireEvent.click(screen.getByTestId('StopGeneratingButton'));
            });
            expect(mockDoStopGenerating).toHaveBeenCalledTimes(2);

            // The old cancel failing late does not touch the new run.
            await act(async () => {
                rejectFirst(new Error('late'));
            });
            expect(screen.queryByTestId('stop-generating-error')).toBeNull();
            expect(screen.queryByTestId('StopGeneratingButton')).toBeNull();
        });

        test('a failed cancel restores Stop and shows an error', async () => {
            generatingNow();
            mockDoStopGenerating.mockRejectedValue(new Error('boom'));
            renderView();

            await act(async () => {
                fireEvent.click(screen.getByTestId('StopGeneratingButton'));
            });

            expect(screen.getByTestId('StopGeneratingButton')).toBeTruthy();
            expect(screen.getByTestId('stop-generating-error')).toBeTruthy();
        });

        test('generation ending brings send back', () => {
            generatingNow();
            const {rerender} = renderView();
            expect(screen.getByTestId('StopGeneratingButton')).toBeTruthy();

            mockGenerating = false;
            mockPostId = '';
            rerender(
                <Provider store={store}>
                    <AgentChatThreadView
                        rootId='root1'
                        agentName='Matty'
                        layout='panel'
                        isThreadView={false}
                        testId='thread-pane'
                    />
                </Provider>,
            );
            expect(screen.getByTestId('host-send')).toBeTruthy();
            expect(screen.queryByTestId('StopGeneratingButton')).toBeNull();
        });

        test('posts get their own Stop back once nothing generates (reload or reconnect mid-stream)', () => {
            generatingNow();
            const view = () => (
                <Provider store={store}>
                    <AgentChatThreadView
                        rootId='root1'
                        agentName='Matty'
                        layout='panel'
                        isThreadView={false}
                        testId='thread-pane'
                    />
                </Provider>
            );
            const {rerender} = render(view());
            expect(screen.getByTestId('thread-viewer').getAttribute('data-composer-stop')).toBe('true');

            mockGenerating = false;
            mockPostId = '';
            rerender(view());
            expect(screen.getByTestId('thread-viewer').getAttribute('data-composer-stop')).toBe('false');
        });

        test('Enter in the textbox is blocked from the host while generating, Shift+Enter is not', () => {
            generatingNow();
            renderView();
            const box = screen.getByTestId('textbox');

            fireEvent.keyDown(box, {key: 'Enter'});
            expect(mockHostKeyDown).not.toHaveBeenCalled();

            fireEvent.keyDown(box, {key: 'Enter', shiftKey: true});
            expect(mockHostKeyDown).toHaveBeenCalledTimes(1);
        });

        test('Enter reaches the host when idle', () => {
            renderView();
            fireEvent.keyDown(screen.getByTestId('textbox'), {key: 'Enter'});
            expect(mockHostKeyDown).toHaveBeenCalledTimes(1);
        });
    });
});
