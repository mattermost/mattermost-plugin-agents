// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen, within} from '@testing-library/react';

// Minimal react-intl shim — see mcp_tools_viewer.test.tsx for rationale.
jest.mock('react-intl', () => {
    const React = require('react'); // eslint-disable-line @typescript-eslint/no-shadow, no-shadow, global-require

    const interpolate = (msg: string, values?: Record<string, unknown>) => {
        if (!values) {
            return msg;
        }
        return msg.replace(/{(\w+)}/g, (_, k) => String(values[k] ?? ''));
    };

    return {
        __esModule: true,
        IntlProvider: ({children}: {children: React.ReactNode}) => React.createElement(React.Fragment, null, children),
        FormattedMessage: ({defaultMessage, values}: {defaultMessage?: string; values?: Record<string, unknown>}) =>
            React.createElement(React.Fragment, null, interpolate(defaultMessage ?? '', values)),
        useIntl: () => ({
            formatMessage: ({defaultMessage}: {defaultMessage?: string}, values?: Record<string, unknown>) =>
                interpolate(defaultMessage ?? '', values),
        }),
    };
});

jest.mock('@/license', () => ({
    useIsLicensedFor: jest.fn(() => true),
    useLicenseLevelName: jest.fn(() => () => 'Enterprise'),
    requiredLevelFor: jest.fn(() => 2),
}));

/* eslint-disable import/first */
import {IntlProvider} from 'react-intl';

import {chooseOption, getSelect, selectedLabel} from '../../../tests/compass_select';

import MCPServerToolRow from './mcp_server_tool_row';
import {MCPServerConfig, MCPServerInfo, MCPToolConfig} from './mcp_types';
/* eslint-enable import/first */

function makePluginServer(): MCPServerInfo {
    return {
        name: 'Demo Plugin',
        url: 'plugin://com.example.demo/mcp',
        serverType: 'plugin',
        enabled: true,
        tools: [
            {name: 'com_example_demo__echo', description: 'Echo', inputSchema: null},
        ],
        needsOAuth: false,
        error: null,
        toolConfigs: [{name: 'com_example_demo__echo', policy: 'ask', enabled: true}],
    };
}

function makePluginServerConfig(): MCPServerConfig {
    return {
        name: 'Demo Plugin',
        enabled: true,
        baseURL: 'plugin://com.example.demo/mcp',
        headers: {},
        tool_configs: [{name: 'com_example_demo__echo', policy: 'ask', enabled: true}],
    };
}

function renderRow(server: MCPServerInfo, serverConfig: MCPServerConfig | null) {
    const onServerConfigChange = jest.fn();
    return {
        ...render(
            <IntlProvider locale='en'>
                <MCPServerToolRow
                    server={server}
                    serverConfig={serverConfig}
                    onServerConfigChange={onServerConfigChange}
                />
            </IntlProvider>,
        ),
        onServerConfigChange,
    };
}

