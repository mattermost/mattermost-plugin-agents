// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useMemo} from 'react';

import ToolArguments, {toolArgumentEntries} from './tool_arguments';
import ToolCardShell, {RichCardProps} from './tool_renderers/tool_card_shell';
import {isAwaitingDecision} from './tool_renderers/posts/common';
import {useResolvedIds} from './use_resolved_ids';

/**
 * ToolCard is the generic tool renderer: the shared approval shell with the
 * arguments rendered as the readable field list. Rich per-tool cards reuse the
 * same shell (ToolCardShell) but supply their own arguments body.
 */
const ToolCard: React.FC<RichCardProps> = (props) => {
    const entries = useMemo(() => toolArgumentEntries(props.tool.arguments), [props.tool.arguments]);

    // Always resolve pending cards awaiting a decision so collapsing cannot
    // bypass the Accept lock; collapsed historical/auto-approved cards wait
    // until expanded so they add zero lookup latency.
    const shouldResolve = props.showArguments && (!props.isCollapsed || isAwaitingDecision(props.tool));
    const resolved = useResolvedIds(entries, props.tool, shouldResolve);

    return (
        <ToolCardShell
            {...props}
            isResolving={resolved.isResolving}
        >
            <ToolArguments
                arguments={props.tool.arguments}
                tool={props.tool}
                resolved={resolved}
            />
        </ToolCardShell>
    );
};

export default ToolCard;
