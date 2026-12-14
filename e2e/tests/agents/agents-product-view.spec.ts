// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Agents product view: the product-switcher entry lands in a new chat with the
// workspace default agent, a left sidebar lists agents/threads/Skills,
// and a thread renders in the host ThreadViewer under the product chrome. The
// same thread must stay visible in the Channels DM with the agent.

import fs from 'fs';
import path from 'path';

import {expect, type Page} from '@playwright/test';

import {AgentAPIHelper} from 'helpers/agent-api';
import {AgentChatPage} from 'helpers/agent-chat-page';
import {AgentPageHelper} from 'helpers/agent-page';
import {AIMockContainer, RunAIMockSidecar} from 'helpers/aimock-container';
import {containerTest} from 'helpers/container-fixture';
import {withDeadline} from 'helpers/deadline';
import {buildTextResponse, TITLE_GENERATION_PROMPT_PREFIX} from 'helpers/aimock-fixtures';
import MattermostContainer from 'helpers/mmcontainer';
import {MattermostPage} from 'helpers/mm';
import {showAgentDMAsMessages} from 'helpers/agent-dm-view';
import {AIMOCK_BOT_NAME, AIMOCK_SERVICE_ID, RunAIMockContainer} from 'helpers/plugincontainer';

const username = 'regularuser';
const password = 'regularuser';
const botDisplayName = 'Aimock Bot';
const teamName = 'test';

const FIRST_PROMPT = 'product-view-first-001';
const FIRST_REPLY = 'Product view first reply marker.';
const THREAD_TITLE = 'Product View Thread Title';
const RENAMED_TITLE = 'Renamed Product View Chat';
const ENTER_PROMPT = 'new chat sent with enter';

// Every test that needs an existing conversation creates its own (through the UI, or through the API when
// the test is not about creating one), so tests never depend on each other or on the order they run in.
// Replies carry a marker that does not repeat the prompt, so text locators cannot match the wrong post.
interface Chat {prompt: string; reply: string; title?: string}
const SIDEBAR_CHAT: Chat = {prompt: 'product-view-sidebar-008', reply: 'Sidebar chat reply marker.', title: 'Product View Sidebar Chat'};
const HEADER_CHAT: Chat = {prompt: 'product-view-header-009', reply: 'Header chat reply marker.', title: 'Product View Header Chat'};
const LONG_TITLE = 'A very long Agents chat title that must ellipsize from the start instead of pushing header actions off the bar';
const LONG_TITLE_CHAT: Chat = {prompt: 'product-view-long-title-019', reply: 'Long title reply marker.', title: LONG_TITLE};
const VIEW_CHAT: Chat = {prompt: 'product-view-thread-010', reply: 'Thread view reply marker.'};
const DM_CHAT: Chat = {prompt: 'product-view-dm-011', reply: 'Channels DM reply marker.'};
const ENTER_REPLY_CHAT: Chat = {prompt: 'product-view-reply-enter-012', reply: 'Reply composer enter marker.'};
const COMPLETE_CHAT: Chat = {prompt: 'product-view-autocomplete-013', reply: 'Autocomplete chat reply marker.'};
const STOP_CHAT: Chat = {prompt: 'product-view-stop-seed-014', reply: 'Stop chat reply marker.'};
const SIDEBAR_ARCHIVE_CHAT: Chat = {prompt: 'product-view-sidebar-archive-015', reply: 'Sidebar archive reply marker.', title: 'Product View Sidebar Archive Chat'};
const HEADER_ARCHIVE_CHAT: Chat = {prompt: 'product-view-header-archive-016', reply: 'Header archive reply marker.', title: 'Product View Header Archive Chat'};

// The title generator answers with a blank title, so the sidebar row keeps the "New chat" placeholder.
const EMPTY_TITLE_CHAT: Chat = {prompt: 'product-view-empty-title-017', reply: 'Empty title reply marker.', title: ' '};
const KEPT_CHAT: Chat = {prompt: 'product-view-kept-018', reply: 'Kept chat reply marker.', title: 'Product View Kept Chat'};
const YOUR_AGENTS_CHAT: Chat = {prompt: 'product-view-your-agents-015', reply: 'Your agents chat reply marker.'};
const ATTACH_PROMPT = 'product-view-attach-004';
const ATTACH_FILE = 'product-view-attachment.txt';
const STOP_PROMPT = 'product-view-stop-005';
const STOP_TAIL = 'and that is where the slow reply finally ends.';
const BUSY_PROMPT = 'product-view-busy-007';
const BUSY_TAIL = 'and that is the end of the busy reply.';
const JUMP_PROMPT = 'product-view-jump-006';
const JUMP_PARAGRAPHS = Array.from({length: 30}, (_, i) => `Paragraph ${i + 1} of the long reply, which is only here to make the chat scroll while it streams in.`);
const JUMP_LAST = JUMP_PARAGRAPHS[JUMP_PARAGRAPHS.length - 1];

const replyFixtures = (prompts: string[]) => prompts.flatMap((prompt) => buildTextResponse({userMessage: prompt, content: `Reply to ${prompt}.`}).fixtures);

// The title request embeds the prompt (after a newline), so its fixture must come before the one for the prompt itself.
const chatFixtures = (...chats: Chat[]) => chats.flatMap(({prompt, reply, title}) => [
    ...(title ? [{match: {userMessage: `${TITLE_GENERATION_PROMPT_PREFIX}\n${prompt}`}, response: {content: title}}] : []),
    ...buildTextResponse({userMessage: prompt, content: reply}).fixtures,
]);
const baseFixtures = () => [
    ...chatFixtures({prompt: FIRST_PROMPT, reply: FIRST_REPLY, title: THREAD_TITLE}, SIDEBAR_CHAT, HEADER_CHAT, LONG_TITLE_CHAT, VIEW_CHAT, DM_CHAT, ENTER_REPLY_CHAT, COMPLETE_CHAT, STOP_CHAT, YOUR_AGENTS_CHAT),
    ...chatFixtures(SIDEBAR_ARCHIVE_CHAT, HEADER_ARCHIVE_CHAT, EMPTY_TITLE_CHAT, KEPT_CHAT),
    ...replyFixtures([ENTER_PROMPT, ATTACH_PROMPT]),

    // Streams slowly enough to be stopped mid-way.
    {
        match: {userMessage: STOP_PROMPT},
        response: {content: `A slow reply that streams a couple of characters at a time, long enough to stop part way through, ${STOP_TAIL}`},
        chunkSize: 2,
        streamingProfile: {ttft: 300, tps: 6, jitter: 0},
    },

    // Slow enough to leave the chat while it streams.
    {
        match: {userMessage: BUSY_PROMPT},
        response: {content: `A reply that keeps the agent busy for a few seconds while the user looks at another chat, ${BUSY_TAIL}`},
        chunkSize: 2,
        streamingProfile: {ttft: 300, tps: 8, jitter: 0},
    },

    // Long enough to need scrolling, slow enough to scroll up while it streams.
    {
        match: {userMessage: JUMP_PROMPT},
        response: {content: JUMP_PARAGRAPHS.join('\n\n')},
        chunkSize: 20,
        streamingProfile: {ttft: 300, tps: 20, jitter: 0},
    },
];

const GREETINGS = [
    'How can I help today?',
    'Let\'s get some work done',
    'What should we tackle?',
    'Ready when you are',
    'Where should we start?',
    'Got something on your mind?',
];

