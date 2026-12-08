// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Store, UnknownAction} from 'redux';
import styled from 'styled-components';
import {FormattedMessage, IntlShape, createIntl} from 'react-intl';

import {GlobalState} from '@mattermost/types/store';
import {CodeTagsIcon, FileCodeOutlineIcon} from '@mattermost/compass-icons/components';

// Compass design tokens. Hosts older than the compass-ui rollout don't load
// them, so the plugin brings its own. Never import the standalone variant: it
// overrides the user's theme colors.
import '@mattermost/compass-ui/styles';
import '@/styles/compass_label_overrides.css';

//@ts-ignore it exists
import aiIcon from '../../assets/bot_icon.png';

import manifest from '@/manifest';
import {PluginWebSocketMessage} from '@/types';

import {LLMBotPost, PostUpdateWebsocketMessage} from './components/llmbot_post/llmbot_post';
import PostMenu from './components/post_menu';
import IconThreadSummarization from './components/assets/icon_thread_summarization';
import IconReactForMe from './components/assets/icon_react_for_me';
import RHS from './components/rhs/rhs';
import RHSTitle from './components/rhs/rhs_title';
import ChannelArtifactsRHS, {ChannelArtifactsRHSTitle} from './components/channel_artifacts/channel_artifacts_rhs';
import ChannelArtifactsCountBadge from './components/channel_artifacts/channel_artifacts_count_badge';
import ArtifactBookmarkPicker, {openArtifactBookmarkPicker} from './components/channel_artifacts/artifact_bookmark_picker';
import LibraryArtifactDeepLink from './components/channel_artifacts/library_artifact_deep_link';
import {applyLibraryEvent} from './components/channel_artifacts/library';
import {getChannelArtifactsAvailableHere, getProject} from './selectors';
import ProjectDeepLink from './components/projects/pane/project_deep_link';
import ProjectPaneHost from './components/projects/pane/project_pane_host';
import {openProjectPane} from './components/projects/pane/pane_state';
import ProjectWatcher, {refreshCurrentTeamProjects} from './components/projects/project_watcher';
import {ProjectHeaderIcon, ProjectInfoBadge, ProjectInfoText} from './components/projects/project_channel_indicators';
import {canOpenNewChannelModal, makeProjectChannelTypeOption, syncCreateProjectMenuItem} from './components/projects/create_project_option';
import {PROJECT_UPDATED_EVENT, applyProjectEvent} from './components/projects/project_state';
import CustomPromptsDropdown from './components/custom_prompts/custom_prompts_dropdown';
import CustomPromptsManagement, {PopoutCustomPromptsManagement} from './components/custom_prompts/custom_prompts_management';
import SettingsAccessConfig from './components/system_console/settings_access_config';
import {setSiteURL, doReaction, doRunSearch, doThreadAnalysis} from './client';

import {setOpenRHSAction} from './redux_actions';
import PostEventListener from './websocket';
import {setupRedux} from './redux';
import UnreadsSummarize from './components/unreads_summarize';
import {PostbackPost} from './components/postback_post';
import {AgentMentionReminderPost} from './components/agent_mention_reminder_post';
import {isRHSCompatable} from './mm_webapp';
import SearchButton from './components/search_button';
import AskChannelButton from './components/ask_channel_button';
import {doSelectPost} from './hooks';
import {invalidateConversation} from './hooks/use_conversation';
import {createAgentThreadsSync} from './hooks/use_agent_threads';
import {clearGeneratingPosts, recordPostUpdate} from './components/agent_chat/use_thread_generating';

