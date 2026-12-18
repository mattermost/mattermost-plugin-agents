// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {expect} from '@playwright/test';
import {containerTest} from 'helpers/container-fixture';
import type {Page} from '@playwright/test';

import RunContainer from 'helpers/plugincontainer';
import MattermostContainer from 'helpers/mmcontainer';
import {MattermostPage} from 'helpers/mm';
import {AIPlugin} from 'helpers/ai-plugin';
import {OpenAIMockContainer, RunOpenAIMocks} from 'helpers/openai-mock';

const username = 'regularuser';
const password = 'regularuser';

const test = containerTest(async (own) => {
    const mattermost = own(await RunContainer());
    const openAIMock = own(await RunOpenAIMocks(mattermost.network));
    return { mattermost, openAIMock };
});

let mattermost: MattermostContainer;
let openAIMock: OpenAIMockContainer;

test.beforeAll(async ({ containers }) => {
    ({ mattermost, openAIMock } = containers);
});

async function setupTestPage(page: Page) {
    const mmPage = new MattermostPage(page);
    const aiPlugin = new AIPlugin(page);
    await mmPage.login(mattermost.url(), username, password);
    await aiPlugin.openRHS();
    return {mmPage, aiPlugin};
}

// Host FileDropZone shipped in Mattermost 12.3; older servers use LegacyAgentChatDropZone.
// Drop the legacy branch once min_server_version moves past 12.3.
async function hostHasFileDropZone(page: Page) {
    return page.evaluate(() => Boolean((window as unknown as {WebappUtils?: {components?: {FileDropZone?: unknown}}}).WebappUtils?.components?.FileDropZone));
}

test.describe('Agents RHS drag-and-drop file upload', () => {
    test('drops a file onto the RHS new chat, attaches it to the host composer and sends it with the message', async ({page}) => {
        const {aiPlugin} = await setupTestPage(page);
        const hasHostDropZone = await hostHasFileDropZone(page);

        const rhs = aiPlugin.getRhsContainer();
        await expect(rhs).toBeVisible();
        const composer = rhs.getByTestId('agent-chat-new-composer');

        // The host composer offers attachments once the bot DM channel is ready.
        await aiPlugin.expectComposerUploadsReady(composer);

        const zoneSelector = hasHostDropZone ? '.rhs-file-drop-zone' : '[data-testid="rhs-file-drop-zone"]';
        const overlay = hasHostDropZone ? rhs.locator(`${zoneSelector} .file-overlay`) : rhs.getByTestId('agent-chat-drop-overlay');
        const dataTransfer = await page.evaluateHandle(
            ({name, type, body}) => {
                const dt = new DataTransfer();
                dt.items.add(new File([body], name, {type}));
                return dt;
            },
            {name: 'agents-dnd.txt', type: 'text/plain', body: 'hello from the agents drag-and-drop test'},
        );

        await page.dispatchEvent(zoneSelector, 'dragenter', {dataTransfer});
        await expect(overlay).toBeVisible();
        await page.dispatchEvent(zoneSelector, 'dragover', {dataTransfer});
        await page.dispatchEvent(zoneSelector, 'drop', {dataTransfer});

        // The drop zone hands the file to the host composer, which shows and uploads it.
        await expect(composer.locator('.file-preview__container')).toContainText('agents-dnd.txt', {timeout: 30000});
        await expect(composer.locator('.post-image__uploadingTxt')).toHaveCount(0, {timeout: 30000});
        await expect(overlay).not.toBeVisible();

        await aiPlugin.sendMessage('message with a dropped file');

        // The RHS opens the new thread; the user's post carries the file.
        const thread = rhs.getByTestId('rhs-thread');
        await expect(thread.getByTestId('post-message-text').getByText('message with a dropped file')).toBeVisible({timeout: 30000});
        await expect(thread.getByText('agents-dnd.txt')).toBeVisible({timeout: 30000});
    });

    test('a drag that carries no files shows no drop overlay', async ({page}) => {
        const {aiPlugin} = await setupTestPage(page);
        const hasHostDropZone = await hostHasFileDropZone(page);
        const rhs = aiPlugin.getRhsContainer();
        await aiPlugin.expectComposerUploadsReady(rhs);

        const zoneSelector = hasHostDropZone ? '.rhs-file-drop-zone' : '[data-testid="rhs-file-drop-zone"]';
        const overlay = hasHostDropZone ? rhs.locator(`${zoneSelector} .file-overlay`) : rhs.getByTestId('agent-chat-drop-overlay');
        const dataTransfer = await page.evaluateHandle(() => {
            const dt = new DataTransfer();
            dt.setData('text/plain', 'just text');
            return dt;
        });
        await page.dispatchEvent(zoneSelector, 'dragenter', {dataTransfer});
        await expect(overlay).not.toBeVisible();
    });
});
