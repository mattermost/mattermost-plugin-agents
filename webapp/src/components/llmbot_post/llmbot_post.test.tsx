// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {IntlProvider} from 'react-intl';
import {useSelector} from 'react-redux';

import {doRegenerate, doStopGenerating} from '@/client';
import {invalidateConversation, useConversation} from '@/hooks/use_conversation';
import manifest from '@/manifest';
import {PluginWebSocketMessage} from '@/types';
import type {ConversationResponse, Turn} from '@/types/conversation';

import {ToolCallStatus} from '../tool_types';

import {AGENT_CHAT_SURFACE, AgentChatSurfaceContext} from '../agent_chat/agent_chat_surface_context';
import {clearGeneratingPosts, stopGeneratingPost} from '../agent_chat/use_thread_generating';

import {LLMBotPost, PostUpdateWebsocketMessage} from './llmbot_post';
import {advanceAnimation} from './test_support';
import {THINKING_DELAY_MS, THINKING_FADE_MS, THINKING_MIN_VISIBLE_MS} from './thinking_dots';
import {BACKLOG_DRAIN_MS, FLUSH_MAX_MS} from './use_smooth_text';

jest.mock('react-redux', () => ({
    useSelector: jest.fn(),
}));

jest.mock('react-intl', () => {
    const ReactLocal = jest.requireActual('react') as typeof React;

    return {
        IntlProvider: ({children}: {children: React.ReactNode}) => ReactLocal.createElement(ReactLocal.Fragment, null, children),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => ReactLocal.createElement(ReactLocal.Fragment, null, defaultMessage),
        useIntl: () => ({
            formatMessage: ({defaultMessage}: {defaultMessage: string}, values?: Record<string, unknown>) => {
                if (!values) {
                    return defaultMessage;
                }
                return defaultMessage.replace(/\{(\w+)\}/g, (match, key) => String(values[key] ?? match));
            },
        }),
    };
});

const mockSetPostViewing = jest.fn<Promise<void>, [string, boolean, boolean]>(() => Promise.resolve());
jest.mock('@/client', () => ({
    doPostbackSummary: jest.fn(),
    doRegenerate: jest.fn(() => Promise.resolve()),
    doStopGenerating: jest.fn(() => Promise.resolve()),
    doSetPostViewing: (postId: string, viewing: boolean, keepalive: boolean) => mockSetPostViewing(postId, viewing, keepalive),
}));

jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
}));

jest.mock('@/hooks', () => ({
    useSelectNotAIPost: () => jest.fn(),
}));

jest.mock('@/hooks/use_conversation', () => ({
    invalidateConversation: jest.fn(),
    useConversation: jest.fn(),
}));

jest.mock('@/mm_webapp', () => ({
    PostMessagePreview: null,
}));

const mockPostTextRender = jest.fn<void, [string]>();
jest.mock('../post_text', () => {
    const ReactLocal = jest.requireActual('react') as typeof React;

    return {
        __esModule: true,
        default: ({message}: {message: string}) => {
            mockPostTextRender(message);
            return ReactLocal.createElement('div', null, message);
        },
    };
});

const mockToolApprovalSet = jest.fn<null, [{approvalStage: string; canApprove: boolean}]>(() => null);
jest.mock('../tool_approval_set', () => ({
    __esModule: true,
    default: (props: {approvalStage: string; canApprove: boolean}) => mockToolApprovalSet(props),
}));

// The preview fetches the source post and profile on mount; stub it out so the
// source list can render without a client.
jest.mock('../post_preview', () => ({
    PostPreview: () => null,
}));

const mockUseSelector = useSelector as unknown as jest.Mock;
const mockUseConversation = useConversation as jest.Mock;

type PostUpdateHandler = (msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => void;

// Mattermost IDs are 26 characters of lowercase letters and digits.
const WELL_FORMED_ID = 'c7f2m9xq4v1b8n3k6t5w0hzjd2';

// The author of posts made with makePost; plugin props are only trusted on
// posts by a known agent bot.
const AGENT_BOT_USER_ID = 'bot_user_1';

function withAgentBots(state: Record<string, unknown>) {
    const pluginKey = 'plugins-' + manifest.id;
    return pluginKey in state ? state : {...state, [pluginKey]: {bots: [{id: AGENT_BOT_USER_ID}]}};
}

function makePost(message = '', props: Record<string, unknown> = {}) {
    return {
        id: 'post_1',
        user_id: AGENT_BOT_USER_ID,
        channel_id: 'channel_1',
        root_id: 'root_1',
        message,
        props: {
            conversation_id: WELL_FORMED_ID,
            ...props,
        },
    };
}

function makeTurn(overrides: Partial<Turn> = {}): Turn {
    return {
        id: 'turn_1',
        post_id: 'post_1',
        role: 'assistant',
        content: [],
        tokens_in: 0,
        tokens_out: 0,
        sequence: 1,
        ...overrides,
    };
}

function makeConversation(turns: Turn[], userId = 'user_1'): ConversationResponse {
    return {
        id: WELL_FORMED_ID,
        user_id: userId,
        bot_id: 'bot_1',
        channel_id: 'channel_1',
        root_post_id: 'root_1',
        title: '',
        operation: 'conversation',
        turns,
    };
}

function makeToolOnlyConversation(
    approvalState: NonNullable<Turn['approval_state']>,
    toolStatus: 'rejected' | 'pending',
    userId = 'user_1',
): ConversationResponse {
    const assistantTurn = makeTurn({
        post_id: 'post_1',
        approval_state: approvalState,
        content: [{
            type: 'tool_use',
            id: 'tc_1',
            name: 'mattermost__get_channel_info',
            status: toolStatus,
        }],
    });

    if (toolStatus !== 'rejected') {
        return makeConversation([assistantTurn], userId);
    }

    return makeConversation([
        assistantTurn,
        makeTurn({
            id: 'turn_2',
            post_id: null,
            role: 'tool_result',
            sequence: 2,
            content: [{
                type: 'tool_result',
                tool_use_id: 'tc_1',
                content: 'Tool call rejected by user',
            }],
        }),
    ], userId);
}

function renderPost(
    post = makePost(),
    websocketRegister?: (postID: string, listenerID: string, handler: PostUpdateHandler) => void,
) {
    return render(
        <IntlProvider locale='en'>
            <LLMBotPost
                post={post}
                websocketRegister={websocketRegister}
                websocketUnregister={jest.fn()}
            />
        </IntlProvider>,
    );
}

function postUpdateMessage(data: PostUpdateWebsocketMessage): PluginWebSocketMessage<PostUpdateWebsocketMessage> {
    return {data} as PluginWebSocketMessage<PostUpdateWebsocketMessage>;
}

// What the post shows outside its activity area and any folding ghost.
function mainAreaText(): string {
    const post = screen.getByTestId('llm-bot-post').cloneNode(true) as HTMLElement;
    post.querySelectorAll('[data-testid="llm-bot-tool-activity"], [data-testid="llm-bot-folding-text"]').forEach((node) => node.remove());
    return post.textContent ?? '';
}

// Post text without the collapsed row, whose label repeats the latest invocation.
function textWithoutActivityHeader(container: HTMLElement): string {
    const clone = container.cloneNode(true) as HTMLElement;
    clone.querySelectorAll('[data-testid="llm-bot-tool-activity-header"]').forEach((node) => node.remove());
    return clone.textContent ?? '';
}

function expandToolActivity() {
    act(() => {
        fireEvent.click(screen.getByTestId('llm-bot-tool-activity-header'));
    });
}

beforeEach(() => {
    mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
        entities: {
            channels: {
                channels: {
                    channel_1: {type: 'D'},
                },
            },
            posts: {
                posts: {},
            },
            users: {
                currentUserId: 'user_1',
            },
        },
    })));

    mockUseConversation.mockReturnValue({
        conversation: null,
        loading: false,
        error: null,
    });

    mockPostTextRender.mockClear();
});

describe('LLMBotPost streaming fallback rendering', () => {
    test('keeps streamed error text visible after stream end while refetch is pending', async () => {
        const errorText = 'Sorry! An error occurred while accessing the LLM.';
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        expect(screen.getByText('Working...')).toBeTruthy();
        expect(listener).toBeDefined();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: errorText}));
        });

        await expect(screen.findByText(errorText)).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
        });

        expect(screen.getByText(errorText)).toBeTruthy();
        expect(screen.queryByText('Working...')).toBeNull();
    });

    test('shows the answer once when the persisted turn lands before the end event', () => {
        const answer = 'Posting the release notes now.';
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'complete', content: [{type: 'text', text: answer}]}),
            ]),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: answer}));
        });

        // The end empties the conversation cache until the refetch lands.
        mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
        });

        expect(screen.getAllByText(answer)).toHaveLength(1);
    });

    test('renders updated post message when the streaming text websocket was missed', async () => {
        const errorText = 'Sorry! An error occurred while accessing the LLM.';
        const {rerender} = renderPost(makePost());

        expect(screen.getByText('Working...')).toBeTruthy();

        rerender(
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={makePost(errorText)}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>,
        );

        await waitFor(() => {
            expect(screen.getByText(errorText)).toBeTruthy();
        });
        expect(screen.queryByText('Working...')).toBeNull();
    });
});

