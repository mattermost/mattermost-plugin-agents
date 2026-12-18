// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {test, expect, Page} from '@playwright/test';

import {AgentAPIHelper} from 'helpers/agent-api';
import {AgentPageHelper} from 'helpers/agent-page';
import {chooseCompassOption} from 'helpers/compass-select';
import {containerTest} from 'helpers/container-fixture';
import {MattermostPage} from 'helpers/mm';
import {RunOpenAIMocks} from 'helpers/openai-mock';
import RunSystemConsoleContainer, {adminUsername, adminPassword} from 'helpers/system-console-container';

const providerConfigTestTimeoutMs = 180000;

type ProviderFixtureConfig = Parameters<typeof RunSystemConsoleContainer>[0];

function createCompatibleService(overrides: Record<string, unknown> = {}) {
    return {
        id: 'compatible-service',
        name: 'Compatible Service',
        type: 'openaicompatible',
        apiKey: 'mock-compatible-key',
        apiURL: 'http://openai:8080',
        defaultModel: 'gpt-mock',
        tokenLimit: 16384,
        outputTokenLimit: 4096,
        streamingTimeoutSeconds: 30,
        useResponsesAPI: false,
        ...overrides,
    };
}

function createOpenAIService(overrides: Record<string, unknown> = {}) {
    return {
        id: 'openai-service',
        name: 'OpenAI Service',
        type: 'openai',
        apiKey: 'mock-openai-key',
        apiURL: 'http://openai:8080',
        defaultModel: 'gpt-mock',
        tokenLimit: 16384,
        outputTokenLimit: 4096,
        streamingTimeoutSeconds: 30,
        useResponsesAPI: false,
        ...overrides,
    };
}

function createAnthropicService(overrides: Record<string, unknown> = {}) {
    return {
        id: 'anthropic-service',
        name: 'Anthropic Service',
        type: 'anthropic',
        apiKey: 'mock-anthropic-key',
        apiURL: 'http://openai:8080',
        defaultModel: 'claude-3-7-sonnet',
        tokenLimit: 16384,
        outputTokenLimit: 8192,
        ...overrides,
    };
}

async function stubAgentModelFetch(page: Page): Promise<void> {
    await page.context().route(/\/plugins\/mattermost-ai\/agents\/models\/fetch(\?.*)?$/, async (route) => {
        if (route.request().method() !== 'POST') {
            await route.continue();
            return;
        }
        await route.fulfill({
            status: 200,
            contentType: 'application/json',
            body: '[]',
        });
    });
}

const providerTest = (config: ProviderFixtureConfig) => containerTest(async (own) => {
    const mattermost = own(await RunSystemConsoleContainer(config));
    own(await RunOpenAIMocks(mattermost.network));
    return {mattermost};
});

const validationTest = providerTest({
    services: [
        createCompatibleService({
            id: 'validation-service',
            name: 'Validation Service',
        }),
    ],
    bots: [],
});

const openAIDirectTest = providerTest({
    services: [
        createOpenAIService({
            id: 'openai-direct-service',
            name: 'OpenAI Direct Service',
            useResponsesAPI: false,
        }),
    ],
    bots: [],
});

const compatibleMigrationTest = providerTest({
    services: [
        createCompatibleService({
            id: 'responses-service',
            name: 'Responses Compatible Service',
            useResponsesAPI: true,
        }),
        createCompatibleService({
            id: 'plain-service',
            name: 'Plain Compatible Service',
            useResponsesAPI: false,
        }),
    ],
    legacyBots: [
        {
            id: 'legacy-openai-bot',
            name: 'legacyresponsesbot',
            displayName: 'Legacy Responses Agent',
            serviceID: 'responses-service',
            customInstructions: 'You are a helpful migration test agent.',
            enableVision: true,
            disableTools: false,
            enabledNativeTools: ['web_search'],
            reasoningEnabled: true,
            reasoningEffort: 'high',
        },
    ],
});

const anthropicMigrationTest = providerTest({
    services: [
        createAnthropicService(),
    ],
    legacyBots: [
        {
            id: 'legacy-anthropic-bot',
            name: 'legacyanthropicbot',
            displayName: 'Legacy Anthropic Agent',
            serviceID: 'anthropic-service',
            customInstructions: 'You are a thoughtful migration test agent.',
            enableVision: true,
            disableTools: false,
            enabledNativeTools: ['web_search'],
            reasoningEnabled: true,
            thinkingBudget: 2048,
            structuredOutputEnabled: false,
        },
    ],
});

