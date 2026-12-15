// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useId, useState} from 'react';
import {useIntl} from 'react-intl';
import {useStore} from 'react-redux';
import styled from 'styled-components';
import PencilOutlineIcon from '@mattermost/compass-icons/components/pencil-outline';
import PlusIcon from '@mattermost/compass-icons/components/plus';
import SyncIcon from '@mattermost/compass-icons/components/sync';

import {GlobalState} from '@mattermost/types/store';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {IconButton} from '@mattermost/compass-ui/components/icon-button';
import {PopoverMenu, PopoverMenuGroup} from '@mattermost/compass-ui/components/popover-menu';
import {UserAvatar} from '@mattermost/compass-ui/components/user-avatar';
import {WithTooltip} from '@mattermost/shared/components/tooltip';

import {getProfilePictureUrl} from '@/client';
import type {LLMBot} from '@/bots';
import Dropdown, {TooltipTrigger} from '@/components/dropdown';
import {noMotionWhenReduced} from '@/components/llmbot_post/motion';
import {handleMenuNavigation} from '@/components/menu/menu_keyboard';
import {AgentPickerList, IconMenuItem} from '@/components/menu/menu_parts';
import Submenu from '@/components/menu/submenu';
import {useFocusMenuOnOpen} from '@/components/menu/use_focus_menu_on_open';
import ContextUsageIndicator from '@/components/rhs/context_usage_indicator';
import ToolProviderPopover from '@/components/tool_providers/tool_provider_popover';
import {renameAIThread} from '@/hooks/use_agent_threads';
import {useConversation} from '@/hooks/use_conversation';
import {useConversationIdForThread} from '@/hooks/use_conversation_id_for_thread';
import {useMenuTransition} from '@/hooks/use_menu_transition';

import AgentChatNameMenu from './agent_chat_name_menu';
import AgentChatRenameDialog from './agent_chat_rename_dialog';
import {chatTitle} from './chat_title';
import ChatTitleDropdown from './chat_title_dropdown';

// 'page' is the Agents product's chat header (a <header> bar with the level-1 heading); 'rhs' the
// RHS title, which sits in the host's own header; 'embed' is the compact cross-plugin embed bar.
export type ChatTitleSurface = 'page' | 'rhs' | 'embed';

interface BaseTitleBarProps {
    bot: LLMBot;

    // The open chat, once it is known to be this agent's (the chat menu and the context ring act on it).
    rootId?: string;

    // A chat is open, even while it is still loading and its rootId is not yet validated. The new-chat
    // features (tools, switching agent) follow this, not rootId. Defaults to whether rootId is set.
    inThread?: boolean;

    // The agents a new chat can switch to.
    bots: LLMBot[];
}

interface StandardTitleBarProps extends BaseTitleBarProps {
    surface: 'page' | 'rhs';
    onSwitchAgent: (bot: LLMBot) => void;
    onSelectChat: (rootId: string) => void;

    // Starts a new chat with this agent.
    onNewChat: () => void;
    onViewAll: () => void;

    // Opens every agent's chats. The RHS passes the header Back handler; the title bar offers it
    // on the RHS surface (new chat and open chat).
    onShowAllChats?: () => void;

    // Present only when the current user may edit this agent.
    onOpenSettings?: () => void;

    // Before the avatar (the RHS's Back button).
    leading?: React.ReactNode;
}

interface EmbedTitleBarProps extends BaseTitleBarProps {
    surface: 'embed';
    onSwitchAgent?: (bot: LLMBot) => void;

    // Renders the title as a level-1 heading (true for page layout, false for panel layout).
    heading?: boolean;
}

type AgentChatTitleBarProps = StandardTitleBarProps | EmbedTitleBarProps;

const TEST_IDS: Record<ChatTitleSurface, {menu: string; newChat: string}> = {
    page: {menu: 'agent-chat-menu-button', newChat: 'agent-chat-new-chat-button'},
    rhs: {menu: 'bot-selector-rhs', newChat: 'new-chat'},
    embed: {menu: 'agent-chat-menu-button', newChat: 'agent-chat-new-chat-button'},
};

const EMBED_AGENTS_LIST_MAX_HEIGHT = 200;

interface EmbedTitleMenuProps {
    bot: LLMBot;
    rootId?: string;
    inThread: boolean;
    conversationId: string;
    bots: LLMBot[];
    onSwitchAgent?: (bot: LLMBot) => void;
    heading: boolean;
    testId: string;
}

