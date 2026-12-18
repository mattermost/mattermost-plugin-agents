// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {deflateSync} from 'node:zlib';

import {expect} from '@playwright/test';
import {containerTest} from 'helpers/container-fixture';

import MattermostContainer from 'helpers/mmcontainer';
import {MattermostPage} from 'helpers/mm';
import {
    OpenAIMockContainer,
    RunOpenAIMocks,
    buildChatCompletionMockRule,
    buildTextResponse,
    normalizeChatCompletionMockPath,
    titleGenerationMockRule,
} from 'helpers/openai-mock';
import {RunAIMockContainer} from 'helpers/plugincontainer';

const username = 'regularuser';
const password = 'regularuser';
// OpenAI's documented hard side cap is 65535px; a 1-pixel-taller image is omitted.
const openaiMaxImageDimension = 65535;
const oversizedSide = openaiMaxImageDimension + 1;
const tallRootMessage = `Project status image for thread summarization (1 × ${oversizedSide} pixels)`;
const tallSummaryResponse = `Thread summary completed. One oversized image was omitted because it exceeds the ${openaiMaxImageDimension} pixel limit.`;
const tallOmissionContext = `Image omitted because its dimensions (1x${oversizedSide})`;
// Mattermost previews resize width to 1920px but do not cap height, so a tall
// 1x65536 PNG still exceeds the provider's pixel limit and must be omitted,
// whereas a wide 65536x1 PNG is resized into a 1920px-wide preview and sent.
const oversizedTallPNG = grayscalePNG(1, oversizedSide);
const wideRootMessage = `Wide panorama image for preview delivery (${oversizedSide} × 1 pixels)`;
const wideSummaryResponse = 'Thread summary completed using the resized Mattermost preview image.';
const oversizedWidePNG = grayscalePNG(oversizedSide, 1);

function crc32(data: Buffer): number {
    let crc = 0xffffffff;
    for (const byte of data) {
        crc ^= byte;
        for (let i = 0; i < 8; i++) {
            crc = (crc >>> 1) ^ (crc & 1 ? 0xedb88320 : 0);
        }
    }
    return (crc ^ 0xffffffff) >>> 0;
}

function pngChunk(type: string, data: Buffer): Buffer {
    const typeBuf = Buffer.from(type, 'ascii');
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])));
    return Buffer.concat([len, typeBuf, data, crc]);
}

function grayscalePNG(width: number, height: number): Buffer {
    const raw = Buffer.alloc((width + 1) * height, 0xff);
    for (let y = 0; y < height; y++) {
        raw[y * (width + 1)] = 0;
    }
    const ihdr = Buffer.alloc(13);
    ihdr.writeUInt32BE(width, 0);
    ihdr.writeUInt32BE(height, 4);
    ihdr[8] = 8;
    return Buffer.concat([
        Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
        pngChunk('IHDR', ihdr),
        pngChunk('IDAT', deflateSync(raw)),
        pngChunk('IEND', Buffer.alloc(0)),
    ]);
}

function pngWidthFromDataURL(body: string): number | null {
    const match = /data:image\/png;base64,([A-Za-z0-9+/=]+)/.exec(body);
    if (!match) {
        return null;
    }
    const buf = Buffer.from(match[1], 'base64');
    if (buf.length < 24) {
        return null;
    }
    return buf.readUInt32BE(16);
}

const test = containerTest(async (own) => {
    const mattermost = own(await RunAIMockContainer({
        bot: {
            enableVision: true,
        },
    }));
    const openAIMock = own(await RunOpenAIMocks(mattermost.network));
    return {mattermost, openAIMock};
});

let mattermost: MattermostContainer;
let openAIMock: OpenAIMockContainer;

test.beforeAll(async ({containers}) => {
    ({mattermost, openAIMock} = containers);
});