// Side-effect import: registers a listener so invalidateConversation also
// clears the matching composition cache.
import '@/hooks/use_conversation_context';
import {notifyMCPConnectionUpdated, MCPConnectionEvent} from './hooks/use_mcp_connection_events';
import {handleAskChannelCommand, handleSummarizeChannelCommand} from './commands';
import SearchHints from './components/search_hints';
import {useBotlist, resolveActiveBot, getSelectedAgentId, fetchAndStoreBots} from './bots';
import {botsFromState, makeChannelAutoReplySchema} from './components/channel_settings/autoreply_schema';
import {handleChannelAutoReplyUpdated, ChannelAutoReplyUpdatedEvent} from './components/channel_settings/autoreply_state';
import {shouldSuppressBotNotification} from './notifications';
import AgentsTour from './components/tutorial/agents_tour';
import AgentsHeaderSettings from './components/agents/agents_header_settings';
import AgentsPage, {AGENTS_ROUTE} from './components/agents/agents_page';
import AgentDMChannelView from './components/agents/agent_dm_channel_view';
import AgentDMSidebarChats from './components/agents/agent_dm_sidebar_chats';
import {isAgentDMChannel} from './agent_dm_view';
import IconAI from './components/assets/icon_ai';
import {licenseAllows} from './license';
import DictationButton from './components/dictation/dictation_button';
import {refreshDictationAvailability, scheduleDictationAvailabilityRefresh} from './dictation/availability';
import {notifyDictationSessionEnded} from './dictation/session_events';

type WebappStore = Store<GlobalState, UnknownAction>

// Static intl for plain-string labels computed outside React (product label,
// channel-settings schema). Locale is resolved once at call time; a locale
// switch without reload keeps old labels, matching the product-label precedent.
function getStaticIntl(store: WebappStore): IntlShape {
    const state = store.getState() as any;
    const locale = state.entities?.i18n?.locale ?? 'en';
    let messages: Record<string, string>;
    try {
        // eslint-disable-next-line global-require, import/no-dynamic-require
        messages = require(`./i18n/${locale}.json`);
    } catch {
        // eslint-disable-next-line global-require
        messages = require('./i18n/en.json');
    }
    return createIntl({
        locale,
        messages,
        defaultLocale: 'en',
    });
}

function getAgentsProductLabel(store: WebappStore): string {
    return getStaticIntl(store).formatMessage({defaultMessage: 'Agents'});
}

const IconAIContainer = styled.img`
	border-radius: 50%;
    width: 24px;
    height: 24px;
`;

// Product switcher: in the global header, inherit the same muted header text color as the Channels glyph
// (see Mattermost ProductBranding). In the dropdown, match string product icons (ProductMenuItem uses --button-bg).
const ProductSwitcherIconWrapper = styled.span`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 24px;
    min-width: 24px;
    height: 24px;
    flex-shrink: 0;
    color: inherit;

    .product-switcher-menu & {
        color: var(--button-bg);
    }

    svg {
        width: 18px;
        height: 18px;
    }
`;

const ProductSwitcherIconAI = (props: {className?: string}) => (
    <ProductSwitcherIconWrapper className={props.className}>
        <IconAI/>
    </ProductSwitcherIconWrapper>
);

const ChannelHeaderIcon = () => {
    const {bots} = useBotlist();

    // Only show icon if user has access to at least one bot
    if (!bots || bots.length === 0) {
        return null;
    }

    return (
        <IconAIContainer
            src={aiIcon}
            alt=''
        />
    );
};

