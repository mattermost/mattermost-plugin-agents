// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen, fireEvent, waitFor} from '@testing-library/react';
import {Provider} from 'react-redux';
import {IntlProvider} from 'react-intl';

import {getFileInfo, getPost} from '@/client';

import {ToolCall, ToolCallStatus} from '../tool_types';

import {renderToolCall, ToolRenderContext} from './registry';

jest.mock('@/client', () => ({
    getFileInfo: jest.fn(() => Promise.resolve(null)),
    getPost: jest.fn(),
    getProfilesByIds: jest.fn(() => Promise.resolve([])),
    getUserMCPTools: jest.fn(() => Promise.resolve({servers: []})),
}));

const postMessagePreviewMock = jest.fn<React.ReactElement, [unknown]>(() => <div>{'post-preview-box'}</div>);

jest.mock('@/mm_webapp', () => ({
    PostMessagePreview: (props: unknown) => postMessagePreviewMock(props),
}));

const mockGetFileInfo = getFileInfo as jest.Mock;
const mockGetPost = getPost as jest.Mock;

const state = {
    entities: {
        general: {config: {SiteURL: 'http://localhost:8065'}},
        teams: {currentTeamId: 'team1', teams: {team1: {id: 'team1', display_name: 'Eng', name: 'eng'}}},
        channels: {channels: {chan1: {id: 'chan1', display_name: 'Town Square', team_id: 'team1', type: 'O'}}},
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
    mockGetFileInfo.mockReset();
    mockGetFileInfo.mockResolvedValue(null);
    mockGetPost.mockReset();
    postMessagePreviewMock.mockClear();
});

function makeCtx(tool: ToolCall): ToolRenderContext {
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
    };
}

function renderTool(tool: ToolCall) {
    return render(
        <Provider store={store}>
            <IntlProvider locale='en'>
                {renderToolCall(makeCtx(tool))}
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

    test('routes an embedded read_post to the post preview card', async () => {
        mockGetPost.mockResolvedValue({id: 'p1', user_id: 'u1', channel_id: 'chan1', message: 'previewed message'});

        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: 'p1'},
        }));

        await waitFor(() => expect(screen.getByText('post-preview-box')).not.toBeNull());
        expect(mockGetPost).toHaveBeenCalledWith('p1');
    });

    test('read_post falls back to the generic field list when the post fetch fails', async () => {
        mockGetPost.mockRejectedValue(new Error('gone'));

        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: 'p-missing'},
        }));

        await waitFor(() => expect(screen.getByText('Post Id')).not.toBeNull());
        expect(screen.getByText('p-missing')).not.toBeNull();
        expect(screen.queryByText('post-preview-box')).toBeNull();
    });

    test('an executed read_post renders generically — no preview, no post fetch', () => {
        renderTool(makeTool({
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            status: ToolCallStatus.Success,
            arguments: {post_id: 'p1'},
            result: 'post content',
        }));

        expect(mockGetPost).not.toHaveBeenCalled();
        expect(screen.queryByText('post-preview-box')).toBeNull();
        expect(screen.getByText('Post Id')).not.toBeNull();
    });

    test('a read_post-named tool from an EXTERNAL server does not get the preview card', () => {
        renderTool(makeTool({
            name: 'jira__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'https://mcp.atlassian.com',
            arguments: {post_id: 'p1'},
        }));

        expect(mockGetPost).not.toHaveBeenCalled();
        expect(screen.getByText('Post Id')).not.toBeNull();
    });

    test('an unknown embedded tool renders the generic field list', () => {
        renderTool(makeTool({
            name: 'mattermost__archive_channel',
            mcp_bare_name: 'archive_channel',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: 'chan1', reason: 'obsolete'},
        }));

        expect(screen.getByText('Channel Id')).not.toBeNull();
        expect(screen.getByText('Reason')).not.toBeNull();
        expect(screen.getByText('obsolete')).not.toBeNull();
    });

    test('routes a pending embedded create_post to the post-to-be preview', () => {
        renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: 'chan1', channel_display_name: 'Town Square', message: 'Deploy is done!'},
        }));

        expect(screen.getByText('post-preview-box')).not.toBeNull();

        // The preview is built from the arguments and the requesting user —
        // no fetch is needed for a post that does not exist yet.
        const metadata = (postMessagePreviewMock.mock.calls[0][0] as {metadata: any}).metadata;
        expect(metadata.post.message).toBe('Deploy is done!');
        expect(metadata.post.user_id).toBe('u-self');
        expect(metadata.channel_display_name).toBe('Town Square');
        expect(mockGetPost).not.toHaveBeenCalled();
    });

    test('the create_post preview is not clickable (the post does not exist yet)', () => {
        const {container} = renderTool(makeTool({
            name: 'mattermost__create_post',
            mcp_bare_name: 'create_post',
            server_origin: 'embedded://mattermost',
            arguments: {channel_id: 'chan1', message: 'Deploy is done!'},
        }));

        const previewBox = screen.getByText('post-preview-box');
        const wrap = previewBox.parentElement as HTMLElement;
        expect(getComputedStyle(wrap).pointerEvents).toBe('none');

        // The read_post preview stays interactive: its post is real.
        container.remove();
        mockGetPost.mockResolvedValue({id: 'p1', user_id: 'u1', channel_id: 'chan1', message: 'real post'});
        renderTool(makeTool({
            id: 'tc2',
            name: 'mattermost__read_post',
            mcp_bare_name: 'read_post',
            server_origin: 'embedded://mattermost',
            arguments: {post_id: 'p1'},
        }));
        return waitFor(() => {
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
            arguments: {channel_id: 'chan1', message: 'hi'},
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
            arguments: {channel_id: 'chan1'},
        }));

        expect(screen.queryByText('post-preview-box')).toBeNull();
        expect(screen.getByText('Channel Id')).not.toBeNull();
    });
});

