// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useMemo} from 'react';
import styled from 'styled-components';
import {FormattedMessage} from 'react-intl';
import {useSelector} from 'react-redux';

import {GlobalState} from '@mattermost/types/store';

import {PostMessagePreview} from '@/mm_webapp';

import {ToolCall} from '../../tool_types';
import {ResolvedIdBadge, toolArgumentEntries} from '../../tool_arguments';
import {ResolvedIdEntry, useResolvedIds} from '../../use_resolved_ids';
import ToolCard from '../../tool_card';
import ToolCardShell, {RichCardProps} from '../tool_card_shell';

import {PreviewWrap, isAwaitingDecision} from './common';

// The create_post preview shows a post that does not exist yet, so none of the
// preview's interactive elements (permalink jump, avatar, username) can lead
// anywhere real.
const StaticPreviewWrap = styled(PreviewWrap)`
    pointer-events: none;
`;

const TargetBar = styled.div`
    margin-top: var(--spacing-md);
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
`;

const TargetRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--spacing-xs);
    font-size: 12px;
    line-height: 20px;
`;

const TargetLabel = styled.span`
    font-weight: 600;
    color: var(--center-channel-color);
`;

const RawTargetId = styled.span`
    font-family: var(--font-family-monospace, monospace);
    color: rgba(var(--center-channel-color-rgb), 0.72);
    overflow-wrap: anywhere;
`;

interface CreatePostParsed {
    message: string;
    channelId?: string;
    rootId?: string;
}

function parseCreatePost(args: ToolCall['arguments']): CreatePostParsed | null {
    if (args == null || typeof args !== 'object' || Array.isArray(args)) {
        return null;
    }
    const obj = args as {[key: string]: unknown};
    if (typeof obj.message !== 'string' || obj.message === '') {
        return null;
    }
    return {
        message: obj.message,
        channelId: typeof obj.channel_id === 'string' && obj.channel_id !== '' ? obj.channel_id : undefined, // eslint-disable-line no-undefined
        rootId: typeof obj.root_id === 'string' && obj.root_id !== '' ? obj.root_id : undefined, // eslint-disable-line no-undefined
    };
}

const unresolvedEntry: ResolvedIdEntry = {status: 'unresolved'};

/**
 * Card for create_post: while the call awaits approval, shows the verified
 * canonical destination handle (~channel · team, DM, or GM — never the
 * user-editable display_name or model-supplied channel_display_name) and the
 * post-to-be preview. Locks Accept while destination ID resolution is in
 * flight. Falls back to the generic card when the arguments don't parse or the
 * call has already executed.
 */
const CreatePostPreviewCard: React.FC<RichCardProps> = (props) => {
    const parsed = parseCreatePost(props.tool.arguments);
    const awaiting = isAwaitingDecision(props.tool);
    const entries = useMemo(() => toolArgumentEntries(props.tool.arguments), [props.tool.arguments]);
    const resolved = useResolvedIds(entries, props.tool, Boolean(parsed) && awaiting);

    const currentUserId = useSelector((state: GlobalState) => state.entities.users.currentUserId);
    const channel = useSelector((state: GlobalState) => state.entities.channels.channels[parsed?.channelId || '']);
    const team = useSelector((state: GlobalState) => state.entities.teams.teams[channel?.team_id || '']);

    // Stable timestamp so the preview doesn't re-date itself on every render.
    const createAt = useMemo(() => Date.now(), []);

    if (!parsed || !awaiting) {
        return <ToolCard {...props}/>;
    }

    const channelEntry = parsed.channelId ? (resolved.lookup('channel_id', parsed.channelId) ?? unresolvedEntry) : null;
    const rootEntry = parsed.rootId ? (resolved.lookup('root_id', parsed.rootId) ?? unresolvedEntry) : null;
    const canonicalChannelHandle = channelEntry?.status === 'resolved' ? (channelEntry.hint.handle ?? null) : null;

    // PostMessagePreview prepends "~" before channel_display_name, so strip
    // our leading "~" to avoid rendering "~~channel · team".
    const previewChannelLabel = canonicalChannelHandle ? canonicalChannelHandle.replace(/^~/, '') : null;

    return (
        <ToolCardShell
            {...props}
            isResolving={resolved.isResolving}
        >
            {(channelEntry || rootEntry) && (
                <TargetBar>
                    {channelEntry && parsed.channelId && (
                        <TargetRow>
                            <TargetLabel>
                                <FormattedMessage
                                    id='ai.tool_call.create_post.channel_target'
                                    defaultMessage='Channel'
                                />
                            </TargetLabel>
                            <ResolvedIdBadge entry={channelEntry}/>
                            <RawTargetId>{parsed.channelId}</RawTargetId>
                        </TargetRow>
                    )}
                    {rootEntry && parsed.rootId && (
                        <TargetRow>
                            <TargetLabel>
                                <FormattedMessage
                                    id='ai.tool_call.create_post.reply_target'
                                    defaultMessage='Reply to'
                                />
                            </TargetLabel>
                            <ResolvedIdBadge entry={rootEntry}/>
                            <RawTargetId>{parsed.rootId}</RawTargetId>
                        </TargetRow>
                    )}
                </TargetBar>
            )}
            <StaticPreviewWrap>
                <PostMessagePreview
                    metadata={{
                        channel_display_name: previewChannelLabel,
                        channel_id: parsed.channelId ?? '',
                        channel_type: channel?.type,
                        post_id: '',
                        team_name: team?.name ?? '',
                        post: {
                            id: '',
                            message: parsed.message,
                            user_id: currentUserId,
                            channel_id: parsed.channelId ?? '',
                            create_at: createAt,
                        },
                    }}
                />
            </StaticPreviewWrap>
        </ToolCardShell>
    );
};

export default CreatePostPreviewCard;
