// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';

interface AgentChatDropZoneProps {
    children: React.ReactNode;
    testId?: string;

    // The channels' overlay over the center channel (the product view) or the right-hand sidebar.
    overlayType?: 'center' | 'right';
}

// Makes a whole chat surface (the product view chat, the RHS pane) a drop target for the host
// composer inside it. The host draws the channels' overlay and hands a drop to the composer, as if
// the files were picked with its attach button. The host binds its own drop target with a
// page-level selector that does not exist in the plugin's views, so it publishes this component.
// On a host without it there is no drop target here, and the content renders as it is.
const AgentChatDropZone = ({children, testId, overlayType}: AgentChatDropZoneProps) => {
    const HostFileDropZone = window.WebappUtils?.components?.FileDropZone;
    if (!HostFileDropZone) {
        return <>{children}</>;
    }

    return (
        <HostFileDropZone
            testId={testId}
            overlayType={overlayType}
        >
            {children}
        </HostFileDropZone>
    );
};

export default AgentChatDropZone;