describe('LLMBotPost viewing reports', () => {
    let hasFocus: jest.SpyInstance;

    beforeEach(() => {
        mockSetPostViewing.mockClear();
        hasFocus = jest.spyOn(document, 'hasFocus').mockReturnValue(true);
    });

    afterEach(() => {
        hasFocus.mockRestore();
    });

    function renderStreamingPost() {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });
        const view = renderPost(makePost(), websocketRegister);
        const send = (data: Omit<PostUpdateWebsocketMessage, 'post_id'>) => act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', ...data}));
        });
        return {...view, send};
    }

    const reports = () => mockSetPostViewing.mock.calls.map(([postId, viewing]) => ({postId, viewing}));

    test('a response streaming on screen is reported as viewed until it ends', () => {
        const {send, unmount} = renderStreamingPost();
        expect(reports()).toEqual([]);

        send({control: 'progress', progress_phase: 'checking_mcp', progress_seq: 1});
        expect(reports()).toEqual([{postId: 'post_1', viewing: true}]);

        send({control: 'start'});
        send({next: 'partial'});
        expect(reports()).toEqual([{postId: 'post_1', viewing: true}]);

        send({control: 'end'});
        expect(reports()).toEqual([{postId: 'post_1', viewing: true}, {postId: 'post_1', viewing: true}]);

        unmount();
        expect(reports()).toEqual([
            {postId: 'post_1', viewing: true},
            {postId: 'post_1', viewing: true},
            {postId: 'post_1', viewing: false},
        ]);
    });

    test('leaving the window mid-stream withdraws the report', () => {
        const {send, unmount} = renderStreamingPost();
        send({control: 'start'});
        send({next: 'partial'});

        hasFocus.mockReturnValue(false);
        act(() => {
            window.dispatchEvent(new Event('blur'));
        });

        expect(reports()).toEqual([{postId: 'post_1', viewing: true}, {postId: 'post_1', viewing: false}]);

        send({control: 'end'});
        unmount();
        expect(reports()).toHaveLength(2);
    });
});

describe('LLMBotPost setup progress', () => {
    test('advances phases in order and ignores regressions', () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'checking_mcp',
                progress_seq: 1,
            }));
        });
        expect(screen.getByText('Checking MCP connections and tools...')).toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'preparing_request',
                progress_seq: 3,
            }));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'loading_conversation',
                progress_seq: 2,
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
        });
        expect(screen.getByText('Preparing request...')).toBeTruthy();
        expect(screen.queryByText('Loading conversation context...')).toBeNull();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'connecting_provider',
                progress_seq: 4,
            }));
        });
        expect(screen.getByText('Connecting to provider...')).toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Hello'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'connecting_provider',
                progress_seq: 4,
            }));
        });
        expect(screen.getByText('Hello')).toBeTruthy();
        expect(screen.queryByText('Connecting to provider...')).toBeNull();
    });

    test('shows reasoning when start was missed and ignores a late start', () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'progress',
                progress_phase: 'connecting_provider',
                progress_seq: 4,
            }));
        });
        expect(screen.getByText('Connecting to provider...')).toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'reasoning_summary',
                reasoning: 'Reasoning before text',
            }));
        });
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Thinking');

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
        });
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Thinking');
        expect(screen.queryByText('Starting...')).toBeNull();
    });
});

describe('LLMBotPost tool activity area', () => {
    // A response that used a tool: the intermediate round's text folds into
    // the collapsed activity area, the anchor round stays the post message.
    function conversationWithToolRound() {
        return {
            id: WELL_FORMED_ID,
            user_id: 'user_1',
            bot_id: 'bot_1',
            channel_id: 'channel_1',
            root_post_id: 'root_1',
            title: '',
            operation: 'conversation',
            turns: [
                {
                    id: 'u1',
                    post_id: 'user_post',
                    role: 'user',
                    sequence: 1,
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [{type: 'text', text: 'look that up'}],
                },
                {
                    id: 'r1',
                    post_id: null,
                    role: 'assistant',
                    sequence: 2,
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [
                        {type: 'text', text: 'Let me look that up'},
                        {type: 'tool_use', id: 'tc_a', name: 'search_tools', status: 'auto_approved'},
                    ],
                },
                {
                    id: 'tr1',
                    post_id: null,
                    role: 'tool_result',
                    sequence: 3,
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [{type: 'tool_result', tool_use_id: 'tc_a', content: 'ok', status: 'success'}],
                },
                {
                    id: 'anchor',
                    post_id: 'post_1',
                    role: 'assistant',
                    sequence: 4,
                    approval_state: 'done',
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [{type: 'text', text: 'Here is the answer'}],
                },
            ],
        };
    }

    beforeEach(() => {
        mockUseConversation.mockReturnValue({
            conversation: conversationWithToolRound(),
            loading: false,
            error: null,
        });
    });

    test('hides intermediate text behind the collapsed activity row and keeps the answer visible', () => {
        renderPost();

        expect(screen.getByText('Here is the answer')).toBeTruthy();
        expect(screen.queryByText('Let me look that up')).toBeNull();
        expect(screen.getByTestId('llm-bot-tool-activity')).toBeTruthy();
    });

    test('reveals the intermediate round when the activity row is expanded', () => {
        renderPost();

        fireEvent.click(screen.getByTestId('llm-bot-tool-activity-header'));

        expect(screen.getByText('Let me look that up')).toBeTruthy();
        expect(screen.getByText('Here is the answer')).toBeTruthy();
    });

    test('folds the reasoning of the answer round into the activity area', () => {
        const conversation = conversationWithToolRound();
        conversation.turns[3] = {
            ...conversation.turns[3],
            content: [{type: 'thinking', text: 'Weighing the result'}, {type: 'text', text: 'Here is the answer'}],
        };
        mockUseConversation.mockReturnValue({conversation, loading: false, error: null});

        renderPost();

        expect(mainAreaText()).toContain('Here is the answer');
        expect(mainAreaText()).not.toContain('Thinking');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toMatch(/^Used /);

        expandToolActivity();
        expect(within(screen.getByTestId('llm-bot-tool-activity-rounds')).getByText('Thinking')).toBeTruthy();
    });
});

describe('LLMBotPost mid-stream text routing', () => {
    beforeEach(() => {
        jest.useFakeTimers();
    });

    afterEach(() => {
        jest.clearAllTimers();
        jest.useRealTimers();
    });

    function streamingPost() {
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        const send = listener!;
        return (data: Omit<PostUpdateWebsocketMessage, 'post_id'>) => act(() => {
            send(postUpdateMessage({post_id: 'post_1', ...data}));
        });
    }

    // ToolRunner re-emits a round's calls in the resolved phase once they ran; that closes the round.
    function resolvedToolCall(id: string, name: string) {
        return {
            control: 'tool_call',
            tool_call: JSON.stringify([{id, name, description: '', status: ToolCallStatus.Success}]),
            tool_call_phase: 'resolved' as const,
        };
    }

    function serverTool(...uses: Array<{id: string; query: string}>) {
        return {
            control: 'server_tool',
            server_tool: JSON.stringify(uses.map((use) => ({...use, tool: 'web_search', status: 'success'}))),
        };
    }

    test('streams the first round into the main area and folds it away when a tool call lands', () => {
        const send = streamingPost();
        send({control: 'start'});
        send({next: 'Let me look that up'});

        expect(screen.queryByTestId('llm-bot-tool-activity')).toBeNull();
        expect(mainAreaText()).toContain('Let me look that up');

        send(resolvedToolCall('tc_a', 'search_tools'));

        expect(screen.getByTestId('llm-bot-tool-activity')).toBeTruthy();
        expect(screen.getByTestId('llm-bot-folding-text').textContent).toBe('Let me look that up');

        advanceAnimation();
        expect(screen.queryByTestId('llm-bot-folding-text')).toBeNull();
        expect(mainAreaText()).not.toContain('Let me look that up');
    });

    test('streams the answer after a tool call into the main area as it arrives', () => {
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'search_tools'));

        send({next: 'Here is what'});
        expect(mainAreaText()).toContain('Here is what');

        send({next: 'Here is what I found'});
        expect(mainAreaText()).toContain('Here is what I found');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Search Tools');
    });

    test('folds narration away once the next tool call shows it was not the answer', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'other_user'), loading: false, error: null});
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'search_tools'));
        send({next: 'Now let me read the channel'});

        send({control: 'tool_call', tool_call: JSON.stringify([{id: 'tc_b', name: 'read_channel', description: '', status: ToolCallStatus.Pending}])});

        expect(screen.getByTestId('llm-bot-folding-text').textContent).toBe('Now let me read the channel');
        advanceAnimation();
        expect(mainAreaText()).not.toContain('Now let me read the channel');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Read Channel');
    });

    test('moves narration into the expanded stack without a fold', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'other_user'), loading: false, error: null});
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'search_tools'));
        expandToolActivity();
        send({next: 'Now let me read the channel'});

        send({control: 'tool_call', tool_call: JSON.stringify([{id: 'tc_b', name: 'read_channel', description: '', status: ToolCallStatus.Pending}])});

        expect(screen.queryByTestId('llm-bot-folding-text')).toBeNull();
        expect(within(screen.getByTestId('llm-bot-tool-activity-rounds')).getByText('Now let me read the channel')).toBeTruthy();
    });

    test('folds the first round away when a provider tool starts after it', () => {
        const send = streamingPost();
        send({control: 'start'});
        send({next: 'I will search the web'});
        send(serverTool({id: 'srv1', query: 'release notes'}));

        expect(screen.getByTestId('llm-bot-folding-text').textContent).toBe('I will search the web');
        advanceAnimation();
        expect(mainAreaText()).not.toContain('I will search the web');
    });

    // Gemini reports its search with the final chunk, after the answer it grounded.
    test('keeps the answer in the main area when its search is reported after it', () => {
        const send = streamingPost();
        send({control: 'start'});
        send({next: 'Norris won the race.'});
        send({
            control: 'server_tool',
            server_tool: JSON.stringify([{id: 'srv1', tool: 'web_search', status: 'success', query: 'latest f1 winner', retroactive: true}]),
        });
        send({control: 'end'});
        advanceAnimation();

        expect(screen.queryByTestId('llm-bot-folding-text')).toBeNull();
        expect(mainAreaText()).toContain('Norris won the race.');

        expandToolActivity();
        const stackText = screen.getByTestId('llm-bot-tool-activity-rounds').textContent ?? '';
        expect(stackText).toContain('Searched the web for "latest f1 winner"');
        expect(stackText).not.toContain('Norris won the race.');
    });

    test('keeps text after provider tools in the main area until another invocation follows', () => {
        const send = streamingPost();
        send({control: 'start'});
        send(serverTool({id: 'srv1', query: 'first'}));
        send({next: 'That found nothing.'});

        expect(mainAreaText()).toContain('That found nothing.');

        send(serverTool({id: 'srv1', query: 'first'}, {id: 'srv2', query: 'second'}));

        expect(screen.getByTestId('llm-bot-folding-text').textContent).toBe('That found nothing.');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Searched the web for "second"');
    });

    test('shows a reasoning block after a tool round on the activity line, not below it', () => {
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'search_tools'));
        send({control: 'reasoning_summary', reasoning: 'Weighing the result'});

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Thinking');
        expect(mainAreaText()).not.toContain('Thinking');

        send({control: 'reasoning_summary_done', reasoning: 'Weighing the result'});
        send({next: 'Here is the answer'});
        send({control: 'end'});

        expect(mainAreaText()).toContain('Here is the answer');
        expect(mainAreaText()).not.toContain('Thinking');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toMatch(/^Used /);
    });

    test('carries the setup status and the first tool on the same line', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'other_user'), loading: false, error: null});
        const send = streamingPost();
        send({control: 'progress', progress_phase: 'connecting_provider', progress_seq: 4});
        const header = screen.getByTestId('llm-bot-tool-activity-header');
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Connecting to provider...');

        send({control: 'start'});
        send({control: 'tool_call', tool_call: JSON.stringify([{id: 'tc_a', name: 'read_channel', description: '', status: ToolCallStatus.Pending}])});

        expect(screen.getByTestId('llm-bot-tool-activity-header')).toBe(header);
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Read Channel');
    });

    test('keeps a live pending call out of the activity line until the conversation shows who the requester is', () => {
        mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'read_channel'));
        send({control: 'tool_call', tool_call: JSON.stringify([{id: 'tc_b', name: 'create_post', description: '', status: ToolCallStatus.Pending}])});
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Read Channel');

        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'other_user'), loading: false, error: null});
        send({control: 'annotations', annotations: '[]'});

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Create Post');
    });

    test('keeps a call awaiting the requester out of the activity line while the conversation refetches', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        const send = streamingPost();
        send({control: 'start'});
        send(resolvedToolCall('tc_a', 'read_channel'));
        send({control: 'tool_call', tool_call: JSON.stringify([{id: 'tc_b', name: 'create_post', description: '', status: ToolCallStatus.Pending}])});
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Read Channel');

        mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
        send({control: 'end'});

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Read Channel');
    });

    test('leaves a response without tool calls streaming in the main area', () => {
        const send = streamingPost();
        send({control: 'start'});
        send({next: 'Here is'});
        send({next: 'Here is the answer'});

        expect(screen.queryByTestId('llm-bot-tool-activity')).toBeNull();
        expect(screen.queryByTestId('llm-bot-folding-text')).toBeNull();
        expect(screen.getByText('Here is the answer')).toBeTruthy();
    });
});