describe('MCPServerToolRow — plugin row policy dropdown re-enable', () => {
    test('plugin wire tool name renders with short user-visible label', () => {
        renderRow(makePluginServer(), makePluginServerConfig());

        fireEvent.click(screen.getByText('Demo Plugin'));

        expect(screen.getByText('echo')).not.toBeNull();
        expect(screen.queryByText('com_example_demo__echo')).toBeNull();
    });

    test('plugin row renders policy dropdown enabled', () => {
        renderRow(makePluginServer(), makePluginServerConfig());

        fireEvent.click(screen.getByText('Demo Plugin'));

        const select = getSelect('Approval policy for echo') as HTMLButtonElement;

        expect(select.disabled).toBe(false);
        expect(selectedLabel(select)).toBe('Ask Every Time');
    });

    test('plugin row policy change calls onServerConfigChange with merged tool_configs', () => {
        const {onServerConfigChange} = renderRow(makePluginServer(), makePluginServerConfig());
        fireEvent.click(screen.getByText('Demo Plugin'));

        chooseOption(getSelect('Approval policy for echo'), 'Auto Run (Everywhere)');

        expect(onServerConfigChange).toHaveBeenCalledTimes(1);
        const [updated] = onServerConfigChange.mock.calls[0];

        expect(updated.tool_configs).toEqual([
            {name: 'com_example_demo__echo', policy: 'auto_run_everywhere', enabled: true},
        ]);
    });

    test('plugin row tool toggle disables the tool in tool_configs', () => {
        const {onServerConfigChange} = renderRow(makePluginServer(), makePluginServerConfig());
        fireEvent.click(screen.getByText('Demo Plugin'));

        fireEvent.click(screen.getByRole('switch', {name: 'Disable tool echo on Demo Plugin'}));

        expect(onServerConfigChange).toHaveBeenCalledTimes(1);
        const [updated] = onServerConfigChange.mock.calls[0];
        expect(updated.tool_configs).toEqual([
            {name: 'com_example_demo__echo', policy: 'ask', enabled: false},
        ]);
    });
});