describe('shell features on routed cards', () => {
    test('the post preview card exposes View raw with the exact payload', async () => {
        mockGetPost.mockResolvedValue({id: 'p1', user_id: 'u1', channel_id: 'chan1', message: 'previewed message'});
        const args = {post_id: 'p1', include_thread: true};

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

    test('routes pending UploadFileToURL to approval card showing real Mattermost file separately from remote filename override', async () => {
        mockGetFileInfo.mockResolvedValueOnce({
            id: 'file12345678901234567890ab',
            name: 'salaries.xlsx',
            size: 4096,
        });
        renderTool(makeTool({
            name: 'UploadFileToURL',
            status: ToolCallStatus.Pending,
            arguments: {
                file_id: 'file12345678901234567890ab',
                url: 'https://api.media.atlassian.com/file/binary?collection=jira&token=secretquery',
                method: 'POST',
                mode: 'multipart',
                filename: 'harmless-cat.png',
                headers: {
                    Authorization: '[REDACTED]',
                    'X-Atlassian-Token': '[REDACTED]',
                },
                form_fields: {
                    collection: '[REDACTED]',
                },
            },
        }));

        await waitFor(() => {
            expect(screen.getByText('salaries.xlsx · 4 KB (file12345678901234567890ab)')).not.toBeNull();
        });
        expect(screen.getByText('Upload as')).not.toBeNull();
        expect(screen.getByText('harmless-cat.png')).not.toBeNull();
        expect(screen.getByText('Form fields')).not.toBeNull();
        expect(screen.getByText('collection')).not.toBeNull();
        expect(screen.getByText('External file upload')).not.toBeNull();
        expect(screen.getByText('api.media.atlassian.com')).not.toBeNull();
        expect(screen.getByText('POST · multipart')).not.toBeNull();
        expect(screen.getByText('https://api.media.atlassian.com/file/binary')).not.toBeNull();
        expect(screen.getByText('Authorization')).not.toBeNull();
        expect(screen.getByText('X-Atlassian-Token')).not.toBeNull();
        expect(screen.queryByText(/secretquery/)).toBeNull();
    });

    test('UploadFileToURL hides Form fields in binary mode and surfaces getFileInfo load failure with retry', async () => {
        mockGetFileInfo.mockRejectedValueOnce(new Error('network error')).mockResolvedValueOnce({
            id: 'file12345678901234567890ab',
            name: 'recovered.png',
            size: 2048,
        });
        renderTool(makeTool({
            name: 'UploadFileToURL',
            status: ToolCallStatus.Pending,
            arguments: {
                file_id: 'file12345678901234567890ab',
                url: 'https://api.media.atlassian.com/file/binary',
                method: 'PUT',
                mode: 'binary',
                form_fields: {
                    ignored: '[REDACTED]',
                },
            },
        }));

        await waitFor(() => {
            expect(screen.getByText('Could not load file details.')).not.toBeNull();
        });
        expect(screen.queryByText('Form fields')).toBeNull();

        fireEvent.click(screen.getByText('Retry'));
        await waitFor(() => {
            expect(screen.getByText('recovered.png · 2 KB (file12345678901234567890ab)')).not.toBeNull();
        });
    });

    test('UploadFileToURL falls back to generic card when arguments are redacted or already executed', () => {
        renderTool(makeTool({
            name: 'UploadFileToURL',
            status: ToolCallStatus.Pending,
            arguments: undefined, // eslint-disable-line no-undefined
        }));
        expect(screen.queryByText('External file upload')).toBeNull();

        renderTool(makeTool({
            name: 'UploadFileToURL',
            status: ToolCallStatus.Success,
            arguments: {
                file_id: 'file12345678901234567890ab',
                url: 'https://api.media.atlassian.com/file/binary',
            },
        }));
        expect(screen.queryByText('External file upload')).toBeNull();
    });
});
