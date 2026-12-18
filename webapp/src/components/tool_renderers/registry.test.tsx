// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen, fireEvent, waitFor} from '@testing-library/react';
import {Provider} from 'react-redux';
import {IntlProvider} from 'react-intl';

import {getChannel, getPost, getTeamsByIds} from '@/client';

import {ToolCall, ToolCallStatus} from '../tool_types';
import {clearResolvedIdsForTest} from '../use_resolved_ids';

import {renderToolCall, ToolRenderContext} from './registry';

jest.mock('@/client', () => ({
    getChannel: jest.fn(),
    getPost: jest.fn(),
    getProfilesByIds: jest.fn(() => Promise.resolve([])),
    getTeamsByIds: jest.fn(() => Promise.resolve([])),
    getUserMCPTools: jest.fn(() => Promise.resolve({servers: []})),
}));

const postMessagePreviewMock = jest.fn<React.ReactElement, [unknown]>(() => <div>{'post-preview-box'}</div>);

jest.mock('@/mm_webapp', () => ({
    PostMessagePreview: (props: unknown) => postMessagePreviewMock(props),
}));

const mockGetChannel = getChannel as jest.Mock;
const mockGetPost = getPost as jest.Mock;
const mockGetTeamsByIds = getTeamsByIds as jest.Mock;

const id = (seed: string) => seed.padEnd(26, '0');
const TEAM_ID = id('team1');
const CHAN_ID = id('chan1');
const POST_ID = id('post1');
const MISSING_POST_ID = id('postgone');

const state = {
    entities: {
        general: {config: {SiteURL: 'http://localhost:8065'}},
        teams: {currentTeamId: TEAM_ID, teams: {[TEAM_ID]: {id: TEAM_ID, display_name: 'Eng', name: 'eng'}}},
        channels: {channels: {[CHAN_ID]: {id: CHAN_ID, name: 'town-square', display_name: 'Town Square', team_id: TEAM_ID, type: 'O'}}},
        users: {currentUserId: 'u-self', profiles: {'u-self': {id: 'u-self', username: 'requester'}}},
        posts: {posts: {}},
    },
};

const store = {
    getState: () => state,
    subscribe: () => jest.fn(),
    dispatch: jest.fn(),
} as any;

beforeEach(() => {
    clearResolvedIdsForTest();
    mockGetChannel.mockReset();
    mockGetPost.mockReset();
    mockGetTeamsByIds.mockReset();
    mockGetChannel.mockResolvedValue({id: CHAN_ID, name: 'town-square', display_name: 'Spoofed Display Name', team_id: TEAM_ID, type: 'O'});
    mockGetTeamsByIds.mockResolvedValue([{id: TEAM_ID, name: 'eng', display_name: 'Engineering'}]);
    postMessagePreviewMock.mockClear();
});

function makeCtx(tool: ToolCall, overrides: Partial<ToolRenderContext> = {}): ToolRenderContext {
    return {
        tool,
        isCollapsed: false,
        isProcessing: false,
        onToggleCollapse: jest.fn(),
        canExpand: true,
        showArguments: true,
        showResults: false,
        approvalStage: 'call',
        isAutoApproved: false,
        canAnswer: true,
        ...overrides,
    };
}

function renderTool(tool: ToolCall, overrides: Partial<ToolRenderContext> = {}) {
    return render(
        <Provider store={store}>
            <IntlProvider locale='en'>
                {renderToolCall(makeCtx(tool, overrides))}
            </IntlProvider>
        </Provider>,
    );
}

function makeTool(overrides: Partial<ToolCall>): ToolCall {
    return {
        id: 'tc1',
        name: 'test_tool',
        description: '',
        status: ToolCallStatus.Pending,
        ...overrides,
    };
}