const SCREENSHOT_DIR = process.env.AGENTS_PRODUCT_VIEW_SHOT_DIR || path.join(__dirname, '..', '..', 'screenshots', 'agents-product-view');

let mattermost: MattermostContainer;
let aimock: AIMockContainer;
let botUserId = '';
let dmChannelId = '';

async function shot(page: Page, name: string): Promise<void> {
    fs.mkdirSync(SCREENSHOT_DIR, {recursive: true});
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({path: path.join(SCREENSHOT_DIR, `${name}.png`), fullPage: true});
}

async function login(page: Page): Promise<void> {
    await new MattermostPage(page).login(mattermost.url(), username, password);
}

const sidebar = (page: Page) => page.getByRole('complementary', {name: 'Agents'});
const newChatComposer = (page: Page) => new AgentChatPage(page).newChatComposer();

// The host ThreadViewer's own reply composer under the thread, and its text box.
const replyComposerBox = (page: Page) => page.getByTestId('agent-chat-thread').getByTestId('comment-create');
const replyComposer = (page: Page) => replyComposerBox(page).getByTestId('reply_textbox');

async function openAgentsFromSwitcher(page: Page): Promise<void> {
    // The host labels this button differently across versions ("Open product menu", "Product switch menu").
    await page.getByRole('button', {name: /product.*menu/i}).click();
    await page.getByRole('menuitem', {name: 'Agents'}).click();
    await expect(page).toHaveURL(/\/plug\/mattermost-ai\/agents/);
}

const threadUrl = (rootId: string) => `${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}/${rootId}`;

// Sends the chat's prompt from the new-chat composer and returns the new thread's root post id.
async function startChatViaUi(page: Page, chat: Chat): Promise<string> {
    await login(page);
    const chatPage = new AgentChatPage(page);
    await chatPage.openNewChat(mattermost.url(), botUserId);
    const rootId = await chatPage.sendNewChat(botUserId, chat.prompt);
    await expect(page.getByTestId('agent-chat-thread').getByText(chat.reply)).toBeVisible({timeout: 60000});
    return rootId;
}

// Creates a finished conversation through the API (a DM to the agent) and returns its root post id.
async function seedThread(chat: Chat, agent = {channelId: dmChannelId, botId: botUserId}): Promise<string> {
    const client = await mattermost.getClient(username, password);
    const root = await client.createPost({channel_id: agent.channelId, message: chat.prompt} as any);
    await expect.poll(async () => {
        const thread = await client.getPostThread(root.id);
        return Object.values(thread.posts).some((p) => p.user_id === agent.botId && p.message.includes(chat.reply));
    }, {timeout: 60000}).toBe(true);
    return root.id;
}

// Whether GET /ai_threads lists the chat rooted at rootId.
async function isListed(rootId: string): Promise<boolean> {
    const client = await mattermost.getClient(username, password);
    const threads = await (await fetch(`${mattermost.url()}/plugins/mattermost-ai/ai_threads`, {
        headers: {Authorization: `Bearer ${client.getToken()}`},
    })).json();
    return threads.some((t: {root_post_id: string}) => t.root_post_id === rootId);
}

// Ensures an agent's chat list in the sidebar is expanded (agents start collapsed when unset).
async function ensureAgentChatsExpanded(page: Page, displayName = botDisplayName): Promise<void> {
    const nav = sidebar(page);
    const collapse = nav.getByRole('button', {name: `Collapse ${displayName} chats`});
    const expand = nav.getByRole('button', {name: `Expand ${displayName} chats`});
    await expect(collapse.or(expand)).toBeVisible({timeout: 30000});
    if (await expand.isVisible()) {
        await expand.click();
    }
    await expect(collapse).toBeVisible();
}

// Opens a sidebar row's actions menu, picks Archive chat, checks the confirmation sits above the
// product chrome, and confirms. The row leaves the list.
async function archiveFromSidebar(page: Page, rowTitle: string): Promise<void> {
    await ensureAgentChatsExpanded(page);
    const list = sidebar(page).getByRole('list', {name: `${botDisplayName} chats`});
    const row = list.getByRole('listitem').filter({has: page.getByRole('button', {name: rowTitle, exact: true})});
    await expect(row).toHaveCount(1, {timeout: 60000});
    await row.hover();
    await row.getByRole('button', {name: `Actions for ${rowTitle}`}).click();

    await page.getByRole('menu', {name: `Actions for ${rowTitle}`}).getByRole('menuitem', {name: 'Archive chat'}).click();

    const dialog = page.getByRole('dialog', {name: 'Archive chat'});
    await expect(dialog).toBeVisible();
    // The dialog animates in, so sample the hit-test until it settles instead of once.
    await expect.poll(async () => {
        const box = await dialog.boundingBox();
        if (!box) {
            return false;
        }
        return page.evaluate(({x, y}) => {
            const hit = document.elementFromPoint(x, y);
            const header = document.getElementById('global-header');
            const headerBox = header?.getBoundingClientRect();
            const overHeader = headerBox ? document.elementFromPoint(headerBox.left + (headerBox.width / 2), headerBox.top + (headerBox.height / 2)) : null;
            const dialogHit = Boolean(hit?.closest('[role="dialog"]'));
            const headerCovered = header ? !header.contains(overHeader) : true;
            return dialogHit && headerCovered;
        }, {x: box.x + (box.width / 2), y: box.y + (box.height / 2)});
    }, {message: 'the archive dialog covers the product chrome', timeout: 10000}).toBe(true);

    const archiveResponse = page.waitForResponse((r) => r.url().endsWith('/archive'));
    await dialog.getByRole('button', {name: 'Archive'}).click();
    const response = await archiveResponse;
    expect(response.status(), await response.text()).toBe(200);
    await expect(dialog).toBeHidden();
    await expect(row).toHaveCount(0, {timeout: 15000});
}

const MATTERMOST_START_MS = 240000;
const AIMOCK_START_MS = 120000;

const test = containerTest(async (own) => {
    const mattermost = own(await withDeadline('Starting Mattermost', MATTERMOST_START_MS, () => RunAIMockContainer()));
    const aimock = own(await withDeadline('Starting aimock', AIMOCK_START_MS, () => RunAIMockSidecar(mattermost.network, {fixtures: baseFixtures()})));
    return {mattermost, aimock};
});

