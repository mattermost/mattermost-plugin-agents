// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import {getUserMCPTools, refreshUserMCPTools} from '@/client';

import McpsTab from './mcps_tab';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');

    // Stable intl object: the catalog loader is memoized on intl, so a fresh one per render would reload forever.
    const intl = {
        formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
    return {
        ...actual,
        useIntl: () => intl,
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

jest.mock('@/client', () => ({
    getUserMCPTools: jest.fn(),
    refreshUserMCPTools: jest.fn(),
}));

jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
    useLicenseLevelName: jest.fn(() => () => 'Enterprise'),
    requiredLevelFor: jest.fn(() => 2),
}));

jest.mock('@/hooks/use_mcp_connection_events', () => ({
    useMCPConnectionEvents: jest.fn(),
}));

jest.mock('@/hooks/use_server_supports_scoped_sessions', () => ({
    useServerSupportsScopedSessions: jest.fn(() => true),
}));

// WithTooltip renders its title alongside children so tests can assert the tooltip text.
jest.mock('@mattermost/shared/components/tooltip', () => ({
    WithTooltip: ({children, title}: {children: React.ReactNode; title?: React.ReactNode}) => (
        <>
            {children}
            <div>{title}</div>
        </>
    ),
}));

const mockedGetUserMCPTools = getUserMCPTools as unknown as jest.Mock;
const mockedRefreshUserMCPTools = refreshUserMCPTools as unknown as jest.Mock;

const serviceAccountToggleName = /^Use service accounts for authentication/;
const serviceAccountWarning = /^Anyone who can use this agent acts with its shared service account access/;
const orphanWarning = /from servers that are no longer available/;
const unavailableTooltip = /not available to this agent/;
const serverToggleName = /Enable all tools for \{serverName\}|Disable all tools for \{serverName\}/;
const toolToggleName = /Enable tool \{toolName\} on \{serverName\}|Disable tool \{toolName\} on \{serverName\}/;

const mattermostServer = {
    name: 'Mattermost',
    serverOrigin: 'embedded://mattermost',
    kind: 'embedded' as const,
    authenticated: true,
    needsOAuth: false,
    authEmail: '',
    serviceAccountConfigured: false,
    tools: [
        {name: 'read_post', description: '', enabled: true, policy: 'auto_run'},
    ],
};

type RenderOpts = {
    agentId?: string;
    enabledTools?: Array<{server_origin: string; tool_name: string}>;
    autoEnableNewMCPTools?: boolean;
    useServiceAccountAuth?: boolean;
    scopedChannelMode?: boolean;
    serviceAccountFieldsLocked?: boolean;
    canEditServiceAccountAuth?: boolean;
    projectAgent?: boolean;
};

function renderTab({
    agentId,
    enabledTools = [],
    autoEnableNewMCPTools = true,
    useServiceAccountAuth = false,
    scopedChannelMode = false,
    serviceAccountFieldsLocked = false,
    canEditServiceAccountAuth = true,
    projectAgent = false,
}: RenderOpts = {}) {
    const onChange = jest.fn();
    const onReconcileEnabledTools = jest.fn();
    return {
        ...render(
            <IntlProvider locale='en'>
                <McpsTab
                    agentId={agentId}
                    enabledTools={enabledTools}
                    autoEnableNewMCPTools={autoEnableNewMCPTools}
                    useServiceAccountAuth={useServiceAccountAuth}
                    scopedChannelMode={scopedChannelMode}
                    scopedExtraChannelIds={[]}
                    hasUnsavedChanges={false}
                    serviceAccountFieldsLocked={serviceAccountFieldsLocked}
                    canEditServiceAccountAuth={canEditServiceAccountAuth}
                    projectAgent={projectAgent}
                    onChange={onChange}
                    onReconcileEnabledTools={onReconcileEnabledTools}
                />
            </IntlProvider>,
        ),
        onChange,
        onReconcileEnabledTools,
    };
}