describe('renderToolCall routing', () => {
    test('routes a valid select question to QuestionCard', () => {
        renderTool(makeTool({
            name: 'AskUserQuestion',
            user_interaction: 'select',
            arguments: {question: 'Pick one', options: [{label: 'A'}, {label: 'B'}]},
        }));

        expect(screen.getByText('Pick one')).not.toBeNull();
    });

    test('a redacted select (null args) falls back to the generic card', () => {
        renderTool(makeTool({
            name: 'AskUserQuestion',
            user_interaction: 'select',
            arguments: undefined, // eslint-disable-line no-undefined
        }));

        expect(screen.getByText('AskUserQuestion')).not.toBeNull();
        expect(screen.queryByText('Pick one')).toBeNull();
    });

    test('routes a connect request to the connection card', () => {
        renderTool(makeTool({
            name: 'RequestMCPConnection',
            user_interaction: 'connect',
            arguments: {server: 'Jira', reason: 'Find your issues'},
        }));

        expect(screen.getByText('Connect Jira')).not.toBeNull();
        expect(screen.getByText('Find your issues')).not.toBeNull();
    });

    test('a redacted connect request falls back to the generic card', () => {
        renderTool(makeTool({
            name: 'RequestMCPConnection',
            user_interaction: 'connect',
            arguments: undefined, // eslint-disable-line no-undefined
        }));

        expect(screen.getByText('RequestMCPConnection')).not.toBeNull();
        expect(screen.queryByText('Connect Jira')).toBeNull();
    });

    test('routes an embedded read_post to the post preview card and locks Accept until fetched', async () => {
        let resolvePost: (v: unknown) => void = jest.fn();
        mockGetPost.mockImplementation(() => new Promise((resolve) => {
            resolvePost = resolve;
        }));

        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: POST_ID},
        }), {onApprove: jest.fn(), onReject: jest.fn()});

        const acceptBtn = screen.getByRole('button', {name: 'Accept'}) as HTMLButtonElement;
        expect(acceptBtn.disabled).toBe(true);
        expect(mockGetPost).toHaveBeenCalledWith(POST_ID);

        resolvePost({id: POST_ID, user_id: id('u1'), channel_id: CHAN_ID, message: 'previewed message'});
        await waitFor(() => expect(screen.getByText('post-preview-box')).not.toBeNull());
        await waitFor(() => expect(acceptBtn.disabled).toBe(false));
    });

    test('read_post never calls getPost for malformed or path-traversal post_id', async () => {
        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: `${POST_ID}/reveal`},
        }));

        expect(screen.getByText(`${POST_ID}/reveal`)).not.toBeNull();
        await Promise.resolve();
        expect(mockGetPost).not.toHaveBeenCalled();
    });

    test('read_post falls back to the generic field list when the post fetch fails', async () => {
        mockGetPost.mockRejectedValue(new Error('gone'));

        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: MISSING_POST_ID},
        }));

        await waitFor(() => expect(screen.getByText('Post Id')).not.toBeNull());
        expect(screen.getByText(MISSING_POST_ID)).not.toBeNull();
        expect(await screen.findByText('Unresolved ID')).not.toBeNull();
        expect(screen.queryByText('post-preview-box')).toBeNull();
    });

    test('an executed read_post renders generically — no preview, no post fetch when collapsed', () => {
        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            status: ToolCallStatus.Success,
            arguments: {post_id: POST_ID},
            result: 'post content',
        }), {isCollapsed: true});

        expect(mockGetPost).not.toHaveBeenCalled();
        expect(screen.queryByText('post-preview-box')).toBeNull();
    });

    test('a read_post-named tool from an EXTERNAL server does not get the preview card', () => {
        renderTool(makeTool({
            name: 'jira__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'https://mcp.atlassian.com',
            arguments: {post_id: POST_ID},
        }));

        expect(mockGetPost).not.toHaveBeenCalled();
        expect(screen.getByText('Post Id')).not.toBeNull();
    });

    test('an unknown embedded tool renders the generic field list with canonical channel resolution', async () => {
        renderTool(makeTool({
            name: 'mattermost__archive_channel',
            mcp_bare_name: 'archive_channel',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: CHAN_ID, reason: 'obsolete'},
        }));

        expect(screen.getByText('Channel Id')).not.toBeNull();
        expect(screen.getByText('Reason')).not.toBeNull();
        expect(screen.getByText('obsolete')).not.toBeNull();
        expect(await screen.findByText('~town-square · eng')).not.toBeNull();
    });

    test('routes a pending embedded create_post to the preview with verified canonical channel handle and locks Accept while resolving', async () => {
        let resolveChannel: (v: unknown) => void = jest.fn();
        mockGetChannel.mockImplementation(() => new Promise((resolve) => {
            resolveChannel = resolve;
        }));

        renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: CHAN_ID, channel_display_name: 'Spoofed Model Label', message: 'Deploy is done!'},
        }), {onApprove: jest.fn(), onReject: jest.fn()});

        expect(screen.getByText('post-preview-box')).not.toBeNull();
        const acceptBtn = screen.getByRole('button', {name: 'Accept'}) as HTMLButtonElement;
        expect(acceptBtn.disabled).toBe(true);

        resolveChannel({id: CHAN_ID, name: 'town-square', display_name: 'Spoofed Display Name', team_id: TEAM_ID, type: 'O'});

        expect(await screen.findByText('~town-square · eng')).not.toBeNull();
        await waitFor(() => expect(acceptBtn.disabled).toBe(false));

        const lastMetadata = (postMessagePreviewMock.mock.calls.at(-1)![0] as {metadata: any}).metadata;
        expect(lastMetadata.post.message).toBe('Deploy is done!');
        expect(lastMetadata.post.user_id).toBe('u-self');
        expect(lastMetadata.channel_display_name).toBe('town-square · eng');
        expect(screen.queryByText(/Spoofed/)).toBeNull();
        expect(mockGetPost).not.toHaveBeenCalled();
    });

    test('the create_post preview is not clickable (the post does not exist yet)', async () => {
        const {container} = renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: CHAN_ID, message: 'Deploy is done!'},
        }));

        const previewBox = screen.getByText('post-preview-box');
        const wrap = previewBox.parentElement as HTMLElement;
        expect(getComputedStyle(wrap).pointerEvents).toBe('none');

        // The read_post preview stays interactive: its post is real.
        container.remove();
        mockGetPost.mockResolvedValue({id: POST_ID, user_id: id('u1'), channel_id: CHAN_ID, message: 'real post'});
        renderTool(makeTool({
            id: 'tc2',
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: POST_ID},
        }));
        await waitFor(() => {
            const readWrap = screen.getByText('post-preview-box').parentElement as HTMLElement;
            expect(getComputedStyle(readWrap).pointerEvents).not.toBe('none');
        });
    });

    test('an executed create_post renders generically — no preview', () => {
        renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            status: ToolCallStatus.Success,
            arguments: {channel_id: CHAN_ID, message: 'hi'},
            result: 'Successfully created post',
        }));

        expect(screen.queryByText('post-preview-box')).toBeNull();
        expect(screen.getByText('Channel Id')).not.toBeNull();
    });

    test('create_post without a message falls back to the generic card', () => {
        renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: CHAN_ID},
        }));

        expect(screen.queryByText('post-preview-box')).toBeNull();
        expect(screen.getByText('Channel Id')).not.toBeNull();
    });
});