describe('MCPServerToolRow — unconfigured tool defaults', () => {
    test('unconfigured tools show the server default policy', () => {
        const server: MCPServerInfo = {
            ...makePluginServer(),
            serverType: 'remote',
            name: 'Remote',
            url: 'https://mcp.example.com',
            tools: [
                {name: 'list_things', description: 'List', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm'},
                {name: 'delete_thing', description: 'Delete', inputSchema: null, defaultPolicy: 'ask'},
            ],
        };
        const config = {...makePluginServerConfig(), name: 'Remote', baseURL: 'https://mcp.example.com', tool_configs: []};
        const {onServerConfigChange} = renderRow(server, config);
        fireEvent.click(screen.getByText('Remote'));

        expect(selectedLabel(getSelect('Approval policy for list_things'))).toBe('Auto Run (DM)');
        expect(selectedLabel(getSelect('Approval policy for delete_thing'))).toBe('Ask Every Time');

        // Disabling the tool does not choose a policy for it, so the stored
        // entry keeps following the default.
        fireEvent.click(screen.getByRole('switch', {name: 'Disable tool list_things on Remote'}));
        expect(onServerConfigChange).toHaveBeenCalledWith(expect.objectContaining({
            tool_configs: [{name: 'list_things', policy: '', enabled: false}],
        }));
    });

    test('a stored entry without a policy shows the default and stores a policy only when one is picked', () => {
        const server: MCPServerInfo = {
            ...makePluginServer(),
            serverType: 'remote',
            name: 'Remote',
            url: 'https://mcp.example.com',
            tools: [{name: 'list_things', description: 'List', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm'}],
        };
        const config = {
            ...makePluginServerConfig(),
            name: 'Remote',
            baseURL: 'https://mcp.example.com',
            tool_configs: [{name: 'list_things', policy: '' as const, enabled: false}],
        };
        const {onServerConfigChange} = renderRow(server, config);
        fireEvent.click(screen.getByText('Remote'));

        expect(selectedLabel(getSelect('Approval policy for list_things'))).toBe('Auto Run (DM)');

        fireEvent.click(screen.getByRole('switch', {name: 'Enable tool list_things on Remote'}));
        expect(onServerConfigChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tool_configs: [{name: 'list_things', policy: '', enabled: true}],
        }));

        chooseOption(getSelect('Approval policy for list_things'), 'Ask Every Time');
        expect(onServerConfigChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tool_configs: [{name: 'list_things', policy: 'ask', enabled: false}],
        }));
    });

    test('picking the policy a tool already defaults to stores it', () => {
        const server: MCPServerInfo = {
            ...makePluginServer(),
            serverType: 'remote',
            name: 'Remote',
            url: 'https://mcp.example.com',
            tools: [{name: 'list_things', description: 'List', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm'}],
        };
        const config = {...makePluginServerConfig(), name: 'Remote', baseURL: 'https://mcp.example.com', tool_configs: []};
        const {onServerConfigChange} = renderRow(server, config);
        fireEvent.click(screen.getByText('Remote'));

        chooseOption(getSelect('Approval policy for list_things'), 'Auto Run (DM)');

        expect(onServerConfigChange).toHaveBeenLastCalledWith(expect.objectContaining({
            tool_configs: [{name: 'list_things', policy: 'auto_run_in_dm', enabled: true}],
        }));
    });
});

describe('MCPServerToolRow — grouped tools and bulk policy controls', () => {
    const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};

    beforeEach(() => {
        useIsLicensedFor.mockReturnValue(true);
    });

    function makeRemoteServer(tools: MCPServerInfo['tools']): MCPServerInfo {
        return {
            name: 'Remote',
            url: 'https://mcp.example.com',
            serverType: 'remote',
            enabled: true,
            tools,
            needsOAuth: false,
            error: null,
        };
    }

    const annotatedTools: MCPServerInfo['tools'] = [
        {name: 'list_things', description: 'List', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm'},
        {name: 'get_thing', description: 'Get', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm'},
        {name: 'delete_thing', description: 'Delete', inputSchema: null, defaultPolicy: 'ask'},
    ];

    function makeRemoteConfig(toolConfigs: MCPServerConfig['tool_configs']): MCPServerConfig {
        return {name: 'Remote', enabled: true, baseURL: 'https://mcp.example.com', headers: {}, tool_configs: toolConfigs};
    }

    test('groups tools by the read-only annotation with counts', () => {
        renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([]));
        fireEvent.click(screen.getByText('Remote'));

        const readGroup = screen.getByRole('group', {name: 'Read-only tools'});
        const writeGroup = screen.getByRole('group', {name: 'Write tools'});
        expect(within(readGroup).getByText('list_things')).not.toBeNull();
        expect(within(readGroup).getByText('get_thing')).not.toBeNull();
        expect(within(readGroup).queryByText('delete_thing')).toBeNull();
        expect(within(writeGroup).getByText('delete_thing')).not.toBeNull();
        expect(within(readGroup).getByText('2')).not.toBeNull();
    });

    test('does not group a server that annotates no tool as read-only', () => {
        const tools = annotatedTools.map((tool) => ({...tool, readOnlyHint: false}));
        renderRow(makeRemoteServer(tools), makeRemoteConfig([]));
        fireEvent.click(screen.getByText('Remote'));

        expect(screen.queryByRole('group')).toBeNull();
        expect(screen.getByText('delete_thing')).not.toBeNull();
        expect(getSelect('Approval policy for all tools on Remote')).not.toBeNull();
    });

    test('group control sets only that group, keeping enabled state and overrides', () => {
        const {onServerConfigChange} = renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([
            {name: 'list_things', policy: 'auto_run_in_dm', enabled: false, retrieval_description_override: 'Lists things'},
            {name: 'delete_thing', policy: 'ask', enabled: true},
        ]));
        fireEvent.click(screen.getByText('Remote'));

        chooseOption(getSelect('Approval policy for all read-only tools on Remote'), 'Auto Run (Everywhere)');

        expect(onServerConfigChange).toHaveBeenCalledTimes(1);
        expect(onServerConfigChange.mock.calls[0][0].tool_configs).toEqual([
            {name: 'list_things', policy: 'auto_run_everywhere', enabled: false, retrieval_description_override: 'Lists things'},
            {name: 'delete_thing', policy: 'ask', enabled: true},
            {name: 'get_thing', policy: 'auto_run_everywhere', enabled: true},
        ]);
    });

    test('all-tools control sets every tool on the server', () => {
        const {onServerConfigChange} = renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([]));
        fireEvent.click(screen.getByText('Remote'));

        chooseOption(getSelect('Approval policy for all tools on Remote'), 'Ask Every Time');

        expect(onServerConfigChange.mock.calls[0][0].tool_configs).toEqual([
            {name: 'list_things', policy: 'ask', enabled: true},
            {name: 'get_thing', policy: 'ask', enabled: true},
            {name: 'delete_thing', policy: 'ask', enabled: true},
        ]);
    });

    test('bulk controls show the shared policy, or Mixed when tools differ', () => {
        renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([]));
        fireEvent.click(screen.getByText('Remote'));

        expect(selectedLabel(getSelect('Approval policy for all read-only tools on Remote'))).toBe('Auto Run (DM)');
        expect(selectedLabel(getSelect('Approval policy for all write tools on Remote'))).toBe('Ask Every Time');
        expect(selectedLabel(getSelect('Approval policy for all tools on Remote'))).toBe('Mixed');
    });

    test('bulk controls are disabled without tool approval policies', () => {
        useIsLicensedFor.mockImplementation((capability: string) => capability !== 'tool_approval_policies');
        renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([]));
        fireEvent.click(screen.getByText('Remote'));

        expect((getSelect('Approval policy for all tools on Remote') as HTMLButtonElement).disabled).toBe(true);
        expect((getSelect('Approval policy for all read-only tools on Remote') as HTMLButtonElement).disabled).toBe(true);

        // Bulk enable/disable switches remain usable below Enterprise.
        expect((screen.getByRole('switch', {name: 'Disable all tools on Remote'}) as HTMLInputElement).disabled).toBe(false);
        expect((screen.getByRole('switch', {name: 'Disable all read-only tools on Remote'}) as HTMLInputElement).disabled).toBe(false);
    });

    test('bulk enable/disable toggles only the targeted group and preserves policies and overrides', () => {
        const {onServerConfigChange} = renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([
            {name: 'list_things', policy: 'auto_run_in_dm', enabled: true, retrieval_description_override: 'Lists things'},
            {name: 'delete_thing', policy: 'ask', enabled: true},
        ]));
        fireEvent.click(screen.getByText('Remote'));

        // Disabling read-only tools keeps list_things's policy + override, leaves get_thing unchosen (policy: ''), and leaves delete_thing untouched.
        fireEvent.click(screen.getByRole('switch', {name: 'Disable all read-only tools on Remote'}));

        expect(onServerConfigChange).toHaveBeenCalledTimes(1);
        expect(onServerConfigChange.mock.calls[0][0].tool_configs).toEqual([
            {name: 'list_things', policy: 'auto_run_in_dm', enabled: false, retrieval_description_override: 'Lists things'},
            {name: 'delete_thing', policy: 'ask', enabled: true},
            {name: 'get_thing', policy: '', enabled: false},
        ]);
    });

    test('all-tools bulk enable/disable switch toggles every tool without choosing unreviewed policies', () => {
        const {onServerConfigChange} = renderRow(makeRemoteServer(annotatedTools), makeRemoteConfig([
            {name: 'list_things', policy: 'auto_run_in_dm', enabled: false},
        ]));
        fireEvent.click(screen.getByText('Remote'));

        const allSwitch = screen.getByRole('switch', {name: 'Enable all tools on Remote'});
        expect(allSwitch.getAttribute('aria-checked')).toBe('false');
        fireEvent.click(allSwitch);

        expect(onServerConfigChange.mock.calls[0][0].tool_configs).toEqual([
            {name: 'list_things', policy: 'auto_run_in_dm', enabled: true},
            {name: 'get_thing', policy: '', enabled: true},
            {name: 'delete_thing', policy: '', enabled: true},
        ]);
    });
});

