// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {act, fireEvent, render, screen, waitFor, within} from '@testing-library/react';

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

jest.mock('../../client', () => ({
    getMCPServerTools: jest.fn(),
    getPluginConfig: jest.fn(),
    getMCPSuggestedDescription: jest.fn(),
}));

jest.mock('../access_control/console_policy_section', () => ({
    __esModule: true,
    default: ({resourceId}: {resourceId: string}) => (
        <div data-testid='console-policy-section'>{resourceId}</div>
    ),
}));

/* eslint-disable import/first */
import {IntlProvider} from 'react-intl';

import {getMCPServerTools, getMCPSuggestedDescription, getPluginConfig} from '../../client';
import {notifyMCPConnectionUpdated} from '../../hooks/use_mcp_connection_events';
import {chooseOption, getSelect, selectedLabel} from '../../../tests/compass_select';

import MCPServerWizard, {MCPServerWizardMode, reauthReasons} from './mcp_server_wizard';
import {MCPServerConfig, MCPServerInfo} from './mcp_types';
/* eslint-enable import/first */

const mockGetMCPServerTools = getMCPServerTools as jest.Mock;
const mockGetPluginConfig = getPluginConfig as jest.Mock;
const mockGetSuggestion = getMCPSuggestedDescription as jest.Mock;

const SERVER_ID = 'srv1234567890abcdefghijklm';

function discoveredServer(overrides: Partial<MCPServerInfo> = {}): MCPServerInfo {
    return {
        name: 'Tracker',
        url: 'https://mcp.example.com/mcp',
        serverType: 'remote',
        enabled: true,
        id: SERVER_ID,
        needsOAuth: false,
        error: null,
        tools: [
            {name: 'list_issues', description: 'List issues', inputSchema: null, readOnlyHint: true, defaultPolicy: 'ask', suggestedPolicy: 'auto_run_in_dm'},
            {name: 'delete_issue', description: 'Delete an issue', inputSchema: null, defaultPolicy: 'ask', suggestedPolicy: 'ask'},
        ],
        ...overrides,
    };
}

// renderWizard renders the wizard against a saved configuration holding
// storedServers; servers the wizard persists are saved into it.
function renderWizard(mode: MCPServerWizardMode, existingNames: string[] = [], storedServers: MCPServerConfig[] = []) {
    let stored = storedServers;
    mockGetPluginConfig.mockImplementation(async () => ({mcp: {servers: stored}}));
    const onPersist = jest.fn(async (server: MCPServerConfig) => {
        const {resetOAuthTrust, ...settings} = server;
        const saved = {...settings, id: server.id ?? SERVER_ID, ...(resetOAuthTrust ? {oauthTrustID: 'fresh'} : {})};
        stored = [...stored.filter((s) => s.id !== saved.id), saved];
        return saved;
    });
    const onClose = jest.fn();
    render(
        <IntlProvider locale='en'>
            <MCPServerWizard
                mode={mode}
                existingNames={existingNames}
                onPersist={onPersist}
                onClose={onClose}
            />
        </IntlProvider>,
    );
    return {onPersist, onClose};
}

function fillDetails(name: string, url: string) {
    fireEvent.change(screen.getByLabelText('Name'), {target: {value: name}});
    fireEvent.change(screen.getByLabelText('Server URL'), {target: {value: url}});
}