describe('LLMBotPost streaming re-renders', () => {
    function conversationWithPersistedAnswer() {
        return {
            id: WELL_FORMED_ID,
            user_id: 'user_1',
            bot_id: 'bot_1',
            channel_id: 'channel_1',
            root_post_id: 'root_1',
            title: '',
            operation: 'conversation',
            turns: [
                {
                    id: 'u1',
                    post_id: 'user_post',
                    role: 'user',
                    sequence: 1,
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [{type: 'text', text: 'hello'}],
                },
                {
                    id: 'anchor',
                    post_id: 'post_1',
                    role: 'assistant',
                    sequence: 2,
                    approval_state: 'done',
                    tokens_in: 0,
                    tokens_out: 0,
                    content: [{type: 'text', text: 'Persisted answer'}],
                },
            ],
        };
    }

    // Every chunk re-renders the post. Rounds that already finished have not
    // changed, so re-rendering their markdown on each chunk is wasted work on
    // the hottest path in the component.
    test('does not re-render a settled round for each streamed chunk', () => {
        mockUseConversation.mockReturnValue({
            conversation: conversationWithPersistedAnswer(),
            loading: false,
            error: null,
        });

        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        const settledRenders = () => mockPostTextRender.mock.calls.filter(([msg]) => msg === 'Persisted answer').length;

        const send = listener!;
        act(() => {
            send(postUpdateMessage({post_id: 'post_1', next: 'chunk one'}));
        });
        const afterFirstChunk = settledRenders();

        for (const next of ['chunk one two', 'chunk one two three', 'chunk one two three four']) {
            act(() => {
                send(postUpdateMessage({post_id: 'post_1', next}));
            });
        }

        expect(settledRenders()).toBe(afterFirstChunk);
        expect(screen.getByText('chunk one two three four')).toBeTruthy();
    });
});

describe('LLMBotPost rounds awaiting a decision', () => {
    function withRequesterProfile() {
        mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
            entities: {
                channels: {channels: {channel_1: {type: 'O'}}},
                general: {config: {}, license: {}},
                posts: {posts: {}},
                preferences: {myPreferences: {}},
                users: {currentUserId: 'user_1', profiles: {requester_1: {username: 'alice'}}},
            },
        })));
    }

    // A response stopped on a tool call: the anchor round holds the text asking to run it and the call.
    function conversationAwaitingApproval(userId = 'user_1', earlierTurns: Turn[] = []) {
        return makeConversation([
            makeTurn({id: 'u1', post_id: 'user_post', role: 'user', content: [{type: 'text', text: 'post that for me'}]}),
            ...earlierTurns,
            makeTurn({
                id: 'anchor',
                sequence: 3,
                approval_state: 'call',
                content: [
                    {type: 'text', text: 'I will post that'},
                    {type: 'tool_use', id: 'tc_a', name: 'create_post', status: 'pending'},
                ],
            }),
        ], userId);
    }

    test('keeps a round the requester must decide on out of the activity area', () => {
        mockUseConversation.mockReturnValue({conversation: conversationAwaitingApproval(), loading: false, error: null});

        renderPost();

        expect(screen.getByText('I will post that')).toBeTruthy();
        expect(screen.queryByTestId('llm-bot-tool-activity')).toBeNull();
    });

    test('folds the same round into the activity area for a viewer who owes no decision', () => {
        mockUseConversation.mockReturnValue({conversation: conversationAwaitingApproval('someone_else'), loading: false, error: null});

        renderPost();

        expect(screen.queryByText('I will post that')).toBeNull();
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Waiting for the requester to approve tool use');
    });

    test('does not summarize the activity row while a decision is pending', () => {
        mockUseConversation.mockReturnValue({
            conversation: conversationAwaitingApproval('user_1', [makeTurn({
                id: 'meta',
                post_id: null,
                sequence: 2,
                content: [{type: 'tool_use', id: 'tc_meta', name: 'search_tools', status: 'auto_approved'}],
            })]),
            loading: false,
            error: null,
        });

        renderPost();

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Search Tools');
        expect(screen.queryByText('Used 1 tool')).toBeNull();
    });

    test.each([
        {name: 'call stage', stage: 'call' as const, status: 'pending' as const},
        {name: 'result stage', stage: 'result' as const, status: 'success' as const},
    ])('tells an onlooker the requester owes a decision at the $name', ({stage, status}) => {
        const conversation = conversationAwaitingApproval('requester_1');
        const anchorTurn = conversation.turns[conversation.turns.length - 1];
        anchorTurn.approval_state = stage;
        anchorTurn.content = [{type: 'tool_use', id: 'tc_a', name: 'create_post', status}];
        mockUseConversation.mockReturnValue({conversation, loading: false, error: null});
        withRequesterProfile();

        renderPost();

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Waiting for @alice to approve tool use');
        expect(screen.getByTestId('llm-bot-activity-waiting')).toBeTruthy();
        expect(screen.queryByTestId('llm-bot-activity-spinner')).toBeNull();
    });

    test('tells an onlooker about a live pending call once the stream ends, and clears it when generation resumes', () => {
        jest.useFakeTimers();
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'u1', post_id: 'user_post', role: 'user', content: [{type: 'text', text: 'post that for me'}]}),
            ], 'requester_1'),
            loading: false,
            error: null,
        });
        withRequesterProfile();

        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'tool_call',
                tool_call: JSON.stringify([{id: 'tc_a', name: 'create_post', description: '', status: ToolCallStatus.Pending}]),
            }));
        });

        // The end invalidates the conversation; the live round must carry the state until the refetch lands.
        mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
        });

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Waiting for @alice to approve tool use');

        // Expanded, the waiting round's cards get its call stage, still without controls.
        mockToolApprovalSet.mockClear();
        expandToolActivity();
        expect(mockToolApprovalSet).toHaveBeenLastCalledWith(expect.objectContaining({approvalStage: 'call', canApprove: false}));

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
        });
        advanceAnimation();

        expect(screen.queryByText('Waiting for @alice to approve tool use')).toBeNull();
        jest.useRealTimers();
    });

    test('tells an onlooker the requester owes an answer to a question', () => {
        const conversation = conversationAwaitingApproval('requester_1');
        const anchorTurn = conversation.turns[conversation.turns.length - 1];
        anchorTurn.content = [{type: 'tool_use', id: 'tc_q', name: 'AskUserQuestion', status: 'pending', user_interaction: 'select'}];
        mockUseConversation.mockReturnValue({conversation, loading: false, error: null});
        withRequesterProfile();

        renderPost();

        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Waiting for an answer from @alice');
    });

    test('does not show the waiting line to the requester', () => {
        mockUseConversation.mockReturnValue({conversation: conversationAwaitingApproval(), loading: false, error: null});

        renderPost();

        expect(screen.queryByTestId('llm-bot-activity-waiting')).toBeNull();
    });

    // A pending tool_call can land over the websocket before the refetch persists the round.
    test('keeps a live pending tool call out of the activity area for the requester', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'u1', post_id: 'user_post', role: 'user', content: [{type: 'text', text: 'post that for me'}]}),
            ]),
            loading: false,
            error: null,
        });

        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'tool_call',
                tool_call: JSON.stringify([{id: 'tc_search', name: 'search_tools', description: '', status: ToolCallStatus.Success}]),
                tool_call_phase: 'resolved',
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'I will post that'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'tool_call',
                tool_call: JSON.stringify([{id: 'tc_a', name: 'create_post', description: '', status: ToolCallStatus.Pending}]),
            }));
        });

        expect(screen.getByText('I will post that')).toBeTruthy();
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Search Tools');
    });
});

