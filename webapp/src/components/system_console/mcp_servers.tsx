// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useId, useState} from 'react';
import styled from 'styled-components';
import {PlusIcon} from '@mattermost/compass-icons/components';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';
import {GlobalState} from '@mattermost/types/store';

import {AdminPanelHeader} from '@mattermost/compass-ui/components/admin-panel-header';
import {Button} from '@mattermost/compass-ui/components/button';
import {Divider} from '@mattermost/compass-ui/components/divider';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {Toast} from '@mattermost/compass-ui/components/toast';

import {useMCPConnectionEvents} from '../../hooks/use_mcp_connection_events';

import manifest from '@/manifest';

import {useIsLicensedFor} from '@/license';

import {UnderlineTab, UnderlineTabs} from '../underline_tabs';

import {CopyableTextItem} from './copyable_text_item';
import {BuiltInPluginServersSection} from './mcp_builtin_servers_section';
import MCPRemoteServerList from './mcp_remote_server_list';
import MCPServerWizard, {MCPServerWizardMode, PersistMCPServer} from './mcp_server_wizard';
import MCPToolsViewer from './mcp_tools_viewer';
import {useMCPToolsList} from './use_mcp_tools_list';
import type {
    MCPConfig as BaseMCPConfig,
    MCPEmbeddedServerConfig as BaseMCPEmbeddedServerConfig,
    MCPServerConfig as BaseMCPServerConfig,
    MCPToolConfig as BaseMCPToolConfig,
} from './mcp_types';

import {LicenseChip} from './enterprise_chip';

import {BooleanItem, ItemList, TextItem} from './item';

export type MCPToolConfig = BaseMCPToolConfig;
export type MCPEmbeddedServerConfig = BaseMCPEmbeddedServerConfig;

export type MCPServerConfig = BaseMCPServerConfig & {

    // Optional: the backend tag has omitempty, so pre-feature servers omit the key entirely.
    serviceAccountHeaders?: {[key: string]: string};
};

export type MCPConfig = Omit<BaseMCPConfig, 'servers'> & {
    servers: MCPServerConfig[] | null;
};

// Like a React state setter: work that finishes asynchronously passes a
// function so it applies to the configuration as it is then, not as it was
// when the work started.
export type MCPConfigUpdate = MCPConfig | ((current: MCPConfig) => MCPConfig);

type Props = {
    mcpConfig: MCPConfig;

    // The servers as last saved, matched by id, for actions that run against
    // the saved configuration.
    savedServers?: MCPServerConfig[];
    onChange: (update: MCPConfigUpdate) => void;

    // onPersistServer saves one server straight away: remote servers are
    // added and edited in the server dialog, which saves as it goes.
    onPersistServer: PersistMCPServer;

    // onDeleteServer deletes one saved server straight away.
    onDeleteServer: (serverID: string) => Promise<void>;
};

const getIdleTimeoutInputValue = (idleTimeoutMinutes?: number): string => {
    if (typeof idleTimeoutMinutes !== 'number' || idleTimeoutMinutes <= 0) {
        return '';
    }

    return idleTimeoutMinutes.toString();
};

// MCP client and embedded server are always enabled; users can still
// disable individual tools but cannot turn off MCP entirely.
// Spread mcpConfig so fields like plugin_servers and embeddedServer.id
// survive rebuilds that only override a subset of keys.
const normalizeMCPConfig = (mcpConfig: MCPConfig): MCPConfig => ({
    ...mcpConfig,
    enabled: true,
    enablePluginServer: mcpConfig?.enablePluginServer ?? false,
    servers: Array.isArray(mcpConfig?.servers) ? mcpConfig.servers : [],
    embeddedServer: {
        ...(mcpConfig?.embeddedServer || {}),
        enabled: true,
    },
    idleTimeoutMinutes: mcpConfig?.idleTimeoutMinutes,
});