describe('MCPServerWizard add flow', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    test('saves the server, connects, and saves an explicit policy for every reviewed tool', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const {onPersist, onClose} = renderWizard({kind: 'add'});

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        expect(screen.queryByRole('button', {name: 'Reset OAuth trust'})).toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        const [created, createdScope] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(created).toEqual(expect.objectContaining({name: 'Tracker', baseURL: 'https://mcp.example.com/mcp', enabled: true}));
        expect(created.id).toBeUndefined();
        expect(created.tool_configs).toBeUndefined();
        expect(createdScope).toBe('server');
        expect(mockGetMCPServerTools).toHaveBeenCalledWith(SERVER_ID);

        // Tools are pre-set to the suggested policies, grouped by the hint.
        const readGroup = await screen.findByRole('group', {name: 'Read-only tools'});
        expect(within(readGroup).getByText('list_issues')).not.toBeNull();
        expect(selectedLabel(getSelect('Approval policy for list_issues'))).toBe('Auto Run (DM)');
        expect(selectedLabel(getSelect('Approval policy for delete_issue'))).toBe('Ask Every Time');

        chooseOption(getSelect('Approval policy for delete_issue'), 'Auto Run (DM)');
        fireEvent.click(screen.getByRole('button', {name: 'Accept and save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(onPersist).toHaveBeenCalledTimes(2);
        const [reviewed, reviewedScope] = onPersist.mock.calls[1] as unknown as [MCPServerConfig, string];
        expect(reviewedScope).toBe('tool_configs');
        expect(reviewed.id).toBe(SERVER_ID);
        expect(reviewed.tool_configs).toEqual([
            {name: 'list_issues', policy: 'auto_run_in_dm', enabled: true},
            {name: 'delete_issue', policy: 'auto_run_in_dm', enabled: true},
        ]);
    });

    test('runs the OAuth sign-in and lists the tools once it finishes', async () => {
        mockGetMCPServerTools.
            mockResolvedValueOnce(discoveredServer({needsOAuth: true, oauthURL: 'https://idp.example.com/start', tools: []})).
            mockResolvedValueOnce(discoveredServer());
        const open = jest.spyOn(window, 'open').mockReturnValue(null);
        renderWizard({kind: 'add'});

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        fireEvent.click(await screen.findByRole('button', {name: 'Sign in'}));
        expect(open).toHaveBeenCalledWith('https://idp.example.com/start', '_blank', 'noopener,noreferrer');

        act(() => {
            notifyMCPConnectionUpdated({status: 'connected', serverName: 'Tracker'});
        });

        expect(await screen.findByRole('group', {name: 'Read-only tools'})).not.toBeNull();
        expect(mockGetMCPServerTools).toHaveBeenCalledTimes(2);
        open.mockRestore();
    });

    test('shows a connection error and lets the admin fix the details', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({error: 'could not connect to the MCP server', tools: []}));
        const {onPersist} = renderWizard({kind: 'add'});

        fillDetails('Tracker', 'https://mcp.example.com/wrong');
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        expect(await screen.findByText('could not connect to the MCP server')).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Edit details'}));

        fireEvent.change(screen.getByLabelText('Server URL'), {target: {value: 'https://mcp.example.com/mcp'}});
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        expect(await screen.findByRole('group', {name: 'Read-only tools'})).not.toBeNull();

        // The second save updates the server the first one created.
        const updated = onPersist.mock.calls[1][0] as MCPServerConfig;
        expect(updated.id).toBe(SERVER_ID);
        expect(updated.baseURL).toBe('https://mcp.example.com/mcp');
    });

    test('skipping warns about default policies and saves no tool policies', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'add'});

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Skip connecting'}));

        expect(screen.getByText('Save without reviewing tools?')).not.toBeNull();
        expect(screen.getByText(/Unreviewed tools default to Ask Every Time/)).not.toBeNull();
        expect(onPersist).not.toHaveBeenCalled();

        fireEvent.click(screen.getByRole('button', {name: 'Save without connecting'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(onPersist).toHaveBeenCalledTimes(1);
        expect((onPersist.mock.calls[0][0] as MCPServerConfig).tool_configs).toBeUndefined();
        expect(mockGetMCPServerTools).not.toHaveBeenCalled();
    });

    test('requires a unique name and a URL before saving', () => {
        const {onPersist} = renderWizard({kind: 'add'}, ['Tracker']);

        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));
        expect(screen.getByText('Enter a name for the server.')).not.toBeNull();
        expect(screen.getByText(/Enter the server URL/)).not.toBeNull();

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Skip connecting'}));
        expect(screen.getByText('Another server already uses this name.')).not.toBeNull();
        expect(onPersist).not.toHaveBeenCalled();
    });
});