describe('LLMBotPost server tool activity rendering', () => {
    test('renders provider tool activity from server_tool websocket events', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);
        expect(listener).toBeDefined();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'in_progress', query: 'release notes'},
                ]),
            }));
        });

        await expect(screen.findByText('Searched the web for "release notes"')).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'release notes'},
                    {id: 'srv2', tool: 'code_interpreter', status: 'success', sub_tool: 'bash', command: 'ls', output: 'file.txt'},
                ]),
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'All done.'}));
        });

        await waitFor(() => {
            expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Ran code in the provider sandbox');
        });
        expect(mainAreaText()).toContain('All done.');

        expandToolActivity();
        const stack = within(screen.getByTestId('llm-bot-tool-activity-rounds'));
        expect(stack.getByText('Searched the web for "release notes"')).toBeTruthy();
        expect(stack.getByText('Ran code in the provider sandbox')).toBeTruthy();
    });

    test('a fresh stream clears prior server tool activity', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_fetch', status: 'success', url: 'https://example.com/doc'},
                ]),
            }));
        });

        await expect(screen.findByText('Fetched example.com')).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
        });

        await waitFor(() => {
            expect(screen.queryByText('Fetched example.com')).toBeNull();
        });
    });

    test('ignores a non-array server_tool payload instead of crashing', () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: 'null',
            }));
        });

        expect(screen.getByText('Error parsing server tool data')).toBeTruthy();
    });
});

describe('LLMBotPost live activity ordering', () => {
    // RoundView renders activity above text, so activity after text starts a new
    // round. Otherwise narration between two sandbox runs collapses above both.
    // `next` payloads are cumulative: the server only resets its message
    // builder at resolved tool_call boundaries, never at activity boundaries.
    test('narration between two sandbox runs renders in arrival order', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        const {container} = renderPost(makePost(), websocketRegister);
        expect(listener).toBeDefined();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: "I'll write the script."}));
        });
        await expect(screen.findByText("I'll write the script.")).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'first'},
                ]),
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: "I'll write the script.That found nothing. Retrying."}));
        });
        await expect(screen.findByText('That found nothing. Retrying.')).resolves.toBeTruthy();
        expandToolActivity();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'first'},
                    {id: 'srv2', tool: 'web_search', status: 'success', query: 'second'},
                ]),
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: "I'll write the script.That found nothing. Retrying.Done."}));
        });
        await expect(screen.findByText('Done.')).resolves.toBeTruthy();

        // Assert real DOM order, not just presence — the bug was purely ordering.
        const rendered = textWithoutActivityHeader(container);
        const positions = [
            "I'll write the script.",
            'Searched the web for "first"',
            'That found nothing. Retrying.',
            'Searched the web for "second"',
            'Done.',
        ].map((needle) => rendered.indexOf(needle));

        expect(positions.every((pos) => pos >= 0)).toBe(true);
        expect(positions).toEqual([...positions].sort((a, b) => a - b));
    });

    test('splitting does not duplicate the text it closed a round on', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        const {container} = renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Only once.'}));
        });
        await expect(screen.findByText('Only once.')).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'q'},
                ]),
            }));
        });
        await expect(screen.findByText('Searched the web for "q"')).resolves.toBeTruthy();
        expandToolActivity();

        expect(screen.getAllByText('Only once.')).toHaveLength(1);
        expect((container.textContent ?? '').split('Only once.').length - 1).toBe(1);

        // The next cumulative payload still carries the frozen text; only the
        // remainder may render or the frozen round's text shows twice.
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Only once.And the rest.'}));
        });
        await expect(screen.findByText('And the rest.')).resolves.toBeTruthy();
        expect((container.textContent ?? '').split('Only once.').length - 1).toBe(1);
    });

    test('activity before any text keeps a single round', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        const {container} = renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'q'},
                ]),
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Here you go.'}));
        });

        await expect(screen.findByText('Here you go.')).resolves.toBeTruthy();

        const rendered = container.textContent ?? '';
        expect(rendered.indexOf('Searched the web for "q"')).toBeLessThan(rendered.indexOf('Here you go.'));
    });

    test('reasoning that follows provider activity joins the activity line as a new round', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'first'},
                ]),
            }));
        });
        await expect(screen.findByText('Searched the web for "first"')).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'reasoning_summary',
                reasoning: 'Considering the result',
            }));
        });
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Thinking');
        expect(mainAreaText()).not.toContain('Thinking');

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Final answer.'}));
        });
        await expect(screen.findByText('Final answer.')).resolves.toBeTruthy();
        expect(mainAreaText()).toContain('Final answer.');
        expect(mainAreaText()).not.toContain('Thinking');

        expandToolActivity();
        const stackText = screen.getByTestId('llm-bot-tool-activity-rounds').textContent ?? '';
        expect(stackText.indexOf('Searched the web for "first"')).toBeLessThan(stackText.indexOf('Thinking'));
        expect(stackText).not.toContain('Final answer.');
    });

    // Matches splitTurnIntoRounds: a thinking block after text starts a new
    // round even with no activity in between, so live and persisted rendering
    // agree and the refetch does not reflow the post.
    test('reasoning that follows text starts a new live round', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        const {container} = renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Intro.'}));
        });
        await expect(screen.findByText('Intro.')).resolves.toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'reasoning_summary',
                reasoning: 'Weighing the options',
            }));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Intro.Answer.'}));
        });
        await expect(screen.findByText('Answer.')).resolves.toBeTruthy();

        // While live, the reasoning rides the status line and the text stays put.
        expect(screen.getByTestId('llm-bot-tool-activity-current').textContent).toBe('Thinking');
        expect(mainAreaText()).toContain('Intro.');

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
        });
        expect(screen.queryByTestId('llm-bot-tool-activity')).toBeNull();

        const rendered = container.textContent ?? '';
        expect(rendered.indexOf('Intro.')).toBeLessThan(rendered.indexOf('Thinking'));
        expect(rendered.indexOf('Thinking')).toBeLessThan(rendered.indexOf('Answer.'));
        expect(rendered.split('Intro.').length - 1).toBe(1);
    });

    // Snapshots are cumulative and invocations update in place, so a status
    // change must reach an invocation already frozen into an earlier round or
    // its spinner sticks until the refetch.
    test('a status update reaches an invocation frozen into an earlier round', async () => {
        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'in_progress'},
                ]),
            }));
        });
        await expect(screen.findByText('Searched the web')).resolves.toBeTruthy();

        // Reasoning after activity freezes srv1 into a completed live round.
        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'reasoning_summary',
                reasoning: 'Looking at the results',
            }));
        });

        act(() => {
            listener?.(postUpdateMessage({
                post_id: 'post_1',
                control: 'server_tool',
                server_tool: JSON.stringify([
                    {id: 'srv1', tool: 'web_search', status: 'success', query: 'release notes'},
                    {id: 'srv2', tool: 'code_interpreter', status: 'in_progress'},
                ]),
            }));
        });

        // The frozen round's card must pick up the completed query/status.
        expandToolActivity();
        const stack = within(screen.getByTestId('llm-bot-tool-activity-rounds'));
        await expect(stack.findByText('Searched the web for "release notes"')).resolves.toBeTruthy();
        expect(stack.queryByText('Searched the web')).toBeNull();
        expect(stack.getByText('Ran code in the provider sandbox')).toBeTruthy();
    });
});

describe('LLMBotPost remount of empty-message tool-only posts', () => {
    test.each([
        {
            name: 'rejected tool_use',
            approvalState: 'done' as const,
            toolStatus: 'rejected' as const,
            userId: 'user_1',
        },
        {
            name: 'pending tool_use',
            approvalState: 'call' as const,
            toolStatus: 'pending' as const,
            userId: 'user_1',
        },
        {
            name: 'pending tool_use as an onlooker',
            approvalState: 'call' as const,
            toolStatus: 'pending' as const,
            userId: 'other_user',
        },
    ])('does not show Working... when conversation already has a $name', ({approvalState, toolStatus, userId}) => {
        mockUseConversation.mockReturnValue({
            conversation: makeToolOnlyConversation(approvalState, toolStatus, userId),
            loading: false,
            error: null,
        });

        renderPost(makePost());

        expect(screen.queryByText('Working...')).toBeNull();
    });

    test('shows Working... after continue while generation resumes over persisted rounds', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeToolOnlyConversation('call', 'pending', 'other_user'),
            loading: false,
            error: null,
        });

        let listener: PostUpdateHandler | undefined;
        const websocketRegister = jest.fn((postID, listenerID, handler) => {
            listener = handler;
        });

        renderPost(makePost(), websocketRegister);

        expect(screen.queryByText('Working...')).toBeNull();
        expect(listener).toBeDefined();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'continue'}));
        });

        expect(screen.getByText('Working...')).toBeTruthy();
    });

    test('still shows Working... when the conversation is loaded but this post has no rounds yet', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({
                    id: 'user_turn',
                    post_id: 'root_1',
                    role: 'user',
                    sequence: 1,
                    content: [{type: 'text', text: 'hello'}],
                }),
            ]),
            loading: false,
            error: null,
        });

        renderPost(makePost());

        expect(screen.getByText('Working...')).toBeTruthy();
    });
});

describe('LLMBotPost conversation_id prop handling', () => {
    // Keep call assertions scoped to each test; the file-level beforeEach only
    // re-stubs the return value.
    beforeEach(() => {
        mockUseConversation.mockClear();
    });

    test('passes a well-formed conversation_id to useConversation', () => {
        renderPost();

        expect(mockUseConversation).toHaveBeenCalledWith(WELL_FORMED_ID);
    });

    // Post props are free-form JSON, so the prop can hold anything; a value
    // that is not a well-formed id must be treated as absent.
    test.each([
        {name: 'relative path segments', value: '../../some/other/route'},
        {name: 'too short', value: 'abc'},
        {name: 'right length but contains a separator', value: 'abcdefghijklmnopqrstuvwxy/'},
        {name: 'not a string', value: 42},
        {name: 'null', value: null},
    ])('ignores a conversation_id that is not well-formed: $name', ({value}) => {
        expect(() => renderPost(makePost('', {conversation_id: value}))).not.toThrow();

        expect(mockUseConversation).toHaveBeenCalledWith(void 0); // eslint-disable-line no-void
    });

    // Any user can set props on their own posts, so a conversation_id on a
    // post no agent bot wrote must not load that conversation into it.
    test('ignores a conversation_id on a post not written by an agent bot', () => {
        renderPost({...makePost(), user_id: 'someone_else'});

        expect(mockUseConversation).not.toHaveBeenCalledWith(WELL_FORMED_ID);
        expect(mockUseConversation).toHaveBeenCalledWith(void 0); // eslint-disable-line no-void
    });
});

