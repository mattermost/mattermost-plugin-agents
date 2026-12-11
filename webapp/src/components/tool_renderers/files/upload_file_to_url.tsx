// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage, IntlShape, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';

import {Button} from '@mattermost/compass-ui/components/button';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Tag} from '@mattermost/compass-ui/components/tag';
import {FileInfo} from '@mattermost/types/files';
import {GlobalState} from '@mattermost/types/store';

import {getFileInfo} from '@/client';

import {ToolCall} from '../../tool_types';
import ToolCard from '../../tool_card';
import ToolCardShell, {RichCardProps} from '../tool_card_shell';

import {isAwaitingDecision} from '../posts/common';

const UploadPreview = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-sm, 8px);
    margin-top: var(--spacing-sm, 8px);
`;

const SummaryGrid = styled.dl`
    display: grid;
    grid-template-columns: auto 1fr;
    gap: var(--spacing-xs, 4px) var(--spacing-md, 12px);
    margin: 0;
    padding: var(--spacing-sm, 8px) var(--spacing-md, 12px);
    border-radius: 4px;
    background: rgba(var(--center-channel-color-rgb), 0.04);
    font-size: 13px;
    line-height: 18px;
`;

const FieldLabel = styled.dt`
    font-weight: 600;
    color: rgba(var(--center-channel-color-rgb), 0.72);
    white-space: nowrap;
`;

const FieldValue = styled.dd`
    margin: 0;
    color: var(--center-channel-color);
    word-break: break-all;
`;

const DestinationRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--spacing-xs, 6px);
`;

const HostName = styled.strong`
    font-weight: 600;
    color: var(--center-channel-color);
`;

const URLDetail = styled.div`
    margin-top: 2px;
    font-size: 12px;
    color: rgba(var(--center-channel-color-rgb), 0.64);
    word-break: break-all;
`;

const HeaderChips = styled.div`
    display: flex;
    flex-wrap: wrap;
    gap: var(--spacing-xs, 4px);
`;

const FileErrorRow = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs, 6px);
    margin-top: 2px;
    font-size: 12px;
    color: var(--error-text);