describe('MCPServerWizard saved-state handling', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    const pageCopy: MCPServerConfig = {
        id: SERVER_ID,
        name: 'Tracker',
        enabled: true,
        baseURL: 'https://mcp.example.com/mcp',
        headers: {},
        tool_configs: [],
    };

    // addAndConnect adds a server and connects to it, with getPluginConfig
    // returning savedServers once the server is saved.
    const addAndConnect = (savedServers: MCPServerConfig[]) => {
        const rendered = renderWizard({kind: 'add'});
        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        mockGetPluginConfig.mockImplementation(async () => ({mcp: {servers: savedServers}}));
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));
        return rendered;
    };

    test('a review starts from the saved server, keeping policies saved since', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const savedSince = {...pageCopy, tool_configs: [{name: 'delete_issue', policy: 'auto_run_everywhere' as const, enabled: true}]};
        const {onPersist, onClose} = addAndConnect([savedSince]);

        expect(await screen.findByRole('group', {name: 'Write tools'})).not.toBeNull();
        expect(selectedLabel(getSelect('Approval policy for delete_issue'))).toBe('Auto Run (Everywhere)');

        fireEvent.click(screen.getByRole('button', {name: 'Accept and save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        const [reviewed, scope] = onPersist.mock.calls[1] as unknown as [MCPServerConfig, string];
        expect(scope).toBe('tool_configs');
        expect(reviewed.tool_configs).toEqual([
            {name: 'list_issues', policy: 'auto_run_in_dm', enabled: true},
            {name: 'delete_issue', policy: 'auto_run_everywhere', enabled: true},
        ]);
    });

    test('a review of a server that is no longer saved shows an error and saves nothing more', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const {onPersist} = addAndConnect([]);

        expect(await screen.findByText('The server is no longer configured. Reload the page.')).not.toBeNull();
        expect(screen.queryByRole('button', {name: 'Accept and save'})).toBeNull();
        expect(onPersist).toHaveBeenCalledTimes(1);
    });

    test('the dialog cannot be closed while the server is being saved', async () => {
        let finishSave: (server: MCPServerConfig & {id: string}) => void = () => null;
        const {onPersist, onClose} = renderWizard({kind: 'add'});
        onPersist.mockImplementation(() => new Promise((resolve) => {
            finishSave = resolve;
        }));

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        expect((screen.getByRole('button', {name: 'Cancel'}) as HTMLButtonElement).disabled).toBe(true);
        fireEvent.click(screen.getByRole('button', {name: 'Close'}));
        expect(onClose).not.toHaveBeenCalled();

        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        await act(async () => {
            finishSave({...pageCopy, id: SERVER_ID});
        });
    });

    test('Finish later cannot close the review while its policies are being saved', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const {onPersist, onClose} = addAndConnect([pageCopy]);
        expect(await screen.findByRole('group', {name: 'Write tools'})).not.toBeNull();
        let finishSave: (server: MCPServerConfig & {id: string}) => void = () => null;
        onPersist.mockImplementation(() => new Promise((resolve) => {
            finishSave = resolve;
        }));

        fireEvent.click(screen.getByRole('button', {name: 'Accept and save'}));
        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(2));

        const finishLater = screen.getByRole('button', {name: 'Finish later'}) as HTMLButtonElement;
        expect(finishLater.disabled).toBe(true);
        fireEvent.click(finishLater);
        expect(onClose).not.toHaveBeenCalled();

        await act(async () => {
            finishSave({...pageCopy, id: SERVER_ID});
        });
        expect(onClose).toHaveBeenCalledTimes(1);
    });
});

