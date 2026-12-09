// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useRef, useState} from 'react';
import {useIntl} from 'react-intl';
import styled from 'styled-components';

import {HOST_COMPOSER_FILE_INPUT_SELECTOR} from './agent_chat_host_styles';

const hasFiles = (dataTransfer: DataTransfer | null): boolean => Boolean(dataTransfer?.types && Array.from(dataTransfer.types).includes('Files'));

// Above the host ThreadViewer's own stacking (its sticky date separators and
// post menus); no compass token covers z-index.
const DROP_OVERLAY_Z_INDEX = 20;

// The prototype's dashed drop outline; neither the host nor compass has a
// dashed border variable.
const DROP_OVERLAY_BORDER = '1.5px dashed var(--button-bg)';

interface AgentChatDropZoneProps {
    children: React.ReactNode;
    testId?: string;

    // The channels' overlay over the center channel (the product view) or the right-hand sidebar.
    overlayType?: 'center' | 'right';
}

// Fallback for Mattermost servers prior to 12.3 (before window.WebappUtils.components.FileDropZone
// shipped). Safe to drop — along with HOST_COMPOSER_FILE_INPUT_SELECTOR and the <12.3 E2E branch —
// once plugin.json min_server_version moves past 12.3.
const LegacyAgentChatDropZone = ({children, testId}: Pick<AgentChatDropZoneProps, 'children' | 'testId'>) => {
    const intl = useIntl();
    const zoneRef = useRef<HTMLDivElement>(null);
    const depth = useRef(0);
    const [dragging, setDragging] = useState(false);

    const fileInput = () => zoneRef.current?.querySelector<HTMLInputElement>(HOST_COMPOSER_FILE_INPUT_SELECTOR) ?? null;
    const accepts = (e: React.DragEvent) => hasFiles(e.dataTransfer) && fileInput() !== null;

    const onDragEnter = (e: React.DragEvent) => {
        if (!accepts(e)) {
            return;
        }
        e.preventDefault();
        depth.current += 1;
        setDragging(true);
    };

    const onDragOver = (e: React.DragEvent) => {
        if (!accepts(e)) {
            return;
        }
        e.preventDefault();
        e.dataTransfer.dropEffect = 'copy';
    };

    const onDragLeave = (e: React.DragEvent) => {
        if (!hasFiles(e.dataTransfer) || depth.current === 0) {
            return;
        }
        depth.current = Math.max(0, depth.current - 1);
        if (depth.current === 0) {
            setDragging(false);
        }
    };

    const onDrop = (e: React.DragEvent) => {
        if (!hasFiles(e.dataTransfer)) {
            return;
        }
        e.preventDefault();
        depth.current = 0;
        setDragging(false);
        const input = fileInput();
        const files = e.dataTransfer.files;
        if (!input || !files?.length) {
            return;
        }

        // The host's change handler on that input (FileUpload.handleChange) uploads input.files.
        input.files = files;
        input.dispatchEvent(new Event('change', {bubbles: true}));
    };

    return (
        <LegacyZone
            ref={zoneRef}
            data-testid={testId}
            onDragEnter={onDragEnter}
            onDragOver={onDragOver}
            onDragLeave={onDragLeave}
            onDrop={onDrop}
        >
            {children}
            {dragging && (
                <Overlay
                    data-testid='agent-chat-drop-overlay'
                    aria-hidden={true}
                >
                    <OverlayLabel>{intl.formatMessage({defaultMessage: 'Drop file to attach'})}</OverlayLabel>
                </Overlay>
            )}
        </LegacyZone>
    );
};

// Makes a whole chat surface (the product view chat, the RHS pane) a drop target for the host
// composer inside it. On Mattermost 12.3+ this delegates to the host's published FileDropZone
// (which binds FileUpload directly, keeping the channels' overlay and upload-policy enforcement).
// On older servers it falls back to LegacyAgentChatDropZone (droppable once min_server_version > 12.3).
const AgentChatDropZone = ({children, testId, overlayType}: AgentChatDropZoneProps) => {
    const HostFileDropZone = window.WebappUtils?.components?.FileDropZone;
    if (!HostFileDropZone) {
        return (
            <LegacyAgentChatDropZone testId={testId}>
                {children}
            </LegacyAgentChatDropZone>
        );
    }

    return (
        <ZoneShell>
            <HostFileDropZone
                className={testId}
                overlayType={overlayType}
            >
                {children}
            </HostFileDropZone>
        </ZoneShell>
    );
};

const ZoneShell = styled.div`
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
    min-height: 0;

    > * {
        display: flex;
        flex: 1 1 auto;
        flex-direction: column;
        min-width: 0;
        min-height: 0;
    }
`;

const LegacyZone = styled.div`
    position: relative;
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
`;

const Overlay = styled.div`
    position: absolute;
    inset: 0;
    z-index: ${DROP_OVERLAY_Z_INDEX};
    display: flex;
    align-items: center;
    justify-content: center;
    border: ${DROP_OVERLAY_BORDER};
    background: rgba(var(--button-bg-rgb), 0.08);
    pointer-events: none;
`;

const OverlayLabel = styled.p`
    margin: 0;
    padding: var(--spacing-s) var(--spacing-l);
    border: var(--border-default);
    border-radius: var(--radius-s);
    background: var(--center-channel-bg);
    font-family: var(--font-family-body);
    font-size: var(--font-size-100);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-100);
    color: var(--button-bg);
`;

export default AgentChatDropZone;
