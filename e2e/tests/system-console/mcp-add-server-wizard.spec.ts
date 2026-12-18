// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {expect, type Locator, type Page} from '@playwright/test';
import {GenericContainer, Wait} from 'testcontainers';

import {containerTest, type Own} from 'helpers/container-fixture';
import {withDeadline} from 'helpers/deadline';
import MattermostContainer from 'helpers/mmcontainer';
import {MattermostPage} from 'helpers/mm';
import {SystemConsoleHelper} from 'helpers/system-console';
import {SECRET_PLACEHOLDER} from 'helpers/bot-config';
import {OpenAIMockContainer, RunOpenAIMocks} from 'helpers/openai-mock';
import RunSystemConsoleContainer, {adminUsername, adminPassword, type MCPServerConfig} from 'helpers/system-console-container';
import {
    MOCK_MCP_PATH,
    MOCK_OAUTH_AUTHORIZE_URL,
    MOCK_OAUTH_SERVER_URL,
    buildMCPOAuthConnectedMocks,
    buildMCPOAuthMocks,
} from 'helpers/mcp-oauth-mock';
import {buildMCPToolsServerMocks} from 'helpers/mcp-tools-mock';

/**
 * Test Suite: Adding a remote MCP server through the connect-and-review wizard
 *
 * The admin saves the server, signs in when it uses OAuth, and reviews its
 * tools, which are grouped and pre-set from the server's readOnlyHint
 * annotations. Accepting saves an explicit policy for every tool. Skipping
 * the connection saves the server with no policies; the Tools tab then marks
 * its tools as not reviewed and opens the same review for them.
 */

const OAUTH_SERVER_NAME = 'Ticket Tracker';
const PLAIN_SERVER_NAME = 'Docs Search';
const PLAIN_SERVER_PATH = '/mock-docs-mcp';

const oauthTools = [
    {name: 'list_tickets', description: 'List open tickets', readOnlyHint: true},
    {name: 'get_ticket', description: 'Get one ticket', readOnlyHint: true},
    {name: 'close_ticket', description: 'Close a ticket', readOnlyHint: false},
];
const plainTools = [
    {name: 'search_docs', description: 'Search the documentation', readOnlyHint: true},
    {name: 'publish_doc', description: 'Publish a document'},
];

// Screenshots for the pull request are taken only when SHOT_DIR is set.
async function shot(target: Page | Locator, name: string) {
    const dir = process.env.SHOT_DIR;
    if (dir) {
        await target.screenshot({path: `${dir}/${name}.png`});
    }
}

type SavedMCPServer = {
    name: string;
    oauthTrustID?: string;
    description?: string;
    serviceAccountHeaders?: Record<string, string>;
    tool_configs?: Array<{name: string; policy: string; enabled: boolean}>;
};

// savedToolConfigs returns a saved server's tool configs sorted by name:
// discovery does not list tools in a fixed order.
async function savedToolConfigs(page: Page, name: string) {
    const toolConfigs = (await savedServer(page, name))?.tool_configs ?? [];
    return [...toolConfigs].sort((a, b) => a.name.localeCompare(b.name));
}

async function savedServer(page: Page, name: string): Promise<SavedMCPServer | undefined> {
    const config = await page.evaluate(async () => {
        const response = await fetch('/plugins/mattermost-ai/admin/config', {
            headers: {'X-Requested-With': 'XMLHttpRequest'},
        });
        return response.json();
    });
    return (config.mcp?.servers ?? []).find((server: SavedMCPServer) => server.name === name);
}

async function openAddServerWizard(page: Page, baseURL: string): Promise<Locator> {
    const mmPage = new MattermostPage(page);
    const systemConsole = new SystemConsoleHelper(page);
    await mmPage.login(baseURL, adminUsername, adminPassword);
    await systemConsole.navigateToAgentsSettings(baseURL, 'mcp');

    await page.getByRole('button', {name: 'Add Remote MCP Server'}).click();
    const dialog = page.getByRole('dialog', {name: 'Add remote MCP server'});
    await expect(dialog).toBeVisible();
    return dialog;
}