describe('reauthReasons', () => {
    const base: MCPServerConfig = {
        id: SERVER_ID,
        name: 'Tracker',
        enabled: true,
        baseURL: 'https://mcp.example.com/mcp',
        headers: {'X-Key': 'one'},
        description: 'Issues',
        clientID: 'client-a',
        clientSecret: 'secret-a',
        serviceAccountHeaders: {Authorization: 'Bearer a'},
    };

    test.each([
        {name: 'renaming', change: {name: 'Tracker 2'}, want: ['name']},
        {name: 'moving to another host', change: {baseURL: 'https://other.example.com/mcp'}, want: ['url']},
        {name: 'moving to another port', change: {baseURL: 'https://mcp.example.com:8443/mcp'}, want: ['url']},
        {name: 'moving to another scheme', change: {baseURL: 'http://mcp.example.com/mcp'}, want: ['url']},
        {name: 'changing only the path', change: {baseURL: 'https://mcp.example.com/v2/mcp'}, want: []},
        {name: 'changing only the host case or default port', change: {baseURL: 'https://MCP.example.com:443/mcp'}, want: []},
        {name: 'changing the OAuth client ID', change: {clientID: 'client-b'}, want: ['clientID']},
        {name: 'removing the OAuth client ID', change: {clientID: ''}, want: ['clientID']},
        {name: 'rotating the OAuth client secret', change: {clientSecret: 'secret-b'}, want: []},
        {name: 'changing headers', change: {headers: {'X-Key': 'two'}}, want: []},
        {name: 'changing service account headers', change: {serviceAccountHeaders: {Authorization: 'Bearer b'}}, want: []},
        {name: 'editing the description', change: {description: 'Tickets'}, want: []},
        {name: 'disabling the server', change: {enabled: false}, want: []},
        {name: 'several at once', change: {name: 'T', baseURL: 'https://x.example.com', clientID: 'c'}, want: ['name', 'url', 'clientID']},
    ])('$name', ({change, want}) => {
        expect(reauthReasons(base, {...base, ...change})).toEqual(want);
    });

    test('a save that trims a stored name moves its sign-ins', () => {
        expect(reauthReasons({...base, name: ' Tracker '}, base)).toEqual(['name']);
    });
});

