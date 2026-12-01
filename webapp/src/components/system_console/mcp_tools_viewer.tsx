// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import styled from 'styled-components';
import {RefreshIcon} from '@mattermost/compass-icons/components';
import {FormattedMessage, useIntl} from 'react-intl';

import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {clearMCPToolsCache, getVettedToolSeed, updatePluginServer} from '../../client';
import {pluginIDFromServerOrigin} from '../../utils/tool_names';

import MCPServerToolRow from './mcp_server_tool_row';
import {
    MCPConfig,
    MCPServerConfig,
    MCPServerInfo,
    MCPToolConfig,
    MCPToolsResponse,
} from './mcp_types';
import {EMBEDDED_MATTERMOST_BASE_URL} from './vetted_tool_configs';
import {useSettingsReadOnly} from './settings_read_only';

type MCPToolsViewerProps = {
    mcpConfig: MCPConfig;

    // Like a React state setter: pass a function to apply the change to the
    // configuration as it is when the change is applied.
    onConfigChange: (update: MCPConfig | ((current: MCPConfig) => MCPConfig)) => void;

    // The tools list, owned by the parent (see useMCPToolsList): null until
    // it first loads.
    toolsData: MCPToolsResponse | null;

    // Why the latest load of the list failed, if it did.
    toolsError: string | null;

    // Asks the parent to load the list again; resolves when it is done.
    onRefreshTools: () => Promise<void>;
};

// The stable ID identifies a server when it has one; name and URL only serve
// servers stored before IDs were minted.
const indexOfServer = (servers: MCPServerConfig[], {id, name, url}: {id?: string; name: string; url: string}) => {
    if (id) {
        const byID = servers.findIndex((sc) => sc.id === id);
        if (byID >= 0) {
            return byID;
        }
    }
    const byName = servers.findIndex((sc) => sc.name === name);
    return byName >= 0 ? byName : servers.findIndex((sc) => sc.baseURL === url);
};

