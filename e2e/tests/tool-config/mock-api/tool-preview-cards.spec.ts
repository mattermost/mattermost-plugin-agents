import { expect, type Page, type Locator } from '@playwright/test';
import { containerTest } from 'helpers/container-fixture';
import MattermostContainer from 'helpers/mmcontainer';
import { MattermostPage } from 'helpers/mm';
import {
    OpenAIMockContainer,
    RunOpenAIMocks,
    buildToolCallResponse,
    buildTextResponse,
} from 'helpers/openai-mock';
import { RunToolConfigContainerWithPolicies } from 'helpers/tool-config-container';
import { adminUsername, adminPassword } from 'helpers/system-console-container';
import { createBotConfigHelper } from 'helpers/bot-config';
import { toolCard } from 'helpers/llmbot-post';

/**
 * Test Suite: post preview cards (renderer registry)
 *
 * Uses Smocker to return synthetic tool calls and verifies the pending
 * approval cards show permalink-style previews — read_post previews the
 * referenced (seeded) post, create_post previews the post-to-be from its
 * arguments — with "View raw" still exposing the exact payloads. The "ask"
 * policy keeps the cards in the pending approval stage.
 */

let mattermost: MattermostContainer;
let openAIMock: OpenAIMockContainer;

const embeddedReadPostTool = 'mattermost__read_post';
const embeddedCreatePostTool = 'mattermost__create_post';
const embeddedAddChannelMembersTool = 'mattermost__add_channel_members';
const embeddedAddChannelMemberTool = 'mattermost__add_channel_member';
const embeddedDMTool = 'mattermost__dm';
const readPostLabel = 'Read Post';
const createPostLabel = 'Create Post';
const addChannelMembersLabel = 'Add Channel Members';
const addChannelMemberLabel = 'Add Channel Member';
const dmToolLabel = 'Dm';

type EmbeddedToolConfig = {
    name: string;
    policy: 'ask' | 'auto_run_in_dm' | 'auto_run_everywhere';
    enabled: boolean;
};

async function setEmbeddedToolPolicies(toolConfigs: EmbeddedToolConfig[]) {
    const helper = await createBotConfigHelper(mattermost);
    const pluginConfig = await helper.getPluginConfig();

    if (!pluginConfig.config.mcp) {
        throw new Error('mattermost-ai MCP config is not available');
    }

    pluginConfig.config.mcp.embeddedServer = {
        ...(pluginConfig.config.mcp.embeddedServer || {}),
        enabled: true,
        tool_configs: toolConfigs,
    };

    await helper.updatePluginConfig(pluginConfig);
}

async function getTownSquareChannelID(): Promise<string> {
    const adminClient = await mattermost.getAdminClient();
    const teams = await adminClient.getMyTeams();
    const defaultTeam = teams[0];
    const channels = await adminClient.getMyChannels(defaultTeam.id);
    const townSquare = channels.find((channel) => channel.name === 'town-square');

    if (!townSquare) {
        throw new Error('town-square channel not found');
    }

    return townSquare.id;
}

async function waitForSentPost(page: Page, message: string, timeout: number = 30000): Promise<Locator> {
    const post = page.locator('.post').filter({
        has: page.locator('.post-message__text').getByText(message, {exact: true}),
    }).last();
    await expect(post).toBeVisible({timeout});
    return post;
}

async function openThreadForPost(post: Locator, timeout: number = 30000): Promise<void> {
    const replyIndicator = post.getByText(/\d+ repl/i);
    await expect(replyIndicator).toBeVisible({timeout});
    await replyIndicator.click();
    const rhs = post.page().locator('#rhsContainer');
    await rhs.waitFor({state: 'visible', timeout: 10000});
    await rhs.locator('[data-testid="llm-bot-post"]').first().waitFor({state: 'visible', timeout: 10000});
}