describe('MCPServerWizard edit mode', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    const saved: MCPServerConfig = {
        id: SERVER_ID,
        name: 'Tracker',
        enabled: true,
        baseURL: 'https://mcp.example.com/mcp',
        headers: {},
        description: 'Issues',
        clientID: '',
        clientSecret: '',
        serviceAccountHeaders: {Authorization: 'Bearer pat'},
        tool_configs: [{name: 'list_issues', policy: 'auto_run_in_dm', enabled: true}],
    };

    test('starts from the saved server and shows every setting', async () => {
        const pageCopy = {...saved, description: 'stale'};
        renderWizard({kind: 'edit', server: pageCopy}, ['Tracker'], [saved]);

        expect(screen.getByRole('dialog', {name: 'Edit Tracker'})).not.toBeNull();
        expect(await screen.findByDisplayValue('Issues')).not.toBeNull();
        expect(screen.getByRole('button', {name: 'Auto-fill from server'})).not.toBeNull();
        expect(screen.getByText('Service Account Authentication')).not.toBeNull();
        expect(screen.getByDisplayValue('Bearer pat')).not.toBeNull();
        expect(screen.getByLabelText('OAuth client ID')).not.toBeNull();
        expect(screen.getByText('Enable server')).not.toBeNull();
        expect(screen.getByTestId('console-policy-section').textContent).toBe(SERVER_ID);
    });

    test('an unlicensed service account keeps its headers read-only, including removal', async () => {
        const {useIsLicensedFor} = jest.requireMock('@/license') as {useIsLicensedFor: jest.Mock};
        useIsLicensedFor.mockReturnValue(false);
        try {
            renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

            expect(await screen.findByDisplayValue('Bearer pat')).toHaveProperty('disabled', true);
            expect(screen.getByRole('button', {name: 'Remove header'})).toHaveProperty('disabled', true);
        } finally {
            useIsLicensedFor.mockReturnValue(true);
        }
    });

    test('an edit that keeps sign-ins saves its settings without a warning and keeps tool policies', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [{...saved, oauthTrustID: 'current'}]);

        fireEvent.change(await screen.findByDisplayValue('Bearer pat'), {target: {value: 'Bearer rotated'}});
        fireEvent.change(screen.getByDisplayValue('Issues'), {target: {value: 'Tickets'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(screen.queryByText(/will have to sign in/)).toBeNull();
        const [edited, scope] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(scope).toBe('settings');
        expect(edited).toEqual(expect.objectContaining({id: SERVER_ID, description: 'Tickets', serviceAccountHeaders: {Authorization: 'Bearer rotated'}}));
        expect(edited.oauthTrustID).toBe('current');
        expect(edited).not.toHaveProperty('resetOAuthTrust');
        expect('tool_configs' in edited).toBe(false);
        expect(mockGetMCPServerTools).not.toHaveBeenCalled();
    });

    test('only a confirmed reset requests a new OAuth client, then reconnects with the new trust ID', async () => {
        mockGetMCPServerTools.
            mockResolvedValueOnce(discoveredServer({error: 'Connection failed', tools: []})).
            mockResolvedValueOnce(discoveredServer({needsOAuth: true, oauthURL: 'https://idp.example.com/start', tools: []}));
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, [], [{...saved, oauthTrustID: 'current'}]);

        fireEvent.click(await screen.findByRole('button', {name: 'Reset OAuth trust'}));

        expect(screen.getByText('Users will have to sign in to Tracker again')).not.toBeNull();
        expect(screen.getByText(/Verify the provider change.*trust the OAuth server it discovers and register a new client/)).not.toBeNull();
        expect(onPersist).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole('button', {name: 'Reset trust'}));

        fireEvent.click(await screen.findByRole('button', {name: 'Edit details'}));
        expect(onPersist).toHaveBeenCalledWith(expect.objectContaining({id: SERVER_ID, oauthTrustID: 'current', resetOAuthTrust: true}), 'settings');
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        expect(await screen.findByRole('button', {name: 'Sign in'})).not.toBeNull();
        const retry = onPersist.mock.calls[1][0];
        expect(retry.oauthTrustID).toBe('fresh');
        expect(retry).not.toHaveProperty('resetOAuthTrust');
    });

    test('backing out of a reset keeps draft edits but an ordinary save does not reset trust', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, [], [saved]);
        fireEvent.change(await screen.findByLabelText('Description'), {target: {value: 'Updated description'}});
        fireEvent.click(screen.getByRole('button', {name: 'Reset OAuth trust'}));
        fireEvent.click(screen.getByRole('button', {name: 'Back'}));
        expect(onPersist).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(onPersist.mock.calls[0][0].description).toBe('Updated description');
        expect(onPersist.mock.calls[0][0]).not.toHaveProperty('resetOAuthTrust');
    });

    test('backing out of a reset and entering a client ID cannot send a hidden reset request', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, [], [saved]);
        fireEvent.click(await screen.findByRole('button', {name: 'Reset OAuth trust'}));
        fireEvent.click(screen.getByRole('button', {name: 'Back'}));
        expect(onPersist).not.toHaveBeenCalled();

        fireEvent.change(screen.getByLabelText('OAuth client ID'), {target: {value: 'static'}});
        expect(screen.queryByRole('button', {name: 'Reset OAuth trust'})).toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        expect(screen.queryByText(/Verify the provider change/)).toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));
        await screen.findByRole('button', {name: 'Accept and save'});
        expect(onPersist.mock.calls[0][0]).not.toHaveProperty('resetOAuthTrust');
    });

    test('clearing a saved static client ID does not offer a trust reset', async () => {
        renderWizard({kind: 'edit', server: saved}, [], [{...saved, clientID: 'static'}]);
        const client = await screen.findByDisplayValue('static');
        expect(screen.queryByRole('button', {name: 'Reset OAuth trust'})).toBeNull();
        fireEvent.change(client, {target: {value: ''}});
        expect(screen.queryByRole('button', {name: 'Reset OAuth trust'})).toBeNull();
    });

    test('a rename warns that users sign in again, then signs in and reviews the tools', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({name: 'Tracker 2'}));
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('Tracker'), {target: {value: 'Tracker 2'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        expect(screen.getByText('Users will have to sign in to Tracker 2 again')).not.toBeNull();
        expect(screen.getByText(/Renaming removes saved sign-ins/)).not.toBeNull();
        expect(onPersist).not.toHaveBeenCalled();

        fireEvent.click(screen.getByRole('button', {name: 'Back'}));
        expect(screen.getByDisplayValue('Tracker 2')).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));

        await waitFor(() => expect(mockGetMCPServerTools).toHaveBeenCalledWith(SERVER_ID));
        const [edited, scope] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(scope).toBe('settings');
        expect(edited.name).toBe('Tracker 2');
        expect('tool_configs' in edited).toBe(false);

        // The review keeps the policy already chosen and pre-sets the rest.
        expect(await screen.findByRole('group', {name: 'Read-only tools'})).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Accept and save'}));
        await waitFor(() => expect(onClose).toHaveBeenCalled());
        const [reviewed, reviewedScope] = onPersist.mock.calls[1] as unknown as [MCPServerConfig, string];
        expect(reviewedScope).toBe('tool_configs');
        expect(reviewed.tool_configs).toEqual([
            {name: 'list_issues', policy: 'auto_run_in_dm', enabled: true},
            {name: 'delete_issue', policy: 'ask', enabled: true},
        ]);
    });

    test('moving the server to another URL clears its tool policies for review', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer());
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('https://mcp.example.com/mcp'), {target: {value: 'https://other.example.com/mcp'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        expect(screen.getByText(/Changing the host removes saved sign-ins/)).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));

        await waitFor(() => expect(onPersist).toHaveBeenCalled());
        const [edited] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(edited.baseURL).toBe('https://other.example.com/mcp');
        expect(edited.tool_configs).toEqual([]);
    });

    test('a path-only URL change saves without a warning and keeps tool policies', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('https://mcp.example.com/mcp'), {target: {value: 'https://mcp.example.com/v2/mcp'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(screen.queryByRole('button', {name: 'Save and sign in again'})).toBeNull();
        const [edited] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(edited.baseURL).toBe('https://mcp.example.com/v2/mcp');
        expect(edited.tool_configs).toBeUndefined();
    });

    test('a disabled server is saved without connecting after a sign-in-ending edit', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByLabelText('OAuth client ID'), {target: {value: 'client-new'}});
        fireEvent.click(screen.getAllByDisplayValue('false')[0]);
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        expect(screen.getByText(/Changing the OAuth client ID/)).not.toBeNull();
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        const [edited] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(edited).toEqual(expect.objectContaining({clientID: 'client-new', enabled: false}));
        expect(mockGetMCPServerTools).not.toHaveBeenCalled();
    });

    test('auto-fills the description from the saved server, until its connection settings are edited', async () => {
        mockGetSuggestion.mockResolvedValue({description: 'Tracks issues', source: 'description', needsOAuth: false});
        renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        const autoFill = await screen.findByRole('button', {name: 'Auto-fill from server'}) as HTMLButtonElement;
        expect(autoFill.disabled).toBe(false);
        fireEvent.click(autoFill);
        expect(await screen.findByDisplayValue('Tracks issues')).not.toBeNull();
        expect(mockGetSuggestion).toHaveBeenCalledWith(SERVER_ID);

        fireEvent.change(screen.getByDisplayValue('https://mcp.example.com/mcp'), {target: {value: 'https://other.example.com/mcp'}});
        expect((screen.getByRole('button', {name: 'Auto-fill from server'}) as HTMLButtonElement).disabled).toBe(true);
    });

    test('a connection error after a sign-in-ending edit lets the admin fix the details', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({tools: [], error: 'could not connect to the MCP server'}));
        renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('Tracker'), {target: {value: 'Tracker 2'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));

        fireEvent.click(await screen.findByRole('button', {name: 'Edit details'}));
        expect(screen.getByDisplayValue('Tracker 2')).not.toBeNull();
    });

    test('the OAuth client ID is saved trimmed, so stray spaces do not end sign-ins', async () => {
        const withClient = {...saved, clientID: 'client-a'};
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: withClient}, ['Tracker'], [withClient]);

        fireEvent.change(await screen.findByDisplayValue('client-a'), {target: {value: 'client-a '}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(screen.queryByRole('button', {name: 'Save and sign in again'})).toBeNull();
        const [edited] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        expect(edited.clientID).toBe('client-a');
    });

    const addAuthorizationParam = (name: string, value: string) => {
        fireEvent.click(screen.getByRole('button', {name: 'Add Parameter'}));
        fireEvent.change(screen.getAllByPlaceholderText('Parameter value (e.g. offline)').at(-1) as HTMLElement, {target: {value}});
        fireEvent.change(screen.getAllByPlaceholderText('Parameter name (e.g. access_type)').at(-1) as HTMLElement, {target: {value: name}});
    };

    const saveAndGetAuthorizationParams = async (onPersist: jest.Mock) => {
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        const [edited] = onPersist.mock.calls[0] as unknown as [MCPServerConfig, string];
        return edited.authorizationParams;
    };

    test('authorization parameters are saved trimmed, in clear text, without ending sign-ins', async () => {
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        await screen.findByDisplayValue('Tracker');
        addAuthorizationParam(' access_type ', ' offline ');
        expect((screen.getByRole('textbox', {name: 'Parameter value'}) as HTMLInputElement).type).toBe('text');
        expect(screen.getByRole('textbox', {name: 'Parameter name'})).not.toBeNull();

        expect(await saveAndGetAuthorizationParams(onPersist)).toEqual({access_type: 'offline'});
        expect(screen.queryByRole('button', {name: 'Save and sign in again'})).toBeNull();
        await waitFor(() => expect(onClose).toHaveBeenCalled());
    });

    test('a blank authorization parameter row is dropped', async () => {
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        await screen.findByDisplayValue('Tracker');
        fireEvent.click(screen.getByRole('button', {name: 'Add Parameter'}));

        expect(await saveAndGetAuthorizationParams(onPersist)).toEqual({});
    });

    test('authorization parameter rows stay separate while a name is typed', async () => {
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        await screen.findByDisplayValue('Tracker');
        addAuthorizationParam('prompt', 'consent');
        addAuthorizationParam('prompt', 'login');
        fireEvent.change(screen.getAllByPlaceholderText('Parameter name (e.g. access_type)')[1], {target: {value: 'prompt_mode'}});

        expect(await saveAndGetAuthorizationParams(onPersist)).toEqual({prompt: 'consent', prompt_mode: 'login'});
    });

    test('adding a row keeps a value that has no name yet', async () => {
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        await screen.findByDisplayValue('Tracker');
        addAuthorizationParam('', 'offline');
        addAuthorizationParam('prompt', 'consent');
        fireEvent.change(screen.getAllByPlaceholderText('Parameter name (e.g. access_type)')[0], {target: {value: 'access_type'}});

        expect(await saveAndGetAuthorizationParams(onPersist)).toEqual({access_type: 'offline', prompt: 'consent'});
    });

    test('a stored parameter named __proto__ survives an unrelated save', async () => {
        const server = {...saved, authorizationParams: JSON.parse('{"__proto__": "kept"}')};
        const {onPersist} = renderWizard({kind: 'edit', server}, ['Tracker'], [server]);

        await screen.findByDisplayValue('Tracker');

        expect(Object.entries(await saveAndGetAuthorizationParams(onPersist) ?? {})).toEqual([['__proto__', 'kept']]);
    });

    test.each([
        {name: 'a value without a name', params: [[' ', 'offline']], error: 'Enter a name for every authorization parameter.'},
        {name: 'a name without a value', params: [['access_type', ' ']], error: 'Enter a value for access_type.'},
        {name: 'a name used twice once trimmed', params: [['prompt', 'consent'], [' prompt ', 'none']], error: 'prompt is set more than once.'},
        {name: 'a name used twice differing only by case', params: [['prompt', 'consent'], ['Prompt', 'none']], error: 'Prompt is set more than once.'},
    ])('an authorization parameter with $name is not saved', async ({params, error}) => {
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        await screen.findByDisplayValue('Tracker');
        params.forEach(([name, value]) => addAuthorizationParam(name, value));
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        const errorEl = screen.getByText(error);
        expect(errorEl).not.toBeNull();
        const errorContainer = errorEl.closest('[id]');
        expect(errorContainer).not.toBeNull();
        expect(screen.getAllByRole('textbox', {name: 'Parameter name'})[0].getAttribute('aria-describedby')).toBe(errorContainer?.id);
        expect(onPersist).not.toHaveBeenCalled();
    });

    test('fixing a setting after a failed reconnect connects and reviews again', async () => {
        mockGetMCPServerTools.
            mockResolvedValueOnce(discoveredServer({tools: [], error: 'could not connect to the MCP server'})).
            mockResolvedValueOnce(discoveredServer());
        const {onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('Tracker'), {target: {value: 'Tracker 2'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));
        fireEvent.click(screen.getByRole('button', {name: 'Save and sign in again'}));
        fireEvent.click(await screen.findByRole('button', {name: 'Edit details'}));

        // A description fix does not end sign-ins on its own, but the server still
        // has to be connected to and reviewed.
        fireEvent.change(screen.getByDisplayValue('Issues'), {target: {value: 'Issues and bugs'}});
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        expect(await screen.findByRole('group', {name: 'Read-only tools'})).not.toBeNull();
        expect(onClose).not.toHaveBeenCalled();
    });

    test('a server that is no longer saved cannot be edited', async () => {
        const {onPersist} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], []);

        expect(await screen.findByText('The server is no longer configured. Reload the page.')).not.toBeNull();
        expect(screen.queryByRole('button', {name: 'Save'})).toBeNull();
        expect(onPersist).not.toHaveBeenCalled();
    });
});

