// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import type React from 'react';
import type {UnknownAction} from 'redux';

import type {Channel} from '@mattermost/types/channels';

// Props the host passes a registerChannelViewComponent component.
export interface ChannelViewComponentProps {
    channel: Channel;
    channelId: string;
    teamId: string;
    focusedPostId?: string;
}

// Props the host passes a registerSidebarChannelChildrenComponent component.
export interface SidebarChannelChildrenProps {
    channel: Channel;
    currentTeamName: string;
    isCurrentChannel: boolean;
}

export interface PluginRegistry {
    registerPostTypeComponent(typeName: string, component: React.ElementType)

    // Replaces the center of the channels whose matcher returns true (the post list and composer;
    // the host keeps the channel header). Absent on servers before it shipped. The matcher runs on
    // every store update while a channel is open. Returns a registration id.
    registerChannelViewComponent?(registration: {
        matcher: (state: any, channel: Channel) => boolean;
        component: React.ComponentType<ChannelViewComponentProps>;
    }): string;

    // Renders a component under the sidebar item of the channels whose matcher returns true (in any
    // category), such as an agent's chats under its DM. Absent on servers before it shipped.
    registerSidebarChannelChildrenComponent?(registration: {
        matcher: (state: any, channel: Channel) => boolean;
        component: React.ComponentType<SidebarChannelChildrenProps>;
    }): string;

    // Add more if needed from https://developers.mattermost.com/extend/plugins/webapp/reference
}

// Global type definitions
declare global {
    interface Window {
        WebappUtils?: {
            sendWebSocketMessage: (msg: {
                action: string;
                seq: number;
                data: {
                    data: string;
                    [key: string]: any;
                };
            }) => void;
            browserHistory?: {
                push: (path: string) => void;
                replace?: (path: string) => void;
                listen?: (listener: (location: {pathname: string; search: string; hash: string}) => void) => () => void;
            };

            // Absent on servers that predate it.
            isolatedFrames?: {
                register: (frame: HTMLIFrameElement, handler: (event: MessageEvent) => void) => () => void;
            };

            // Published host API; absent on older hosts. Returns the Redux action that opens the
            // modal: the caller must dispatch it.
            openUserSettings?: (dialogProps: {isContentProductSettings: boolean}) => UnknownAction;

            // Published host modals; absent on older hosts. openModalById returns the Redux action
            // that opens the modal: the caller must dispatch it.
            modals?: {
                canOpenModalId?: (modalId: string) => boolean;
                openModalById?: (modalId: string, props: Record<string, unknown>) => UnknownAction;
            };

            // Absent on older hosts.
            popouts?: {
                isPopoutWindow?: () => boolean;
            };

            // Published host components; absent on older hosts.
            components?: {
                FileDropZone?: React.ComponentType<{
                    children: React.ReactNode;
                    overlayType?: 'center' | 'right';
                    className?: string;
                    id?: string;
                }>;
            };

            // Published host editor utilities; supportsAgentComposerStop is absent on older hosts.
            editor?: {
                supportsAgentComposerStop?: boolean;
            };
        };
        PostUtils?: {
            formatText: (text: string, options?: unknown) => string;
            messageHtmlToComponent: (html: string, options?: unknown) => React.ReactNode;
        };
    }
}