// Compact name menu for the 'embed' surface: only Rename chat in an open thread,
// or Switch agent in a new chat when multiple bots and onSwitchAgent are provided.
const EmbedTitleMenu = ({bot, rootId, inThread, conversationId, bots, onSwitchAgent, heading, testId}: EmbedTitleMenuProps) => {
    const intl = useIntl();
    const store = useStore<GlobalState>();
    const [menuOpen, setMenuOpenState] = useState(false);
    const menu = useMenuTransition(menuOpen);
    const [agentsSubmenu, setAgentsSubmenu] = useState<{open: boolean; focus: boolean}>({open: false, focus: false});
    const [renameOpen, setRenameOpen] = useState(false);
    const [renamedTitle, setRenamedTitle] = useState<{conversationId: string; title: string} | null>(null);
    const menuId = `agent-chat-embed-menu-${useId().replace(/:/g, '')}`;

    const setMenuOpen = useCallback((next: boolean) => {
        setMenuOpenState(next);
        if (!next) {
            setAgentsSubmenu({open: false, focus: false});
        }
    }, []);

    useFocusMenuOnOpen(menuOpen, menuId);

    const {conversation} = useConversation(conversationId);
    const currentTitle = renamedTitle?.conversationId === conversationId ? renamedTitle.title : (conversation?.title ?? '');
    const hasChat = Boolean(rootId && conversationId);

    const title = rootId ? chatTitle(intl, currentTitle) : '';
    const nameLabel = rootId ? title : bot.displayName;
    const menuLabel = rootId ?
        intl.formatMessage({defaultMessage: '{title}, {name} options'}, {title, name: bot.displayName}) :
        intl.formatMessage({defaultMessage: '{name} options'}, {name: bot.displayName});

    const switchable = !inThread && onSwitchAgent && bots.length > 1 ? {bots, onSwitch: onSwitchAgent} : null;
    const hasMenuItems = Boolean(rootId || switchable);

    const handleRenameSubmit = useCallback(async (nextTitle: string) => {
        if (!conversationId) {
            return;
        }
        await renameAIThread(store, conversationId, nextTitle);
        setRenamedTitle({conversationId, title: nextTitle});
        setRenameOpen(false);
    }, [conversationId, store]);

    if (!hasMenuItems) {
        return (
            <StaticTitle
                as={heading ? 'h1' : 'span'}
                title={nameLabel}
                data-testid='agent-chat-static-title'
            >
                {nameLabel}
            </StaticTitle>
        );
    }

    const agentsLabel = intl.formatMessage({defaultMessage: 'Switch agent'});

    return (
        <>
            <Dropdown
                isOpen={menu.rendered}
                onOpenChange={setMenuOpen}
                placement='bottom-start'
                target={(
                    <ChatTitleDropdown
                        label={nameLabel}
                        ariaLabel={menuLabel}
                        expanded={menuOpen}
                        onClick={() => setMenuOpen(!menuOpen)}
                        testId={testId}
                        heading={heading}
                    />
                )}
            >
                <PopoverMenu
                    id={menuId}
                    open={menuOpen}
                    onExited={menu.onExited}
                    role='menu'
                    aria-label={menuLabel}
                    onKeyDown={handleMenuNavigation}
                >
                    <PopoverMenuGroup>
                        {switchable && (
                            <Submenu
                                label={agentsLabel}
                                icon={<SyncIcon/>}
                                menuLabel={agentsLabel}
                                data-testid='agent-chat-switch-agent'
                                open={agentsSubmenu.open}
                                focusOnOpen={agentsSubmenu.open && agentsSubmenu.focus}
                                onOpen={(focus) => setAgentsSubmenu({open: true, focus})}
                                onClose={() => setAgentsSubmenu({open: false, focus: false})}
                            >
                                <AgentPickerList
                                    bots={switchable.bots}
                                    activeId={bot.id}
                                    maxHeight={EMBED_AGENTS_LIST_MAX_HEIGHT}
                                    onPick={(other) => {
                                        setMenuOpen(false);
                                        if (other.id !== bot.id) {
                                            switchable.onSwitch(other);
                                        }
                                    }}
                                />
                            </Submenu>
                        )}
                        {rootId && (
                            <IconMenuItem
                                icon={<PencilOutlineIcon/>}
                                label={intl.formatMessage({defaultMessage: 'Rename chat'})}
                                disabled={!hasChat}
                                onClick={() => {
                                    setMenuOpen(false);
                                    setRenameOpen(true);
                                }}
                            />
                        )}
                    </PopoverMenuGroup>
                </PopoverMenu>
            </Dropdown>
            <AgentChatRenameDialog
                show={renameOpen}
                initialTitle={currentTitle}
                onSubmit={handleRenameSubmit}
                onClose={() => setRenameOpen(false)}
            />
        </>
    );
};