test.describe('Agents product view', () => {
    test.beforeAll(async ({containers}) => {
        ({mattermost, aimock} = containers);
        const client = await mattermost.getClient(username, password);
        const me = await client.getMe();
        const bot = await client.getUserByUsername(AIMOCK_BOT_NAME);
        botUserId = bot.id;
        dmChannelId = (await client.createDirectChannel([me.id, botUserId])).id;
    });

    test('product switcher opens a new chat with the default agent, not the agents list', async ({page}) => {
        await login(page);
        await openAgentsFromSwitcher(page);

        const chat = page.getByRole('region', {name: `Chat with ${botDisplayName}`});
        await expect(chat).toBeVisible({timeout: 30000});
        await expect(chat.getByRole('heading', {name: botDisplayName, level: 1})).toBeVisible();

        // The product root hands over to the agent's new-chat URL, replacing itself in the history.
        await expect(page).toHaveURL(new RegExp(`/plug/mattermost-ai/agents/chat/${botUserId}$`));

        // Exactly one greeting out of the six, never the agents list.
        const greeting = chat.getByRole('heading', {level: 2, name: new RegExp(`^(${GREETINGS.map((g) => g.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')})$`)});
        await expect(greeting).toHaveCount(1);
        await expect(page.getByPlaceholder('Search agents...')).toHaveCount(0);

        const composer = newChatComposer(page);
        const textbox = composer.getByRole('textbox');
        await expect(textbox).toBeEnabled();
        await expect(textbox).toBeFocused();

        // Horizontally centered in the chat pane; vertically in the middle band
        // (it is nudged slightly above true center by design).
        const paneBox = (await chat.boundingBox())!;
        const composerBox = (await composer.boundingBox())!;
        const horizontalOffset = Math.abs((composerBox.x + (composerBox.width / 2)) - (paneBox.x + (paneBox.width / 2)));
        expect(horizontalOffset).toBeLessThan(4);
        const verticalRatio = ((composerBox.y + (composerBox.height / 2)) - paneBox.y) / paneBox.height;
        expect(verticalRatio).toBeGreaterThan(0.3);
        expect(verticalRatio).toBeLessThan(0.65);

        await shot(page, '01_landing_new_chat');
    });

    test('cold-load of the product URL renders an enabled composer without a spinner', async ({page}) => {
        await login(page);

        // Fresh document load of the product route (no client-side navigation).
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents`, {waitUntil: 'domcontentloaded'});

        const composer = newChatComposer(page);
        await expect(composer.getByRole('textbox')).toBeEnabled({timeout: 30000});
        await expect(composer.getByRole('textbox')).toHaveAttribute('placeholder', `Message ${botDisplayName}`);
        await expect(page.getByRole('region', {name: `Chat with ${botDisplayName}`}).getByRole('progressbar')).toHaveCount(0);
        await expect(page.getByText('Setting up chat…')).toHaveCount(0);

        const teamState = await page.evaluate(() => {
            const store = (window as any).store;
            const teams = store?.getState().entities.teams;
            return {currentTeamId: teams?.currentTeamId ?? null, myTeams: Object.keys(teams?.myMembers ?? {}).length};
        });
        test.info().annotations.push({type: 'cold-load currentTeamId', description: JSON.stringify(teamState)});
    });

    test('sending a first message opens the thread, lists it in the sidebar and leaves it read', async ({page}) => {
        await login(page);
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents`, {waitUntil: 'domcontentloaded'});

        const textbox = newChatComposer(page).getByRole('textbox');
        await expect(textbox).toBeEnabled({timeout: 30000});
        await textbox.fill(FIRST_PROMPT);
        // The host's Send button is used here; Enter is covered by its own tests below.
        await newChatComposer(page).getByTestId('SendMessageButton').click();

        await expect(page).toHaveURL(new RegExp(`/plug/mattermost-ai/agents/chat/${botUserId}/[a-z0-9]{26}$`), {timeout: 30000});
        const rootId = new URL(page.url()).pathname.split('/').pop()!;

        const thread = page.getByTestId('agent-chat-thread');
        await expect(thread.getByText(FIRST_PROMPT, {exact: true})).toBeVisible({timeout: 30000});
        await expect(thread.getByText(FIRST_REPLY)).toBeVisible({timeout: 60000});

        // The host reply composer is pinned below the messages (not centered any more).
        const reply = replyComposer(page);
        await expect(reply).toBeVisible();
        const paneBox = (await page.getByRole('region', {name: `Chat with ${botDisplayName}`}).boundingBox())!;
        const replyBox = (await reply.boundingBox())!;
        expect(replyBox.y + replyBox.height).toBeGreaterThan(paneBox.y + (paneBox.height * 0.8));

        // Agents start collapsed when no expand/collapse preference is set; expanding reveals the thread.
        const expand = sidebar(page).getByRole('button', {name: `Expand ${botDisplayName} chats`});
        await expect(expand).toHaveAttribute('aria-expanded', 'false', {timeout: 30000});
        await expect(sidebar(page).getByRole('list', {name: `${botDisplayName} chats`})).toHaveCount(0);
        await expand.click();

        // The thread is listed under the agent (title may still be the placeholder).
        const threadList = sidebar(page).getByRole('list', {name: `${botDisplayName} chats`});
        await expect(threadList.getByRole('button', {name: new RegExp(`^(${THREAD_TITLE}|New chat)$`)})).toHaveCount(1, {timeout: 30000});
        await expect(threadList.getByRole('button', {name: THREAD_TITLE, exact: true})).toBeVisible({timeout: 60000});
        await expect(threadList.getByRole('button', {name: THREAD_TITLE, exact: true})).toHaveAttribute('aria-current', /^(page|true)$/);

        // Not left unread: no unread replies/mentions on the thread for the user.
        const client = await mattermost.getClient(username, password);
        const me = await client.getMe();
        const team = (await client.getMyTeams()).find((t) => t.name === teamName)!;
        await expect.poll(async () => {
            const response = await fetch(`${mattermost.url()}/api/v4/users/${me.id}/teams/${team.id}/threads/${rootId}`, {
                headers: {Authorization: `Bearer ${client.getToken()}`},
            });
            if (!response.ok) {
                return `status ${response.status}`;
            }
            const body = await response.json();
            return {replies: body.unread_replies, mentions: body.unread_mentions};
        }, {timeout: 30000}).toEqual({replies: 0, mentions: 0});

        await shot(page, '02_thread');
    });

    test('sidebar: All agents, new chat, thread selection, collapse and keyboard use', async ({page}) => {
        const rootId = await startChatViaUi(page, SIDEBAR_CHAT);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});

        await ensureAgentChatsExpanded(page);
        const nav = sidebar(page);
        const threadRow = nav.getByRole('button', {name: SIDEBAR_CHAT.title, exact: true});
        await expect(threadRow).toBeVisible({timeout: 30000});
        await expect(page.getByTestId('agent-chat-thread').getByText(SIDEBAR_CHAT.reply)).toBeVisible({timeout: 30000});

        // All agents shows the existing agents list at /all.
        await nav.getByRole('button', {name: 'All agents'}).click();
        await expect(page).toHaveURL(/\/plug\/mattermost-ai\/agents\/all$/);
        await expect(page.getByPlaceholder('Search agents...')).toBeVisible();
        await shot(page, '03_all_agents');

        // [+] starts a fresh chat with that agent.
        await nav.getByRole('button', {name: `New chat with ${botDisplayName}`}).click();
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`));
        await expect(newChatComposer(page).getByRole('textbox')).toBeFocused();

        // Clicking a thread opens it.
        await threadRow.click();
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}/${rootId}$`));
        await expect(page.getByTestId('agent-chat-thread').getByText(SIDEBAR_CHAT.reply)).toBeVisible();

        // Chevron collapses and expands the agent's thread list, and persists across reloads.
        const collapse = nav.getByRole('button', {name: `Collapse ${botDisplayName} chats`});
        await expect(collapse).toHaveAttribute('aria-expanded', 'true');
        await collapse.click();
        await expect(threadRow).toHaveCount(0);
        const expand = nav.getByRole('button', {name: `Expand ${botDisplayName} chats`});
        await expect(expand).toHaveAttribute('aria-expanded', 'false');
        await page.reload({waitUntil: 'domcontentloaded'});
        await expect(expand).toHaveAttribute('aria-expanded', 'false', {timeout: 30000});
        await expect(threadRow).toHaveCount(0);
        await expand.click();
        await expect(threadRow).toBeVisible();
        await page.reload({waitUntil: 'domcontentloaded'});
        await expect(threadRow).toBeVisible({timeout: 30000});

        // Keyboard: rows are real buttons reachable and activatable without a mouse.
        await nav.getByRole('button', {name: 'All agents'}).focus();
        await page.keyboard.press('Enter');
        await expect(page).toHaveURL(/\/agents\/all$/);
        await threadRow.focus();
        await page.keyboard.press('Enter');
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}/${rootId}$`));

        // The opened chat moves focus to its reply box once it has mounted; moving focus on before
        // that would lose it to the reply box.
        await expect(replyComposer(page)).toBeFocused();
        await nav.getByRole('button', {name: `New chat with ${botDisplayName}`}).focus();
        await page.keyboard.press('Space');
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`));
    });

    test('sidebar "Your agents" lists only agents the user created or chats with, and the open one', async ({page}) => {
        const suffix = Date.now().toString(36);
        const agentApi = new AgentAPIHelper(mattermost.url());
        const adminToken = (await mattermost.getAdminClient()).getToken();
        const userClient = await mattermost.getClient(username, password);
        const createAgent = (token: string, displayName: string) => agentApi.createTestAgent(token, {
            displayName: `${displayName} ${suffix}`,
            username: `${displayName.toLowerCase().replace(/ /g, '')}${suffix}`,
            serviceID: AIMOCK_SERVICE_ID,
        });
        const unrelated = await createAgent(adminToken, 'Unrelated Agent');
        const chatted = await createAgent(adminToken, 'Chatted Agent');
        const own = await createAgent(userClient.getToken(), 'Own Agent');

        const me = await userClient.getMe();
        const chattedDm = await userClient.createDirectChannel([me.id, chatted.botUserID!]);
        await seedThread(YOUR_AGENTS_CHAT, {channelId: chattedDm.id, botId: chatted.botUserID!});

        await login(page);
        const agentPage = new AgentPageHelper(page);
        await agentPage.navigateToAgents(mattermost.url());
        await expect(agentPage.getAgentRowButton(unrelated.displayName)).toBeVisible();
        const yourAgents = sidebar(page).getByRole('region', {name: 'Your agents'});
        const agentRow = (agent: {displayName: string}) => yourAgents.getByRole('button', {name: agent.displayName, exact: true});

        await expect(agentRow(chatted)).toBeVisible({timeout: 30000});
        await expect(agentRow(own)).toBeVisible();
        await expect(agentRow(unrelated)).toHaveCount(0);

        // Starting a chat from All agents lists that agent while its chat is open.
        await agentPage.clickAgentRow(unrelated.displayName);
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${unrelated.botUserID}$`));
        await expect(agentRow(unrelated)).toBeVisible();

        await sidebar(page).getByRole('button', {name: 'All agents'}).click();
        await expect(page).toHaveURL(/\/agents\/all$/);
        await expect(agentRow(chatted)).toBeVisible();
        await expect(agentRow(unrelated)).toHaveCount(0);
        await shot(page, '05_your_agents');
    });

    test('thread shows your message and the reply, with its time in the controls and the host reply box in the column', async ({page}) => {
        const rootId = await seedThread(VIEW_CHAT);
        await login(page);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});
        const thread = page.getByTestId('agent-chat-thread');
        await expect(thread.getByText(VIEW_CHAT.reply)).toBeVisible({timeout: 30000});

        // This thread is the test's own, so each filter matches exactly one post.
        const ownPost = thread.locator('.post').filter({hasText: VIEW_CHAT.prompt});
        const replyPost = thread.locator('.post').filter({hasText: VIEW_CHAT.reply});
        await expect(ownPost).toBeVisible();

        // The reply's time is in its controls bar, not in a host header.
        await expect(replyPost.getByTestId('controls-bar-time')).toBeVisible();

        // Your message sits to the right of the agent's reply.
        const ownBox = (await ownPost.locator('.post__content > .post__img + div').boundingBox())!;
        const replyBox = (await replyPost.locator('.post__content > .post__img + div').boundingBox())!;
        expect(ownBox.x).toBeGreaterThan(replyBox.x);

        // The host's own reply composer is under the thread, in the messages' column: the same left
        // and right edges as the list of posts (agent_chat_host_styles.ts).
        await expect(replyComposer(page)).toBeVisible();
        const columnBox = (await thread.locator('.innerList').boundingBox())!;
        const composerBox = (await replyComposerBox(page).boundingBox())!;
        expect(Math.abs(composerBox.x - columnBox.x)).toBeLessThan(2);
        expect(Math.abs((composerBox.x + composerBox.width) - (columnBox.x + columnBox.width))).toBeLessThan(2);

        // Hovering the reply tints its bubble; a control clicked with the mouse keeps focus, but the bubble
        // must not stay tinted once the pointer has left (focus from a click is not keyboard focus).
        const bubble = replyPost.locator('.post__content > .post__img + div');
        const tint = () => bubble.evaluate((el) => getComputedStyle(el).backgroundColor);
        await page.mouse.move(0, 0);
        const idle = await tint();
        await bubble.hover();
        await expect.poll(tint).not.toBe(idle);
        await replyPost.getByRole('button', {name: 'Copy'}).click();
        await page.mouse.move(0, 0);
        await expect.poll(tint).toBe(idle);
    });

    test('header: a long chat title ellipsizes and keeps the new-chat action visible', async ({page}) => {
        const rootId = await startChatViaUi(page, LONG_TITLE_CHAT);
        await page.setViewportSize({width: 900, height: 800});
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});
        const chat = page.getByRole('region', {name: `Chat with ${botDisplayName}`});
        await expect(chat.getByTestId('agent-chat-thread').getByText(LONG_TITLE_CHAT.reply)).toBeVisible({timeout: 30000});

        const header = chat.locator(`header[aria-label="${botDisplayName}"]`);
        const trigger = page.getByTestId('agent-chat-menu-button');
        const newChat = page.getByTestId('agent-chat-new-chat-button');
        await expect(header.getByRole('heading', {level: 1, name: LONG_TITLE, exact: true})).toBeVisible({timeout: 15000});
        await expect(trigger).toHaveAttribute('title', LONG_TITLE);
        await expect(newChat).toBeVisible();

        // Real layout: the label overflows its box and CSS ellipsizes; the new-chat control stays in view.
        const metrics = await trigger.evaluate((button) => {
            const wrap = button.parentElement;
            const label = button.querySelector('[class*="dropdown__label"]') as HTMLElement | null;
            const heading = button.querySelector('h1');
            const style = getComputedStyle(button);
            const wrapStyle = wrap ? getComputedStyle(wrap) : null;
            const labelStyle = label ? getComputedStyle(label) : null;
            const surface = heading ?? label;
            return {
                overflow: style.overflow,
                textAlign: style.textAlign,
                minWidth: style.minWidth,
                maxWidth: style.maxWidth,
                wrapMaxWidth: wrapStyle?.maxWidth ?? '',
                wrapWidth: wrap?.getBoundingClientRect().width ?? 0,
                buttonWidth: button.getBoundingClientRect().width,
                labelOverflow: labelStyle?.overflow ?? '',
                labelTextOverflow: labelStyle?.textOverflow ?? '',
                surfaceScrollWidth: surface?.scrollWidth ?? 0,
                surfaceClientWidth: surface?.clientWidth ?? 0,
                newChatVisible: (() => {
                    const el = document.querySelector('[data-testid="agent-chat-new-chat-button"]') as HTMLElement | null;
                    if (!el) {
                        return false;
                    }
                    const box = el.getBoundingClientRect();
                    return box.width > 0 && box.right <= window.innerWidth;
                })(),
            };
        });
        expect(metrics.overflow).toBe('hidden');
        expect(metrics.textAlign).toBe('start');
        expect(parseFloat(metrics.minWidth)).toBe(0);
        // getComputedStyle resolves rem to px (Mattermost root makes 40rem → 400px).
        expect(metrics.maxWidth).toMatch(/^min\(100%, \d+(\.\d+)?(px|rem)\)$/);
        expect(metrics.wrapMaxWidth).toMatch(/^min\(100%, \d+(\.\d+)?(px|rem)\)$/);
        // Wrapper and button share the same used width — no leftover gap from a cyclic max-width.
        expect(Math.abs(metrics.wrapWidth - metrics.buttonWidth)).toBeLessThan(1);
        expect(metrics.labelOverflow).toBe('hidden');
        expect(metrics.labelTextOverflow).toBe('ellipsis');
        expect(metrics.surfaceScrollWidth).toBeGreaterThan(metrics.surfaceClientWidth);
        expect(metrics.newChatVisible).toBe(true);

        await shot(page, 'long_title_truncated_header');
    });

    test('header: chat title opens the agent menu; the actions menu switches, renames and creates chats', async ({page}) => {
        const rootId = await startChatViaUi(page, HEADER_CHAT);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});
        const chat = page.getByRole('region', {name: `Chat with ${botDisplayName}`});
        await expect(chat.getByTestId('agent-chat-thread').getByText(HEADER_CHAT.reply)).toBeVisible({timeout: 30000});

        // The header is a <header> landmark named after the agent; in an open chat the h1 is the chat title.
        const header = chat.locator(`header[aria-label="${botDisplayName}"]`);
        await expect(header).toBeVisible();
        await expect(header.getByRole('heading', {level: 1, name: HEADER_CHAT.title, exact: true})).toBeVisible({timeout: 15000});

        // The name button carries the full title and the agent name in its accessible name.
        const trigger = page.getByTestId('agent-chat-menu-button');
        await expect(trigger).toHaveAttribute('aria-label', `${HEADER_CHAT.title}, ${botDisplayName} options`);
        await trigger.click();
        await expect(trigger).toHaveAttribute('aria-expanded', 'true');
        const nameMenu = page.getByRole('menu', {name: `${HEADER_CHAT.title}, ${botDisplayName} options`});
        // The menu has a Recent chats submenu first, then the chat actions. A regular user cannot edit the agent, so no Agent settings.
        await expect(nameMenu.getByRole('menuitem')).toHaveText(['Recent chats', 'New chat', 'Rename chat', 'Archive chat', 'View all agents']);
        await page.keyboard.press('Escape');
        await expect(nameMenu).toHaveCount(0);

        // The Recent chats submenu lists this agent's chats, the open one marked.
        await trigger.click();
        const menu = page.getByRole('menu', {name: `${HEADER_CHAT.title}, ${botDisplayName} options`});
        await menu.getByRole('menuitem', {name: 'Recent chats'}).click();
        const recent = page.getByRole('menu', {name: 'Recent chats'});
        await expect(recent.getByRole('menuitem', {name: HEADER_CHAT.title, exact: true})).toHaveAttribute('aria-current', 'true');
        await expect(menu.getByRole('menuitem', {name: 'Rename chat'})).toBeEnabled();

        // Rename updates the sidebar title.
        await menu.getByRole('menuitem', {name: 'Rename chat'}).click();
        const name = page.getByLabel('Chat name');
        await expect(name).toHaveValue(HEADER_CHAT.title, {timeout: 10000});
        await name.fill(RENAMED_TITLE);
        const renameResponse = page.waitForResponse((r) => r.url().endsWith('/title') && r.request().method() === 'PUT');
        await page.getByRole('button', {name: 'Save'}).click();
        expect((await renameResponse).status()).toBe(200);
        await expect(name).toHaveCount(0);
        await ensureAgentChatsExpanded(page);
        await expect(sidebar(page).getByRole('button', {name: RENAMED_TITLE, exact: true})).toBeVisible({timeout: 15000});
        await expect(header.getByRole('heading', {level: 1, name: RENAMED_TITLE, exact: true})).toBeVisible();

        // New chat from the header's new-chat button.
        await page.getByTestId('agent-chat-new-chat-button').click();
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`));

        // The new-chat state shows the agent name and has no chat to rename or archive.
        await expect(header.getByRole('heading', {level: 1, name: botDisplayName})).toBeVisible();
        await expect(page.getByTestId('agent-chat-new-chat-button')).toHaveCount(0);
        await trigger.click();
        const newMenu = page.getByRole('menu', {name: `${botDisplayName} options`});
        await expect(newMenu.getByRole('menuitem', {name: 'View all agents'})).toBeVisible();
        await expect(newMenu.getByRole('menuitem', {name: 'Rename chat'})).toHaveCount(0);
        await expect(newMenu.getByRole('menuitem', {name: 'Archive chat'})).toHaveCount(0);
        await page.keyboard.press('Escape');
    });

    test('header: Archive chat archives the open chat and lands on a new chat', async ({page}) => {
        const rootId = await startChatViaUi(page, HEADER_ARCHIVE_CHAT);
        await ensureAgentChatsExpanded(page);
        await expect(sidebar(page).getByRole('button', {name: HEADER_ARCHIVE_CHAT.title, exact: true})).toBeVisible({timeout: 30000});

        // Archive chat is enabled once the agent's reply, which carries the conversation id, is in.
        const trigger = page.getByTestId('agent-chat-menu-button');
        const menu = page.getByRole('menu', {name: /options$/});
        await trigger.click();
        await expect(menu.getByRole('menuitem', {name: 'Archive chat'})).toBeEnabled({timeout: 30000});
        await menu.getByRole('menuitem', {name: 'Archive chat'}).click();

        // Cancel keeps the chat.
        const dialog = page.getByRole('dialog', {name: 'Archive chat'});
        await expect(dialog).toContainText(`Archive "${HEADER_ARCHIVE_CHAT.title}"?`);
        await dialog.getByRole('button', {name: 'Cancel'}).click();
        await expect(dialog).toBeHidden();
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}/${rootId}$`));

        await trigger.click();
        await menu.getByRole('menuitem', {name: 'Archive chat'}).click();
        const archiveResponse = page.waitForResponse((r) => r.url().endsWith('/archive'));
        await dialog.getByRole('button', {name: 'Archive'}).click();
        expect((await archiveResponse).status()).toBe(200);
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`), {timeout: 15000});
        await expect(sidebar(page).getByRole('button', {name: HEADER_ARCHIVE_CHAT.title, exact: true})).toHaveCount(0);
        expect(await isListed(rootId)).toBe(false);
    });

    test('sidebar: archiving the open chat lands on a new chat with its agent', async ({page}) => {
        const rootId = await startChatViaUi(page, SIDEBAR_ARCHIVE_CHAT);

        await archiveFromSidebar(page, SIDEBAR_ARCHIVE_CHAT.title!);
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`), {timeout: 15000});
        await expect(newChatComposer(page).getByRole('textbox')).toBeVisible();
        expect(await isListed(rootId)).toBe(false);
    });

    test('sidebar: a chat with a blank title ("New chat" row) is archived without leaving the open chat', async ({page}) => {
        const emptyRootId = await seedThread(EMPTY_TITLE_CHAT);
        const keptRootId = await seedThread(KEPT_CHAT);
        await login(page);
        await page.goto(threadUrl(keptRootId), {waitUntil: 'domcontentloaded'});
        await expect(page.getByTestId('agent-chat-thread').getByText(KEPT_CHAT.reply)).toBeVisible({timeout: 30000});

        await archiveFromSidebar(page, 'New chat');
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}/${keptRootId}$`));
        await expect(sidebar(page).getByRole('button', {name: KEPT_CHAT.title, exact: true})).toBeVisible();
        expect(await isListed(emptyRootId)).toBe(false);
        expect(await isListed(keptRootId)).toBe(true);
    });

    test('Agent settings is offered to an admin and opens the agent editor', async ({page}) => {
        await new MattermostPage(page).login(mattermost.url(), 'admin', 'admin');
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}`, {waitUntil: 'domcontentloaded'});
        const chat = page.getByRole('region', {name: `Chat with ${botDisplayName}`});
        await expect(newChatComposer(page).getByRole('textbox')).toBeEnabled({timeout: 30000});

        const trigger = page.getByTestId('agent-chat-menu-button');
        const menu = page.getByRole('menu', {name: `${botDisplayName} options`});
        await expect.poll(async () => {
            await trigger.click();

            // count() does not auto-wait: let the menu render before counting.
            await expect(menu.getByRole('menuitem', {name: 'View all agents'})).toBeVisible();
            const count = await menu.getByRole('menuitem', {name: 'Agent settings'}).count();
            await page.keyboard.press('Escape');
            await expect(menu).toHaveCount(0);
            return count;
        }, {timeout: 15000}).toBe(1);

        await trigger.click();
        await menu.getByRole('menuitem', {name: 'Agent settings'}).click();

        // The editor opens as a modal over the chat, with its tabs.
        await expect(page.getByRole('tab', {name: 'Configuration'})).toBeVisible({timeout: 15000});

        // The modal sits below the host menu layer (--z-index-menu, 1100) so host and portaled
        // menus opened from the Access tab stack above the modal and stay reachable.
        await page.getByRole('tab', {name: 'Access'}).click();
        const stacking = await page.evaluate(() => {
            const overlay = document.querySelector<HTMLElement>('[data-mm-ai-modal-shell]');
            const modalZ = overlay ? Number(getComputedStyle(overlay).zIndex) : NaN;
            const hostMenuZ = Number(getComputedStyle(document.documentElement).getPropertyValue('--z-index-menu').trim());
            return {modalZ, hostMenuZ};
        });
        expect(stacking.modalZ).toBeLessThan(stacking.hostMenuZ);

        // Open the portaled user picker (Agent admins) and verify an option is hit-testable and selectable over the modal.
        const picker = page.getByRole('combobox', {name: 'Search for people or teams'});
        await picker.click();
        const listbox = page.getByRole('listbox', {name: 'Search for people or teams'});
        const firstOption = listbox.getByRole('option').first();
        await expect(firstOption).toBeVisible({timeout: 10000});

        await expect.poll(async () => {
            const box = await firstOption.boundingBox();
            if (!box) {
                return false;
            }
            return page.evaluate(({x, y}) => {
                const hit = document.elementFromPoint(x, y);
                return Boolean(hit?.closest('[role="listbox"]'));
            }, {x: box.x + (box.width / 2), y: box.y + (box.height / 2)});
        }, {message: 'portaled menu option is hit-testable above the settings modal', timeout: 10000}).toBe(true);

        await firstOption.click();
    });

    test('Skills page: create, edit, pin and delete a skill', async ({page}) => {
        await login(page);
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}`, {waitUntil: 'domcontentloaded'});
        await sidebar(page).getByRole('button', {name: 'Skills'}).click();
        await expect(page).toHaveURL(/\/agents\/prompts$/);
        await expect(page.getByRole('heading', {name: 'Skills', level: 1}).and(page.locator(':not(#global-header *)'))).toBeVisible({timeout: 30000});

        await page.getByRole('button', {name: 'Create new'}).click();
        await page.getByPlaceholder('Enter a title for your skill').fill('Product Page Prompt');
        await page.getByPlaceholder('Enter a brief description').fill('Created on the product page');
        await page.getByPlaceholder('Enter the skill instructions').fill('Summarize {{.Username}} notes');
        await page.getByRole('button', {name: 'Save', exact: true}).click();

        const open = page.getByRole('button', {name: 'Open skill Product Page Prompt'});
        await expect(open).toBeVisible({timeout: 10000});
        await shot(page, '04_custom_prompts');

        // Edit.
        await open.click();
        const title = page.getByPlaceholder('Enter a title for your skill');
        await expect(title).toHaveValue('Product Page Prompt');
        await title.fill('Product Page Prompt Edited');
        await page.getByRole('button', {name: 'Save', exact: true}).click();
        await expect(page.getByRole('button', {name: 'Open skill Product Page Prompt Edited'})).toBeVisible({timeout: 10000});

        // Pin (persisted server side).
        await page.getByRole('button', {name: 'Pin skill'}).click();
        await expect(page.getByRole('button', {name: 'Unpin skill'})).toHaveAttribute('aria-pressed', 'true');
        const client = await mattermost.getClient(username, password);
        const prompts = await (await fetch(`${mattermost.url()}/plugins/mattermost-ai/custom-prompts`, {
            headers: {Authorization: `Bearer ${client.getToken()}`},
        })).json();
        const created = prompts.find((p: {name: string}) => p.name === 'Product Page Prompt Edited');
        expect(created).toBeTruthy();
        await expect.poll(async () => {
            const pins = await (await fetch(`${mattermost.url()}/plugins/mattermost-ai/custom-prompts/pins`, {
                headers: {Authorization: `Bearer ${client.getToken()}`},
            })).json();
            return pins;
        }).toContain(created.id);

        // Delete with confirmation: cancel keeps it, confirm removes it.
        await page.getByRole('button', {name: 'Open skill Product Page Prompt Edited'}).click();
        await page.getByRole('button', {name: 'Delete', exact: true}).click();
        const dialog = page.getByRole('dialog', {name: 'Delete skill'});
        await expect(dialog).toBeVisible();
        await dialog.getByRole('button', {name: 'Cancel'}).click();
        await expect(dialog).toBeHidden();
        await page.getByRole('button', {name: 'Delete', exact: true}).click();
        await page.getByRole('dialog', {name: 'Delete skill'}).getByRole('button', {name: 'Delete'}).click();
        await expect(page.getByRole('button', {name: 'Open skill Product Page Prompt Edited'})).toHaveCount(0, {timeout: 10000});
    });

    test('the same thread is visible in the Channels DM and the stock DM view still works', async ({page}) => {
        const rootId = await seedThread(DM_CHAT);
        await login(page);
        await page.goto(`${mattermost.url()}/${teamName}/messages/@${AIMOCK_BOT_NAME}`, {waitUntil: 'domcontentloaded'});

        // Hosts with registerChannelViewComponent show the agent chat here (agent-dm-channel-view.spec.ts); this checks the plain messages.
        await showAgentDMAsMessages(page, dmChannelId);

        const channelView = page.getByTestId('channel_view');
        const messages = channelView.getByTestId('post-message-text');
        await expect(messages.getByText(DM_CHAT.prompt, {exact: true})).toBeVisible({timeout: 30000});

        // With collapsed reply threads the DM shows the root; the bot reply is in its thread. The DM
        // holds other tests' threads too, so use this thread's own root post.
        const rootPost = channelView.locator(`#post_${rootId}`);
        await rootPost.getByRole('button', {name: /1 reply/i}).click();
        await expect(page.locator('#rhsContainer').getByText(DM_CHAT.reply)).toBeVisible({timeout: 15000});
        await expect(page.locator('#rhsContainer').getByText(DM_CHAT.prompt, {exact: true})).toBeVisible();

        // Stock composer still posts into the DM.
        const textbox = page.getByTestId('post_textbox');
        await expect(textbox).toBeEnabled();
        await textbox.fill('stock dm composer still works');
        await textbox.press('Enter');
        await expect(messages.getByText('stock dm composer still works')).toBeVisible();
    });

    test('Enter sends from the thread reply composer', async ({page}) => {
        const rootId = await seedThread(ENTER_REPLY_CHAT);
        await login(page);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});

        const reply = replyComposer(page);
        await expect(reply).toBeEnabled({timeout: 30000});
        await reply.fill('reply sent with enter');
        await reply.press('Enter');
        await expect(page.getByTestId('agent-chat-thread').getByTestId('post-message-text').getByText('reply sent with enter')).toBeVisible({timeout: 30000});

        // Cleared and focused, ready for the next reply.
        await expect(reply).toHaveValue('');
        await expect(reply).toBeFocused();
    });

    test('the reply composer autocompletes @mentions and :emoji:, and Enter sends once the list is closed', async ({page}) => {
        const rootId = await seedThread(COMPLETE_CHAT);
        await login(page);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});

        const thread = page.getByTestId('agent-chat-thread');
        const reply = replyComposer(page);
        const suggestions = page.locator('#suggestionList');
        await expect(reply).toBeEnabled({timeout: 30000});

        // "@" opens the mention list; Enter picks the user instead of sending.
        await reply.pressSequentially(`mention @${AIMOCK_BOT_NAME.slice(0, 3)}`);
        await expect(suggestions.getByText(`@${AIMOCK_BOT_NAME}`).first()).toBeVisible({timeout: 15000});
        await reply.press('Enter');
        await expect(reply).toHaveValue(`mention @${AIMOCK_BOT_NAME} `);
        await expect(suggestions).toHaveCount(0);

        // ":smi" offers emoji the same way.
        await reply.pressSequentially(':smi');
        await expect(suggestions).toBeVisible({timeout: 15000});
        await reply.press('Enter');
        // The host inserts the emoji itself (or its :name: where it can't).
        await expect(reply).toHaveValue(new RegExp(`^mention @${AIMOCK_BOT_NAME} (?!:smi )\\S+ $`, 'u'));
        await expect(suggestions).toHaveCount(0);

        // With the list closed, Enter sends.
        await reply.press('Enter');
        await expect(thread.getByTestId('post-message-text').filter({hasText: `mention @${AIMOCK_BOT_NAME}`})).toBeVisible({timeout: 30000});
        await expect(reply).toHaveValue('');
    });

    test('while the agent replies, the reply\'s own Stop control stops it', async ({page}) => {
        const rootId = await seedThread(STOP_CHAT);
        await login(page);
        await page.goto(threadUrl(rootId), {waitUntil: 'domcontentloaded'});

        const thread = page.getByTestId('agent-chat-thread');
        const reply = replyComposer(page);
        await expect(reply).toBeEnabled({timeout: 30000});
        await reply.fill(STOP_PROMPT);
        await reply.press('Enter');

        const stoppedPost = thread.getByTestId('llm-bot-post').last();
        const stop = thread.getByTestId('StopGeneratingButton').or(stoppedPost.getByTestId('stop-generating-button'));
        await expect(stop).toBeVisible({timeout: 30000});
        await stop.click();

        await expect(stoppedPost.getByTestId('llm-bot-generation-stopped')).toBeVisible({timeout: 15000});
        await expect(stop).toHaveCount(0);
        await expect(stoppedPost).not.toContainText(STOP_TAIL);
    });

    test('a file dropped on the chat goes to the host composer and out with the first message', async ({page}) => {
        await login(page);
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}`, {waitUntil: 'domcontentloaded'});

        const composer = newChatComposer(page);
        const textbox = composer.getByRole('textbox');
        await expect(textbox).toBeEnabled({timeout: 30000});
        await expect(composer.locator('input[type="file"]')).toBeAttached({timeout: 30000});

        // Host FileDropZone shipped in Mattermost 12.3; older servers use LegacyAgentChatDropZone.
        // Drop the legacy branch once min_server_version moves past 12.3.
        const hasHostDropZone = await page.evaluate(() => Boolean((window as unknown as {WebappUtils?: {components?: {FileDropZone?: unknown}}}).WebappUtils?.components?.FileDropZone));

        const dataTransfer = await page.evaluateHandle(({name, body}) => {
            const dt = new DataTransfer();
            dt.items.add(new File([body], name, {type: 'text/plain'}));
            return dt;
        }, {name: ATTACH_FILE, body: 'attached from the product view'});
        const zone = hasHostDropZone ? '.agent-chat-file-drop-zone' : '[data-testid="agent-chat-file-drop-zone"]';
        const overlay = hasHostDropZone ? page.locator(`${zone} .file-overlay`) : page.getByTestId('agent-chat-drop-overlay');
        await page.dispatchEvent(zone, 'dragenter', {dataTransfer});
        await expect(overlay).toBeVisible();
        await page.dispatchEvent(zone, 'dragover', {dataTransfer});
        await page.dispatchEvent(zone, 'drop', {dataTransfer});
        await expect(overlay).not.toBeVisible();

        // The host shows the file in its composer and finishes the upload before the message can go out.
        await expect(composer.locator('.file-preview__container')).toContainText(ATTACH_FILE, {timeout: 30000});
        await expect(composer.locator('.post-image__uploadingTxt')).toHaveCount(0, {timeout: 30000});

        await textbox.fill(ATTACH_PROMPT);
        await composer.getByTestId('SendMessageButton').click();
        await expect(page).toHaveURL(new AgentChatPage(page).threadUrlPattern(botUserId), {timeout: 15000});

        // The user's root post carries the file.
        const thread = page.getByTestId('agent-chat-thread');
        const newRootId = new URL(page.url()).pathname.split('/').pop()!;
        const userPost = thread.locator(`#rhsPost_${newRootId}`);
        await expect(userPost.getByText(ATTACH_PROMPT, {exact: true})).toBeVisible({timeout: 30000});
        await expect(userPost.getByText(ATTACH_FILE)).toBeVisible({timeout: 30000});

        const client = await mattermost.getClient(username, password);
        const root = await client.getPost(newRootId);
        expect(root.file_ids).toHaveLength(1);
    });

    test('Enter sends from the new-chat composer', async ({page}) => {
        await login(page);
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}`, {waitUntil: 'domcontentloaded'});

        const textbox = newChatComposer(page).getByRole('textbox');
        await expect(textbox).toBeEnabled({timeout: 30000});
        await textbox.fill(ENTER_PROMPT);

        // Shift+Enter adds a newline instead of sending.
        await textbox.press('Shift+Enter');
        await expect(textbox).toHaveValue(`${ENTER_PROMPT}\n`);
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`));
        await new AgentChatPage(page).pressEnterUntilSent(botUserId);

        await expect(page.getByTestId('agent-chat-thread').getByTestId('post-message-text').getByText(ENTER_PROMPT, {exact: true})).toBeVisible({timeout: 30000});

        // The draft is cleared, so going back to a new chat starts empty.
        await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/chat/${botUserId}`, {waitUntil: 'domcontentloaded'});
        await expect(newChatComposer(page).getByRole('textbox')).toHaveValue('', {timeout: 30000});
    });

    test('scrolled up while the agent answers, a jump button appears above the composer and scrolls back down', async ({page}) => {
        test.setTimeout(120000);
        await login(page);
        const chatPage = new AgentChatPage(page);
        await chatPage.openNewChat(mattermost.url(), botUserId);
        await chatPage.sendNewChat(botUserId, JUMP_PROMPT);

        const thread = page.getByTestId('agent-chat-thread');
        const scroller = thread.locator('#threadViewerScrollContainer');
        const jump = thread.getByTestId('jump-to-latest');
        const distance = () => scroller.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight);

        // Once the reply has outgrown the view, scroll to the top while it is still streaming.
        await expect.poll(() => scroller.evaluate((el) => el.scrollHeight - el.clientHeight), {timeout: 30000}).toBeGreaterThan(300);
        await scroller.evaluate((el) => {
            el.scrollTop = 0;
        });
        await expect(jump).toHaveAttribute('data-visible', 'true');
        await expect(jump.getByRole('button', {name: new RegExp(`${botDisplayName} is responding`)})).toBeVisible();
        await expect(jump).not.toContainText('responding');

        // It floats above the composer, not over it.
        const jumpBox = (await jump.boundingBox())!;
        const composerBox = (await replyComposerBox(page).boundingBox())!;
        expect(jumpBox.y + jumpBox.height).toBeLessThanOrEqual(composerBox.y);

        // One click goes to the newest text and the button leaves.
        await jump.getByRole('button').click();
        await expect.poll(distance, {timeout: 10000}).toBeLessThan(120);
        await expect(jump).toHaveAttribute('data-visible', 'false');

        // Let the reply finish so later tests start from an idle agent.
        await expect(thread.getByText(JUMP_LAST)).toBeVisible({timeout: 60000});
    });

    test('a chat whose agent is answering shows the wave in the sidebar until the reply finishes', async ({page}) => {
        test.setTimeout(120000);
        await login(page);
        const chatPage = new AgentChatPage(page);
        await chatPage.openNewChat(mattermost.url(), botUserId);
        await chatPage.sendNewChat(botUserId, BUSY_PROMPT);
        const busyUrl = page.url();

        // The wave shows on the chat's row while its agent is answering, open or not.
        await ensureAgentChatsExpanded(page);
        const indicator = sidebar(page).getByTestId('thread-generating');
        await expect(indicator).toHaveCount(1);

        // Leave for a new chat while the reply is still streaming: the busy chat's row still shows it.
        await sidebar(page).getByRole('button', {name: `New chat with ${botDisplayName}`}).click();
        await expect(page).toHaveURL(new RegExp(`/agents/chat/${botUserId}$`));
        await expect(indicator).toHaveCount(1);

        // It goes when the reply has finished.
        await expect(indicator).toHaveCount(0, {timeout: 60000});

        // Coming back shows the finished reply.
        await page.goto(busyUrl, {waitUntil: 'domcontentloaded'});
        await expect(page.getByTestId('agent-chat-thread').getByText(BUSY_TAIL)).toBeVisible({timeout: 30000});
    });

    test.describe('sidebar "+" menu', () => {
        const addButton = (page: Page) => sidebar(page).getByRole('button', {name: 'Add agent or chat'});
        const addMenu = (page: Page) => page.getByRole('menu', {name: 'Add agent or chat'});

        test('"Create new agent" opens the create form; Back and Escape return to the list', async ({page}) => {
            await new MattermostPage(page).login(mattermost.url(), 'admin', 'admin');
            await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/all`, {waitUntil: 'domcontentloaded'});

            await addButton(page).click();
            await expect(addMenu(page).getByRole('menuitem')).toHaveText(['New chat', 'Create new agent']);
            await page.keyboard.press('Escape');

            for (const leave of ['back', 'escape'] as const) {
                await addButton(page).click();
                await addMenu(page).getByRole('menuitem', {name: 'Create new agent'}).click();
                await expect(page).toHaveURL(/\/plug\/mattermost-ai\/agents\/all\/new$/);
                const back = page.getByRole('button', {name: /Back/});
                await expect(back).toBeVisible({timeout: 15000});

                if (leave === 'back') {
                    await back.click();
                } else {
                    await page.keyboard.press('Escape');
                }
                await expect(page).toHaveURL(/\/plug\/mattermost-ai\/agents\/all$/);
                await expect(page.getByPlaceholder('Search agents...')).toBeVisible();
            }
        });

        test('"Create new agent" is hidden for a user who cannot create agents', async ({page}) => {
            // Regular users can create agents by default; take that away for this test only.
            await mattermost.revokeManageOwnAgentFromSystemUser();
            try {
                await login(page);
                await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/all`, {waitUntil: 'domcontentloaded'});
                await addButton(page).click();
                const menu = addMenu(page);
                await expect(menu.getByRole('menuitem', {name: 'New chat'})).toBeVisible();
                await expect(menu.getByRole('menuitem', {name: 'Create new agent'})).toHaveCount(0);
            } finally {
                await mattermost.grantSelfServiceAgentPermissions();
            }
        });

        test('"New chat" lists the agents and choosing one opens its new-chat composer', async ({page}) => {
            await login(page);
            await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/all`, {waitUntil: 'domcontentloaded'});
            await addButton(page).click();
            await addMenu(page).getByRole('menuitem', {name: 'New chat'}).click();
            const agents = page.getByRole('menu', {name: 'Choose an agent'});
            await agents.getByRole('menuitem', {name: botDisplayName}).click();
            await expect(page).toHaveURL(new RegExp(`/plug/mattermost-ai/agents/chat/${botUserId}$`));
            await expect(newChatComposer(page).getByRole('textbox')).toBeEnabled({timeout: 30000});
            await expect(addMenu(page)).toHaveCount(0);
        });

        test('the agents submenu shows loading and empty states', async ({page}) => {
            let release: () => void = () => undefined;
            const gate = new Promise<void>((resolve) => {
                release = resolve;
            });
            let emptyList = false;
            await page.route('**/plugins/mattermost-ai/ai_bots', async (route) => {
                await gate;
                const response = await route.fetch();
                const body = await response.json();
                await route.fulfill({response, json: emptyList ? {...body, bots: []} : body});
            });

            await login(page);
            await page.goto(`${mattermost.url()}/plug/mattermost-ai/agents/all`, {waitUntil: 'domcontentloaded'});
            await addButton(page).click();
            await addMenu(page).getByRole('menuitem', {name: 'New chat'}).click();
            const agents = page.getByRole('menu', {name: 'Choose an agent'});
            await expect(agents.getByText('Loading agents…')).toBeVisible();

            emptyList = true;
            release();
            await expect(agents.getByRole('menuitem', {name: 'No agents available'})).toBeDisabled({timeout: 15000});
        });
    });
});