async function mentionBotAndOpenThread(page: Page, mmPage: MattermostPage, botName: string, message: string, timeout: number = 30000): Promise<void> {
    await mmPage.mentionBot(botName, message);
    const post = await waitForSentPost(page, `@${botName} ${message}`, timeout);
    await openThreadForPost(post, timeout);
}

const test = containerTest(async (own) => {
    const mattermost = own(await RunToolConfigContainerWithPolicies());
    const openAIMock = own(await RunOpenAIMocks(mattermost.network));
    return { mattermost, openAIMock };
});

test.describe('post preview cards (Mocked LLM)', () => {
    test.beforeAll(async ({ containers }) => {
        ({ mattermost, openAIMock } = containers);
        await setEmbeddedToolPolicies([
            {name: 'read_post', policy: 'ask', enabled: true},
            {name: 'create_post', policy: 'ask', enabled: true},
            {name: 'add_channel_members', policy: 'ask', enabled: true},
            {name: 'add_channel_member', policy: 'ask', enabled: true},
            {name: 'dm', policy: 'ask', enabled: true},
        ]);
    });

    test('shows a preview of the referenced post before approval, with View raw', async ({ page }) => {
        test.setTimeout(120000);

        const townSquareChannelID = await getTownSquareChannelID();
        const adminClient = await mattermost.getAdminClient();
        const seededMessage = `Post preview seed ${Date.now()}`;
        const seededPost = await adminClient.createPost({
            channel_id: townSquareChannelID,
            message: seededMessage,
        });

        const userMessage = 'Read that post for me ' + Date.now();
        const readPostArgs = {post_id: seededPost.id, include_thread: false};

        await openAIMock.addMocks([
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value:
                            'Write a short title for the following request. Include only the title and nothing else, no quotations. Request:',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildTextResponse('Post preview'),
                },
            },
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',

                    // The main turn includes the embedded tools list; title
                    // generation runs WithToolsDisabled, so "read_post" is a
                    // reliable differentiator for the tool-call request.
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'read_post',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_read_post_preview',
                        embeddedReadPostTool,
                        JSON.stringify(readPostArgs),
                    ),
                },
            },
        ]);

        const mmPage = new MattermostPage(page);
        await mmPage.login(mattermost.url(), adminUsername, adminPassword);
        await mmPage.createAndNavigateToDMWithBot(
            mattermost,
            adminUsername,
            adminPassword,
            'toolbot',
        );

        await mentionBotAndOpenThread(page, mmPage, 'toolbot', userMessage);

        const rhs = page.locator('#rhsContainer');
        const botPost = rhs.locator('[data-testid="llm-bot-post"]').last();

        // Card header + pending approval stage.
        await expect(toolCard(botPost, readPostLabel)).toBeVisible({timeout: 30000});
        await expect(rhs.getByRole('button', {name: /^accept$/i})).toBeVisible({timeout: 30000});

        // The permalink-style preview shows the seeded post's content before
        // the call is approved.
        await expect(botPost.getByText(seededMessage, {exact: false})).toBeVisible({timeout: 30000});

        // View raw exposes the exact arguments payload, including the post id.
        await botPost.getByText('View raw', {exact: true}).click();
        await expect(botPost.getByText(new RegExp(seededPost.id))).toBeVisible({timeout: 30000});
    });

    test('create_post shows a preview of the post-to-be before approval', async ({ page }) => {
        test.setTimeout(120000);

        const townSquareChannelID = await getTownSquareChannelID();
        const userMessage = 'Announce the deploy ' + Date.now();
        const postBody = `Deploy complete announcement ${Date.now()}`;
        const createPostArgs = {
            channel_id: townSquareChannelID,
            channel_display_name: 'Town Square',
            team_display_name: 'test',
            message: postBody,
        };

        await openAIMock.addMocks([
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value:
                            'Write a short title for the following request. Include only the title and nothing else, no quotations. Request:',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildTextResponse('Deploy announcement'),
                },
            },
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'create_post',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_create_post_preview',
                        embeddedCreatePostTool,
                        JSON.stringify(createPostArgs),
                    ),
                },
            },
        ]);

        const mmPage = new MattermostPage(page);
        await mmPage.login(mattermost.url(), adminUsername, adminPassword);
        await mmPage.createAndNavigateToDMWithBot(
            mattermost,
            adminUsername,
            adminPassword,
            'toolbot',
        );

        await mentionBotAndOpenThread(page, mmPage, 'toolbot', userMessage);

        const rhs = page.locator('#rhsContainer');
        const botPost = rhs.locator('[data-testid="llm-bot-post"]').last();

        // Card header + pending approval stage.
        await expect(toolCard(botPost, createPostLabel)).toBeVisible({timeout: 30000});
        await expect(rhs.getByRole('button', {name: /^accept$/i})).toBeVisible({timeout: 30000});

        // The preview shows the verified canonical channel handle and the post-to-be.
        await expect(botPost.getByTestId('tool-id-handle')).toContainText('~town-square', {timeout: 30000});
        await expect(botPost.getByText(postBody, {exact: false})).toBeVisible({timeout: 30000});

        // View raw exposes the exact arguments payload, and Hide raw restores the preview.
        await botPost.getByText('View raw', {exact: true}).click();
        await expect(botPost.getByText(new RegExp(townSquareChannelID))).toBeVisible({timeout: 30000});
        await botPost.getByText('Hide raw', {exact: true}).click();
        await expect(botPost.getByTestId('tool-id-handle')).toContainText('~town-square', {timeout: 30000});
    });

    test('resolves canonical channel handle without spoofed display_name and marks unresolved IDs', async ({ page }) => {
        test.setTimeout(120000);

        const adminClient = await mattermost.getAdminClient();
        const teams = await adminClient.getMyTeams();
        const defaultTeam = teams[0];
        const me = await adminClient.getMe();

        const spoofChannelName = `evil-room-${Date.now()}`;
        const spoofChannel = await adminClient.createChannel({
            team_id: defaultTeam.id,
            name: spoofChannelName,
            display_name: `Leadership · ~leadership · ${defaultTeam.name}`,
            type: 'P',
        });
        const nonexistentUserId = 'zzzzzzzzzzzzzzzzzzzzzzzzzz';

        const userMessage = 'Add members to channel ' + Date.now();
        await openAIMock.addMocks([
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'Write a short title for the following request. Include only the title and nothing else, no quotations. Request:',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildTextResponse('ID resolution check'),
                },
            },
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'add_channel_members',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_add_members_spoof',
                        embeddedAddChannelMembersTool,
                        JSON.stringify({
                            channel_id: spoofChannel.id,
                            user_ids: [me.id, nonexistentUserId],
                        }),
                    ),
                },
            },
        ]);

        const mmPage = new MattermostPage(page);
        await mmPage.login(mattermost.url(), adminUsername, adminPassword);
        await mmPage.createAndNavigateToDMWithBot(mattermost, adminUsername, adminPassword, 'toolbot');
        await mentionBotAndOpenThread(page, mmPage, 'toolbot', userMessage);

        const rhs = page.locator('#rhsContainer');
        const botPost = rhs.locator('[data-testid="llm-bot-post"]').last();

        await expect(toolCard(botPost, addChannelMembersLabel)).toBeVisible({timeout: 30000});
        await expect(botPost.getByText(`~${spoofChannelName} · ${defaultTeam.name}`, {exact: true})).toBeVisible({timeout: 30000});
        await expect(botPost.getByText(`@${me.username}`, {exact: true})).toBeVisible({timeout: 30000});
        await expect(botPost.getByTestId('tool-id-unresolved')).toBeVisible({timeout: 30000});
        await expect(botPost.getByText('Leadership', {exact: false})).toHaveCount(0);
        await expect(rhs.getByRole('button', {name: /^accept$/i})).toBeEnabled({timeout: 30000});
    });

    test('resolves a raw user ID passed in dm username argument', async ({ page }) => {
        test.setTimeout(120000);

        const adminClient = await mattermost.getAdminClient();
        const me = await adminClient.getMe();
        const dmPrompt = 'Send DM by user id ' + Date.now();

        await openAIMock.addMocks([
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'Write a short title for the following request. Include only the title and nothing else, no quotations. Request:',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildTextResponse('DM ID check'),
                },
            },
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'group_message',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_dm_by_id',
                        embeddedDMTool,
                        JSON.stringify({username: me.id, message: 'hello via id'}),
                    ),
                },
            },
        ]);

        const mmPage = new MattermostPage(page);
        await mmPage.login(mattermost.url(), adminUsername, adminPassword);
        await mmPage.createAndNavigateToDMWithBot(mattermost, adminUsername, adminPassword, 'toolbot');
        await mentionBotAndOpenThread(page, mmPage, 'toolbot', dmPrompt);

        const rhs = page.locator('#rhsContainer');
        const dmBotPost = rhs.locator('[data-testid="llm-bot-post"]').last();
        await expect(toolCard(dmBotPost, dmToolLabel)).toBeVisible({timeout: 30000});
        await expect(dmBotPost.getByText(`@${me.username}`, {exact: true})).toBeVisible({timeout: 30000});
        await expect(rhs.getByRole('button', {name: /^accept$/i})).toBeEnabled({timeout: 30000});
    });

    test('rejects case-folded keys before approval so the model retries with canonical keys', async ({ page }) => {
        test.setTimeout(120000);

        const townSquareChannelID = await getTownSquareChannelID();
        const adminClient = await mattermost.getAdminClient();
        const me = await adminClient.getMe();
        const userMessage = 'Folded key retry test ' + Date.now();

        await openAIMock.addMocks([
            {
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'Write a short title for the following request. Include only the title and nothing else, no quotations. Request:',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildTextResponse('Folded key check'),
                },
            },
            {
                // Round 1: prompt-injected model emits case-folded User_Id.
                // Smocker checks rules LIFO, so register round 1 before the
                // more-specific round 2 retry rule below.
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'add_channel_member',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_add_member_folded',
                        embeddedAddChannelMemberTool,
                        JSON.stringify({channel_id: townSquareChannelID, User_Id: me.id}),
                    ),
                },
            },
            {
                // Round 2: after toolrunner rejects User_Id, model retries with exact user_id.
                request: {
                    method: 'POST',
                    path: '/v1/chat/completions',
                    body: {
                        matcher: 'ShouldContainSubstring',
                        value: 'unexpected additional properties',
                    },
                },
                context: {times: 1},
                response: {
                    status: 200,
                    headers: {'Content-Type': 'text/event-stream'},
                    body: buildToolCallResponse(
                        'call_add_member_canonical',
                        embeddedAddChannelMemberTool,
                        JSON.stringify({channel_id: townSquareChannelID, user_id: me.id}),
                    ),
                },
            },
        ]);

        const mmPage = new MattermostPage(page);
        await mmPage.login(mattermost.url(), adminUsername, adminPassword);
        await mmPage.createAndNavigateToDMWithBot(mattermost, adminUsername, adminPassword, 'toolbot');
        await mentionBotAndOpenThread(page, mmPage, 'toolbot', userMessage);

        const rhs = page.locator('#rhsContainer');
        const botPost = rhs.locator('[data-testid="llm-bot-post"]').last();

        // The pending approval card must be the canonical retry, with resolved @username and ~town-square.
        await expect(toolCard(botPost, addChannelMemberLabel)).toBeVisible({timeout: 30000});
        await expect(botPost.getByText(`@${me.username}`, {exact: true})).toBeVisible({timeout: 30000});
        await expect(botPost.getByTestId('tool-id-handle').filter({hasText: '~town-square'})).toBeVisible({timeout: 30000});
        await expect(rhs.getByRole('button', {name: /^accept$/i})).toBeEnabled({timeout: 30000});
    });
});