// The provider lives on the Docker network. Approve the redirect using the
// admin's browser session, leaving registration and token exchange to the plugin.
async function approveOAuth(dialog: Locator, authorizeURL: string, clientID: string) {
    const page = dialog.page();
    const context = page.context();
    const authorizeRequest = context.waitForEvent('request', (request) => request.url().startsWith(`${authorizeURL}?`));
    const signInWindow = context.waitForEvent('page');
    await dialog.getByRole('button', {name: 'Sign in', exact: true}).click();
    const params = new URL((await authorizeRequest).url()).searchParams;
    expect(params.get('client_id')).toBe(clientID);
    const callbackURL = new URL(params.get('redirect_uri') ?? '');
    callbackURL.searchParams.set('code', 'mock-authorization-code');
    callbackURL.searchParams.set('state', params.get('state') ?? '');
    const callback = await context.request.get(callbackURL.toString());
    expect(callback.status()).toBe(200);
    await (await signInWindow).close();
    await page.bringToFront();
}

let mattermost: MattermostContainer;
let openAIMock: OpenAIMockContainer;

async function runPanel(own: Own, servers: MCPServerConfig[], allowedConnections: string[] = []) {
    const mattermost = own(await RunSystemConsoleContainer({
        mcp: {
            enabled: true,
            enablePluginServer: false,
            embeddedServer: {enabled: true},
            idleTimeoutMinutes: 30,
            servers,
        },

        // The MCP panel is shown once an AI service is configured.
        services: [
            {
                id: 'mock-service',
                name: 'Mock Service',
                type: 'openaicompatible',
                apiKey: 'mock',
                apiURL: 'http://openai:8080',
                defaultModel: 'gpt-mock',
                useResponsesAPI: false,
            },
        ],
        bots: [
            {
                id: 'mock-bot',
                name: 'mockbot',
                displayName: 'Mock Bot',
                serviceID: 'mock-service',
                customInstructions: '',
                enabledNativeTools: [],
            },
        ],
    }, allowedConnections));
    const openAIMock = own(await RunOpenAIMocks(mattermost.network));
    return {mattermost, openAIMock};
}

const test = containerTest(async (own) => runPanel(own, []));

