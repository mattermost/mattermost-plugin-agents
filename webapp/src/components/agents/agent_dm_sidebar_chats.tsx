// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useMemo} from 'react';
import {useSelector} from 'react-redux';
import {createGlobalStyle} from 'styled-components';

import type {Channel} from '@mattermost/types/channels';
import {GlobalState} from '@mattermost/types/store';

import {openChatRootId} from '@/agent_dm_open_chat';
import {dmOtherUserId} from '@/agent_dm_view';
import {useBotlist} from '@/bots';

import {buildAgentDMPath} from './agent_dm_route';
import {QUIET_OPACITY} from './agent_threads_list';
import {AgentThreadsSection} from './product_sidebar';
import {getHistory} from './use_agents_route';

export interface AgentDMSidebarChatsProps {
    channel: Channel;
    currentTeamName: string;
    isCurrentChannel: boolean;
}

// The agent's sidebar controls (collapse/expand chevron, [+] new chat) and recent chats nested
// under its DM item in the host's channel sidebar (registerSidebarChannelChildrenComponent),
// sharing AgentThreadsSection with the Agents product sidebar.
const AgentDMSidebarChats = ({channel, currentTeamName, isCurrentChannel}: AgentDMSidebarChatsProps) => {
    const currentUserId = useSelector<GlobalState, string>((state) => state.entities.users.currentUserId);
    const {bots} = useBotlist();
    const botId = dmOtherUserId(channel.name, currentUserId);
    const bot = useMemo(() => bots?.find((b) => b.id === botId) ?? null, [bots, botId]);

    // The bots list lacks the DM channel of a DM opened after it was fetched; this channel is it.
    const listBots = useMemo(() => (bot ? [{...bot, dmChannelID: channel.id}] : null), [bot, channel.id]);

    const openRootId = useSelector<GlobalState, string>((state) => (isCurrentChannel ? openChatRootId(state, channel.id) : ''));

    const toChat = useCallback((_botId: string, rootId?: string) => {
        if (!bot) {
            return;
        }
        const history = getHistory();
        const target = buildAgentDMPath(currentTeamName, bot.username, rootId);
        if (isCurrentChannel && !rootId && !openRootId && history?.location?.pathname === target) {
            return;
        }
        history?.push(target);
    }, [bot, currentTeamName, isCurrentChannel, openRootId]);

    if (!listBots) {
        return null;
    }

    return (
        <>
            <AgentDMSidebarHostStyle/>
            <AgentThreadsSection
                bots={listBots}
                activeBotId={isCurrentChannel ? botId : undefined} // eslint-disable-line no-undefined
                activeRootId={openRootId}
                onSelectThread={toChat}
                onNewChat={toChat}
                hostAgentRow={true}
            />
        </>
    );
};

// Positions the shared chevron and new-chat controls onto the host's 32px DM row above the nested
// chats, keeps room on the right so the DM name and host menu don't collide with [+], and treats
// the host row and its overlaid controls as one hover/focus target.
const AgentDMSidebarHostStyle = createGlobalStyle`
    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) {
        position: relative;
    }

    #SidebarContainer .SidebarChannel.hasChildren:not(.collapsed):has([data-agent-dm-row-control]:focus-within) {
        overflow: visible;
    }

    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) .SidebarLink,
    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) .SidebarLink:hover,
    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) .SidebarLink.menuOpen {
        padding-right: calc(var(--spacing-l) + var(--spacing-xxl) + var(--spacing-xxxs));
    }

    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) .SidebarLink:hover .SidebarMenu_menuButton,
    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]) .SidebarLink.menuOpen .SidebarMenu_menuButton {
        margin-right: 0;
    }

    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]):has(
        .SidebarLink:hover,
        .SidebarLink:focus-within,
        .SidebarLink.menuOpen,
        [data-agent-dm-row-control]:hover,
        [data-agent-dm-row-control]:focus-within
    ) .SidebarLink:not(.selected) {
        background-color: var(--sidebar-text-hover-bg);
    }

    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]):has(
        .SidebarLink:hover,
        .SidebarLink:focus-within,
        .SidebarLink.menuOpen,
        [data-agent-dm-row-control]:hover,
        [data-agent-dm-row-control]:focus-within
    ) [data-agent-dm-chevron] {
        opacity: ${QUIET_OPACITY};
    }

    #SidebarContainer .SidebarChannel.hasChildren:has([data-agent-dm-sidebar]):has(
        .SidebarLink:hover,
        .SidebarLink:focus-within,
        .SidebarLink.menuOpen,
        [data-agent-dm-row-control]:hover,
        [data-agent-dm-row-control]:focus-within
    ) [data-agent-dm-new-chat] {
        opacity: 1;
    }
`;

export default AgentDMSidebarChats;