describe('LLMBotPost stopped generation notice', () => {
    function inChannelWithRequester(teammateNameDisplay = 'username') {
        mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
            entities: {
                channels: {channels: {channel_1: {type: 'O'}}},
                general: {config: {TeammateNameDisplay: teammateNameDisplay}, license: {}},
                posts: {posts: {}},
                preferences: {myPreferences: {}},
                users: {
                    currentUserId: 'user_1',
                    profiles: {requester_1: {username: 'alice', nickname: '', first_name: 'Alice', last_name: 'Smith'}},
                },
            },
        })));
    }

    function stoppedNotice() {
        return screen.queryByTestId('llm-bot-generation-stopped')?.textContent ?? null;
    }

    test.each([
        {name: 'the requester', requester: 'user_1', nameDisplay: 'username', expected: 'You stopped generating this response.'},
        {name: 'an onlooker', requester: 'requester_1', nameDisplay: 'username', expected: 'alice stopped generating this response.'},
        {name: 'an onlooker who shows full names', requester: 'requester_1', nameDisplay: 'full_name', expected: 'Alice Smith stopped generating this response.'},
        {name: 'an onlooker without the requester profile', requester: 'requester_2', nameDisplay: 'username', expected: 'The requester stopped generating this response.'},
    ])('tells $name that the response was stopped', ({requester, nameDisplay, expected}) => {
        inChannelWithRequester(nameDisplay);
        mockUseConversation.mockReturnValue({conversation: makeConversation([], requester), loading: false, error: null});

        renderPost(makePost('Partial answer', {generation_stopped: true}));

        expect(stoppedNotice()).toBe(expected);
        expect(screen.getByText('Partial answer')).toBeTruthy();
    });

    test('shows no notice on a response that was not stopped', () => {
        inChannelWithRequester();
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'requester_1'), loading: false, error: null});

        renderPost(makePost('Full answer'));

        expect(stoppedNotice()).toBeNull();
    });

    test('shows the stop instead of Working... when it came before any text', () => {
        inChannelWithRequester();
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'requester_1'), loading: false, error: null});

        renderPost(makePost('', {generation_stopped: true}));

        expect(stoppedNotice()).toBe('alice stopped generating this response.');
        expect(screen.queryByText('Working...')).toBeNull();
    });

    test('hides the notice while a new run streams onto the post', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost('Partial answer', {generation_stopped: true}), (postID, listenerID, handler) => {
            listener = handler;
        });
        expect(stoppedNotice()).not.toBeNull();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'New answer'}));
        });

        expect(stoppedNotice()).toBeNull();
    });

    test('tells the requester right away when they press Stop Generating', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Partial'}));
        });
        expect(stoppedNotice()).toBeNull();

        fireEvent.click(screen.getByTestId('stop-generating-button'));

        expect(stoppedNotice()).toBe('You stopped generating this response.');
    });

    test('a failed cancel from the post\'s own Stop brings Stop back and drops the stopped notice', async () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        (doStopGenerating as jest.Mock).mockRejectedValueOnce(new Error('network'));
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Partial'}));
        });

        await act(async () => {
            fireEvent.click(screen.getByTestId('stop-generating-button'));
        });

        expect(stoppedNotice()).toBeNull();
        expect(screen.queryByTestId('stop-generating-button')).not.toBeNull();
    });

    test('tells the requester right away when they stop a regenerate', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([makeTurn({content: [{type: 'text', text: 'Old answer'}]})]),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost('Old answer'), (postID, listenerID, handler) => {
            listener = handler;
        });

        fireEvent.click(screen.getByTestId('regenerate-button'));
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'New partial'}));
        });
        fireEvent.click(screen.getByTestId('stop-generating-button'));

        expect(stoppedNotice()).toBe('You stopped generating this response.');
    });
});

describe('LLMBotPost Stop in agent chat surfaces', () => {
    test.each([
        {name: 'no surface (Channels DM, host RHS)', wrap: false},
        {name: 'an agent chat view (the host composer has no Stop)', wrap: true},
    ])('while generating, $name shows the post\'s Stop', ({wrap}) => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        let listener: PostUpdateHandler | undefined;
        const post = (
            <LLMBotPost
                post={makePost()}
                websocketRegister={(_postID, _listenerID, handler) => {
                    listener = handler;
                }}
                websocketUnregister={jest.fn()}
            />
        );
        render(
            <IntlProvider locale='en'>
                {wrap ? <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>{post}</AgentChatSurfaceContext.Provider> : post}
            </IntlProvider>,
        );
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Partial'}));
        });
        expect(screen.queryByTestId('stop-generating-button')).not.toBeNull();
    });
});

describe('LLMBotPost meetings license gating', () => {
    const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};

    beforeEach(() => {
        useIsLicensedFor.mockReturnValue(true);
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([]),
            loading: false,
            error: null,
        });
        mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
            entities: {
                channels: {
                    channels: {
                        channel_1: {type: 'D'},
                    },
                },
                posts: {
                    posts: {
                        root_1: {props: {referenced_transcript_post_id: 'transcript_1'}},
                    },
                },
                users: {
                    currentUserId: 'user_1',
                },
            },
        })));
    });

    test('shows Post summary for a transcription result at Enterprise', () => {
        renderPost(makePost('Call summary'));

        expect(screen.getByText('Post summary')).not.toBeNull();
    });

    test('hides Post summary below Enterprise', () => {
        useIsLicensedFor.mockReturnValue(false);
        renderPost(makePost('Call summary'));

        expect(screen.queryByText('Post summary')).toBeNull();
    });

    test('shows Post summary for a summary posted without a conversation', () => {
        mockUseConversation.mockReturnValue({conversation: null, loading: false, error: null});
        renderPost(makePost('Call summary', {conversation_id: ''}));

        expect(screen.getByText('Post summary')).not.toBeNull();
    });

    test('hides Post summary outside a DM', () => {
        mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
            entities: {
                channels: {channels: {channel_1: {type: 'O'}}},
                posts: {posts: {root_1: {props: {referenced_transcript_post_id: 'transcript_1'}}}},
                users: {currentUserId: 'user_1'},
            },
        })));
        renderPost(makePost('Call summary'));

        expect(screen.queryByText('Post summary')).toBeNull();
    });
});

describe('LLMBotPost thinking indicator', () => {
    const dots = () => screen.queryByTestId('llm-bot-thinking');
    let listener: PostUpdateHandler | undefined;

    function renderPost(wrap: boolean) {
        listener = undefined; // eslint-disable-line no-undefined
        const post = (
            <LLMBotPost
                post={{...makePost(), user_id: 'bot_1'}}
                websocketRegister={(_postID, _listenerID, handler) => {
                    listener = handler;
                }}
                websocketUnregister={jest.fn()}
            />
        );
        return render(
            <IntlProvider locale='en'>
                {wrap ? <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>{post}</AgentChatSurfaceContext.Provider> : post}
            </IntlProvider>,
        );
    }

    const send = (data: Partial<PostUpdateWebsocketMessage>) => act(() => {
        listener?.(postUpdateMessage({post_id: 'post_1', ...data}));
    });
    const wait = (ms: number) => act(() => {
        jest.advanceTimersByTime(ms);
    });

    beforeEach(() => {
        jest.useFakeTimers();
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
    });

    afterEach(() => {
        jest.useRealTimers();
    });

    test('shows after the delay while generating with nothing yet, and replaces Working...', () => {
        renderPost(true);
        send({control: 'start'});
        expect(dots()).toBeNull();
        expect(screen.queryByText('Working...')).toBeNull();
        wait(THINKING_DELAY_MS);
        expect(dots()).not.toBeNull();
        expect(screen.queryByText('Working...')).toBeNull();
        expect(screen.getByRole('status').textContent).toBe('The agent is thinking');
    });

    test('is absent without the agent chat surface', () => {
        renderPost(false);
        send({control: 'start'});
        wait(THINKING_DELAY_MS * 4);
        expect(dots()).toBeNull();
        expect(screen.queryByText('Working...')).not.toBeNull();
    });

    test.each([
        {name: 'text', data: {next: 'Hello'}},
        {name: 'reasoning', data: {control: 'reasoning_summary', reasoning: 'Thinking it over'}},
        {name: 'a tool call', data: {control: 'tool_call', tool_call: JSON.stringify([{id: 'tc1', name: 'search', description: '', arguments: {}, status: ToolCallStatus.Pending}])}},
    ])('hides once $name arrives, and never coexists after the hold', ({data}) => {
        renderPost(true);
        send({control: 'start'});
        wait(THINKING_DELAY_MS);
        expect(dots()).not.toBeNull();
        send(data);
        wait(THINKING_MIN_VISIBLE_MS + THINKING_FADE_MS);
        expect(dots()).toBeNull();
    });

    test('content before the delay means the dots never appear', () => {
        renderPost(true);
        send({control: 'start'});
        wait(THINKING_DELAY_MS - 10);
        send({next: 'Fast'});
        wait(THINKING_DELAY_MS * 4);
        expect(dots()).toBeNull();
    });

    test('stop while only dots show ends them', () => {
        renderPost(true);
        send({control: 'start'});
        wait(THINKING_DELAY_MS);
        send({control: 'cancel'});
        wait(THINKING_MIN_VISIBLE_MS + THINKING_FADE_MS);
        expect(dots()).toBeNull();
    });

    test('a new generation shows the dots again', () => {
        renderPost(true);
        send({control: 'start'});
        wait(THINKING_DELAY_MS);
        send({next: 'Done'});
        send({control: 'cancel'});
        wait(THINKING_MIN_VISIBLE_MS + THINKING_FADE_MS);
        expect(dots()).toBeNull();
        send({control: 'continue'});
        wait(THINKING_DELAY_MS);
        expect(dots()).not.toBeNull();
    });
});