test.describe('Agent provider configuration', () => {
    validationTest('shows validation errors for required fields and invalid usernames in the agent builder', async ({page, containers: {mattermost: mm}}) => {
        test.setTimeout(providerConfigTestTimeoutMs);

        const mmPage = new MattermostPage(page);
        const agentPage = new AgentPageHelper(page);

        await stubAgentModelFetch(page);
        await mmPage.login(mm.url(), adminUsername, adminPassword);
        await agentPage.navigateToAgents(mm.url());
        await agentPage.getCreateButton().click();
        await agentPage.waitForModal();

        await agentPage.getModalSaveButton().click();

        await expect(page.getByText('Display name is required')).toBeVisible({timeout: 10000});
        await expect(page.getByText('Username is required')).toBeVisible({timeout: 10000});
        await expect(agentPage.getAIServiceSelect()).toHaveText('Validation Service');

        await agentPage.getDisplayNameInput().fill('Validation Agent');
        await agentPage.getUsernameInput().fill('Invalid Name');
        await chooseCompassOption(agentPage.getAIServiceSelect(), 'Validation Service');
        await agentPage.getModalSaveButton().click();

        await expect(page.getByText('Username must start with a letter and contain only lowercase letters, numbers, periods, hyphens, and underscores')).toBeVisible({
            timeout: 10000,
        });
    });

    openAIDirectTest('creates direct OpenAI agents with native tools on by default and no structured output control', async ({page, containers: {mattermost: mm}}) => {
        test.setTimeout(providerConfigTestTimeoutMs);

        const mmPage = new MattermostPage(page);
        const agentPage = new AgentPageHelper(page);

        await stubAgentModelFetch(page);
        await mmPage.login(mm.url(), adminUsername, adminPassword);
        await agentPage.navigateToAgents(mm.url());
        await agentPage.getCreateButton().click();
        await agentPage.waitForModal();

        await agentPage.getDisplayNameInput().fill('Direct OpenAI Agent');
        await agentPage.getUsernameInput().fill('directopenaibot');
        await chooseCompassOption(agentPage.getAIServiceSelect(), 'OpenAI Direct Service');

        await agentPage.getModalSaveButton().click();
        await agentPage.waitForModalClosed();
        await expect(agentPage.getAgentRowByName('Direct OpenAI Agent')).toBeVisible({timeout: 15000});

        await agentPage.openAgentActions('Direct OpenAI Agent');
        await agentPage.clickEditAction('Direct OpenAI Agent');
        await agentPage.waitForModal();
        await agentPage.expandAdvancedConfiguration();

        await expect(agentPage.getNativeToolsSection('Native OpenAI Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getNativeToolCheckbox('Native OpenAI Tools')).toBeChecked();
        await expect(agentPage.getReasoningEffortSelect()).toBeVisible({timeout: 10000});

        // Structured output is a per-service policy now; the agent editor must not offer it.
        await expect(page.getByText('Structured Output', {exact: true})).toHaveCount(0);
    });

    compatibleMigrationTest('edits migrated OpenAI-compatible settings from the agent builder', async ({page, containers: {mattermost: mm}}) => {
        test.setTimeout(providerConfigTestTimeoutMs);

        // The activation migration made the agent and recorded its first version.
        const agentApi = new AgentAPIHelper(mm.url());
        const token = (await mm.getClient(adminUsername, adminPassword)).getToken();
        const migrated = (await agentApi.getAgents(token)).find((agent) => agent.name === 'legacyresponsesbot');
        expect(migrated).toBeDefined();
        expect(migrated!.creatorID ?? '').toBe('');
        const history = await agentApi.getAgentVersions(token, migrated!.id);
        expect(history.versions[history.versions.length - 1]).toMatchObject({version: 1, source: 'system'});

        const mmPage = new MattermostPage(page);
        const agentPage = new AgentPageHelper(page);

        await stubAgentModelFetch(page);
        await mmPage.login(mm.url(), adminUsername, adminPassword);
        await agentPage.navigateToAgents(mm.url());
        await expect(agentPage.getAgentRowByName('Legacy Responses Agent')).toBeVisible({timeout: 15000});

        await agentPage.openAgentActions('Legacy Responses Agent');
        await agentPage.clickEditAction('Legacy Responses Agent');
        await agentPage.waitForModal();
        await agentPage.expandAdvancedConfiguration();

        await expect(agentPage.getNativeToolsSection('Native OpenAI Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getNativeToolCheckbox('Native OpenAI Tools')).toBeChecked();
        await expect(agentPage.getReasoningEffortSelect()).toHaveText('High');

        await chooseCompassOption(agentPage.getAIServiceSelect(), 'Plain Compatible Service');
        await expect(agentPage.getNativeToolsSection('Native OpenAI Tools')).toHaveCount(0);
        await expect(agentPage.getReasoningEffortSelect()).toHaveCount(0);

        await chooseCompassOption(agentPage.getAIServiceSelect(), 'Responses Compatible Service');
        await expect(agentPage.getNativeToolsSection('Native OpenAI Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getReasoningEffortSelect()).toHaveText('High');

        await agentPage.getNativeToolCheckbox('Native OpenAI Tools').click();
        await expect(agentPage.getNativeToolCheckbox('Native OpenAI Tools')).not.toBeChecked();
        await chooseCompassOption(agentPage.getReasoningEffortSelect(), 'Minimal');

        await agentPage.getModalSaveButton().click();
        await agentPage.waitForModalClosed();

        await agentPage.openAgentActions('Legacy Responses Agent');
        await agentPage.clickEditAction('Legacy Responses Agent');
        await agentPage.waitForModal();
        await agentPage.expandAdvancedConfiguration();

        await expect(agentPage.getAIServiceSelect()).toHaveText('Responses Compatible Service');
        await expect(agentPage.getNativeToolsSection('Native OpenAI Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getNativeToolCheckbox('Native OpenAI Tools')).not.toBeChecked();
        await expect(agentPage.getReasoningEffortSelect()).toHaveText('Minimal');
    });

    anthropicMigrationTest('edits migrated Anthropic settings from the agent builder', async ({page, containers: {mattermost: mm}}) => {
        test.setTimeout(providerConfigTestTimeoutMs);

        const mmPage = new MattermostPage(page);
        const agentPage = new AgentPageHelper(page);

        await stubAgentModelFetch(page);
        await mmPage.login(mm.url(), adminUsername, adminPassword);
        await agentPage.navigateToAgents(mm.url());
        await expect(agentPage.getAgentRowByName('Legacy Anthropic Agent')).toBeVisible({timeout: 15000});

        await agentPage.openAgentActions('Legacy Anthropic Agent');
        await agentPage.clickEditAction('Legacy Anthropic Agent');
        await agentPage.waitForModal();
        await agentPage.expandAdvancedConfiguration();

        await expect(agentPage.getNativeToolsSection('Native Claude Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getNativeToolCheckbox('Native Claude Tools')).toBeChecked();
        await expect(agentPage.getReasoningEnableCheckbox('Extended Thinking')).toBeChecked();

        // Anthropic is configured by effort; the migrated budget has no field.
        await expect(agentPage.getThinkingEffortSelect()).toHaveText('Model default');
        await expect(page.getByText('Thinking Budget (tokens)', {exact: true})).toHaveCount(0);
        await chooseCompassOption(agentPage.getThinkingEffortSelect(), 'Low');

        await agentPage.getNativeToolCheckbox('Native Claude Tools').click();
        await expect(agentPage.getNativeToolCheckbox('Native Claude Tools')).not.toBeChecked();

        // Structured output is a per-service policy now; the agent editor must not
        // offer it even for a migrated agent whose stored config carries the
        // deprecated structuredOutputEnabled field.
        await expect(page.getByText('Structured Output', {exact: true})).toHaveCount(0);

        await agentPage.getModalSaveButton().click();
        await agentPage.waitForModalClosed();

        await agentPage.openAgentActions('Legacy Anthropic Agent');
        await agentPage.clickEditAction('Legacy Anthropic Agent');
        await agentPage.waitForModal();
        await agentPage.expandAdvancedConfiguration();

        await expect(agentPage.getNativeToolsSection('Native Claude Tools')).toBeVisible({timeout: 10000});
        await expect(agentPage.getNativeToolCheckbox('Native Claude Tools')).not.toBeChecked();
        await expect(agentPage.getReasoningEnableCheckbox('Extended Thinking')).toBeChecked();
        await expect(agentPage.getThinkingEffortSelect()).toHaveText('Low');
    });
});