export default class Plugin {
    postEventListener: PostEventListener = new PostEventListener();
    private store: WebappStore | null = null;
    // eslint-disable-next-line @typescript-eslint/no-unused-vars, @typescript-eslint/no-empty-function
    public async initialize(registry: any, store: WebappStore) {
        setupRedux(registry, store);
        this.store = store;

        setSiteURL(window.location.origin + (window.basename || ''));

        registry.registerDesktopNotificationHook(this.blockFastBotNotifications.bind(this));

        registry.registerTranslations((locale: string) => {
            try {
                // eslint-disable-next-line global-require
                return require(`./i18n/${locale}.json`);
            } catch (e) {
                return {};
            }
        });

        let rhs: any = null;
        let artifactsRhs: any = null;
        if (isRHSCompatable()) {
            rhs = registry.registerRightHandSidebarComponent(RHS, RHSTitle);
            setOpenRHSAction(rhs.showRHSPlugin);
            artifactsRhs = registry.registerRightHandSidebarComponent(
                ChannelArtifactsRHS,
                ChannelArtifactsRHSTitle,
            );
        }

        // The stored AI thread list follows the user's own agent chats: a finished turn, a rename
        // or a generated title.
        const agentThreadsSync = createAgentThreadsSync(store);

        // Handle all post-related websocket events with one handler
        const handlePostUpdate = (msg: PluginWebSocketMessage<PostUpdateWebsocketMessage>) => {
            this.postEventListener.handlePostUpdateWebsockets(msg);
            recordPostUpdate(store.getState(), msg);
            agentThreadsSync.handlePostUpdate(msg);
        };
        registry.registerWebSocketEventHandler('custom_mattermost-ai_postupdate', handlePostUpdate);
        registry.registerWebSocketEventHandler('custom_mattermost-ai_tool_call_status_updated', handlePostUpdate);

        // Invalidate conversation cache when backend publishes conversation updates
        registry.registerWebSocketEventHandler(
            'custom_mattermost-ai_conversation_updated',
            (msg: PluginWebSocketMessage<{conversation_id: string; title?: string; archived?: boolean}>) => {
                invalidateConversation(msg.data.conversation_id);
                agentThreadsSync.handleConversationUpdated(msg.data);
            },
        );

        // Events missed while disconnected: an `end` would leave a reply generating for good, and
        // the thread list may be stale.
        if (registry.registerReconnectHandler) {
            registry.registerReconnectHandler(() => {
                clearGeneratingPosts();
                agentThreadsSync.handleReconnect();
                refreshCurrentTeamProjects(store);
                refreshDictationAvailability(store.dispatch);
            });
        }

        // MCP OAuth connect/disconnect: refresh cached tool lists in open UI.
        registry.registerWebSocketEventHandler(
            'custom_mattermost-ai_mcp_connection_updated',
            (msg: PluginWebSocketMessage<MCPConnectionEvent>) => {
                notifyMCPConnectionUpdated(msg.data);
            },
        );

        const LLMBotPostWithWebsockets = (props: any) => {
            return (
                <LLMBotPost
                    {...props}
                    websocketRegister={this.postEventListener.registerPostUpdateListener}
                    websocketUnregister={this.postEventListener.unregisterPostUpdateListener}
                />
            );
        };

        // Refetch in place rather than clearing first: the previous list stays
        // readable until fresh data replaces it. A null window would be visible
        // to the channel-settings tab's synchronous shouldRender, making the
        // "Agents" tab disappear and reappear on every config change. A failed
        // refetch leaves the stale list, which is preferable to no list.
        const refreshRuntimeBotsCache = () => {
            fetchAndStoreBots(store.dispatch).catch(() => { /* best effort */ });
        };

        for (const event of ['created', 'updated', 'deleted']) {
            registry.registerWebSocketEventHandler(
                `custom_mattermost-ai_channel_artifact_${event}`,
                (msg: {data?: Record<string, unknown>}) => applyLibraryEvent(store as never, event, msg.data),
            );
        }

        registry.registerWebSocketEventHandler(PROJECT_UPDATED_EVENT, (msg: {data?: unknown}) => applyProjectEvent(store.dispatch, msg.data));

        // A project the user was just added to is not in the list loaded earlier.
        registry.registerWebSocketEventHandler('user_added', (msg: {data?: {user_id?: string}}) => {
            if (msg.data?.user_id === store.getState().entities.users.currentUserId) {
                refreshCurrentTeamProjects(store);
            }
        });

        // The plugin server announces dictation availability changes from plugin
        // config and license changes itself, but not from server config changes,
        // which can change the license level of a development server.
        registry.registerWebSocketEventHandler('config_changed', () => {
            refreshRuntimeBotsCache();
            scheduleDictationAvailabilityRefresh(store.dispatch);
        });

        registry.registerWebSocketEventHandler('custom_mattermost-ai_dictation_availability_changed', () => {
            scheduleDictationAvailabilityRefresh(store.dispatch);
        });

        // The server ended one of this user's dictation sessions.
        registry.registerWebSocketEventHandler(
            'custom_mattermost-ai_dictation_session_ended',
            (msg: PluginWebSocketMessage<{session_id?: unknown; reason?: unknown}>) => {
                notifyDictationSessionEnded(msg.data?.session_id, msg.data?.reason);
            },
        );

        if (registry.registerPostEditorActionComponent) {
            registry.registerPostEditorActionComponent(DictationButton);
        }

        // Agent CRUD refreshes server-side bot cache but does not emit config_changed; mirror that refresh so RHS dropdown updates.
        registry.registerWebSocketEventHandler('custom_mattermost-ai_bots_invalidate', refreshRuntimeBotsCache);

        registry.registerPostTypeComponent('custom_llmbot', LLMBotPostWithWebsockets);
        registry.registerPostTypeComponent('custom_llm_postback', PostbackPost);
        registry.registerPostTypeComponent('custom_agent_mention_reminder', AgentMentionReminderPost);
        if (registry.registerPostActionComponent) {
            registry.registerPostActionComponent(PostMenu);
        } else {
            registry.registerPostDropdownMenuAction(<><span className='icon'><IconThreadSummarization/></span><FormattedMessage defaultMessage='Summarize Thread'/></>, (postId: string) => {
                const state = store.getState();
                const team = state.entities.teams.teams[state.entities.teams.currentTeamId];
                window.WebappUtils.browserHistory.push('/' + team.name + '/messages/@ai');
                doThreadAnalysis(postId, 'summarize_thread', '');
                if (rhs) {
                    store.dispatch(rhs.showRHSPlugin);
                }
            }, () => licenseAllows(store.getState(), 'thread_summarization'));
            registry.registerPostDropdownMenuAction(<><span className='icon'><IconReactForMe/></span><FormattedMessage defaultMessage='React for me'/></>, doReaction);
        }

        registry.registerAdminConsoleCustomSetting('Config', SettingsAccessConfig);
        const agentsProductLabel = getAgentsProductLabel(store);

        // Channel settings tab (Mattermost >= 11.10 only). The schema is built
        // exactly once: the host re-runs hydration whenever the schema object
        // reference changes, so it must stay stable for the plugin's lifetime.
        if (registry.registerChannelSettingsTab) {
            registry.registerChannelSettingsTab(makeChannelAutoReplySchema(store, getStaticIntl(store)));

            // Re-sync an open settings modal when the setting changes remotely.
            registry.registerWebSocketEventHandler(
                'custom_mattermost-ai_channel_autoreply_updated',
                (msg: PluginWebSocketMessage<ChannelAutoReplyUpdatedEvent>) => {
                    handleChannelAutoReplyUpdated(
                        () => botsFromState(store.getState()),
                        msg.data,
                    );
                },
            );

            // Warm the runtime bots cache so the synchronous shouldRender can
            // see agent availability before any AI surface has been opened.
            fetchAndStoreBots(store.dispatch).catch(() => { /* best effort */ });
        }

        if (rhs) {
            registry.registerChannelHeaderButtonAction(<ChannelHeaderIcon/>, () => {
                store.dispatch(rhs.toggleRHSPlugin);
            },
            agentsProductLabel,
            agentsProductLabel,
            );
        }

        if (artifactsRhs && registry.registerChannelHeaderMenuAction) {
            registry.registerChannelHeaderMenuAction(
                <FormattedMessage defaultMessage='Channel artifacts'/>,
                () => {
                    store.dispatch(artifactsRhs.showRHSPlugin);
                },
                (state: GlobalState) => Boolean(getChannelArtifactsAvailableHere(state as any)),
            );
        }

        // Channel Info RHS menu (Mattermost builds that expose the hook).
        if (artifactsRhs && typeof (registry as any).registerChannelInfoMenuAction === 'function') {
            (registry as any).registerChannelInfoMenuAction(
                <i className='icon icon-code-tags'/>,
                <FormattedMessage defaultMessage='Channel artifacts'/>,
                () => {
                    store.dispatch(artifactsRhs.showRHSPlugin);
                },
                (state: GlobalState) => Boolean(getChannelArtifactsAvailableHere(state as any)),
                <ChannelArtifactsCountBadge/>,
                true,
            );
        }

        // Bookmarks "+" / header Bookmarks Bar: pick a library artifact to pin.
        if (typeof (registry as any).registerChannelBookmarksMenuAction === 'function') {
            (registry as any).registerChannelBookmarksMenuAction(
                <FileCodeOutlineIcon size={18}/>,
                <FormattedMessage defaultMessage='Add channel artifact'/>,
                (channelId: string) => {
                    openArtifactBookmarkPicker(channelId);
                },
                (state: GlobalState) => Boolean(getChannelArtifactsAvailableHere(state as any)),
            );
        }

        if (registry.registerNewMessagesSeparatorActionComponent) {
            registry.registerNewMessagesSeparatorActionComponent(UnreadsSummarize);
        }

        if (registry.registerChannelHeaderIcon) {
            registry.registerChannelHeaderIcon(AskChannelButton);
        }

        this.registerProjectSurfaces(registry, store);

        // Register slash commands
        if (rhs) {
            registry.registerSlashCommandWillBePostedHook((message: string, args: any) => {
                if (message.startsWith('/ask-channel') && !licenseAllows(store.getState(), 'semantic_search')) {
                    return {
                        error: {
                            message: 'The /ask-channel command is available on Enterprise plans and above.',
                        },
                    };
                }
                if (message.startsWith('/summarize-channel') && !licenseAllows(store.getState(), 'channel_summarization')) {
                    return {
                        error: {
                            message: 'The /summarize-channel command is available on Professional plans and above.',
                        },
                    };
                }

                if (message.startsWith('/ask-channel')) {
                    const query = message.replace('/ask-channel', '').trim();
                    return handleAskChannelCommand(query, args, store, rhs);
                } else if (message.startsWith('/summarize-channel')) {
                    const commandParams = message.replace('/summarize-channel', '').trim();
                    return handleSummarizeChannelCommand(commandParams, args, store, rhs);
                }
                return {message, args};
            });
        }

        if (registry.registerRootComponent) {
            registry.registerRootComponent(AgentsTour);
            registry.registerRootComponent(PopoutCustomPromptsManagement);
            registry.registerRootComponent(LibraryArtifactDeepLink);
            registry.registerRootComponent(ArtifactBookmarkPicker);
        }
        registry.registerGlobalComponent(CustomPromptsManagement);

        // Register Agents as a product so it appears in the product switcher (grid icon).
        // registerProduct is an internal Mattermost API available on the plugin registry.
        if ((registry as any).registerProduct) {
            (registry as any).registerProduct(
                AGENTS_ROUTE,
                ProductSwitcherIconAI,
                agentsProductLabel,
                AGENTS_ROUTE,
                AgentsPage,
                () => null,
                AgentsHeaderSettings,
            );
        }

        // An agent's DM in the Channels app shows the agent chat, and its recent chats nest under its
        // sidebar item. The chat view has no chat list of its own, so it needs both APIs; servers
        // without them keep the plain DM.
        if (registry.registerChannelViewComponent && registry.registerSidebarChannelChildrenComponent) {
            registry.registerChannelViewComponent({matcher: isAgentDMChannel, component: AgentDMChannelView});
            registry.registerSidebarChannelChildrenComponent({matcher: isAgentDMChannel, component: AgentDMSidebarChats});

            // The matchers read the bots list: load it before the first agent DM opens.
            if (!registry.registerChannelSettingsTab) {
                fetchAndStoreBots(store.dispatch).catch(() => { /* best effort */ });
            }
        }

        if (registry.registerSearchComponents) {
            registry.registerSearchComponents({
                buttonComponent: SearchButton,
                suggestionsComponent: () => null,
                hintsComponent: SearchHints,
                action: async (searchTerms: string) => {
                    if (!licenseAllows(store.getState(), 'semantic_search')) {
                        return;
                    }

                    // Resolve the active bot from the shared selected-agent preference.
                    const state = store.getState() as any;
                    const bots = state['plugins-' + manifest.id]?.bots || [];
                    const activeBot = resolveActiveBot(bots, getSelectedAgentId(state));

                    const result = await doRunSearch(
                        searchTerms,
                        state.entities.teams.currentTeamId,
                        '',
                        activeBot?.id,
                    );
                    doSelectPost(result.postid, result.channelid, store.dispatch);
                    if (rhs) {
                        store.dispatch(rhs.showRHSPlugin);
                    }
                },
            });
        }

        // Register Custom Prompts AI action menu item
        if (registry.registerAIActionMenuItemComponent) {
            registry.registerAIActionMenuItemComponent({
                icon: <CodeTagsIcon size={18}/>,
                text: <FormattedMessage defaultMessage='Skills'/>,
                sortOrder: 10,
                component: CustomPromptsDropdown,
            });
        }
    }