// The title of an agent chat, shared across the product page, the RHS, and the
// compact cross-plugin embed surface.
const AgentChatTitleBar = (props: AgentChatTitleBarProps) => {
    const {surface, bot, rootId, inThread = Boolean(rootId), bots} = props;
    const conversationId = useConversationIdForThread(rootId);
    const testIds = TEST_IDS[surface];

    if (surface === 'embed') {
        const heading = props.heading ?? false;
        return (
            <PageHeader
                $bordered={inThread}
                aria-label={bot.displayName}
            >
                <PageTitle>
                    <UserAvatar
                        src={getProfilePictureUrl(bot.id, bot.lastIconUpdate)}
                        alt=''
                        aria-hidden='true'
                        name={bot.displayName}
                        size='24'
                    />
                    <EmbedTitleMenu
                        bot={bot}
                        rootId={rootId}
                        inThread={inThread}
                        conversationId={conversationId}
                        bots={bots}
                        onSwitchAgent={props.onSwitchAgent}
                        heading={heading}
                        testId={testIds.menu}
                    />
                    {rootId && (
                        <AgentName data-testid='agent-chat-agent-name'>
                            {bot.displayName}
                        </AgentName>
                    )}
                </PageTitle>
                <Actions>
                    {inThread && conversationId && <ContextUsageIndicator conversationId={conversationId}/>}
                </Actions>
            </PageHeader>
        );
    }

    const {onSwitchAgent, onSelectChat, onNewChat, onViewAll, onShowAllChats, onOpenSettings, leading} = props;

    // Tools are for the new-chat state, and not for service account agents (no per-user connections
    // or preferences to manage).
    const showTools = !inThread && bot.useServiceAccountAuth !== true;

    const title = (
        <>
            <UserAvatar
                src={getProfilePictureUrl(bot.id, bot.lastIconUpdate)}
                alt=''
                aria-hidden='true'
                name={bot.displayName}
                size='24'
            />
            <AgentChatNameMenu
                bot={bot}
                rootId={rootId}
                onOpenSettings={onOpenSettings}
                onSelectChat={onSelectChat}
                onNewChat={onNewChat}
                onViewAll={onViewAll}

                // An open chat belongs to its agent: switching starts from a new chat.
                {...(inThread ? {} : {agents: {bots, onSwitch: onSwitchAgent}})}

                // All agent chats is the RHS Back action (new chat and open chat).
                {...(surface === 'rhs' && onShowAllChats ? {onShowAllChats} : {})}

                renderTrigger={({ariaLabel, label, expanded, onClick}) => (
                    <ChatTitleDropdown
                        label={label}
                        ariaLabel={ariaLabel}
                        expanded={expanded}
                        onClick={onClick}
                        testId={testIds.menu}
                        heading={surface === 'page'}
                    />
                )}
            />
            {rootId && (
                <AgentName data-testid='agent-chat-agent-name'>
                    {bot.displayName}
                </AgentName>
            )}
        </>
    );
    const actions = (
        <Actions>
            {showTools && <ToolProviderPopover bot={bot}/>}
            {inThread && (
                <>
                    {conversationId && <ContextUsageIndicator conversationId={conversationId}/>}
                    <NewChatButton
                        onClick={onNewChat}
                        testId={testIds.newChat}
                    />
                </>
            )}
        </Actions>
    );

    if (surface === 'rhs') {
        return (
            <RHSContainer data-testid='rhs-title'>
                {leading}
                {title}
                {actions}
            </RHSContainer>
        );
    }
    return (
        <PageHeader
            $bordered={inThread}
            aria-label={bot.displayName}
        >
            <PageTitle>
                {leading}
                {title}
            </PageTitle>
            {actions}
        </PageHeader>
    );
};