// Draft holding one grant that the loaded catalog does not contain ('deleted_tool').
function renderWithOrphanedTool(useServiceAccountAuth: boolean) {
    const onChange = jest.fn();
    const onReconcileEnabledTools = jest.fn();
    return {
        ...render(
            <IntlProvider locale='en'>
                <McpsTab
                    enabledTools={[
                        {server_origin: 'embedded://mattermost', tool_name: 'read_post'},
                        {server_origin: 'embedded://mattermost', tool_name: 'deleted_tool'},
                    ]}
                    autoEnableNewMCPTools={false}
                    useServiceAccountAuth={useServiceAccountAuth}
                    scopedChannelMode={false}
                    scopedExtraChannelIds={[]}
                    hasUnsavedChanges={false}
                    serviceAccountFieldsLocked={false}
                    canEditServiceAccountAuth={true}
                    onChange={onChange}
                    onReconcileEnabledTools={onReconcileEnabledTools}
                />
            </IntlProvider>,
        ),
        onChange,
        onReconcileEnabledTools,
    };
}

describe('McpsTab', () => {
    beforeEach(() => {
        mockedGetUserMCPTools.mockReset();
        mockedRefreshUserMCPTools.mockReset();
        const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};
        useIsLicensedFor.mockReturnValue(true);
    });

    test.each([
        {name: 'system admin', canEditServiceAccountAuth: true, serviceAccountFieldsLocked: false},
        {name: 'channel admin', canEditServiceAccountAuth: false, serviceAccountFieldsLocked: true},
    ])('a project agent offers no way to leave service accounts, scoped mode or the explicit tool list: $name', async ({canEditServiceAccountAuth, serviceAccountFieldsLocked}) => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});
        renderTab({
            agentId: 'agent_1',
            enabledTools: [{server_origin: 'embedded://mattermost', tool_name: 'read_post'}],
            autoEnableNewMCPTools: false,
            useServiceAccountAuth: true,
            scopedChannelMode: true,
            serviceAccountFieldsLocked,
            canEditServiceAccountAuth,
            projectAgent: true,
        });

        await screen.findByText('Mattermost');
        expect(screen.queryByText(/This agent leads a project channel/)).not.toBeNull();
        expect(screen.queryByRole('checkbox', {name: serviceAccountToggleName})).toBeNull();
        expect(screen.queryByRole('checkbox', {name: /^Automatically enable all MCP tools/})).toBeNull();
        expect(screen.queryByText('Run tools in channels without asking')).toBeNull();
    });

    // MM-69185 regression: when the live MCP catalog drops entries that were
    // saved in enabledTools (orphans), the tab must route the cleanup through
    // onReconcileEnabledTools (which the parent applies to both draft and
    // baseline) rather than the user-edit onChange path. Routing through
    // onChange falsely marks the form dirty and causes "Discard changes?" to
    // appear when the user clicks Cancel without making any edits.
    test('routes orphan reconciliation through onReconcileEnabledTools (MM-69185)', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});

        const onChange = jest.fn();
        const onReconcileEnabledTools = jest.fn();
        const {findByText} = render(
            <IntlProvider locale='en'>
                <McpsTab
                    enabledTools={[
                        {server_origin: 'embedded://mattermost', tool_name: 'read_post'},
                        {server_origin: 'embedded://mattermost', tool_name: 'deleted_tool'},
                    ]}
                    autoEnableNewMCPTools={false}
                    useServiceAccountAuth={false}
                    scopedChannelMode={false}
                    scopedExtraChannelIds={[]}
                    hasUnsavedChanges={false}
                    serviceAccountFieldsLocked={false}
                    canEditServiceAccountAuth={true}
                    onChange={onChange}
                    onReconcileEnabledTools={onReconcileEnabledTools}
                />
            </IntlProvider>,
        );

        await findByText('Mattermost');
        await waitFor(() =>
            expect(onReconcileEnabledTools).toHaveBeenCalledWith([
                {server_origin: 'embedded://mattermost', tool_name: 'read_post'},
            ]),
        );
        expect(onChange).not.toHaveBeenCalled();
    });

    // A service account agent runs tools against the admin-provisioned catalog, so
    // the editing user's own catalog is not authoritative. Reconciling against it
    // would silently drop valid grants (e.g. from an OAuth server this user never
    // connected) the next time the agent is saved.
    test('skips orphan reconciliation while service account auth is enabled', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});

        const withoutServiceAccounts = renderWithOrphanedTool(false);
        await screen.findByText('Mattermost');
        await waitFor(() => expect(withoutServiceAccounts.onReconcileEnabledTools).toHaveBeenCalled());
        expect(screen.getByText(orphanWarning)).not.toBeNull();
        withoutServiceAccounts.unmount();

        const withServiceAccounts = renderWithOrphanedTool(true);
        await screen.findByText('Mattermost');
        expect(screen.queryByText(orphanWarning)).toBeNull();
        expect(withServiceAccounts.onReconcileEnabledTools).not.toHaveBeenCalled();
        expect(withServiceAccounts.onChange).not.toHaveBeenCalled();
    });

    test('service account toggle reflects the draft, updates it, and warns while enabled', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});

        const off = renderTab({useServiceAccountAuth: false});
        await screen.findByText('Mattermost');
        const toggle = screen.getByRole('checkbox', {name: serviceAccountToggleName});
        expect((toggle as HTMLInputElement).checked).toBe(false);
        expect(screen.queryByText(serviceAccountWarning)).toBeNull();

        fireEvent.click(toggle);
        expect(off.onChange).toHaveBeenCalledWith({useServiceAccountAuth: true});
        off.unmount();

        renderTab({useServiceAccountAuth: true});
        await screen.findByText('Mattermost');
        expect((screen.getByRole('checkbox', {name: serviceAccountToggleName}) as HTMLInputElement).checked).toBe(true);
        expect(screen.getByText(serviceAccountWarning)).not.toBeNull();
    });

    // Non-admins cannot enable the setting, but can turn it off when it is already on.
    test('lets users without manage_system turn service account auth off', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});

        const off = renderTab({
            useServiceAccountAuth: false,
            canEditServiceAccountAuth: false,
        });
        await screen.findByText('Mattermost');
        expect(screen.queryByRole('checkbox', {name: serviceAccountToggleName})).toBeNull();
        expect(screen.queryByText(serviceAccountWarning)).toBeNull();
        off.unmount();

        const on = renderTab({
            useServiceAccountAuth: true,
            canEditServiceAccountAuth: false,
        });
        await screen.findByText('Mattermost');
        const toggle = screen.getByRole('checkbox', {name: serviceAccountToggleName});
        expect((toggle as HTMLInputElement).checked).toBe(true);
        expect(screen.getByText(serviceAccountWarning)).not.toBeNull();

        fireEvent.click(toggle);
        expect(on.onChange).toHaveBeenCalledWith({useServiceAccountAuth: false, scopedChannelMode: false, scopedExtraChannelIds: []});
    });

    // Soft-lock mirrors the server sensitive-field ACL: auto-enable and tool
    // grants are disabled while fields-locked, but the SA off-switch stays usable.
    test('disables auto-enable and tool grants while service account fields are locked', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});

        const onChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <McpsTab
                    enabledTools={[]}
                    autoEnableNewMCPTools={false}
                    useServiceAccountAuth={true}
                    scopedChannelMode={false}
                    scopedExtraChannelIds={[]}
                    hasUnsavedChanges={false}
                    serviceAccountFieldsLocked={true}
                    canEditServiceAccountAuth={false}
                    onChange={onChange}
                />
            </IntlProvider>,
        );
        await screen.findByText('Mattermost');

        const autoEnable = screen.getByRole('checkbox', {name: /^Automatically enable all MCP tools/});
        expect((autoEnable as HTMLInputElement).disabled).toBe(true);

        const saToggle = screen.getByRole('checkbox', {name: serviceAccountToggleName});
        expect((saToggle as HTMLInputElement).disabled).toBe(false);

        const serverToggle = screen.getByRole('switch', {name: serverToggleName});
        expect((serverToggle as HTMLInputElement).disabled).toBe(true);
    });

    // The setting must stay reachable even when the catalog renders no servers.
    test('shows the service account toggle when no MCP servers are available', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: []});

        renderTab();

        expect(await screen.findByText(/^No MCP servers are configured/)).not.toBeNull();
        expect(screen.getByRole('checkbox', {name: serviceAccountToggleName})).not.toBeNull();
    });

    test('loads the service-account catalog and hides Connect while SA auth is on', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'n8n',
                serverOrigin: 'https://n8n.example.com/mcp',
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: true,
                tools: [{name: 'workflow_list', description: '', enabled: true, policy: 'ask'}],
            }],
        });

        renderTab({agentId: 'agent-1', useServiceAccountAuth: true});

        await screen.findByText('n8n');
        expect(mockedGetUserMCPTools).toHaveBeenCalledWith({
            agentId: 'agent-1',
            serviceAccount: true,
            agentConfig: true,
        });
        expect(screen.getByText('Connected')).not.toBeNull();
        expect(screen.queryByRole('button', {name: 'Connect'})).toBeNull();
        expect(screen.getByText(/service-account catalog, not your personal MCP connections/)).not.toBeNull();
    });

    test('does not label an SA-only server as not connected', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'OAuth Only',
                serverOrigin: 'https://oauth.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: true,
                authURL: 'http://localhost/oauth/start',
                serviceAccountConfigured: false,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: true});

        await screen.findByText('OAuth Only');
        expect(screen.getByText('No service account credentials')).not.toBeNull();
        expect(screen.queryByText('Not connected')).toBeNull();
        expect(screen.queryByText('Unavailable')).toBeNull();
        expect(screen.queryByRole('button', {name: 'Connect'})).toBeNull();
    });

    test('shows Couldn\'t connect for failed SA credentials while SA auth is on', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'n8n',
                serverOrigin: 'https://n8n.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: false,
                serviceAccountConfigured: true,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: true});

        await screen.findByText('n8n');
        expect(screen.getByText("Couldn't connect")).not.toBeNull();
        expect(screen.queryByText('Unavailable')).toBeNull();
        expect(screen.queryByText('Not connected')).toBeNull();
        expect(screen.queryByRole('button', {name: 'Connect'})).toBeNull();
    });

    test('does not treat a local plugin without tools as an SA credential failure', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Example Plugin',
                serverOrigin: 'plugin://com.example.mcp',
                kind: 'plugin',
                authenticated: false,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: true});

        await screen.findByText('Example Plugin');
        expect(screen.getByText('Not connected')).not.toBeNull();
        expect(screen.queryByText('No service account credentials')).toBeNull();
        expect(screen.queryByText("Couldn't connect")).toBeNull();
    });

    test('shows Unavailable for an SA-only server in user mode without persisting off', async () => {
        const server = {
            name: 'n8n',
            serverOrigin: 'https://n8n.example.com/mcp',
            kind: 'remote' as const,
            authenticated: false,
            needsOAuth: false,
            serviceAccountConfigured: true,
            tools: [{name: 'workflow_list', description: '', enabled: true, policy: 'ask'}],
        };
        mockedGetUserMCPTools.mockResolvedValue({servers: [server]});

        const {onChange, onReconcileEnabledTools} = renderTab({
            useServiceAccountAuth: false,
            autoEnableNewMCPTools: false,
            enabledTools: [{server_origin: server.serverOrigin, tool_name: 'workflow_list'}],
        });

        await screen.findByText('n8n');
        expect(screen.getByText('Unavailable')).not.toBeNull();
        expect(screen.getByText(unavailableTooltip)).not.toBeNull();
        expect(screen.queryByText('Not connected')).toBeNull();
        expect(screen.queryByRole('button', {name: 'Connect'})).toBeNull();

        const serverToggle = screen.getByRole('switch', {name: serverToggleName});
        expect((serverToggle as HTMLInputElement).disabled).toBe(true);
        expect(serverToggle.getAttribute('aria-checked')).toBe('false');

        fireEvent.click(serverToggle);
        expect(onChange).not.toHaveBeenCalled();
        expect(onReconcileEnabledTools).not.toHaveBeenCalled();

        fireEvent.click(screen.getByRole('button', {name: /Press to expand or collapse tools/}));
        const toolToggle = await screen.findByRole('switch', {name: toolToggleName});
        expect((toolToggle as HTMLInputElement).disabled).toBe(true);
        expect(toolToggle.getAttribute('aria-checked')).toBe('false');

        fireEvent.click(toolToggle);
        expect(onChange).not.toHaveBeenCalled();
    });

    test.each([
        {name: 'grants every tool of a server that lists none yet', scopedChannelMode: false, expected: [{server_origin: 'https://jira.example.com/mcp', tool_name: '*'}]},
        {name: 'grants nothing for such a server to a scoped agent', scopedChannelMode: true, expected: null},
    ])('$name', async ({scopedChannelMode, expected}) => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Jira',
                serverOrigin: 'https://jira.example.com/mcp',
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: true,
                tools: [],
            }],
        });

        const {onChange} = renderTab({useServiceAccountAuth: true, autoEnableNewMCPTools: false, scopedChannelMode});

        await screen.findByText('Jira');
        fireEvent.click(screen.getByRole('switch', {name: serverToggleName}));
        if (expected) {
            expect(onChange).toHaveBeenCalledWith({enabledTools: expected});
        } else {
            expect(onChange).not.toHaveBeenCalled();
        }
    });

    test('lets a scoped agent pick built-in web search by name', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Built-in tools',
                serverOrigin: 'builtin://mattermost-agents',
                kind: 'builtin',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {name: 'WebSearch', description: 'Search the web', enabled: true, policy: 'ask'},
                    {name: 'WebSearchFetchSource', description: 'Read a page', enabled: true, policy: 'ask'},
                ],
            }],
        });

        const {onChange} = renderTab({useServiceAccountAuth: true, autoEnableNewMCPTools: false, scopedChannelMode: true});

        await screen.findByText('Built-in tools');
        expect(screen.queryByText('Connected')).toBeNull();
        fireEvent.click(screen.getByRole('button', {name: /Press to expand or collapse tools/}));
        fireEvent.click(screen.getAllByRole('switch', {name: toolToggleName})[0]);

        expect(onChange).toHaveBeenCalledWith({enabledTools: [{server_origin: 'builtin://mattermost-agents', tool_name: 'WebSearch'}]});
    });

    test('does not strip saved grants when an unavailable server lists no tools', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'n8n',
                serverOrigin: 'https://n8n.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: false,
                serviceAccountConfigured: true,
                tools: [],
            }],
        });

        const {onChange, onReconcileEnabledTools} = renderTab({
            useServiceAccountAuth: false,
            autoEnableNewMCPTools: false,
            enabledTools: [{server_origin: 'https://n8n.example.com/mcp', tool_name: 'workflow_list'}],
        });

        await screen.findByText('n8n');
        expect(screen.getByText('Unavailable')).not.toBeNull();
        await waitFor(() => {
            expect(onChange).not.toHaveBeenCalled();
            expect(onReconcileEnabledTools).not.toHaveBeenCalled();
        });
    });

    test('still shows Connect for an unauthenticated OAuth server in user mode', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'OAuth Server',
                serverOrigin: 'https://oauth.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: true,
                authURL: 'http://localhost/oauth/start',
                serviceAccountConfigured: false,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: false});

        await screen.findByText('OAuth Server');
        expect(screen.getByRole('button', {name: 'Connect'})).not.toBeNull();
        expect(screen.queryByText('Unavailable')).toBeNull();
    });

    test('hides Connect when remote MCP is not licensed', async () => {
        const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};
        useIsLicensedFor.mockImplementation((capability: string) => capability !== 'remote_mcp');

        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'OAuth Server',
                serverOrigin: 'https://oauth.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: true,
                authURL: 'http://localhost/oauth/start',
                serviceAccountConfigured: false,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: false});

        await screen.findByText('OAuth Server');
        expect(screen.queryByRole('button', {name: 'Connect'})).toBeNull();
        useIsLicensedFor.mockReturnValue(true);
    });

    test('does not mark an authenticated SA-configured server as unavailable in user mode', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'n8n',
                serverOrigin: 'https://n8n.example.com/mcp',
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: true,
                tools: [{name: 'workflow_list', description: '', enabled: true, policy: 'ask'}],
            }],
        });

        renderTab({
            useServiceAccountAuth: false,
            autoEnableNewMCPTools: false,
            enabledTools: [{server_origin: 'https://n8n.example.com/mcp', tool_name: 'workflow_list'}],
        });

        await screen.findByText('n8n');
        expect(screen.getByText('Connected')).not.toBeNull();
        expect(screen.queryByText('Unavailable')).toBeNull();

        const serverToggle = screen.getByRole('switch', {name: serverToggleName});
        expect(serverToggle.getAttribute('aria-checked')).toBe('true');
        expect((serverToggle as HTMLInputElement).disabled).toBe(false);
    });

    test('keeps Not connected for an unauthenticated user-mode server without SA headers', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Headers Only',
                serverOrigin: 'https://headers.example.com/mcp',
                kind: 'remote',
                authenticated: false,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [],
            }],
        });

        renderTab({useServiceAccountAuth: false});

        await screen.findByText('Headers Only');
        expect(screen.getByText('Not connected')).not.toBeNull();
        expect(screen.queryByText('Unavailable')).toBeNull();
    });

    test('groups tools into Read-only and Write sections with bulk enable/disable switches', async () => {
        const origin = 'https://tracker.example.com/mcp';
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Tracker',
                serverOrigin: origin,
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {name: 'list_issues', description: 'List issues', enabled: true, policy: 'auto_run_in_dm', readOnlyHint: true},
                    {name: 'get_issue', description: 'Get issue', enabled: true, policy: 'auto_run_everywhere', readOnlyHint: true},
                    {name: 'delete_issue', description: 'Delete issue', enabled: true, policy: 'ask', readOnlyHint: false},
                ],
            }],
        });

        const {onChange} = renderTab({
            autoEnableNewMCPTools: false,
            enabledTools: [],
        });

        await screen.findByText('Tracker');
        fireEvent.click(screen.getByRole('button', {name: /Press to expand or collapse tools/}));

        const readGroup = screen.getByRole('group', {name: 'Read-only tools'});
        const writeGroup = screen.getByRole('group', {name: 'Write tools'});
        expect(within(readGroup).getByText('list_issues')).not.toBeNull();
        expect(within(readGroup).getByText('get_issue')).not.toBeNull();
        expect(within(writeGroup).getByText('delete_issue')).not.toBeNull();

        // Read-only policy tags are visible per tool.
        expect(within(readGroup).getByText('Auto Run (DM)')).not.toBeNull();
        expect(within(readGroup).getByText('Auto Run (Everywhere)')).not.toBeNull();
        expect(within(writeGroup).getByText('Ask Every Time')).not.toBeNull();

        // Bulk enable read-only tools grants only the read-only tools.
        fireEvent.click(screen.getByRole('switch', {name: /Enable all read-only tools on/}));
        expect(onChange).toHaveBeenCalledWith({
            enabledTools: [
                {server_origin: origin, tool_name: 'list_issues'},
                {server_origin: origin, tool_name: 'get_issue'},
            ],
        });
    });

    test('shows admin-disabled tools as locked off, allows inspecting schema, and excludes them from grants', async () => {
        const origin = 'https://tracker.example.com/mcp';
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Tracker',
                serverOrigin: origin,
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {
                        name: 'list_issues',
                        description: 'List issues',
                        enabled: true,
                        policy: 'auto_run_in_dm',
                        readOnlyHint: true,
                    },
                    {
                        name: 'delete_issue',
                        description: 'Delete an issue permanently',
                        enabled: false,
                        policy: 'ask',
                        readOnlyHint: false,
                        inputSchema: {type: 'object', properties: {issue_id: {type: 'string'}}},
                    },
                ],
            }],
        });

        const {onChange} = renderTab({
            autoEnableNewMCPTools: false,
            enabledTools: [],
        });

        await screen.findByText('Tracker');
        expect(screen.getByText(/disabled by admin/)).not.toBeNull();

        fireEvent.click(screen.getByRole('button', {name: /Press to expand or collapse tools/}));

        const writeGroup = screen.getByRole('group', {name: 'Write tools'});
        expect(within(writeGroup).getByText('delete_issue')).not.toBeNull();
        expect(within(writeGroup).getByText('Disabled by admin')).not.toBeNull();

        const disabledToolSwitch = within(writeGroup).getByRole('switch', {name: toolToggleName}) as HTMLInputElement;
        expect(disabledToolSwitch.disabled).toBe(true);
        expect(disabledToolSwitch.getAttribute('aria-checked')).toBe('false');

        // Details drawer stays inspectable even for admin-disabled tools.
        fireEvent.click(within(writeGroup).getByRole('button', {name: 'Show tool details'}));
        expect(within(writeGroup).getByText(/"issue_id"/)).not.toBeNull();

        // Bulk write-group toggle is disabled because all write tools are admin-disabled.
        const writeBulkSwitch = within(writeGroup).getByRole('switch', {name: /Enable all write tools on/}) as HTMLInputElement;
        expect(writeBulkSwitch.disabled).toBe(true);

        // Server toggle grants only the admin-enabled tool.
        fireEvent.click(screen.getByRole('switch', {name: serverToggleName}));
        expect(onChange).toHaveBeenCalledWith({
            enabledTools: [{server_origin: origin, tool_name: 'list_issues'}],
        });
    });

    test('disables server toggle when every tool on the server is disabled by admin', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'LockedServer',
                serverOrigin: 'https://locked.example.com/mcp',
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {name: 'dangerous_op', description: 'Blocked globally', enabled: false, policy: 'ask'},
                ],
            }],
        });

        const {onChange} = renderTab({autoEnableNewMCPTools: false, enabledTools: []});
        await screen.findByText('LockedServer');

        const serverToggle = screen.getByRole('switch', {name: serverToggleName}) as HTMLInputElement;
        expect(serverToggle.disabled).toBe(true);
        expect(serverToggle.getAttribute('aria-checked')).toBe('false');
        fireEvent.click(serverToggle);
        expect(onChange).not.toHaveBeenCalled();

        fireEvent.click(screen.getByRole('button', {name: /Press to expand or collapse tools/}));
        expect(screen.getByText('All tools on this server are disabled by an administrator.')).not.toBeNull();
        expect(screen.getByText('dangerous_op')).not.toBeNull();
    });

    test('keeps search enabled when auto-enable all is checked and finds admin-disabled tools', async () => {
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Mattermost',
                serverOrigin: 'embedded://mattermost',
                kind: 'embedded',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {name: 'read_post', description: 'Read a post', enabled: true, policy: 'auto_run_in_dm', readOnlyHint: true},
                    {name: 'delete_post', description: 'Delete a post permanently', enabled: false, policy: 'ask'},
                ],
            }],
        });

        renderTab({autoEnableNewMCPTools: true});
        await screen.findByText('Mattermost');

        const search = screen.getByPlaceholderText('Search servers and tools...') as HTMLInputElement;
        expect(search.disabled).toBe(false);

        fireEvent.change(search, {target: {value: 'delete_post'}});

        // Auto-expanded and narrowed to delete_post even though auto-enable is on and tool is admin-disabled.
        expect(screen.getByText('delete_post')).not.toBeNull();
        expect(screen.queryByText('read_post')).toBeNull();
        expect(screen.getByText('Disabled by admin')).not.toBeNull();
    });

    test('Refresh Tools button triggers refreshUserMCPTools with agent config options', async () => {
        mockedGetUserMCPTools.mockResolvedValue({servers: [mattermostServer]});
        mockedRefreshUserMCPTools.mockResolvedValue({
            servers: [{
                ...mattermostServer,
                tools: [
                    {name: 'read_post', description: '', enabled: true, policy: 'auto_run_in_dm'},
                    {name: 'search_posts', description: 'Search posts', enabled: true, policy: 'auto_run_in_dm'},
                ],
            }],
        });

        renderTab({agentId: 'agent-42', useServiceAccountAuth: true});
        await screen.findByText('Mattermost');

        fireEvent.click(screen.getByRole('button', {name: 'Refresh Tools'}));
        await waitFor(() => expect(mockedRefreshUserMCPTools).toHaveBeenCalledWith({
            agentId: 'agent-42',
            serviceAccount: true,
            agentConfig: true,
        }));
    });

    test('reconciles saved grants for admin-disabled tools so they cannot silently resurrect', async () => {
        const origin = 'https://tracker.example.com/mcp';
        mockedGetUserMCPTools.mockResolvedValue({
            servers: [{
                name: 'Tracker',
                serverOrigin: origin,
                kind: 'remote',
                authenticated: true,
                needsOAuth: false,
                serviceAccountConfigured: false,
                tools: [
                    {name: 'list_issues', description: 'List issues', enabled: true, policy: 'auto_run_in_dm'},
                    {name: 'delete_issue', description: 'Delete issue', enabled: false, policy: 'ask'},
                ],
            }],
        });

        const {onChange, onReconcileEnabledTools} = renderTab({
            autoEnableNewMCPTools: false,
            enabledTools: [
                {server_origin: origin, tool_name: 'list_issues'},
                {server_origin: origin, tool_name: 'delete_issue'},
            ],
        });

        await screen.findByText('Tracker');
        await waitFor(() => expect(onReconcileEnabledTools).toHaveBeenCalledWith([
            {server_origin: origin, tool_name: 'list_issues'},
        ]));
        expect(onChange).not.toHaveBeenCalled();
    });

    test('clears loading and refreshing spinners when a background connection event supersedes an in-flight load', async () => {
        const {useMCPConnectionEvents} = jest.requireMock('@/hooks/use_mcp_connection_events') as {useMCPConnectionEvents: jest.Mock};
        let onConnectionEvent: (() => void) | null = null;
        useMCPConnectionEvents.mockImplementation((cb: () => void) => {
            onConnectionEvent = cb;
        });

        let resolveFirst!: (value: {servers: Array<typeof mattermostServer>}) => void;
        let resolveSecond!: (value: {servers: Array<typeof mattermostServer>}) => void;
        mockedGetUserMCPTools.
            mockImplementationOnce(() => new Promise((resolve) => {
                resolveFirst = resolve;
            })).
            mockImplementationOnce(() => new Promise((resolve) => {
                resolveSecond = resolve;
            }));

        renderTab();
        expect(screen.getByText('Loading MCP tools...')).not.toBeNull();

        // Trigger a background reload while the initial showLoading request is still in flight.
        onConnectionEvent!();

        resolveSecond({servers: [mattermostServer]});
        await screen.findByText('Mattermost');
        expect(screen.queryByText('Loading MCP tools...')).toBeNull();

        // Settling the superseded initial request later must not break rendered state.
        resolveFirst({servers: []});
        await waitFor(() => expect(screen.getByText('Mattermost')).not.toBeNull());
    });
});