// Main component for MCP servers configuration
const MCPServers = ({mcpConfig, savedServers = [], onChange, onPersistServer, onDeleteServer}: Props) => {
    const intl = useIntl();
    const titleId = useId();
    const remoteMcpLicensed = useIsLicensedFor('remote_mcp');
    const [activeTab, setActiveTab] = useState<'config' | 'tools'>('config');
    const [wizardMode, setWizardMode] = useState<MCPServerWizardMode | null>(null);
    const [connectedServer, setConnectedServer] = useState('');
    const [idleTimeoutInputValue, setIdleTimeoutInputValue] = useState<string>(() => getIdleTimeoutInputValue(mcpConfig?.idleTimeoutMinutes));
    const normalizedServers = Array.isArray(mcpConfig?.servers) ? mcpConfig.servers : [];

    const configuredSiteURL = useSelector<GlobalState, string | undefined>(
        (state) => state.entities.general.config.SiteURL,
    );
    const normalizedConfiguredSiteURL = configuredSiteURL?.trim();
    const siteURL = normalizedConfiguredSiteURL ? normalizedConfiguredSiteURL.replace(/\/+$/, '') : window.location.origin;
    const oauthCallbackURL = `${siteURL}/plugins/${manifest.id}/oauth/callback`;

    // Tool-affecting config fingerprint (must be declared before prefetch effect)
    const configFingerprint = JSON.stringify({
        servers: normalizedServers.map((s) => ({
            url: s.baseURL,
            enabled: s.enabled,
            clientID: s.clientID || '',
            oauthTrustID: s.oauthTrustID,
            hasClientSecret: Boolean(s.clientSecret),
        })),
        embeddedEnabled: mcpConfig?.embeddedServer?.enabled,
        enablePluginServer: mcpConfig?.enablePluginServer,
    });

    // The page owns the tools list: it is loaded ahead of the Tools tab, and
    // loaded again whenever it may have changed: on a tool-affecting config
    // change, when the admin signs in to or disconnects from a server (sign-in
    // often finishes in the server dialog, after the list was loaded while
    // the server still needed it), when the dialog closes, and when the Tools
    // tab asks.
    const tools = useMCPToolsList();
    const {refresh: refreshTools} = tools;
    const preloadedToolsData = tools.toolsData;

    useEffect(() => {
        refreshTools();
    }, [configFingerprint, refreshTools]);

    useMCPConnectionEvents(useCallback(() => {
        refreshTools();
    }, [refreshTools]));

    useEffect(() => {
        setIdleTimeoutInputValue(getIdleTimeoutInputValue(mcpConfig?.idleTimeoutMinutes));
    }, [mcpConfig?.idleTimeoutMinutes]);

    useEffect(() => {
        if (connectedServer && !wizardMode) {
            const timer = window.setTimeout(() => setConnectedServer(''), 5000);
            return () => window.clearTimeout(timer);
        }
        return undefined; // eslint-disable-line no-undefined
    }, [connectedServer, wizardMode]);

    const config = normalizeMCPConfig(mcpConfig);

    const updateConfigLater = (update: (current: MCPConfig) => MCPConfig) => {
        onChange((current) => update(normalizeMCPConfig(current)));
    };

    const pluginServers = (preloadedToolsData?.servers ?? []).filter(
        (server) => server.serverType === 'plugin',
    );

    // New servers are added through the wizard, which saves the server,
    // connects to it and has the admin review its tools.
    const addServer = () => setWizardMode({kind: 'add'});

    // A server deleted before it was ever saved only leaves the page.
    const deleteServer = async (server: MCPServerConfig) => {
        if (server.id) {
            await onDeleteServer(server.id);
            return;
        }
        onChange({...config, servers: normalizedServers.filter((s) => s !== server)});
    };

    return (
        <MCPPanel aria-labelledby={titleId}>
            <AdminPanelHeader
                titleId={titleId}
                title={<FormattedMessage defaultMessage='Model Context Protocol (MCP)'/>}
                subtitle={intl.formatMessage({defaultMessage: 'Configure MCP servers to enable AI tools.'})}
                showDivider={false}
            />
            <TabsContainer role='tablist'>
                <UnderlineTab
                    type='button'
                    role='tab'
                    id='mcp-config-tab'
                    aria-controls='mcp-config-panel'
                    aria-selected={activeTab === 'config'}
                    tabIndex={activeTab === 'config' ? 0 : -1}
                    $active={activeTab === 'config'}
                    onClick={() => setActiveTab('config')}
                >
                    <FormattedMessage defaultMessage='Configuration'/>
                </UnderlineTab>
                <UnderlineTab
                    type='button'
                    role='tab'
                    id='mcp-tools-tab'
                    aria-controls='mcp-tools-panel'
                    aria-selected={activeTab === 'tools'}
                    tabIndex={activeTab === 'tools' ? 0 : -1}
                    $active={activeTab === 'tools'}
                    onClick={() => setActiveTab('tools')}
                >
                    <FormattedMessage defaultMessage='Tools'/>
                </UnderlineTab>
            </TabsContainer>

            <MCPPanelBody>
                {activeTab === 'config' && (
                    <ConfigTabPanel
                        role='tabpanel'
                        id='mcp-config-panel'
                        aria-labelledby='mcp-config-tab'
                    >
                        <ItemList title={intl.formatMessage({defaultMessage: 'MCP Configuration'})}>
                            <BooleanItem
                                label={intl.formatMessage({defaultMessage: 'Enable Mattermost MCP Server (HTTP)'})}
                                value={config.enablePluginServer}
                                disableTrue={!remoteMcpLicensed}
                                extra={!remoteMcpLicensed && (
                                    <LicenseChip capability='remote_mcp'/>
                                )}
                                onChange={(enablePluginServer) => onChange({...config, enablePluginServer})}
                                helpText={intl.formatMessage({defaultMessage: 'Exposes Mattermost channels, users, and posts to external MCP clients over HTTP. Streaming requires Mattermost v11.2+.'})}
                            />
                            <TextItem
                                label={intl.formatMessage({defaultMessage: 'Connection Idle Timeout (minutes)'})}
                                value={idleTimeoutInputValue}
                                type='number'
                                onChange={(e) => {
                                    const nextValue = e.target.value;
                                    setIdleTimeoutInputValue(nextValue);

                                    if (nextValue.trim() === '') {
                                        const configWithoutIdleTimeout = {...config};
                                        delete configWithoutIdleTimeout.idleTimeoutMinutes;
                                        onChange({
                                            ...configWithoutIdleTimeout,
                                        });
                                        return;
                                    }

                                    const idleTimeoutMinutes = Number.parseInt(nextValue, 10);
                                    if (Number.isNaN(idleTimeoutMinutes)) {
                                        return;
                                    }

                                    if (idleTimeoutMinutes <= 0) {
                                        const configWithoutIdleTimeout = {...config};
                                        delete configWithoutIdleTimeout.idleTimeoutMinutes;
                                        onChange({
                                            ...configWithoutIdleTimeout,
                                        });
                                        return;
                                    }

                                    onChange({
                                        ...config,
                                        idleTimeoutMinutes,
                                    });
                                }}
                                helptext={intl.formatMessage({defaultMessage: 'Closes inactive user connections after this duration. Lower saves resources; higher improves speed. Default: 30 minutes.'})}
                            />
                            {(remoteMcpLicensed || normalizedServers.length > 0) && (
                                <CopyableTextItem
                                    label={intl.formatMessage({defaultMessage: 'MCP OAuth Callback URL'})}
                                    value={oauthCallbackURL}
                                    helptext={intl.formatMessage({defaultMessage: 'Register this redirect URI in the remote MCP server\u2019s OAuth app.'})}
                                />
                            )}
                        </ItemList>
                        <SectionDivider/>
                        <BuiltInPluginServersSection
                            embeddedServerId={config.embeddedServer.id}
                            pluginServers={pluginServers}
                        />
                        <SectionDivider/>
                        <RemoteServersSection>
                            {!Array.isArray(normalizedServers) || normalizedServers.length < 1 ? (
                                <>
                                    <RemoteServersEmptyState
                                        title={<FormattedMessage defaultMessage='No remote MCP servers configured'/>}
                                        description={<FormattedMessage defaultMessage='Add a server to connect to external MCP tools.'/>}
                                        action={{
                                            emphasis: 'primary',
                                            onClick: addServer,
                                            disabled: !remoteMcpLicensed,
                                            leadingIcon: <Icon glyph={<PlusIcon/>}/>,
                                            children: <FormattedMessage defaultMessage='Add Remote MCP Server'/>,
                                        }}
                                    />
                                    {!remoteMcpLicensed && (
                                        <AddServerContainer>
                                            <LicenseChip capability='remote_mcp'/>
                                        </AddServerContainer>
                                    )}
                                </>
                            ) : (
                                <>
                                    <MCPRemoteServerList
                                        servers={normalizedServers}
                                        toolsData={preloadedToolsData}
                                        onEdit={(server) => setWizardMode({kind: 'edit', server})}
                                        onDelete={deleteServer}
                                    />
                                    <AddServerContainer>
                                        <Button
                                            emphasis='primary'
                                            onClick={addServer}
                                            disabled={!remoteMcpLicensed}
                                            leadingIcon={<Icon glyph={<PlusIcon/>}/>}
                                        >
                                            <FormattedMessage defaultMessage='Add Remote MCP Server'/>
                                        </Button>
                                        {!remoteMcpLicensed && (
                                            <LicenseChip capability='remote_mcp'/>
                                        )}
                                    </AddServerContainer>
                                </>
                            )}
                        </RemoteServersSection>
                    </ConfigTabPanel>
                )}

                {activeTab === 'tools' && (
                    <div
                        role='tabpanel'
                        id='mcp-tools-panel'
                        aria-labelledby='mcp-tools-tab'
                    >
                        <MCPToolsViewer
                            mcpConfig={config}
                            onConfigChange={(update) => (typeof update === 'function' ? updateConfigLater(update) : onChange(update))}
                            toolsData={tools.toolsData}
                            toolsError={tools.error}
                            onRefreshTools={refreshTools}
                        />
                    </div>
                )}
                {wizardMode && (
                    <MCPServerWizard
                        mode={wizardMode}
                        existingNames={[...new Set([...normalizedServers, ...savedServers].map((server) => server.name))]}
                        onPersist={onPersistServer}
                        onClose={(connectedServerName = '') => {
                            setWizardMode(null);
                            setConnectedServer(connectedServerName);
                            refreshTools();
                        }}
                    />
                )}
                {connectedServer && !wizardMode && (
                    <ToastPosition>
                        <Toast
                            type='success'
                            message={intl.formatMessage({defaultMessage: 'Connected to {server}. Tool policies saved.'}, {server: connectedServer})}
                            onDismiss={() => setConnectedServer('')}
                            dismissLabel={intl.formatMessage({defaultMessage: 'Dismiss'})}
                        />
                    </ToastPosition>
                )}
            </MCPPanelBody>
        </MCPPanel>
    );
};