`;

interface ParsedUploadArgs {
    fileId: string;
    url: string;
    host: string;
    method: string;
    mode: string;
    filename?: string;
    headerNames: string[];
    formFieldNames: string[];
}

function formatByteSize(bytes: number, intl: IntlShape): string {
    if (!Number.isFinite(bytes) || bytes < 0) {
        return '';
    }
    if (bytes >= 1024 * 1024) {
        return intl.formatMessage({
            id: 'ai.tool_call.upload_file_to_url.size_mb',
            defaultMessage: '{size} MB',
        }, {size: intl.formatNumber(bytes / (1024 * 1024), {maximumFractionDigits: 1, minimumFractionDigits: 1})});
    }
    if (bytes >= 1024) {
        return intl.formatMessage({
            id: 'ai.tool_call.upload_file_to_url.size_kb',
            defaultMessage: '{size} KB',
        }, {size: intl.formatNumber(Math.round(bytes / 1024))});
    }
    return intl.formatMessage({
        id: 'ai.tool_call.upload_file_to_url.size_b',
        defaultMessage: '{size} B',
    }, {size: intl.formatNumber(bytes)});
}

function sortedKeys(raw: unknown): string[] {
    if (raw == null || typeof raw !== 'object' || Array.isArray(raw)) {
        return [];
    }
    return Object.keys(raw as {[key: string]: unknown}).
        map((k) => k.trim()).
        filter((k) => k !== '').
        sort();
}

function parseUploadArgs(args: ToolCall['arguments']): ParsedUploadArgs | null {
    if (args == null || typeof args !== 'object' || Array.isArray(args)) {
        return null;
    }
    const obj = args as {[key: string]: unknown};
    if (typeof obj.file_id !== 'string' || obj.file_id.trim() === '') {
        return null;
    }
    if (typeof obj.url !== 'string' || obj.url.trim() === '') {
        return null;
    }
    let parsedURL: URL;
    try {
        parsedURL = new URL(obj.url.trim());
    } catch {
        return null;
    }
    if (!parsedURL.hostname) {
        return null;
    }

    const method = typeof obj.method === 'string' && obj.method.trim() !== '' ?
        obj.method.trim().toUpperCase() :
        'POST';
    const mode = typeof obj.mode === 'string' && obj.mode.trim() !== '' ?
        obj.mode.trim().toLowerCase() :
        'multipart';
    const filename = typeof obj.filename === 'string' && obj.filename.trim() !== '' ?
        obj.filename.trim() :
        undefined; // eslint-disable-line no-undefined

    const headerNames = sortedKeys(obj.headers);
    const formFieldNames = sortedKeys(obj.form_fields);

    return {
        fileId: obj.file_id.trim(),
        url: `${parsedURL.origin}${parsedURL.pathname}`,
        host: parsedURL.hostname,
        method,
        mode,
        filename,
        headerNames,
        formFieldNames,
    };
}

/**
 * Approval card for UploadFileToURL: highlights that a Mattermost file will be
 * sent to an external HTTPS host, shows the file, destination host/path, HTTP
 * method/encoding, and header names (never raw auth tokens).
 */
const UploadFileToURLCard: React.FC<RichCardProps> = (props) => {
    const intl = useIntl();
    const parsed = parseUploadArgs(props.tool.arguments);
    const awaiting = isAwaitingDecision(props.tool);

    const reduxFileInfo = useSelector((state: GlobalState) => {
        if (!parsed) {
            return null;
        }
        return state.entities?.files?.files?.[parsed.fileId] ?? null;
    });
    const [fetchedFileInfo, setFetchedFileInfo] = useState<FileInfo | null>(null);
    const [fileLoadFailed, setFileLoadFailed] = useState(false);
    const [retryCount, setRetryCount] = useState(0);

    const fileId = parsed?.fileId ?? '';
    useEffect(() => {
        if (!awaiting || !fileId || reduxFileInfo) {
            setFetchedFileInfo(null);
            setFileLoadFailed(false);
            return undefined; // eslint-disable-line no-undefined
        }
        let cancelled = false;
        setFileLoadFailed(false);
        getFileInfo(fileId).
            then((info) => {
                if (!cancelled) {
                    setFetchedFileInfo(info);
                    setFileLoadFailed(false);
                }
            }).
            catch(() => {
                if (!cancelled) {
                    setFetchedFileInfo(null);
                    setFileLoadFailed(true);
                }
            });
        return () => {
            cancelled = true;
        };
    }, [awaiting, fileId, reduxFileInfo, retryCount]);

    if (!parsed || !awaiting) {
        return <ToolCard {...props}/>;
    }

    const sourceFile = reduxFileInfo ?? fetchedFileInfo;
    const sourceFilename = sourceFile?.name;
    const sourceSize = typeof sourceFile?.size === 'number' && sourceFile.size > 0 ? formatByteSize(sourceFile.size, intl) : '';
    const sourceLabel = sourceFilename ?
        `${sourceFilename}${sourceSize ? ` · ${sourceSize}` : ''} (${parsed.fileId})` :
        parsed.fileId;
    const showRemoteName = Boolean(parsed.filename && parsed.filename !== sourceFilename);
    const showFormFields = parsed.mode === 'multipart' && parsed.formFieldNames.length > 0;

    return (
        <ToolCardShell {...props}>
            <UploadPreview>
                <SectionNotice
                    type='warning'
                    title={intl.formatMessage({
                        id: 'ai.tool_call.upload_file_to_url.warning_title',
                        defaultMessage: 'External file upload',
                    })}
                    description={intl.formatMessage({
                        id: 'ai.tool_call.upload_file_to_url.warning_text',
                        defaultMessage: 'Approving this action sends the Mattermost file below to {host}.',
                    }, {host: parsed.host})}
                />
                <SummaryGrid>
                    <FieldLabel>
                        <FormattedMessage
                            id='ai.tool_call.upload_file_to_url.file_label'
                            defaultMessage='File'
                        />
                    </FieldLabel>
                    <FieldValue>
                        {sourceLabel}
                        {fileLoadFailed && (
                            <FileErrorRow>
                                <FormattedMessage
                                    id='ai.tool_call.upload_file_to_url.file_load_error'
                                    defaultMessage='Could not load file details.'
                                />
                                <Button
                                    emphasis='link'
                                    size='x-small'
                                    onClick={() => setRetryCount((n) => n + 1)}
                                >
                                    <FormattedMessage
                                        id='ai.tool_call.upload_file_to_url.retry'
                                        defaultMessage='Retry'
                                    />
                                </Button>
                            </FileErrorRow>
                        )}
                    </FieldValue>

                    {showRemoteName && (
                        <>
                            <FieldLabel>
                                <FormattedMessage
                                    id='ai.tool_call.upload_file_to_url.remote_name_label'
                                    defaultMessage='Upload as'
                                />
                            </FieldLabel>
                            <FieldValue>{parsed.filename}</FieldValue>
                        </>
                    )}

                    <FieldLabel>
                        <FormattedMessage
                            id='ai.tool_call.upload_file_to_url.destination_label'
                            defaultMessage='Destination'
                        />
                    </FieldLabel>
                    <FieldValue>
                        <DestinationRow>
                            <HostName>{parsed.host}</HostName>
                            <Tag
                                type='info'
                                size='x-small'
                                label={`${parsed.method} · ${parsed.mode}`}
                            />
                        </DestinationRow>
                        <URLDetail>{parsed.url}</URLDetail>
                    </FieldValue>

                    {parsed.headerNames.length > 0 && (
                        <>
                            <FieldLabel>
                                <FormattedMessage
                                    id='ai.tool_call.upload_file_to_url.headers_label'
                                    defaultMessage='Headers'
                                />
                            </FieldLabel>
                            <FieldValue>
                                <HeaderChips>
                                    {parsed.headerNames.map((name) => (
                                        <Tag
                                            key={name}
                                            size='x-small'
                                            label={name}
                                        />
                                    ))}
                                </HeaderChips>
                            </FieldValue>
                        </>
                    )}

                    {showFormFields && (
                        <>
                            <FieldLabel>
                                <FormattedMessage
                                    id='ai.tool_call.upload_file_to_url.form_fields_label'
                                    defaultMessage='Form fields'
                                />
                            </FieldLabel>
                            <FieldValue>
                                <HeaderChips>
                                    {parsed.formFieldNames.map((name) => (
                                        <Tag
                                            key={name}
                                            size='x-small'
                                            label={name}
                                        />
                                    ))}
                                </HeaderChips>
                            </FieldValue>
                        </>
                    )}
                </SummaryGrid>
            </UploadPreview>
        </ToolCardShell>
    );
};

export default UploadFileToURLCard;