// No compass token for the resting and hover washes of the text color behind New chat, which set it
// apart from the bare buttons next to the title.
const NEW_CHAT_FILL = 'rgba(var(--center-channel-color-rgb), 0.08)';
const NEW_CHAT_FILL_HOVER = 'rgba(var(--center-channel-color-rgb), 0.12)';

// The New chat button at the end of a chat title (and of the RHS chat history's title).
export const NewChatButton = ({onClick, testId}: {onClick: () => void; testId: string}) => {
    const intl = useIntl();
    const label = intl.formatMessage({defaultMessage: 'New chat'});
    return (
        <WithTooltip title={label}>
            <TooltipTrigger>
                <FilledIconButton
                    size='small'
                    padding='compact'
                    rounded={true}
                    icon={<Icon glyph={<PlusIcon/>}/>}
                    aria-label={label}
                    data-testid={testId}
                    onClick={onClick}
                />
            </TooltipTrigger>
        </WithTooltip>
    );
};

const FilledIconButton = styled(IconButton)`
    && {
        background-color: ${NEW_CHAT_FILL};
    }

    &&:hover:not(:disabled) {
        background-color: ${NEW_CHAT_FILL_HOVER};
    }
`;

// The prototype's agent-chat header: 56px bar (spacing-m padding around a 32px row).
const PageHeader = styled.header<{$bordered: boolean}>`
    /* Above the new-chat body, whose lift (translateY) can overlap this bar and block its clicks. */
    position: relative;
    z-index: 1;
    display: flex;
    box-sizing: border-box;
    flex: 0 0 auto;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-l);
    min-height: calc(var(--spacing-xxxl) + 2 * var(--spacing-m));
    padding: var(--spacing-m);
    border-bottom: var(--border-default);
    ${({$bordered}) => !$bordered && 'border-bottom-color: transparent;'}
    transition: border-color var(--duration-moderate) var(--ease-transition);

    ${noMotionWhenReduced}
`;

const PageTitle = styled.div`
    display: flex;
    flex: 1 1 auto;
    min-width: 0;
    align-items: center;
    gap: var(--spacing-xs);
    padding-inline: var(--spacing-xs);
`;

// The host pads its title area by 1.6rem on both sides (sass/layout/_sidebar-right.scss
// `.sidebar--right__title`). The title takes that padding back so it can set its own: 12px
// (--spacing-m) at the start, and 4px (--spacing-xxxs) at the end, where the New chat or tools
// button sits close to the host's own header buttons. It is a margin on this element rather than a
// rule on the host's class, so no other RHS panel is affected. Not a compass value: the 1.6rem
// mirrors host CSS.
export const HOST_TITLE_INLINE_PADDING = '1.6rem';

// min-width: 0 all the way down lets a long name ellipsize instead of pushing the host's expand,
// popout and close buttons out of the header. The host wraps the title in its own heading landmark
// (a span#rhsPanelTitle), so none is added here.
const RHSContainer = styled.span`
    display: flex;
    flex: 1 1 auto;
    min-width: 0;
    align-items: center;
    gap: var(--spacing-xxxs);
    margin-left: calc(-1 * ${HOST_TITLE_INLINE_PADDING} + var(--spacing-m));
    margin-right: calc(-1 * ${HOST_TITLE_INLINE_PADDING} + var(--spacing-xxxs));
`;

// Static non-interactive title used on the embed surface when the menu has no items.
const StaticTitle = styled.span`
    flex: 0 1 auto;
    min-width: 0;
    margin: 0;
    overflow: hidden;
    color: var(--center-channel-color);
    font-family: var(--font-family-heading);
    font-size: var(--font-size-200);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-200);
    text-overflow: ellipsis;
    white-space: nowrap;
`;

// Once a chat is open, the agent's name sits to the right of the title's dropdown, outside it:
// body-75 type in the dim text color. It gives way (ellipsis) before the title does.
const AgentName = styled.span`
    flex: 0 100 auto;
    min-width: 0;
    overflow: hidden;
    color: rgba(var(--center-channel-color-rgb), 0.64);
    font-family: var(--font-family-body);
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-regular);
    line-height: var(--line-height-75);
    text-overflow: ellipsis;
    white-space: nowrap;
`;

const Actions = styled.span`
    display: flex;
    flex: 0 0 auto;
    align-items: center;
    gap: var(--spacing-xxs);
    margin-inline-start: auto;
`;

export default AgentChatTitleBar;