describe('MCPServerWizard add mode fields', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    test('includes service account headers, and auto-fill waits until the server is saved', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({tools: [], error: 'could not connect'}));
        const {onPersist} = renderWizard({kind: 'add'});

        expect(screen.getByText('Service Account Authentication')).not.toBeNull();
        expect((screen.getByRole('button', {name: 'Auto-fill from server'}) as HTMLButtonElement).disabled).toBe(true);

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));
        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        fireEvent.click(await screen.findByRole('button', {name: 'Edit details'}));

        expect((screen.getByRole('button', {name: 'Auto-fill from server'}) as HTMLButtonElement).disabled).toBe(false);
    });
});

describe('MCPServerWizard direct messages only', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    function dmOnlyRadio(value: 'True' | 'False') {
        const group = screen.getByRole('radiogroup', {name: 'Direct Messages Only'});
        const radio = Array.from(group.querySelectorAll('label')).find((label) => label.textContent === value)?.querySelector('input');
        expect(radio).toBeTruthy();
        return radio as HTMLInputElement;
    }

    test('a new server is available everywhere unless the admin limits it', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({tools: [], error: 'could not connect'}));
        const {onPersist} = renderWizard({kind: 'add'});
        expect(dmOnlyRadio('False').checked).toBe(true);

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));
        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        expect((onPersist.mock.calls[0] as unknown as [MCPServerConfig])[0].dmOnly).toBeFalsy();
    });

    test('turning it on saves dmOnly with the server', async () => {
        mockGetMCPServerTools.mockResolvedValue(discoveredServer({tools: [], error: 'could not connect'}));
        const {onPersist} = renderWizard({kind: 'add'});

        fillDetails('Tracker', 'https://mcp.example.com/mcp');
        fireEvent.click(dmOnlyRadio('True'));
        fireEvent.click(screen.getByRole('button', {name: 'Save and connect'}));

        await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1));
        expect((onPersist.mock.calls[0] as unknown as [MCPServerConfig])[0].dmOnly).toBe(true);
    });

    test('an edit to another field keeps a server limited to direct messages', async () => {
        const saved: MCPServerConfig = {
            id: SERVER_ID,
            name: 'Tracker',
            enabled: true,
            baseURL: 'https://mcp.example.com/mcp',
            headers: {},
            description: 'Issues',
            dmOnly: true,
            clientID: '',
            clientSecret: '',
        };
        const {onPersist, onClose} = renderWizard({kind: 'edit', server: saved}, ['Tracker'], [saved]);

        fireEvent.change(await screen.findByDisplayValue('Issues'), {target: {value: 'Tickets'}});
        expect(dmOnlyRadio('True').checked).toBe(true);
        fireEvent.click(screen.getByRole('button', {name: 'Save'}));

        await waitFor(() => expect(onClose).toHaveBeenCalled());
        expect(onPersist.mock.calls[0][0]).toEqual(expect.objectContaining({id: SERVER_ID, description: 'Tickets', dmOnly: true}));
    });
});