test('summarizes a channel thread after omitting an oversized tall image', async ({page}) => {
    await openAIMock.addMocks([
        buildChatCompletionMockRule(buildTextResponse(tallSummaryResponse), {
            bodyContains: tallOmissionContext,
        }),
        normalizeChatCompletionMockPath({
            request: {
                method: 'POST',
                path: '/v1/chat/completions',
                body: {
                    matcher: 'ShouldContainSubstring',
                    value: 'data:image/',
                },
            },
            context: {times: 100},
            response: {
                status: 400,
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    error: {
                        message: `At least one image dimension exceeds ${openaiMaxImageDimension} pixels`,
                        type: 'invalid_request_error',
                    },
                }),
            },
        }),
        titleGenerationMockRule(),
    ]);

    const userClient = await mattermost.getClient(username, password);
    const team = await userClient.getTeamByName('test');
    const channel = await userClient.getChannelByName(team.id, 'town-square');
    const form = new FormData();
    form.append('channel_id', channel.id);
    form.append('files', new Blob([oversizedTallPNG], {type: 'image/png'}), 'oversized-tall.png');
    const upload = await userClient.uploadFile(form);
    await userClient.createPost({
        channel_id: channel.id,
        message: tallRootMessage,
        file_ids: [upload.file_infos[0].id],
    });

    const mmPage = new MattermostPage(page);
    await mmPage.login(mattermost.url(), username, password);
    await page.goto(`${mattermost.url()}/test/channels/town-square`);

    const rootPost = page.getByText(tallRootMessage, {exact: true});
    await expect(rootPost).toBeVisible();
    await rootPost.hover();
    await page.getByRole('button', {name: 'reply'}).click();

    const thread = page.getByRole('region', {name: 'Thread Town Square'});
    await thread.getByRole('textbox', {name: 'Reply to this thread...'}).fill('@aimock Please summarize this thread.');
    await thread.getByRole('button', {name: 'Send Now'}).click();

    await expect(thread.getByText(tallSummaryResponse, {exact: true})).toBeVisible({timeout: 30000});
    await expect(thread.getByText(/Sorry! An error occurred while accessing the LLM/)).not.toBeVisible();

    const historyResponse = await fetch(
        `http://localhost:${openAIMock.container.getMappedPort(8081)}/history`,
    );
    expect(historyResponse.ok).toBe(true);
    const history = await historyResponse.json() as Array<{request?: {body?: unknown}}>;
    const requestBodies = history.map((entry) => JSON.stringify(entry.request?.body ?? ''));
    expect(requestBodies.some((body) => body.includes(tallOmissionContext))).toBe(true);
    expect(requestBodies.every((body) => !body.includes('data:image/'))).toBe(true);
});

test('sends the resized Mattermost preview for a wide image instead of the oversized original', async ({page}) => {
    await openAIMock.resetMocks();
    await openAIMock.addMocks([
        buildChatCompletionMockRule(buildTextResponse(wideSummaryResponse), {
            bodyContains: 'data:image/png;base64,',
        }),
        titleGenerationMockRule(),
    ]);

    const userClient = await mattermost.getClient(username, password);
    const team = await userClient.getTeamByName('test');
    const channel = await userClient.getChannelByName(team.id, 'town-square');
    const form = new FormData();
    form.append('channel_id', channel.id);
    form.append('files', new Blob([oversizedWidePNG], {type: 'image/png'}), 'oversized-wide.png');
    const upload = await userClient.uploadFile(form);
    await userClient.createPost({
        channel_id: channel.id,
        message: wideRootMessage,
        file_ids: [upload.file_infos[0].id],
    });

    const mmPage = new MattermostPage(page);
    await mmPage.login(mattermost.url(), username, password);
    await page.goto(`${mattermost.url()}/test/channels/town-square`);

    const rootPost = page.getByText(wideRootMessage, {exact: true});
    await expect(rootPost).toBeVisible();
    await rootPost.hover();
    await page.getByRole('button', {name: 'reply'}).click();

    const thread = page.getByRole('region', {name: 'Thread Town Square'});
    await thread.getByRole('textbox', {name: 'Reply to this thread...'}).fill('@aimock Please describe this panorama.');
    await thread.getByRole('button', {name: 'Send Now'}).click();

    await expect(thread.getByText(wideSummaryResponse, {exact: true})).toBeVisible({timeout: 30000});
    await expect(thread.getByText(/Sorry! An error occurred while accessing the LLM/)).not.toBeVisible();

    const historyResponse = await fetch(
        `http://localhost:${openAIMock.container.getMappedPort(8081)}/history`,
    );
    expect(historyResponse.ok).toBe(true);
    const history = await historyResponse.json() as Array<{request?: {body?: unknown}}>;
    const requestBodies = history.map((entry) => JSON.stringify(entry.request?.body ?? ''));
    const imageBody = requestBodies.find((body) => body.includes('data:image/png;base64,'));
    expect(imageBody).toBeDefined();
    const sentWidth = pngWidthFromDataURL(imageBody ?? '');
    expect(sentWidth).not.toBeNull();
    expect(sentWidth!).toBeLessThanOrEqual(1920);
});
