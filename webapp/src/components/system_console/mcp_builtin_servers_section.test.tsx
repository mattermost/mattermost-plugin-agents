// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {render, screen} from '@testing-library/react';

jest.mock('react-intl', () => {
    const React = require('react'); // eslint-disable-line @typescript-eslint/no-shadow, no-shadow, global-require

    const formatMessage = (
        {defaultMessage}: {defaultMessage?: string},
        values?: Record<string, unknown>,
    ) => {
        let message = defaultMessage ?? '';
        if (values) {
            for (const [key, value] of Object.entries(values)) {
                message = message.replace(new RegExp(`\\{${key}\\}`, 'g'), String(value));
            }
        }
        return message;
    };

    return {
        __esModule: true,
        IntlProvider: ({children}: {children: React.ReactNode}) => React.createElement(React.Fragment, null, children),
        FormattedMessage: ({defaultMessage, values}: {defaultMessage?: string; values?: Record<string, unknown>}) =>
            React.createElement(React.Fragment, null, formatMessage({defaultMessage}, values)),
        useIntl: () => ({
            formatMessage,
        }),
    };
});

jest.mock('../../utils/access_control', () => ({
    useABACSupport: jest.fn(() => ({supported: true, loading: false})),
}));

jest.mock('../access_control/console_policy_section', () => ({
    __esModule: true,
    default: ({resourceId}: {resourceId: string}) => (
        <div data-testid='console-policy-section'>{resourceId}</div>
    ),
}));

/* eslint-disable import/first, import/order */
import {IntlProvider} from 'react-intl';

import {BuiltInPluginServersSection} from './mcp_builtin_servers_section';
import {MCPServerInfo} from './mcp_types';
/* eslint-enable import/first, import/order */

const EMBEDDED_ID = 'abcdefghijklmnopqrstuvwxyz';

function makePluginServer(overrides: Partial<MCPServerInfo> = {}): MCPServerInfo {
    return {
        name: 'Demo Plugin',
        url: 'plugin://com.example.demo/mcp',
        tools: [],
        needsOAuth: false,
        error: null,
        serverType: 'plugin',
        id: 'pluginstableidabcdefghijklm',
        ...overrides,
    };
}

describe('BuiltInPluginServersSection', () => {
    it('renders the Mattermost built-in card and plugin cards', () => {
        render(
            <IntlProvider locale='en'>
                <BuiltInPluginServersSection
                    embeddedServerId={EMBEDDED_ID}
                    pluginServers={[makePluginServer()]}
                />
            </IntlProvider>,
        );

        expect(screen.getByTestId('built-in-plugin-servers-section')).not.toBeNull();
        expect(screen.getByText('Mattermost')).not.toBeNull();
        expect(screen.getByText('Built-in')).not.toBeNull();
        expect(screen.getByText('Demo Plugin')).not.toBeNull();
        expect(screen.getByText('Plugin ID: com.example.demo')).not.toBeNull();
        expect(screen.getByText(EMBEDDED_ID)).not.toBeNull();
        expect(screen.getByText('pluginstableidabcdefghijklm')).not.toBeNull();
    });

    it('omits policy sections when ids are absent', () => {
        const serverWithoutId: MCPServerInfo = {
            name: 'Demo Plugin',
            url: 'plugin://com.example.demo/mcp',
            tools: [],
            needsOAuth: false,
            error: null,
            serverType: 'plugin',
        };
        render(
            <IntlProvider locale='en'>
                <BuiltInPluginServersSection
                    pluginServers={[serverWithoutId]}
                />
            </IntlProvider>,
        );

        expect(screen.queryByTestId('console-policy-section')).toBeNull();
    });

    it.each([
        {supported: true, shown: true},
        {supported: false, shown: false},
    ])('shows the built-in access warning only where ABAC is available (supported=$supported)', ({supported, shown}) => {
        const {useABACSupport} = jest.requireMock('../../utils/access_control') as {useABACSupport: jest.Mock};
        useABACSupport.mockReturnValue({supported, loading: false});
        render(
            <IntlProvider locale='en'>
                <BuiltInPluginServersSection
                    embeddedServerId={EMBEDDED_ID}
                    pluginServers={[]}
                />
            </IntlProvider>,
        );

        expect(screen.queryByText(/Denying access removes nearly all built-in Mattermost tools/) !== null).toBe(shown);
        useABACSupport.mockReturnValue({supported: true, loading: false});
    });

    it('shows unreviewed tool count tag on plugin cards when tools lack a stored policy', () => {
        render(
            <IntlProvider locale='en'>
                <BuiltInPluginServersSection
                    embeddedServerId={EMBEDDED_ID}
                    pluginServers={[
                        makePluginServer({
                            enabled: true,
                            tools: [
                                {name: 'com_example_demo__read', description: 'Read', inputSchema: null, readOnlyHint: true},
                                {name: 'com_example_demo__write', description: 'Write', inputSchema: null},
                                {name: 'com_example_demo__reviewed', description: 'Reviewed', inputSchema: null},
                            ],
                            toolConfigs: [
                                {name: 'com_example_demo__reviewed', policy: 'ask', enabled: true},
                                {name: 'com_example_demo__read', policy: '', enabled: true},
                            ],
                        }),
                    ]}
                />
            </IntlProvider>,
        );

        expect(screen.getByText(/not reviewed/)).not.toBeNull();
    });

    it('hides unreviewed tool count when all plugin tools are reviewed, server is disabled, or server has error', () => {
        render(
            <IntlProvider locale='en'>
                <BuiltInPluginServersSection
                    embeddedServerId={EMBEDDED_ID}
                    pluginServers={[
                        makePluginServer({
                            name: 'Reviewed Plugin',
                            url: 'plugin://com.example.reviewed/mcp',
                            enabled: true,
                            tools: [{name: 'com_example_reviewed__read', description: 'Read', inputSchema: null}],
                            toolConfigs: [{name: 'com_example_reviewed__read', policy: 'auto_run_in_dm', enabled: true}],
                        }),
                        makePluginServer({
                            name: 'Disabled Plugin',
                            url: 'plugin://com.example.disabled/mcp',
                            enabled: false,
                            tools: [{name: 'com_example_disabled__read', description: 'Read', inputSchema: null}],
                        }),
                        makePluginServer({
                            name: 'Errored Plugin',
                            url: 'plugin://com.example.errored/mcp',
                            enabled: true,
                            error: 'failed to connect',
                            tools: [{name: 'com_example_errored__read', description: 'Read', inputSchema: null}],
                        }),
                    ]}
                />
            </IntlProvider>,
        );

        expect(screen.queryByText(/not reviewed/)).toBeNull();
    });
});