    private registerProjectSurfaces(registry: any, store: WebappStore) {
        if (registry.registerRootComponent) {
            registry.registerRootComponent(ProjectWatcher);
            registry.registerRootComponent(ProjectPaneHost);
            registry.registerRootComponent(ProjectDeepLink);
        }

        if (registry.registerChannelTypeOption) {
            // Where the host publishes its new channel dialog, projects get their own entry in the
            // sidebar's + menu, which opens the dialog with only the Public and Private Project
            // tiles. Older hosts show the tiles in the regular dialog instead.
            const intl = getStaticIntl(store);
            const ownDialog = canOpenNewChannelModal() && typeof registry.registerSidebarBrowseOrAddChannelMenuAction === 'function';
            registry.registerChannelTypeOption(makeProjectChannelTypeOption(store, intl, 'O', !ownDialog));
            registry.registerChannelTypeOption(makeProjectChannelTypeOption(store, intl, 'P', !ownDialog));
            if (ownDialog) {
                syncCreateProjectMenuItem(registry, store, intl);
            }
        }

        if (registry.registerChannelHeaderIcon) {
            registry.registerChannelHeaderIcon(ProjectHeaderIcon);
        }

        if (registry.registerChannelIconOverride) {
            registry.registerChannelIconOverride({
                matcher: (state: GlobalState, channel: {id: string}) => Boolean(getProject(state as never, channel.id)),
                iconName: 'flag-outline',
            });
        }

        if (typeof registry.registerChannelInfoMenuAction !== 'function') {
            return;
        }
        const intl = getStaticIntl(store);
        const hasProject = (state: GlobalState, channel: {id: string}) => Boolean(getProject(state as never, channel.id));

        registry.registerChannelInfoMenuAction(
            <i className='icon icon-flag-outline'/>,
            <ProjectInfoText/>,
            (channelId: string) => store.dispatch(openProjectPane(channelId)),
            hasProject,
            <ProjectInfoBadge/>,
            true,
        );
        registry.registerChannelInfoMenuAction(
            <i className='icon icon-kanban'/>,
            intl.formatMessage({defaultMessage: 'Project board'}),
            (channelId: string) => store.dispatch(openProjectPane(channelId, 'board')),
            (state: GlobalState, channel: {id: string}) => Boolean(getProject(state as never, channel.id)?.board_channel_id),
        );
        registry.registerChannelInfoMenuAction(
            <i className='icon icon-check-circle-outline'/>,
            intl.formatMessage({defaultMessage: 'Project checklist'}),
            (channelId: string) => store.dispatch(openProjectPane(channelId, 'checklist')),
            (state: GlobalState, channel: {id: string}) => Boolean(getProject(state as never, channel.id)?.playbook_run_id),
        );
    }

    private async blockFastBotNotifications(
        post: any,
        msgProps: any,
        channel: any,
        teamId: string,
        args: any,
    ): Promise<{args?: any; error?: string}> {
        const state = this.store?.getState();
        const parentPost = post?.root_id ? state?.entities.posts.posts[post.root_id] : null;
        const currentUserId = state?.entities.users.currentUserId;

        if (shouldSuppressBotNotification(post, {currentUserId, parentPost, now: Date.now()})) {
            return {args: {...args, notify: false}};
        }
        return {args};
    }
}

declare global {
    interface Window {
        basename?: string
        registerPlugin(pluginId: string, plugin: Plugin): void
        WebappUtils?: any
    }
}

window.registerPlugin(manifest.id, new Plugin());