test.describe('MCP add server wizard', () => {
    test.beforeAll(async ({containers}) => {
        ({mattermost, openAIMock} = containers);
        await openAIMock.addMocks([
            ...buildMCPOAuthMocks(),
            ...buildMCPOAuthConnectedMocks(oauthTools),
            ...buildMCPToolsServerMocks(PLAIN_SERVER_PATH, plainTools),
        ]);
    });

    test('connects through OAuth and saves the reviewed policies for every tool', async ({page}) => {
        test.setTimeout(120000);
        await page.setViewportSize({width: 1280, height: 1000});

        const dialog = await openAddServerWizard(page, mattermost.url());
        await dialog.getByLabel('Name', {exact: true}).fill(OAUTH_SERVER_NAME);
        await dialog.getByLabel('Server URL').fill(MOCK_OAUTH_SERVER_URL);
        await dialog.getByLabel('Description').fill('Support tickets for the help desk.');
        await dialog.getByLabel('OAuth client ID').fill('test-client-id');
        await dialog.getByLabel('OAuth client secret').fill('test-client-secret');
        await shot(dialog, 'add1');

        await dialog.getByRole('button', {name: 'Save and connect'}).click();
        await expect(dialog.getByText(`Sign in to ${OAUTH_SERVER_NAME}`)).toBeVisible({timeout: 30000});
        await shot(dialog, 'add2');

        await approveOAuth(dialog, MOCK_OAUTH_AUTHORIZE_URL, 'test-client-id');

        // Signing in moves the wizard on to the review, pre-set from the annotations.
        const readGroup = dialog.getByRole('group', {name: 'Read-only tools'});
        const writeGroup = dialog.getByRole('group', {name: 'Write tools'});
        await expect(readGroup).toBeVisible({timeout: 30000});
        await expect(readGroup.getByText('list_tickets', {exact: true})).toBeVisible();
        await expect(writeGroup.getByText('close_ticket', {exact: true})).toBeVisible();
        await expect(dialog.getByRole('combobox', {name: 'Approval policy for list_tickets'})).toHaveText('Auto Run (DM)');
        await expect(dialog.getByRole('combobox', {name: 'Approval policy for close_ticket'})).toHaveText('Ask Every Time');
        await shot(dialog, 'add3');

        // The server is saved before review, with no tool policies yet.
        expect((await savedServer(page, OAUTH_SERVER_NAME))?.tool_configs ?? []).toEqual([]);

        await dialog.getByRole('combobox', {name: 'Approval policy for get_ticket'}).click();
        await page.getByRole('option', {name: 'Ask Every Time'}).click();
        await dialog.getByRole('button', {name: 'Accept and save'}).click();
        await expect(dialog).toBeHidden({timeout: 30000});

        await expect.poll(() => savedToolConfigs(page, OAUTH_SERVER_NAME)).toEqual([
            {name: 'close_ticket', policy: 'ask', enabled: true},
            {name: 'get_ticket', policy: 'ask', enabled: true},
            {name: 'list_tickets', policy: 'auto_run_in_dm', enabled: true},
        ]);
    });

    test('skipping the connection warns, saves no policies, and leaves the tools to review', async ({page}) => {
        test.setTimeout(120000);
        await page.setViewportSize({width: 1280, height: 1000});

        const dialog = await openAddServerWizard(page, mattermost.url());
        await dialog.getByLabel('Name', {exact: true}).fill(PLAIN_SERVER_NAME);
        await dialog.getByLabel('Server URL').fill(`http://openai:8080${PLAIN_SERVER_PATH}`);
        await dialog.getByRole('button', {name: 'Skip connecting'}).click();

        await expect(dialog.getByText('Save without reviewing tools?')).toBeVisible();
        await expect(dialog.getByText(/Unreviewed tools default to Ask Every Time/)).toBeVisible();
        await shot(dialog, 'add4');

        await dialog.getByRole('button', {name: 'Save without connecting'}).click();
        await expect(dialog).toBeHidden({timeout: 30000});
        await expect.poll(async () => (await savedServer(page, PLAIN_SERVER_NAME))?.name).toBe(PLAIN_SERVER_NAME);
        expect((await savedServer(page, PLAIN_SERVER_NAME))?.tool_configs ?? []).toEqual([]);

        // The Tools tab marks the server's tools as not reviewed, showing the
        // policy marking them reviewed stores.
        await page.getByRole('tab', {name: 'Tools', exact: true}).click();
        const markReviewed = page.getByRole('button', {name: `Mark tools on ${PLAIN_SERVER_NAME} as reviewed`});
        await expect(markReviewed).toBeVisible({timeout: 30000});

        // It only informs until the admin opens the tool list.
        await expect(markReviewed).toBeDisabled();
        const serverRow = page.getByRole('button', {name: new RegExp(PLAIN_SERVER_NAME)}).first();
        await serverRow.click();
        await expect(markReviewed).toBeEnabled();
        const notReviewed = page.getByText('Not reviewed', {exact: true});
        await expect(notReviewed).toHaveCount(2);
        await expect(page.getByText('2 tools not reviewed')).toBeVisible();
        await expect(page.getByRole('combobox', {name: 'Approval policy for search_docs'})).toHaveText('Auto Run (DM)');
        await expect(page.getByRole('combobox', {name: 'Approval policy for publish_doc'})).toHaveText('Ask Every Time');
        // The innermost element holding both the button and a tool is the server's row.
        const serverCard = page.locator('div').filter({has: markReviewed}).filter({has: page.getByText('search_docs', {exact: true})}).last();
        await shot(serverCard, 'add5');

        await markReviewed.click();
        await expect(notReviewed).toHaveCount(0);
        await expect(markReviewed).toHaveCount(0);
        await new SystemConsoleHelper(page).clickSave();
        await expect.poll(() => savedToolConfigs(page, PLAIN_SERVER_NAME)).toEqual([
            {name: 'publish_doc', policy: 'ask', enabled: true},
            {name: 'search_docs', policy: 'auto_run_in_dm', enabled: true},
        ]);
    });
});