// Styled components

const ToastPosition = styled.div`
    position: fixed;
    inset-block-end: var(--spacing-xxl);
    inset-inline: var(--spacing-l);
    width: fit-content;
    margin-inline: auto;
    z-index: var(--z-modal);
`;

const RemoteServersSection = styled.div`
	display: flex;
	flex-direction: column;
	gap: var(--spacing-l);
`;

const RemoteServersEmptyState = styled(EmptyState)`
	/* EmptyState title defaults to Heading 400; scale down for this compact section. */
	h2 {
		font-size: var(--font-size-200);
		line-height: var(--line-height-200);
	}

	[class*='empty-state__titles'] {
		gap: var(--spacing-xxxs, 4px);
	}
`;

const SectionDivider = styled(Divider)`
	padding: 0;
`;

const AddServerContainer = styled.div`
    display: flex;
    flex-direction: row;
    align-items: center;
    gap: var(--spacing-m);
`;

/* Mirrors Compass AdminPanel shell so tabs can sit between header and body. */
const MCPPanel = styled.section`
	display: flex;
	flex-direction: column;
	width: 100%;
	max-width: 920px;
	background: var(--center-channel-bg);
	border: 1px solid rgba(var(--center-channel-color-rgb), 0.16);
	border-radius: var(--radius-m);
	box-shadow: var(--elevation-1);
	overflow: hidden;

	[class*='admin-panel-header__main'] {
		padding-bottom: calc(var(--spacing-xxl) - var(--spacing-l));
	}
`;

const TabsContainer = styled(UnderlineTabs)`
	padding: 0 var(--spacing-xxl);
`;

const MCPPanelBody = styled.div`
	flex: 1 1 auto;
	width: 100%;
	padding: var(--spacing-xxl);
	box-sizing: border-box;
`;

const ConfigTabPanel = styled.div`
	display: flex;
	flex-direction: column;
	gap: var(--spacing-m);
`;

export default MCPServers;