// Main component for MCP Tools viewer
const MCPToolsViewer = ({mcpConfig, onConfigChange, toolsData, toolsError, onRefreshTools}: MCPToolsViewerProps) => {
    const intl = useIntl();
    const readOnly = useSettingsReadOnly();
    const [loading, setLoading] = useState(false);
    const [clearing, setClearing] = useState(false);
    const [savingPluginIDs, setSavingPluginIDs] = useState<Set<string>>(() => new Set());

    // A failed action (clearing the cache, saving a plugin server). Load
    // failures come from the parent as toolsError.
    const [error, setError] = useState<string | null>(null);
    const [clearSuccess, setClearSuccess] = useState<string | null>(null);
    const seededRef = useRef(false);

    // An explicit reload starts over: an earlier action's failure no longer
    // describes what is shown.
    const refreshTools = async () => {
        setError(null);
        setLoading(true);
        try {
            await onRefreshTools();
        } finally {
            setLoading(false);
        }
    };

    // Clear the MCP tools cache
    const handleClearCache = async () => {
        setClearing(true);
        setError(null);
        setClearSuccess(null);

        try {
            const response = await clearMCPToolsCache();
            setClearSuccess(response.message);

            // Automatically refresh tools after clearing cache
            await refreshTools();
        } catch (err) {
            setError(err instanceof Error ? err.message : 'Failed to clear cache');
        } finally {
            setClearing(false);
        }
    };

    // Retroactively seed vetted tool configs for existing servers.
    // This runs once after tools are first fetched, to fix servers configured before
    // the vetted-tools feature was added. It merges missing vetted configs into any
    // existing tool_configs rather than skipping servers that already have partial configs.
    useEffect(() => {
        if (!toolsData || seededRef.current) {
            return;
        }
        seededRef.current = true;

        (async () => {
            const baseURLs = new Set([...(mcpConfig.servers ?? []).map((sc) => sc.baseURL), EMBEDDED_MATTERMOST_BASE_URL]);
            const seeds = new Map(await Promise.all([...baseURLs].map(async (baseURL): Promise<[string, MCPToolConfig[]]> => {
                try {
                    return [baseURL, await getVettedToolSeed(baseURL)];
                } catch {
                    return [baseURL, []];
                }
            })));

            // Returns toolConfigs itself when nothing is missing.
            const withSeeded = (toolConfigs: MCPToolConfig[] | undefined, baseURL: string) => {
                const existing = toolConfigs || [];
                const existingNames = new Set(existing.map((tc) => tc.name));
                const missing = (seeds.get(baseURL) ?? []).filter((tc) => !existingNames.has(tc.name));
                return missing.length > 0 ? [...existing, ...missing] : toolConfigs;
            };

            // Returns config itself when nothing is missing.
            const seedConfig = (config: MCPConfig): MCPConfig => {
                let changed = false;
                const servers = config.servers?.map((sc) => {
                    const toolConfigs = withSeeded(sc.tool_configs, sc.baseURL);
                    if (toolConfigs === sc.tool_configs) {
                        return sc;
                    }
                    changed = true;
                    return {...sc, tool_configs: toolConfigs};
                }) ?? config.servers;
                const embeddedToolConfigs = withSeeded(config.embeddedServer.tool_configs, EMBEDDED_MATTERMOST_BASE_URL);
                if (embeddedToolConfigs !== config.embeddedServer.tool_configs) {
                    changed = true;
                }
                if (!changed) {
                    return config;
                }
                return {...config, servers, embeddedServer: {...config.embeddedServer, tool_configs: embeddedToolConfigs}};
            };

            // The admin may have edited the configuration while the seeds
            // loaded, so they are merged into the configuration as it is now.
            if (seedConfig(mcpConfig) !== mcpConfig) {
                onConfigChange(seedConfig);
            }
        })().catch(() => null);
    }, [toolsData]); // eslint-disable-line react-hooks/exhaustive-deps

    // Calculate total tools across all servers
    const totalTools = toolsData?.servers.reduce((sum, server) => sum + server.tools.length, 0) || 0;
    const serversWithErrors = toolsData?.servers.filter((server) => server.error).length || 0;

    // The embedded server uses this key as its origin/URL
    const embeddedClientKey = EMBEDDED_MATTERMOST_BASE_URL;

    // Find the matching ServerConfig for a discovered server
    const findServerConfig = (server: MCPServerInfo): MCPServerConfig | null => {
        if (server.url === embeddedClientKey) {
            return {
                name: server.name,
                enabled: mcpConfig.embeddedServer.enabled,
                baseURL: embeddedClientKey,
                headers: {},
                tool_configs: mcpConfig.embeddedServer.tool_configs,
            };
        }

        if (server.serverType === 'plugin') {
            return {
                name: server.name,
                enabled: server.enabled ?? false,
                baseURL: server.url,
                headers: {},
                tool_configs: server.toolConfigs ?? [],
            };
        }

        const servers = mcpConfig.servers ?? [];
        return servers[indexOfServer(servers, server)] ?? null;
    };

    const handleServerConfigChange = (
        serverInfo: MCPServerInfo,
        updatedServerConfig: MCPServerConfig,
    ) => {
        // Handle the embedded server: write changes back to embeddedServer config
        if (updatedServerConfig.baseURL === embeddedClientKey) {
            onConfigChange({
                ...mcpConfig,
                embeddedServer: {
                    ...mcpConfig.embeddedServer,
                    tool_configs: updatedServerConfig.tool_configs,
                },
            });
            return;
        }

        if (serverInfo.serverType === 'plugin') {
            const pluginID = pluginIDFromServerOrigin(serverInfo.url);
            if (!pluginID) {
                return;
            }

            const prev = findServerConfig(serverInfo);
            const update: {enabled?: boolean; tool_configs?: MCPToolConfig[]} = {};
            if (!prev || prev.enabled !== updatedServerConfig.enabled) {
                update.enabled = updatedServerConfig.enabled;
            }
            const prevConfigs = prev?.tool_configs ?? [];
            const nextConfigs = updatedServerConfig.tool_configs ?? [];
            if (JSON.stringify(prevConfigs) !== JSON.stringify(nextConfigs)) {
                update.tool_configs = nextConfigs;
            }

            if (Object.keys(update).length === 0) {
                return;
            }

            setError(null);
            setSavingPluginIDs((prevIDs) => {
                const next = new Set(prevIDs);
                next.add(pluginID);
                return next;
            });
            updatePluginServer(pluginID, update).
                then(() => onRefreshTools()).
                catch((err) => {
                    setError(
                        err instanceof Error ? err.message : intl.formatMessage({id: 'mcp_tools.update_plugin_server_failed', defaultMessage: 'Failed to update plugin server'}),
                    );
                }).
                finally(() => {
                    setSavingPluginIDs((prevIDs) => {
                        const next = new Set(prevIDs);
                        next.delete(pluginID);
                        return next;
                    });
                });
            return;
        }

        const servers = mcpConfig.servers ?? [];
        const target = indexOfServer(servers, {id: updatedServerConfig.id, name: updatedServerConfig.name, url: updatedServerConfig.baseURL});
        const updatedServers = servers.map((sc, i) => (i === target ? updatedServerConfig : sc));
        onConfigChange({...mcpConfig, servers: updatedServers});
    };

    return (
        <Container>
            <Header>
                <HeaderInfo>
                    <Title>
                        <FormattedMessage defaultMessage='MCP Tools Configuration'/>
                    </Title>
                    {toolsData && (
                        <Summary>
                            <FormattedMessage
                                defaultMessage='{totalTools} tools from {serverCount} servers'
                                values={{
                                    totalTools,
                                    serverCount: toolsData.servers.length,
                                }}
                            />
                            {serversWithErrors > 0 && (
                                <ErrorCount>
                                    <FormattedMessage
                                        defaultMessage=' ({errorCount} with errors)'
                                        values={{errorCount: serversWithErrors}}
                                    />
                                </ErrorCount>
                            )}
                        </Summary>
                    )}
                </HeaderInfo>
                <ButtonGroup>
                    <Button
                        emphasis='secondary'
                        onClick={handleClearCache}
                        loading={clearing}
                        disabled={loading || readOnly}
                    >
                        <FormattedMessage defaultMessage='Clear Cache'/>
                    </Button>
                    <Button
                        emphasis='tertiary'
                        onClick={refreshTools}
                        loading={loading}
                        disabled={clearing}
                        leadingIcon={<Icon glyph={<RefreshIcon/>}/>}
                    >
                        <FormattedMessage defaultMessage='Refresh Tools'/>
                    </Button>
                </ButtonGroup>
            </Header>

            <Content>
                {clearSuccess && (
                    <SectionNotice
                        type='success'
                        title={<FormattedMessage defaultMessage='Cache cleared successfully'/>}
                    />
                )}

                {!toolsData && toolsError === null && (
                    <LoadingState>
                        <Spinner
                            size='24'
                            aria-label={intl.formatMessage({defaultMessage: 'Loading tools...'})}
                        />
                    </LoadingState>
                )}

                {toolsError !== null && (
                    <SectionNotice
                        type='danger'
                        title={<FormattedMessage defaultMessage='Failed to load MCP tools'/>}
                        description={toolsError || undefined} // eslint-disable-line no-undefined
                    />
                )}

                {error && (
                    <SectionNotice
                        type='danger'
                        title={<FormattedMessage defaultMessage='MCP tools action failed'/>}
                        description={error}
                    />
                )}

                {toolsData && toolsData.servers.length === 0 && (
                    <EmptyState title={<FormattedMessage defaultMessage='No MCP servers configured'/>}/>
                )}

                {toolsData && toolsData.servers.length > 0 && (
                    <ServersList>
                        {toolsData.servers.map((server, index) => {
                            const pluginID = server.serverType === 'plugin' ? pluginIDFromServerOrigin(server.url) : '';
                            return (
                                <MCPServerToolRow

                                    // Servers in a duplicate-endpoint conflict share a URL.
                                    key={`${index}:${server.name}:${server.url}`}
                                    server={server}
                                    serverConfig={findServerConfig(server)}
                                    saving={Boolean(pluginID && savingPluginIDs.has(pluginID))}
                                    onServerConfigChange={(updatedConfig) =>
                                        handleServerConfigChange(server, updatedConfig)
                                    }
                                />
                            );
                        })}
                    </ServersList>
                )}
            </Content>
        </Container>
    );
};

// Styled components
const Container = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-l);
`;

const Header = styled.div`
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: var(--spacing-l);
`;

const HeaderInfo = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxxs);
`;

const Title = styled.h3`
    margin: 0;
    font-size: var(--font-size-300);
    font-weight: var(--font-weight-semibold);
    color: var(--center-channel-color);
`;

const Summary = styled.div`
    font-size: var(--font-size-100);
    color: rgba(var(--center-channel-color-rgb), 0.64);
    display: flex;
    align-items: center;
    gap: var(--spacing-xxxs);
`;

const ErrorCount = styled.span`
    color: var(--error-text);
`;

const ButtonGroup = styled.div`
    display: flex;
    gap: var(--spacing-xs);
    align-items: center;
`;

const Content = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-l);
`;

const LoadingState = styled.div`
    display: flex;
    align-items: center;
    justify-content: center;
    padding: var(--spacing-xxxl);
`;

const ServersList = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-m);
`;

export default MCPToolsViewer;