const migrationTest = containerTest(async (own) => {
    const panel = await runPanel(own, [], ['127.0.0.1/32']);
    // The SDK only discovers OAuth metadata over HTTP on loopback. Forward
    // Mattermost's own loopback to Smocker so dynamic registration runs.
    own(await withDeadline('Starting the OAuth loopback proxy', 5 * 60000, () =>
        new GenericContainer('alpine/socat:1.8.1.3')
            .withNetworkMode(`container:${panel.mattermost.container.getId()}`)
            .withCommand(['-d', '-d', 'TCP4-LISTEN:8080,bind=127.0.0.1,reuseaddr,fork', 'TCP:openai:8080'])
            .withWaitStrategy(Wait.forLogMessage('listening on'))
            .start()));
    return panel;
});

migrationTest('requires an admin trust reset when the OAuth issuer changes at the same MCP URL', async ({page, containers}) => {
    migrationTest.setTimeout(120000);
    await page.setViewportSize({width: 1280, height: 1600});
    const baseURL = containers.mattermost.url();
    const origin = 'http://127.0.0.1:8080';
    const serverURL = `${origin}${MOCK_MCP_PATH}`;
    const success = page.getByText(`Connected to ${OAUTH_SERVER_NAME}. Tool policies saved.`, {exact: true});
    const policy = {name: 'get_ticket', policy: 'ask', enabled: true};

    async function useProvider(name: string, description: string) {
        const provider = {issuer: `${origin}/${name}`, clientID: `${name}-client`};
        await containers.openAIMock.addMocks([
            ...buildMCPOAuthMocks(undefined, provider),
            ...buildMCPOAuthConnectedMocks([{name: policy.name, description, readOnlyHint: true}]),
        ]);
        return provider;
    }

    const first = await useProvider('original', 'Get one ticket');
    const add = await openAddServerWizard(page, baseURL);
    await add.getByLabel('Name', {exact: true}).fill(OAUTH_SERVER_NAME);
    await add.getByLabel('Server URL').fill(serverURL);
    await add.getByRole('button', {name: 'Save and connect'}).click();
    await approveOAuth(add, `${first.issuer}/authorize`, first.clientID);
    await expect(add.getByText('Get one ticket', {exact: true})).toBeVisible({timeout: 30000});
    const approval = add.getByRole('combobox', {name: 'Approval policy for get_ticket'});
    await expect(approval).toHaveText('Auto Run (DM)');
    await approval.click();
    await page.getByRole('option', {name: 'Ask Every Time'}).click();
    await add.getByRole('button', {name: 'Accept and save'}).click();
    await expect(success).toBeVisible();
    await expect.poll(() => savedToolConfigs(page, OAUTH_SERVER_NAME)).toEqual([policy]);

    const next = await useProvider('replacement', 'Get a ticket with its full history');
    const start = `${baseURL}/plugins/mattermost-ai/mcp/oauth/${encodeURIComponent(OAUTH_SERVER_NAME)}/start`;
    const paused = await page.context().newPage();
    const conflict = await paused.goto(start);
    expect(conflict?.status()).toBe(409);
    await expect(paused.getByText(OAUTH_SERVER_NAME, {exact: false})).toBeVisible();
    await expect(paused.getByText(/System Admin/)).toBeVisible();
    await expect(paused.getByRole('button', {name: 'Copy message'})).toBeVisible();
    await expect(paused.getByRole('link', {name: 'MCP OAuth documentation'})).toHaveAttribute('href', 'https://docs.mattermost.com/agents/docs/mcp_integrations#reset-oauth-trust-after-a-provider-change');
    await expect(paused.getByRole('link', {name: 'Report a problem'})).toHaveCount(0);
    await paused.close();
    expect(await containers.openAIMock.countRequestsContaining('/replacement/register')).toBe(0);

    await page.getByRole('button', {name: `Edit ${OAUTH_SERVER_NAME}`}).click();
    const edit = page.getByRole('dialog', {name: `Edit ${OAUTH_SERVER_NAME}`});
    await expect(edit.getByLabel('Server URL')).toHaveValue(serverURL);
    await edit.getByRole('button', {name: 'Reset OAuth trust'}).click();
    await edit.getByRole('button', {name: 'Reset trust'}).click();
    await approveOAuth(edit, `${next.issuer}/authorize`, next.clientID);
    await expect(edit.getByText('Get a ticket with its full history', {exact: true})).toBeVisible({timeout: 30000});
    await expect(edit.getByRole('combobox', {name: 'Approval policy for get_ticket'})).toHaveText('Ask Every Time');
    await expect(success).toBeHidden({timeout: 15000});
    await edit.getByRole('button', {name: 'Accept and save'}).click();
    await expect(success).toBeVisible();
    await expect(edit).toBeHidden();
    expect(await savedToolConfigs(page, OAUTH_SERVER_NAME)).toEqual([policy]);
});