describe('LLMBotPost smooth streaming', () => {
    let listener: PostUpdateHandler | undefined;
    const longText = Array.from({length: 120}, (_, i) => `word${i}`).join(' ');

    function renderSurfacePost(wrap: boolean, message = '') {
        listener = undefined; // eslint-disable-line no-undefined
        const post = (
            <LLMBotPost
                post={makePost(message)}
                websocketRegister={(_postID, _listenerID, handler) => {
                    listener = handler;
                }}
                websocketUnregister={jest.fn()}
            />
        );
        return render(
            <IntlProvider locale='en'>
                {wrap ? <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>{post}</AgentChatSurfaceContext.Provider> : post}
            </IntlProvider>,
        );
    }

    const send = (data: Partial<PostUpdateWebsocketMessage>) => act(() => {
        listener?.(postUpdateMessage({post_id: 'post_1', ...data}));
    });
    const wait = (ms: number) => act(() => {
        jest.advanceTimersByTime(ms);
    });

    // The text the answer's PostText last rendered.
    const shown = () => mockPostTextRender.mock.calls.at(-1)?.[0] ?? '';

    beforeEach(() => {
        jest.useFakeTimers();

        // No refetch lands, so the live round stays on screen after end.
        mockUseConversation.mockReturnValue({conversation: null, loading: false, error: null});
    });

    afterEach(() => {
        jest.useRealTimers();
    });

    test.each([
        {name: 'outside the agent chat views text shows as it arrives', wrap: false, immediate: true},
        {name: 'in the agent chat views text is revealed over frames', wrap: true, immediate: false},
    ])('$name', ({wrap, immediate}) => {
        renderSurfacePost(wrap);
        send({control: 'start'});
        send({next: longText});
        expect(shown() === longText).toBe(immediate);
        expect(longText.startsWith(shown())).toBe(true);
        wait(BACKLOG_DRAIN_MS + 50);
        expect(shown()).toBe(longText);
    });

    test.each([
        {name: 'end flushes the buffer within the flush time', data: {control: 'end'}, waitMs: FLUSH_MAX_MS + 20},
        {name: 'cancel (Stop) shows everything at once', data: {control: 'cancel'}, waitMs: 0},
    ])('$name', ({data, waitMs}) => {
        renderSurfacePost(true);
        send({control: 'start'});
        send({next: longText});
        expect(shown()).not.toBe(longText);
        send(data);
        if (waitMs > 0) {
            expect(shown()).not.toBe(longText);
            wait(waitMs);
        }
        expect(shown()).toBe(longText);
    });

    test('a finished post renders in full at once', () => {
        renderSurfacePost(true, longText);
        expect(shown()).toBe(longText);
    });

    test('regenerate starts the new generation from nothing', () => {
        renderSurfacePost(true);
        send({control: 'start'});
        send({next: longText});
        send({control: 'cancel'});
        expect(shown()).toBe(longText);
        send({control: 'start'});
        send({next: 'Fresh '});
        expect(shown()).toBe('Fresh ');
    });
});

describe('LLMBotPost bubble fit', () => {
    test.each([
        {name: 'agent chat views mark the bubble fit', wrap: true, marked: true},
        {name: 'other surfaces leave the bubble alone', wrap: false, marked: false},
    ])('$name', ({wrap, marked}) => {
        const post = (
            <LLMBotPost
                post={makePost('Short reply')}
                websocketUnregister={jest.fn()}
            />
        );

        // Host markup around the post: the bubble is the avatar slot's sibling.
        render(
            <IntlProvider locale='en'>
                <div className='post__content'>
                    <div className='post__img'/>
                    <div>
                        {wrap ? <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>{post}</AgentChatSurfaceContext.Provider> : post}
                    </div>
                </div>
            </IntlProvider>,
        );
        expect(screen.getByTestId('llm-bot-post').hasAttribute('data-bubble-hug')).toBe(marked);
    });
});

describe('LLMBotPost controls below the bubble', () => {
    test.each([
        {name: 'agent chat views mark the controls bar', wrap: true, marker: 'below'},
        {name: 'other surfaces keep the controls inside the bubble', wrap: false, marker: null},
    ])('$name', ({wrap, marker}) => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([makeTurn({content: [{type: 'text', text: 'Old answer'}]})]),
            loading: false,
            error: null,
        });
        const post = (
            <LLMBotPost
                post={makePost('Old answer')}
                websocketUnregister={jest.fn()}
            />
        );
        render(
            <IntlProvider locale='en'>
                {wrap ? <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>{post}</AgentChatSurfaceContext.Provider> : post}
            </IntlProvider>,
        );
        const bar = screen.getByTestId('regenerate-button').closest('[data-bubble-controls]');
        expect(bar?.getAttribute('data-bubble-controls') ?? null).toBe(marker);
        if (!wrap) {
            expect(screen.getByTestId('regenerate-button')).toBeTruthy();
        }
    });
});

describe('LLMBotPost Copy button', () => {
    const answerConversation = () => makeConversation([makeTurn({content: [{type: 'text', text: 'Old **answer**'}]})]);

    const renderSurface = (surface: typeof AGENT_CHAT_SURFACE | null, post = makePost('Old **answer**')) => {
        const node = (
            <LLMBotPost
                post={post}
                websocketUnregister={jest.fn()}
            />
        );
        render(
            <IntlProvider locale='en'>
                {surface ? <AgentChatSurfaceContext.Provider value={surface}>{node}</AgentChatSurfaceContext.Provider> : node}
            </IntlProvider>,
        );
    };

    beforeEach(() => {
        mockUseConversation.mockReturnValue({conversation: answerConversation(), loading: false, error: null});
    });

    test.each([
        {name: 'agent chat views show it', surface: AGENT_CHAT_SURFACE, shown: true},
        {name: 'other surfaces do not', surface: null, shown: false},
    ])('$name', ({surface, shown}) => {
        renderSurface(surface);
        expect(Boolean(screen.queryByTestId('copy-button'))).toBe(shown);
    });

    test('copies the answer markdown even for a viewer who is not the requester', async () => {
        const writeText = jest.fn().mockResolvedValue(null);
        Object.defineProperty(navigator, 'clipboard', {value: {writeText}, configurable: true});
        renderSurface(AGENT_CHAT_SURFACE);

        await act(async () => {
            fireEvent.click(screen.getByTestId('copy-button'));
        });
        expect(writeText).toHaveBeenCalledWith('Old **answer**');
    });

    test('is absent while the reply generates', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([]), loading: false, error: null});
        let listener: PostUpdateHandler | undefined;
        render(
            <IntlProvider locale='en'>
                <AgentChatSurfaceContext.Provider value={AGENT_CHAT_SURFACE}>
                    <LLMBotPost
                        post={makePost()}
                        websocketRegister={(_postID, _listenerID, handler) => {
                            listener = handler;
                        }}
                        websocketUnregister={jest.fn()}
                    />
                </AgentChatSurfaceContext.Provider>
            </IntlProvider>,
        );
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Partial'}));
        });
        expect(screen.queryByTestId('copy-button')).toBeNull();
    });

    test('copies only the final answer, not tool rounds or reasoning', async () => {
        const writeText = jest.fn().mockResolvedValue(null);
        Object.defineProperty(navigator, 'clipboard', {value: {writeText}, configurable: true});
        mockUseConversation.mockReturnValue({
            conversation: {
                ...makeConversation([]),
                turns: [
                    {id: 'u', post_id: null, role: 'user', sequence: 1, tokens_in: 0, tokens_out: 0, content: [{type: 'text', text: 'go'}]},
                    {
                        id: 'r1',
                        post_id: null,
                        role: 'assistant',
                        sequence: 2,
                        tokens_in: 0,
                        tokens_out: 0,
                        content: [{type: 'thinking', text: 'secret'}, {type: 'text', text: 'Looking it up'}, {type: 'tool_use', id: 'tc_a', name: 'search_tools', status: 'auto_approved'}],
                    },
                    {id: 'tr1', post_id: null, role: 'tool_result', sequence: 3, tokens_in: 0, tokens_out: 0, content: [{type: 'tool_result', tool_use_id: 'tc_a', content: 'ok', status: 'success'}]},
                    {id: 'anchor', post_id: 'post_1', role: 'assistant', sequence: 4, approval_state: 'done', tokens_in: 0, tokens_out: 0, content: [{type: 'text', text: 'Final answer'}]},
                ],
            },
            loading: false,
            error: null,
        });
        renderSurface(AGENT_CHAT_SURFACE, makePost('Final answer'));

        await act(async () => {
            fireEvent.click(screen.getByTestId('copy-button'));
        });
        expect(writeText).toHaveBeenCalledWith('Final answer');
    });
});

