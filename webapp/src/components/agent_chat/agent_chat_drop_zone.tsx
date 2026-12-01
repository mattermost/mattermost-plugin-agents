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
// composer inside it via the host's published FileDropZone (which binds FileUpload directly,
// keeping the channels' overlay and upload-policy enforcement). On an older host without it,
// renders the children as is.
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
