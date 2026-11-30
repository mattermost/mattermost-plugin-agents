// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import type React from 'react';
import type {UnknownAction} from 'redux';

export interface PluginRegistry {
    registerPostTypeComponent(typeName: string, component: React.ElementType)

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
            };

            // Absent on servers that predate it.
            isolatedFrames?: {
                register: (frame: HTMLIFrameElement, handler: (event: MessageEvent) => void) => () => void;
            };

            // Published host API; absent on older hosts. Returns the Redux action that opens the
            // modal: the caller must dispatch it.
            openUserSettings?: (dialogProps: {isContentProductSettings: boolean}) => UnknownAction;

            // Absent on older hosts.
            popouts?: {
                isPopoutWindow?: () => boolean;
            };

            // Published host components; absent on older hosts.
            components?: {

                // Makes the surface a drop target for the composer inside it, with the channels'
                // overlay.
                FileDropZone?: React.ComponentType<{
                    children: React.ReactNode;
                    overlayType?: 'center' | 'right';
                    testId?: string;
                }>;
            };
        };
        PostUtils?: {
            formatText: (text: string, options?: unknown) => string;
            messageHtmlToComponent: (html: string, options?: unknown) => React.ReactNode;
        };
    }
}
