// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useState} from 'react';

import {getPost} from '@/client';
import {isValidId} from '@/utils/ids';

import {ToolCall} from '../../tool_types';
import ToolCard from '../../tool_card';
import ToolArguments from '../../tool_arguments';
import {PostPreview} from '../../post_preview';
import ToolCardShell, {RichCardProps} from '../tool_card_shell';

import {PreviewWrap, isAwaitingDecision} from './common';

interface ReadPostParsed {
    postId: string;
}

function parseReadPost(args: ToolCall['arguments']): ReadPostParsed | null {
    if (args == null || typeof args !== 'object' || Array.isArray(args)) {
        return null;
    }
    const postId = (args as {[key: string]: unknown}).post_id;
    if (!isValidId(postId)) {
        return null;
    }
    return {postId};
}

interface FetchedPost {
    userId: string;
    channelId: string;
    message: string;
}

/**
 * Card for read_post: while the call awaits approval, shows the referenced
 * post as a Mattermost permalink-style preview so the user sees what the tool
 * will actually read, and locks Accept until the preview resolves or falls
 * back. Falls back to the generic card when the call has already executed,
 * when post_id is malformed, or when the post can't be fetched.
 */
const ReadPostPreviewCard: React.FC<RichCardProps> = (props) => {
    const parsed = parseReadPost(props.tool.arguments);
    const awaiting = isAwaitingDecision(props.tool);
    const postId = awaiting ? parsed?.postId : undefined; // eslint-disable-line no-undefined

    const [post, setPost] = useState<FetchedPost | null>(null);
    const [failed, setFailed] = useState(false);

    useEffect(() => {
        let cancelled = false;
        setPost(null);
        setFailed(false);
        if (postId) {
            getPost(postId).then((fetched) => {
                if (cancelled) {
                    return;
                }
                if (fetched?.id !== postId) {
                    setFailed(true);
                    return;
                }
                setPost({userId: fetched.user_id, channelId: fetched.channel_id, message: fetched.message});
            }).catch(() => {
                if (!cancelled) {
                    setFailed(true);
                }
            });
        }
        return () => {
            cancelled = true;
        };
    }, [postId]);

    if (!parsed || failed || !awaiting) {
        return <ToolCard {...props}/>;
    }

    const isResolving = Boolean(postId) && !post;

    return (
        <ToolCardShell
            {...props}
            isResolving={isResolving}
        >
            {post ? (
                <PreviewWrap>
                    <PostPreview
                        postId={parsed.postId}
                        userId={post.userId}
                        channelId={post.channelId}
                        content={post.message}
                    />
                </PreviewWrap>
            ) : (
                <ToolArguments arguments={props.tool.arguments}/>
            )}
        </ToolCardShell>
    );
};

export default ReadPostPreviewCard;