describe('LLMBotPost interrupted and stale generation notices', () => {
    const BOT_ID = 'bot_user_1';
    const SHUTDOWN_TEXT = 'This response was interrupted because the Agents plugin was restarted or updated.';
    const LOST_TEXT = 'This response was interrupted because the server went down unexpectedly.';
    const STALE_TEXT = 'This response seems to have stopped. The server may have restarted.';

    function interruptedPost(reason: string, userId = BOT_ID, message = 'Partial answer') {
        return {...makePost(message, {llm_interrupted: reason, llm_interrupted_at: 1700000000000}), user_id: userId};
    }

    beforeEach(() => {
        (doRegenerate as jest.Mock).mockClear();
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([]),
            loading: false,
            error: null,
        });
        mockUseSelector.mockImplementation((selector) => selector(withAgentBots({
            entities: {
                channels: {channels: {channel_1: {type: 'D'}}},
                posts: {posts: {}},
                users: {currentUserId: 'user_1'},
            },
            ['plugins-' + manifest.id]: {bots: [{id: BOT_ID}]},
        })));
    });

    afterEach(() => {
        jest.useRealTimers();
    });

    test('shows only the interrupted notice when a regenerated post still carries the stop marker', () => {
        renderPost({...makePost('Partial answer', {llm_interrupted: 'lost', llm_interrupted_at: 1700000000000, generation_stopped: true}), user_id: BOT_ID});

        expect(screen.getByTestId('llm-bot-post-interrupted')).toBeTruthy();
        expect(screen.queryByTestId('llm-bot-generation-stopped')).toBeNull();
    });

    test.each([
        ['shutdown', SHUTDOWN_TEXT],
        ['lost', LOST_TEXT],
    ])('renders the %s notice below partial content for a bot-authored post', (reason, text) => {
        renderPost(interruptedPost(reason));

        expect(screen.getByText('Partial answer')).toBeTruthy();
        expect(screen.getByText(text)).toBeTruthy();
        expect(screen.queryByText('Working...')).toBeNull();
    });

    test('clears the Working state for an interrupted empty post', () => {
        renderPost(interruptedPost('shutdown', BOT_ID, ''));

        expect(screen.getByText(SHUTDOWN_TEXT)).toBeTruthy();
        expect(screen.queryByText('Working...')).toBeNull();
    });

    test.each([
        ['a non-bot author', 'someone_else'],
        ['an unknown reason', BOT_ID],
    ])('renders nothing special for %s', (label, userId) => {
        const reason = label === 'an unknown reason' ? 'bogus' : 'shutdown';
        renderPost(interruptedPost(reason, userId));

        expect(screen.queryByTestId('llm-bot-post-interrupted')).toBeNull();
        expect(screen.queryByText(SHUTDOWN_TEXT)).toBeNull();
    });

    test('shows Regenerate in the notice for the requester and calls regenerate', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'user_1'), loading: false, error: null});
        renderPost(interruptedPost('shutdown'));

        const notice = screen.getByTestId('llm-bot-post-interrupted');
        fireEvent.click(within(notice).getByText('Regenerate'));

        expect(doRegenerate).toHaveBeenCalledWith('post_1');
        expect(screen.queryByTestId('llm-bot-post-interrupted')).toBeNull();
    });

    test('restores the post when the server refuses to regenerate', async () => {
        (doRegenerate as jest.Mock).mockImplementationOnce(() => Promise.reject(new Error('boom')));
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'user_1'), loading: false, error: null});
        renderPost(interruptedPost('shutdown'));

        fireEvent.click(within(screen.getByTestId('llm-bot-post-interrupted')).getByText('Regenerate'));

        expect(await screen.findByText('Could not regenerate this response.')).toBeTruthy();
        expect(screen.getByText('Partial answer')).toBeTruthy();
        expect(screen.getByTestId('llm-bot-post-interrupted')).toBeTruthy();
    });

    test('offers Stop again when regenerate is refused because the response is still streaming', async () => {
        (doRegenerate as jest.Mock).mockImplementationOnce(() => Promise.reject(Object.assign(new Error('conflict'), {status_code: 409})));
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost('Partial answer'), (postID, listenerID, handler) => {
            listener = handler;
        });

        fireEvent.click(screen.getByTestId('regenerate-button'));

        expect(await screen.findByText(/still being generated/)).toBeTruthy();
        expect(screen.getByText('Stop Generating')).toBeTruthy();
        expect(screen.getByText('Partial answer')).toBeTruthy();

        // Once that stream ends, the stale "still being generated" error goes.
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
        });
        expect(screen.queryByText(/still being generated/)).toBeNull();
    });

    test('hides Regenerate for someone who is not the requester', () => {
        mockUseConversation.mockReturnValue({conversation: makeConversation([], 'other_user'), loading: false, error: null});
        renderPost(interruptedPost('lost'));

        expect(screen.getByText(LOST_TEXT)).toBeTruthy();
        expect(screen.queryByText('Regenerate')).toBeNull();
    });

    test('shows the stale notice after 60s without events and hides it when events resume', () => {
        jest.useFakeTimers();
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(''), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            jest.advanceTimersByTime(59000);
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();

        act(() => {
            jest.advanceTimersByTime(1000);
        });
        expect(screen.getByText(STALE_TEXT)).toBeTruthy();
        fireEvent.click(within(screen.getByTestId('llm-bot-post-stale')).getByText('Regenerate'));
        expect(doRegenerate).toHaveBeenCalledWith('post_1');
        expect(screen.queryByText(STALE_TEXT)).toBeNull();

        act(() => {
            jest.advanceTimersByTime(60000);
        });
        expect(screen.getByText(STALE_TEXT)).toBeTruthy();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();

        // Timer restarts from the last event.
        act(() => {
            jest.advanceTimersByTime(59000);
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'hello'}));
            jest.advanceTimersByTime(59000);
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'end'}));
            jest.advanceTimersByTime(120000);
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();
    });

    test.each([
        ['a finished tool-only post', 'done' as const, 'rejected' as const, 'user_1'],
        ['a pending approval seen by an onlooker', 'call' as const, 'pending' as const, 'other_user'],
    ])('does not show the stale notice for %s', (_label, approvalState, toolStatus, userId) => {
        jest.useFakeTimers();
        mockUseConversation.mockReturnValue({
            conversation: makeToolOnlyConversation(approvalState, toolStatus, userId),
            loading: false,
            error: null,
        });
        renderPost(makePost(''));

        act(() => {
            jest.advanceTimersByTime(120000);
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();
    });

    test.each([
        ['still streaming', 'streaming', true],
        ['finished while unmounted', 'complete', false],
    ] as const)('remounted partial post whose turn is %s refetches once before the stale notice', (_label, refetchedStatus, expectStale) => {
        jest.useFakeTimers();
        (invalidateConversation as jest.Mock).mockClear();
        const withStatus = (status: 'streaming' | 'complete') => ({
            conversation: makeConversation([makeTurn({post_id: 'post_1', status, content: [{type: 'text', text: 'Partial'}]})]),
            loading: false,
            error: null,
        });
        const ui = () => (
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={makePost('Partial')}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>
        );
        mockUseConversation.mockReturnValue(withStatus('streaming'));
        const {rerender} = render(ui());

        // The mount refetch comes first; a missed end must not wait on the stale timer.
        expect(invalidateConversation).toHaveBeenCalledTimes(1);

        act(() => {
            jest.advanceTimersByTime(60000);
        });
        expect(invalidateConversation).toHaveBeenCalledTimes(2);
        expect(screen.queryByText(STALE_TEXT)).toBeNull();

        // The refetch empties the cache, then lands with the server's status.
        mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
        rerender(ui());
        mockUseConversation.mockReturnValue(withStatus(refetchedStatus));
        rerender(ui());

        act(() => {
            jest.advanceTimersByTime(60000);
        });
        expect(Boolean(screen.queryByText(STALE_TEXT))).toBe(expectStale);
        expect(invalidateConversation).toHaveBeenCalledTimes(2);
    });

    test('a heartbeat post flush does not rewind live streamed text', () => {
        let listener: PostUpdateHandler | undefined;
        const ui = (message: string) => (
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={makePost(message)}
                    websocketRegister={(postID: string, listenerID: string, handler: PostUpdateHandler) => {
                        listener = handler;
                    }}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>
        );
        const {rerender} = render(ui(''));

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Hello there, live text'}));
        });
        expect(screen.getByText('Hello there, live text')).toBeTruthy();

        // A heartbeat flush lands with an older snapshot of the post.
        rerender(ui('Hello'));
        expect(screen.getByText('Hello there, live text')).toBeTruthy();
    });

    test.each([
        ['still streaming', null, true],
        ['interrupted by a restart', 'shutdown', false],
    ] as const)('a remounted post whose turn is %s offers Stop: %s', (_label, interruptedReason, wantStop) => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'streaming', content: [{type: 'text', text: 'Partial'}]}),
            ]),
            loading: false,
            error: null,
        });
        const post = interruptedReason ? interruptedPost(interruptedReason, BOT_ID, 'Partial') : {...makePost('Partial'), user_id: BOT_ID};
        renderPost(post);

        expect(Boolean(screen.queryByText('Stop Generating'))).toBe(wantStop);
        if (wantStop) {
            expect(screen.queryByTestId('regenerate-button')).toBeNull();
        }
    });

    test('a failed refetch keeps a remounted streaming turn stoppable and still ends in the stale notice', () => {
        jest.useFakeTimers();
        const streamingConversation = {
            conversation: makeConversation([makeTurn({post_id: 'post_1', status: 'streaming', content: [{type: 'text', text: 'Partial'}]})]),
            loading: false,
            error: null,
        };
        const ui = () => (
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={{...makePost('Partial'), user_id: BOT_ID}}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>
        );
        mockUseConversation.mockReturnValue(streamingConversation);
        const {rerender} = render(ui());
        expect(screen.getByText('Stop Generating')).toBeTruthy();

        act(() => {
            jest.advanceTimersByTime(60000);
        });

        // The refetch fails: no conversation comes back.
        mockUseConversation.mockReturnValue({conversation: null, loading: false, error: new Error('network')});
        rerender(ui());
        expect(screen.getByText('Stop Generating')).toBeTruthy();

        act(() => {
            jest.advanceTimersByTime(60000);
        });
        expect(screen.getByText(STALE_TEXT)).toBeTruthy();
    });

    test('a remounted post shows the partial text of its still-streaming turn', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'turn_0', post_id: null, sequence: 1, status: 'complete', content: [{type: 'text', text: 'Earlier round'}]}),
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'streaming', content: [{type: 'text', text: 'Partial answer so far'}]}),
            ]),
            loading: false,
            error: null,
        });
        renderPost(makePost('Earlier round Partial answer so far'));

        expect(screen.getByText('Partial answer so far')).toBeTruthy();
    });

    test.each([
        ['the requester stops it', true],
        ['the server cancels it', false],
    ] as const)('keeps live text when %s before the stream ends', (_label, clickStop) => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'turn_0', post_id: null, sequence: 1, status: 'complete', content: [{type: 'text', text: 'Earlier round'}]}),
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'streaming', content: [{type: 'text', text: 'Stale snapshot'}]}),
            ]),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(''), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Newer live text'}));
        });
        expect(screen.getByText('Newer live text')).toBeTruthy();

        act(() => {
            if (clickStop) {
                fireEvent.click(screen.getByText('Stop Generating'));
            } else {
                listener?.(postUpdateMessage({post_id: 'post_1', control: 'cancel'}));
            }
        });
        expect(screen.getByText('Newer live text')).toBeTruthy();
        expect(screen.queryByText('Stale snapshot')).toBeNull();
    });

    test('keeps live text after stop while any turn on the post is still streaming', () => {
        mockUseConversation.mockReturnValue({
            conversation: makeConversation([
                makeTurn({id: 'turn_0', post_id: 'post_1', sequence: 1, status: 'complete', content: [{type: 'text', text: 'Undemoted anchor'}]}),
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'streaming', content: [{type: 'text', text: 'Stale snapshot'}]}),
            ]),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        renderPost(makePost(''), (postID, listenerID, handler) => {
            listener = handler;
        });

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Newer live text'}));
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'cancel'}));
        });
        expect(screen.getByText('Newer live text')).toBeTruthy();
        expect(screen.queryByText('Stale snapshot')).toBeNull();
    });

    test('renders a stopped response once when its end event is missed', () => {
        const conv = (status: 'streaming' | 'complete', text: string) => ({
            conversation: makeConversation([
                makeTurn({id: 'turn_0', post_id: null, sequence: 1, status: 'complete', content: [{type: 'text', text: 'Earlier round'}]}),
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status, content: [{type: 'text', text}]}),
            ]),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        const ui = () => (
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={makePost('')}
                    websocketRegister={(postID: string, listenerID: string, handler: PostUpdateHandler) => {
                        listener = handler;
                    }}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>
        );
        mockUseConversation.mockReturnValue(conv('streaming', 'Stale snapshot'));
        const {rerender} = render(ui());

        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'Final text'}));
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'cancel'}));
        });

        // No end event; a later refetch lands with the finalized turn.
        mockUseConversation.mockReturnValue(conv('complete', 'Final text'));
        rerender(ui());
        expect(screen.getAllByText('Final text')).toHaveLength(1);
    });

    test('a stopped regenerate keeps its live text instead of the prior generation', () => {
        const conv = (text: string) => ({
            conversation: makeConversation([
                makeTurn({id: 'turn_1', post_id: 'post_1', sequence: 2, status: 'complete', content: [{type: 'text', text}]}),
            ], 'user_1'),
            loading: false,
            error: null,
        });
        let listener: PostUpdateHandler | undefined;
        const ui = () => (
            <IntlProvider locale='en'>
                <LLMBotPost
                    post={makePost('Old answer')}
                    websocketRegister={(postID: string, listenerID: string, handler: PostUpdateHandler) => {
                        listener = handler;
                    }}
                    websocketUnregister={jest.fn()}
                />
            </IntlProvider>
        );
        mockUseConversation.mockReturnValue(conv('Old answer'));
        const {rerender} = render(ui());

        fireEvent.click(screen.getByTestId('regenerate-button'));
        act(() => {
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'start'}));
            listener?.(postUpdateMessage({post_id: 'post_1', next: 'New answer'}));
            listener?.(postUpdateMessage({post_id: 'post_1', control: 'cancel'}));
        });
        expect(screen.getByText('New answer')).toBeTruthy();
        expect(screen.queryByText('Old answer')).toBeNull();

        // No end event; a later refetch lands with the new finalized turn.
        mockUseConversation.mockReturnValue(conv('New answer'));
        rerender(ui());
        expect(screen.getAllByText('New answer')).toHaveLength(1);
    });

    test('does not show the stale notice for a completed post', () => {
        jest.useFakeTimers();
        renderPost(makePost('Done'));

        act(() => {
            jest.advanceTimersByTime(120000);
        });
        expect(screen.queryByText(STALE_TEXT)).toBeNull();
    });

    describe('approved tool calls', () => {
        function approvalRunConversation(status: 'streaming' | 'interrupted') {
            return {
                conversation: makeConversation([
                    makeTurn({id: 'u1', post_id: 'user_post', role: 'user', sequence: 1, content: [{type: 'text', text: 'what is MM-1?'}]}),
                    makeTurn({
                        id: 'anchor',
                        sequence: 2,
                        status,
                        approval_state: 'done',
                        content: [
                            {type: 'text', text: 'Let me look that up.'},
                            {type: 'tool_use', id: 'tc_1', name: 'jira__get_issue', status: 'accepted'},
                        ],
                    }),
                ], 'user_1'),
                loading: false,
                error: null,
            };
        }

        test('show as running, not stalled, while their run heartbeats', () => {
            jest.useFakeTimers();
            (invalidateConversation as jest.Mock).mockClear();
            mockUseConversation.mockReturnValue(approvalRunConversation('streaming'));
            let listener: PostUpdateHandler | undefined;
            const ui = () => (
                <IntlProvider locale='en'>
                    <LLMBotPost
                        post={{...makePost('Let me look that up.'), user_id: BOT_ID}}
                        websocketRegister={(postID: string, listenerID: string, handler: PostUpdateHandler) => {
                            listener = handler;
                        }}
                        websocketUnregister={jest.fn()}
                    />
                </IntlProvider>
            );
            const {rerender} = render(ui());

            // A remount refetches its cached streaming turn once; heartbeats
            // after that must not trigger another.
            expect(invalidateConversation).toHaveBeenCalledTimes(1);
            (invalidateConversation as jest.Mock).mockClear();

            const heartbeatAfter = (ms: number) => act(() => {
                jest.advanceTimersByTime(ms);
                listener?.(postUpdateMessage({post_id: 'post_1', control: 'heartbeat'}));
            });
            for (let i = 0; i < 6; i++) {
                heartbeatAfter(50000);
            }
            expect(screen.queryByText(STALE_TEXT)).toBeNull();
            expect(screen.queryByTestId('llm-bot-post-interrupted')).toBeNull();
            expect(screen.getByTestId('llm-bot-activity-spinner')).toBeTruthy();
            expect(invalidateConversation).not.toHaveBeenCalled();

            // The server refuses to regenerate over a live run, and it has no Stop.
            expect(screen.queryByTestId('regenerate-button')).toBeNull();
            expect(screen.queryByText('Stop Generating')).toBeNull();

            // A run whose node died stops heartbeating: refetch once, then
            // offer Regenerate until the recovery sweep marks the post.
            act(() => {
                jest.advanceTimersByTime(60000);
            });
            expect(invalidateConversation).toHaveBeenCalledTimes(1);
            mockUseConversation.mockReturnValue({conversation: null, loading: true, error: null});
            rerender(ui());
            mockUseConversation.mockReturnValue(approvalRunConversation('streaming'));
            rerender(ui());
            act(() => {
                jest.advanceTimersByTime(60000);
            });
            expect(within(screen.getByTestId('llm-bot-post-stale')).getByText('Regenerate')).toBeTruthy();
        });

        test.each([
            ['shutdown', SHUTDOWN_TEXT],
            ['lost', LOST_TEXT],
        ])('show as interrupted, with Regenerate and no spinner, after a %s', (reason, text) => {
            mockUseConversation.mockReturnValue(approvalRunConversation('interrupted'));
            mockToolApprovalSet.mockClear();
            renderPost(interruptedPost(reason, BOT_ID, 'Let me look that up.'));

            const notice = screen.getByTestId('llm-bot-post-interrupted');
            expect(within(notice).getByText(text)).toBeTruthy();
            expect(within(notice).getByText('Regenerate')).toBeTruthy();
            expect(screen.queryByTestId('llm-bot-activity-spinner')).toBeNull();
            expect(screen.getByTestId('llm-bot-tool-activity-header').textContent).toMatch(/^Used /);
            expect(within(screen.getByTestId('llm-bot-tool-activity-header')).getByTestId('llm-bot-tool-status').getAttribute('data-status')).toBe('error');

            expandToolActivity();
            const lastCall = mockToolApprovalSet.mock.calls[mockToolApprovalSet.mock.calls.length - 1][0] as unknown as {approvalStage: string; toolCalls: Array<{status: ToolCallStatus; interrupted?: boolean}>};
            expect(lastCall.approvalStage).toBe('done');
            expect(lastCall.toolCalls).toEqual([expect.objectContaining({status: ToolCallStatus.Error, interrupted: true})]);
        });
    });

    describe('composer stop integration', () => {
        afterEach(() => {
            clearGeneratingPosts();
        });

        test('hides the post Stop button when composerStop is true, stops on stopGeneratingPost, and resumes if cancel fails', async () => {
            const mockStop = doStopGenerating as jest.Mock;
            let rejectCancel: (err: Error) => void = jest.fn();
            mockStop.mockReturnValueOnce(new Promise((_resolve, reject) => {
                rejectCancel = reject;
            }));

            let listener: ((msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => void) | null = null;
            const post = makePost('', {llm_requester_user_id: 'user_1'});
            post.id = 'post_stop_1';

            render(
                <AgentChatSurfaceContext.Provider value={{...AGENT_CHAT_SURFACE, composerStop: true}}>
                    <IntlProvider locale='en'>
                        <LLMBotPost
                            post={post}
                            websocketRegister={(_postID, _listenerID, cb) => {
                                listener = cb;
                            }}
                            websocketUnregister={jest.fn()}
                        />
                    </IntlProvider>
                </AgentChatSurfaceContext.Provider>,
            );

            act(() => {
                listener?.(postUpdateMessage({post_id: 'post_stop_1', control: 'start'}));
                listener?.(postUpdateMessage({post_id: 'post_stop_1', next: 'Working on it'}));
            });

            expect(screen.queryByText('Stop Generating')).toBeNull();
            expect(screen.queryByTestId('llm-bot-generation-stopped')).toBeNull();

            act(() => {
                stopGeneratingPost('post_stop_1');
            });

            expect(screen.getByTestId('llm-bot-generation-stopped')).toBeTruthy();

            await act(async () => {
                rejectCancel(new Error('network'));
            });

            expect(screen.queryByTestId('llm-bot-generation-stopped')).toBeNull();
        });
    });
});