describe('MCPServerToolRow — unreviewed tools', () => {
    const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};

    beforeEach(() => {
        useIsLicensedFor.mockReturnValue(true);
    });

    const remoteServer: MCPServerInfo = {
        name: 'Remote',
        url: 'https://mcp.example.com',
        serverType: 'remote',
        enabled: true,
        needsOAuth: false,
        error: null,
        tools: [
            {name: 'reviewed_tool', description: 'Reviewed', inputSchema: null, defaultPolicy: 'ask'},
            {name: 'toggled_tool', description: 'Toggled', inputSchema: null, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
            {name: 'new_tool', description: 'New', inputSchema: null, readOnlyHint: true, defaultPolicy: 'ask', suggestedPolicy: 'auto_run_in_dm'},
        ],
    };
    const remoteConfig: MCPServerConfig = {
        id: 'server-id',
        name: 'Remote',
        enabled: true,
        baseURL: 'https://mcp.example.com',
        headers: {},
        tool_configs: [
            {name: 'reviewed_tool', policy: 'auto_run_in_dm', enabled: true},
            {name: 'toggled_tool', policy: '', enabled: false},
        ],
    };

    const renderUnreviewed = (server: MCPServerInfo, serverConfig: MCPServerConfig) => {
        const onServerConfigChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <MCPServerToolRow
                    server={server}
                    serverConfig={serverConfig}
                    onServerConfigChange={onServerConfigChange}
                />
            </IntlProvider>,
        );
        fireEvent.click(screen.getByText('Remote'));
        return onServerConfigChange;
    };

    test('marks remote tools without a chosen policy and shows their suggested policy', () => {
        renderUnreviewed(remoteServer, remoteConfig);

        const toolName = (name: string) => screen.getByText(name).parentElement as HTMLElement;
        expect(within(toolName('reviewed_tool')).queryByText('Not reviewed')).toBeNull();
        expect(within(toolName('toggled_tool')).getByText('Not reviewed')).not.toBeNull();
        expect(within(toolName('new_tool')).getByText('Not reviewed')).not.toBeNull();
        expect(selectedLabel(getSelect('Approval policy for new_tool'))).toBe('Auto Run (DM)');
        expect(screen.getByText(/have not been reviewed/)).not.toBeNull();
        expect(screen.getByText(/Suggested policies apply once you mark tools reviewed or pick a policy and save/)).not.toBeNull();
    });

    test('marking tools as reviewed stores the shown policies and keeps chosen ones', () => {
        const onServerConfigChange = renderUnreviewed(remoteServer, remoteConfig);

        fireEvent.click(screen.getByRole('button', {name: 'Mark tools on Remote as reviewed'}));

        expect(onServerConfigChange).toHaveBeenCalledWith({...remoteConfig,
            tool_configs: [
                {name: 'reviewed_tool', policy: 'auto_run_in_dm', enabled: true},
                {name: 'toggled_tool', policy: 'ask', enabled: false},
                {name: 'new_tool', policy: 'auto_run_in_dm', enabled: true},
            ]});
    });

    test('mark-as-reviewed only informs while the tool list is closed', () => {
        const onServerConfigChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <MCPServerToolRow
                    server={remoteServer}
                    serverConfig={remoteConfig}
                    onServerConfigChange={onServerConfigChange}
                />
            </IntlProvider>,
        );

        const markReviewed = screen.getByRole('button', {name: 'Mark tools on Remote as reviewed'}) as HTMLButtonElement;
        expect(markReviewed.disabled).toBe(true);
        fireEvent.click(markReviewed);
        expect(onServerConfigChange).not.toHaveBeenCalled();

        fireEvent.click(screen.getByText('Remote'));
        expect((screen.getByRole('button', {name: 'Mark tools on Remote as reviewed'}) as HTMLButtonElement).disabled).toBe(false);
    });

    test('disables mark-as-reviewed while search hides tools on the server', () => {
        const onServerConfigChange = jest.fn();
        render(
            <IntlProvider locale='en'>
                <MCPServerToolRow
                    server={remoteServer}
                    serverConfig={remoteConfig}
                    onServerConfigChange={onServerConfigChange}
                    visibleTools={[remoteServer.tools[0]]}
                    isSearchFiltered={true}
                />
            </IntlProvider>,
        );

        const markReviewed = screen.getByRole('button', {name: 'Mark tools on Remote as reviewed'}) as HTMLButtonElement;
        expect(markReviewed.disabled).toBe(true);
        fireEvent.click(markReviewed);
        expect(onServerConfigChange).not.toHaveBeenCalled();
    });

    test('offers no mark-as-reviewed once every tool has a chosen policy', () => {
        renderUnreviewed(remoteServer, {...remoteConfig, tool_configs: remoteServer.tools.map((tool) => ({name: tool.name, policy: 'ask' as const, enabled: true}))});

        expect(screen.queryByText('Not reviewed')).toBeNull();
        expect(screen.queryByRole('button', {name: /as reviewed/})).toBeNull();
    });

    test('marks plugin server tools without a chosen policy and explains immediate defaults and save', () => {
        const pluginServer: MCPServerInfo = {
            name: 'Demo Plugin',
            url: 'plugin://com.example.demo/mcp',
            serverType: 'plugin',
            enabled: true,
            needsOAuth: false,
            error: null,
            tools: [
                {name: 'com_example_demo__reviewed_tool', description: 'Reviewed', inputSchema: null, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
                {name: 'com_example_demo__toggled_tool', description: 'Toggled', inputSchema: null, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
                {name: 'com_example_demo__read_tool', description: 'Read', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm', suggestedPolicy: 'auto_run_in_dm'},
                {name: 'com_example_demo__everywhere_tool', description: 'Everywhere', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_everywhere', suggestedPolicy: 'auto_run_everywhere'},
            ],
        };
        const pluginConfig: MCPServerConfig = {
            name: 'Demo Plugin',
            enabled: true,
            baseURL: 'plugin://com.example.demo/mcp',
            headers: {},
            tool_configs: [
                {name: 'com_example_demo__reviewed_tool', policy: 'ask', enabled: true},
                {name: 'com_example_demo__toggled_tool', policy: '', enabled: false},
            ],
        };

        const {onServerConfigChange} = renderRow(pluginServer, pluginConfig);

        // Collapsed state shows count and disables Mark tools as reviewed until expanded.
        const collapsedMarkReviewed = screen.getByRole('button', {name: 'Mark tools on Demo Plugin as reviewed'}) as HTMLButtonElement;
        expect(collapsedMarkReviewed.disabled).toBe(true);

        fireEvent.click(screen.getByText('Demo Plugin'));

        const toolName = (name: string) => screen.getByText(name).parentElement as HTMLElement;
        expect(within(toolName('reviewed_tool')).queryByText('Not reviewed')).toBeNull();
        expect(within(toolName('toggled_tool')).getByText('Not reviewed')).not.toBeNull();
        expect(within(toolName('read_tool')).getByText('Not reviewed')).not.toBeNull();
        expect(within(toolName('everywhere_tool')).getByText('Not reviewed')).not.toBeNull();
        expect(selectedLabel(getSelect('Approval policy for read_tool'))).toBe('Auto Run (DM)');
        expect(selectedLabel(getSelect('Approval policy for everywhere_tool'))).toBe('Auto Run (Everywhere)');
        expect(selectedLabel(getSelect('Approval policy for toggled_tool'))).toBe('Ask Every Time');
        expect(screen.getByText(/default policy declared by the plugin/)).not.toBeNull();
        expect(screen.getByText(/save your choices immediately/)).not.toBeNull();

        fireEvent.click(screen.getByRole('button', {name: 'Mark tools on Demo Plugin as reviewed'}));

        expect(onServerConfigChange).toHaveBeenCalledWith({
            ...pluginConfig,
            tool_configs: [
                {name: 'com_example_demo__reviewed_tool', policy: 'ask', enabled: true},
                {name: 'com_example_demo__toggled_tool', policy: 'ask', enabled: false},
                {name: 'com_example_demo__read_tool', policy: 'auto_run_in_dm', enabled: true},
                {name: 'com_example_demo__everywhere_tool', policy: 'auto_run_everywhere', enabled: true},
            ],
        });
    });

    test('plugin unreviewed notice describes Ask Every Time when tool approval policies are unlicensed', () => {
        const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};
        useIsLicensedFor.mockImplementation((capability: string) => capability !== 'tool_approval_policies');

        try {
            const pluginServer: MCPServerInfo = {
                ...makePluginServer(),
                tools: [
                    {name: 'com_example_demo__read_tool', description: 'Read', inputSchema: null, readOnlyHint: true, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
                ],
                toolConfigs: [],
            };
            const pluginConfig: MCPServerConfig = {
                ...makePluginServerConfig(),
                tool_configs: [],
            };

            renderRow(pluginServer, pluginConfig);
            fireEvent.click(screen.getByText('Demo Plugin'));

            expect(screen.getByText(/run with Ask Every Time on your current license/)).not.toBeNull();
            expect(screen.queryByText(/default policy declared by the plugin/)).toBeNull();
        } finally {
            useIsLicensedFor.mockReturnValue(true);
        }
    });

    test('toggling an unreviewed plugin tool keeps policy empty so it stays unreviewed', () => {
        const pluginServer: MCPServerInfo = {
            ...makePluginServer(),
            tools: [
                {name: 'com_example_demo__read_tool', description: 'Read', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm', suggestedPolicy: 'auto_run_in_dm'},
            ],
            toolConfigs: [],
        };
        const pluginConfig: MCPServerConfig = {
            ...makePluginServerConfig(),
            tool_configs: [],
        };

        const {onServerConfigChange} = renderRow(pluginServer, pluginConfig);
        fireEvent.click(screen.getByText('Demo Plugin'));

        fireEvent.click(screen.getAllByRole('switch')[1]);
        expect(onServerConfigChange).toHaveBeenCalledWith(expect.objectContaining({
            tool_configs: [{name: 'com_example_demo__read_tool', policy: '', enabled: false}],
        }));
    });
});

describe('MCPServerToolRow license gating', () => {
    const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};

    beforeEach(() => {
        useIsLicensedFor.mockReturnValue(true);
    });

    test('keeps a remote server enable toggle usable at Enterprise', () => {
        const server = {...makePluginServer(), serverType: 'remote' as const, name: 'Remote'};
        const config = {...makePluginServerConfig(), enabled: false};
        renderRow(server, config);

        const enable = screen.getByLabelText('Enable Remote') as HTMLInputElement;
        expect(enable.disabled).toBe(false);
    });

    test('disables enabling a remote server below Enterprise and still allows turning it off', () => {
        useIsLicensedFor.mockImplementation((capability: string) => capability !== 'remote_mcp');

        const server = {...makePluginServer(), serverType: 'remote' as const, name: 'Remote'};
        const offConfig = {...makePluginServerConfig(), enabled: false};
        const off = renderRow(server, offConfig);
        expect((screen.getByLabelText('Enable Remote') as HTMLInputElement).disabled).toBe(true);
        off.unmount();

        const onConfig = {...makePluginServerConfig(), enabled: true};
        const {onServerConfigChange} = renderRow(server, onConfig);
        const toggle = screen.getByLabelText('Enable Remote') as HTMLInputElement;
        expect(toggle.disabled).toBe(false);
        fireEvent.click(toggle);
        expect(onServerConfigChange).toHaveBeenCalledWith(expect.objectContaining({enabled: false}));
    });

    test('hides Connect Account when remote MCP is not licensed', () => {
        useIsLicensedFor.mockImplementation((capability: string) => capability !== 'remote_mcp');
        const server = {
            ...makePluginServer(),
            serverType: 'remote' as const,
            name: 'Remote',
            needsOAuth: true,
            oauthURL: 'https://example.com/oauth',
        };
        renderRow(server, makePluginServerConfig());
        fireEvent.click(screen.getByText('Remote'));
        expect(screen.queryByText('Connect Account')).toBeNull();
    });
});

describe('MCPServerToolRow — reset to defaults', () => {
    const embeddedServer: MCPServerInfo = {
        name: 'Mattermost',
        url: 'embedded://mattermost',
        serverType: 'embedded',
        enabled: true,
        needsOAuth: false,
        error: null,
        tools: [
            {name: 'read_post', description: 'Read post', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm', suggestedPolicy: 'auto_run_in_dm'},
            {name: 'create_post', description: 'Create post', inputSchema: null, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
        ],
    };

    const embeddedConfig = (toolConfigs: MCPToolConfig[]): MCPServerConfig => ({
        name: 'Mattermost',
        enabled: true,
        baseURL: 'embedded://mattermost',
        headers: {},
        tool_configs: toolConfigs,
    });

    test('disables Reset to defaults when embedded tools match defaults (including seeded defaults)', () => {
        renderRow(embeddedServer, embeddedConfig([
            {name: 'read_post', policy: 'auto_run_in_dm', enabled: true},
        ]));
        fireEvent.click(screen.getByText('Mattermost'));

        const btn = screen.getByRole('button', {name: 'Reset tools on Mattermost to defaults'}) as HTMLButtonElement;
        expect(btn.disabled).toBe(true);
    });

    test('enables Reset to defaults when an embedded tool is customized and clears tool_configs on click', () => {
        const {onServerConfigChange} = renderRow(embeddedServer, embeddedConfig([
            {name: 'read_post', policy: 'ask', enabled: true},
            {name: 'create_post', policy: '', enabled: false, retrieval_description_override: 'Custom'},
        ]));
        fireEvent.click(screen.getByText('Mattermost'));

        const btn = screen.getByRole('button', {name: 'Reset tools on Mattermost to defaults'}) as HTMLButtonElement;
        expect(btn.disabled).toBe(false);

        fireEvent.click(btn);
        expect(onServerConfigChange).toHaveBeenCalledWith({
            ...embeddedConfig([]),
            tool_configs: [],
        });
    });

    test('enables Reset to defaults for a customized plugin server and clears tool_configs on click', () => {
        const pluginServer: MCPServerInfo = {
            ...makePluginServer(),
            tools: [
                {name: 'com_example_demo__read_tool', description: 'Read', inputSchema: null, readOnlyHint: true, defaultPolicy: 'auto_run_in_dm', suggestedPolicy: 'auto_run_in_dm'},
            ],
        };
        const pluginConfig: MCPServerConfig = {
            ...makePluginServerConfig(),
            tool_configs: [
                {name: 'com_example_demo__read_tool', policy: 'ask', enabled: true},
            ],
        };

        const {onServerConfigChange} = renderRow(pluginServer, pluginConfig);
        fireEvent.click(screen.getByText('Demo Plugin'));

        const btn = screen.getByRole('button', {name: 'Reset tools on Demo Plugin to defaults'}) as HTMLButtonElement;
        expect(btn.disabled).toBe(false);

        fireEvent.click(btn);
        expect(onServerConfigChange).toHaveBeenCalledWith({
            ...pluginConfig,
            tool_configs: [],
        });
    });

    test('hides Reset to defaults for remote servers', () => {
        const remoteServer: MCPServerInfo = {
            ...makePluginServer(),
            name: 'Remote',
            url: 'https://remote.example.com/mcp',
            serverType: 'remote',
        };
        const remoteConfig: MCPServerConfig = {
            name: 'Remote',
            enabled: true,
            baseURL: 'https://remote.example.com/mcp',
            headers: {},
            tool_configs: [{name: 'com_example_demo__echo', policy: 'auto_run_in_dm', enabled: true}],
        };

        renderRow(remoteServer, remoteConfig);
        fireEvent.click(screen.getByText('Remote'));

        expect(screen.queryByRole('button', {name: /to defaults/})).toBeNull();
    });
});