// A server whose tools an admin already reviewed, for editing.
const reviewedTools = [
    {name: 'publish_doc', policy: 'ask', enabled: true},
    {name: 'search_docs', policy: 'auto_run_everywhere', enabled: true},
];

const editTest = containerTest(async (own) => runPanel(own, [{
    name: PLAIN_SERVER_NAME,
    enabled: true,
    baseURL: `http://openai:8080${PLAIN_SERVER_PATH}`,
    headers: {},
    description: 'Documentation search.',
    tool_configs: reviewedTools,
}]));

editTest.describe('MCP server editing', () => {
    editTest('edits a server in the dialog, and asks users to sign in again only for changes that need it', async ({page, containers}) => {
        editTest.setTimeout(120000);

        // Tall enough for the whole edit form to fit in the dialog.
        await page.setViewportSize({width: 1280, height: 1600});
        await containers.openAIMock.addMocks(buildMCPToolsServerMocks(PLAIN_SERVER_PATH, plainTools));

        const mmPage = new MattermostPage(page);
        const systemConsole = new SystemConsoleHelper(page);
        await mmPage.login(containers.mattermost.url(), adminUsername, adminPassword);
        await systemConsole.navigateToAgentsSettings(containers.mattermost.url(), 'mcp');

        // Remote servers are a compact list; editing happens in the dialog.
        const list = page.getByRole('list', {name: 'Remote MCP servers'});
        await expect(list.getByText(PLAIN_SERVER_NAME, {exact: true})).toBeVisible();
        await expect(page.getByText('Service Account Authentication')).toHaveCount(0);
        await list.scrollIntoViewIfNeeded();
        await shot(list, 'shot1');

        // An edit that keeps users' sign-ins just saves.
        await list.getByRole('button', {name: `Edit ${PLAIN_SERVER_NAME}`}).click();
        const dialog = page.getByRole('dialog', {name: `Edit ${PLAIN_SERVER_NAME}`});
        await expect(dialog.getByLabel('Description')).toHaveValue('Documentation search.');
        await expect(dialog.getByRole('button', {name: 'Auto-fill from server'})).toBeEnabled();
        await dialog.getByRole('button', {name: 'Add Header'}).last().click();
        await dialog.getByPlaceholder('Header name (e.g. Authorization)').fill('Authorization');
        await dialog.getByPlaceholder('Header value (e.g. Bearer token)').fill('Bearer service-token');
        await dialog.getByLabel('Description').fill('Search the product documentation.');
        await dialog.getByLabel('Name', {exact: true}).focus();
        await shot(dialog, 'shot2');
        await dialog.getByRole('button', {name: 'Save', exact: true}).click();
        await expect(dialog).toBeHidden({timeout: 30000});

        await expect.poll(async () => (await savedServer(page, PLAIN_SERVER_NAME))?.description).toBe('Search the product documentation.');
        const saved = await savedServer(page, PLAIN_SERVER_NAME);
        // GET /admin/config returns the mask, never the stored header value.
        expect(saved?.serviceAccountHeaders).toEqual({Authorization: SECRET_PLACEHOLDER});
        expect(await savedToolConfigs(page, PLAIN_SERVER_NAME)).toEqual(reviewedTools);

        // Renaming ends users' sign-ins: the admin is warned, then signs in
        // again and reviews the tools, keeping the policies already chosen.
        const renamed = `${PLAIN_SERVER_NAME} Hub`;
        await list.getByRole('button', {name: `Edit ${PLAIN_SERVER_NAME}`}).click();
        await dialog.getByLabel('Name', {exact: true}).fill(renamed);
        await dialog.getByRole('button', {name: 'Save', exact: true}).click();
        await expect(dialog.getByText(`Users will have to sign in to ${renamed} again`)).toBeVisible();
        await expect(page.getByRole('dialog', {name: `Edit ${PLAIN_SERVER_NAME}`})).toBeVisible();
        await expect(dialog.getByText(/Renaming removes saved sign-ins/)).toBeVisible();
        await shot(dialog, 'shot3');

        await dialog.getByRole('button', {name: 'Save and sign in again'}).click();

        // Once saved, the dialog is titled with the new name.
        const renamedDialog = page.getByRole('dialog', {name: `Edit ${renamed}`});
        await expect(renamedDialog.getByRole('group', {name: 'Read-only tools'})).toBeVisible({timeout: 30000});
        await expect(renamedDialog.getByRole('combobox', {name: 'Approval policy for search_docs'})).toHaveText('Auto Run (Everywhere)');
        await shot(renamedDialog, 'shot4');
        await renamedDialog.getByRole('button', {name: 'Accept and save'}).click();
        await expect(renamedDialog).toBeHidden({timeout: 30000});

        await expect.poll(async () => (await savedServer(page, renamed))?.name).toBe(renamed);
        expect(await savedToolConfigs(page, renamed)).toEqual(reviewedTools);
        await expect(list.getByText(renamed, {exact: true})).toBeVisible();

        // A provider migration keeps the server and its policies. Nothing
        // changes until the admin confirms the impact on existing sign-ins.
        await list.getByRole('button', {name: `Edit ${renamed}`}).click();
        await renamedDialog.getByRole('button', {name: 'Reset OAuth trust'}).click();
        await expect(renamedDialog.getByText(/register a new client/)).toBeVisible();
        expect((await savedServer(page, renamed))?.oauthTrustID).toBeFalsy();
        await shot(renamedDialog, 'oauth_trust_confirmation');
        await renamedDialog.getByRole('button', {name: 'Reset trust'}).click();
        await expect(renamedDialog.getByRole('group', {name: 'Read-only tools'})).toBeVisible({timeout: 30000});
        const trustID = (await savedServer(page, renamed))?.oauthTrustID;
        expect(trustID).toBeTruthy();
        await renamedDialog.getByRole('button', {name: 'Accept and save'}).click();
        await expect(renamedDialog).toBeHidden({timeout: 30000});
        expect((await savedServer(page, renamed))?.oauthTrustID).toBe(trustID);
        expect(await savedToolConfigs(page, renamed)).toEqual(reviewedTools);
    });
});