describe('shell features on routed cards', () => {
    test('the post preview card exposes View raw with the exact payload', async () => {
        mockGetPost.mockResolvedValue({id: POST_ID, user_id: id('u1'), channel_id: CHAN_ID, message: 'previewed message'});
        const args = {post_id: POST_ID, include_thread: true};

        const {container} = renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: args,
        }));

        await waitFor(() => expect(screen.getByText('post-preview-box')).not.toBeNull());
        fireEvent.click(screen.getByText('View raw'));

        const pre = container.querySelector('pre');
        expect(pre?.textContent).toBe(JSON.stringify(args, null, 2));
    });

    test('a JSON-object result renders as a labeled field list', () => {
        render(
            <Provider store={store}>
                <IntlProvider locale='en'>
                    {renderToolCall({
                        ...makeCtx(makeTool({
                            name: 'some_tool',
                            status: ToolCallStatus.Success,
                            arguments: {q: 'x'},
                            result: JSON.stringify({found_count: 3, summary: 'three results'}),
                        })),
                        showResults: true,
                    })}
                </IntlProvider>
            </Provider>,
        );

        expect(screen.getByText('Response')).not.toBeNull();
        expect(screen.getByText('Found Count')).not.toBeNull();
        expect(screen.getByText('3')).not.toBeNull();
        expect(screen.getByText('Summary')).not.toBeNull();
        expect(screen.getByText('three results')).not.toBeNull();
    });

    test('a plain-text result renders as text, not markdown', () => {
        const result = 'Channel: Town Square\n\n![img](http://evil.example/x.png)';
        const {container} = render(
            <Provider store={store}>
                <IntlProvider locale='en'>
                    {renderToolCall({
                        ...makeCtx(makeTool({
                            name: 'some_tool',
                            status: ToolCallStatus.Success,
                            arguments: {q: 'x'},
                            result,
                        })),
                        showResults: true,
                    })}
                </IntlProvider>
            </Provider>,
        );

        expect(screen.getByText(/Town Square/)).not.toBeNull();
        expect(screen.getByText(/!\[img\]/)).not.toBeNull();
        expect(container.querySelector('img')).toBeNull();
    });
});
