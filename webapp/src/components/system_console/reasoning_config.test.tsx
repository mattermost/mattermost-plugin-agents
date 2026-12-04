// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import ReasoningConfigItem, {defaultReasoningEffort} from './reasoning_config';
import {LLMBotConfig} from './bot';
import {type LLMService} from './service';

jest.mock('react-intl', () => {
    const actual = jest.requireActual('react-intl');
    return {
        ...actual,
        useIntl: () => ({
            formatMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
        }),
        FormattedMessage: ({defaultMessage}: {defaultMessage: string}) => defaultMessage,
    };
});

const baseService: LLMService = {
    id: 'svc-1',
    name: 'Anthropic',
    type: 'anthropic',
    apiURL: '',
    apiKey: 'test-key',
    orgId: '',
    defaultModel: 'claude-sonnet-4-5-20250929',
    tokenLimit: 0,
    streamingTimeoutSeconds: 0,
    outputTokenLimit: 0,
    useResponsesAPI: false,
    region: '',
    awsAccessKeyID: '',
    awsSecretAccessKey: '',
    vertexProjectID: '',
    vertexProjectNumber: '',
    vertexAuthCredentials: '',
    fallbackServiceID: '',
};

const baseBot: LLMBotConfig = {
    id: 'bot-1',
    name: 'agent',
    displayName: 'Agent',
    serviceID: 'svc-1',
    model: '',
    customInstructions: '',
    enableVision: false,
    disableTools: false,
    channelAccessLevel: 0,
    channelIDs: [],
    userAccessLevel: 0,
    userIDs: [],
    teamIDs: [],
    reasoningEnabled: true,
};

function renderItem(bot: Partial<LLMBotConfig>, service: Partial<LLMService> = {}, onChange = jest.fn()) {
    return render(
        <IntlProvider locale='en'>
            <ReasoningConfigItem
                bot={{...baseBot, ...bot}}
                service={{...baseService, ...service}}
                maxTokens={4096}
                onChange={onChange}
            />
        </IntlProvider>,
    );
}

async function openOptions(name: string): Promise<string[]> {
    fireEvent.click(screen.getByRole('combobox', {name}));
    const options = await screen.findAllByRole('option');
    return options.map((option) => option.textContent ?? '');
}

describe('ReasoningConfigItem Anthropic effort', () => {
    it.each([
        {name: 'unset effort uses the model default', reasoningEffort: '', expected: 'Model default'},
        {name: 'stored effort is shown', reasoningEffort: 'medium', expected: 'Medium'},
        {name: 'stored max is shown', reasoningEffort: 'max', expected: 'Max'},
        {name: 'minimal is shown as low', reasoningEffort: 'minimal', expected: 'Low'},
        {name: 'unknown effort is shown as the model default', reasoningEffort: 'none', expected: 'Model default'},
    ])('$name', async ({reasoningEffort, expected}) => {
        renderItem({reasoningEffort});

        expect(screen.getByRole('combobox', {name: 'Thinking Effort'}).textContent).toContain(expected);
        expect(screen.queryByRole('spinbutton')).toBeNull();
        expect(await openOptions('Thinking Effort')).toEqual(['Model default', 'Low', 'Medium', 'High', 'Extra high', 'Max']);
    });

    it('saves the selected effort', async () => {
        const onChange = jest.fn();
        renderItem({reasoningEffort: ''}, {}, onChange);

        await openOptions('Thinking Effort');
        fireEvent.pointerUp(screen.getByRole('option', {name: 'Extra high'}));

        expect(onChange).toHaveBeenCalledWith(expect.objectContaining({reasoningEffort: 'xhigh'}));
    });
});

describe('ReasoningConfigItem Anthropic always-on thinking note', () => {
    const alwaysOnNote = /This model always thinks/;

    it.each([
        {name: 'Opus 5.5 disabled shows the note', model: 'claude-opus-5-5', reasoningEnabled: false, expected: true},
        {name: 'Fable via service default shows the note', model: '', serviceDefaultModel: 'claude-fable-5-1', reasoningEnabled: false, expected: true},
        {name: 'Sonnet 5 can be disabled', model: 'claude-sonnet-5', reasoningEnabled: false, expected: false},
        {name: 'dated Opus 5 snapshot can be disabled', model: 'claude-opus-5-20260301', reasoningEnabled: false, expected: false},
        {name: 'Haiku 4.5 can be disabled', model: 'claude-haiku-4-5-20251001', reasoningEnabled: false, expected: false},
        {name: 'enabled thinking hides the note', model: 'claude-opus-5-5', reasoningEnabled: true, expected: false},
    ])('$name', ({model, serviceDefaultModel, reasoningEnabled, expected}) => {
        renderItem({model, reasoningEnabled}, serviceDefaultModel ? {defaultModel: serviceDefaultModel} : {});

        expect(Boolean(screen.queryByText(alwaysOnNote))).toBe(expected);
    });
});

describe('defaultReasoningEffort', () => {
    it.each([
        ['anthropic', ''],
        ['gemini', 'medium'],
        ['openai', 'medium'],
        ['', 'medium'],
    ])('%s -> %s', (serviceType, expected) => {
        expect(defaultReasoningEffort(serviceType)).toBe(expected);
    });
});

describe('ReasoningConfigItem Gemini', () => {
    it('keeps the optional thinking budget alongside effort', async () => {
        renderItem({reasoningEffort: 'low'}, {type: 'gemini', defaultModel: 'gemini-2.5-pro'});

        const budgetInput = screen.getByRole('spinbutton') as HTMLInputElement;
        expect(budgetInput).toBeTruthy();
        expect(budgetInput.getAttribute('max')).toBe('4096');
        expect(screen.getByRole('combobox', {name: 'Reasoning Effort'}).textContent).toContain('Low');
        expect(await openOptions('Reasoning Effort')).toEqual(['Minimal', 'Low', 'Medium', 'High']);
    });

    it('omits the thinking budget max cap when service outputTokenLimit is 0 (unlimited)', () => {
        render(
            <IntlProvider locale='en'>
                <ReasoningConfigItem
                    bot={{...baseBot, reasoningEffort: 'low'}}
                    service={{...baseService, type: 'gemini', defaultModel: 'gemini-2.5-pro', outputTokenLimit: 0}}
                    maxTokens={0}
                    onChange={jest.fn()}
                />
            </IntlProvider>,
        );

        const budgetInput = screen.getByRole('spinbutton') as HTMLInputElement;
        expect(budgetInput.getAttribute('max')).toBeNull();
    });
});

describe('ReasoningConfigItem Cohere North', () => {
    it('shows effort-based reasoning even when useResponsesAPI is false', () => {
        renderItem(
            {reasoningEnabled: true, reasoningEffort: 'medium'},
            {type: 'north', useResponsesAPI: false, defaultModel: ''},
        );

        expect(screen.getByText('Reasoning')).toBeTruthy();
        expect(screen.getByText('Reasoning Effort')).toBeTruthy();
        expect(screen.queryByText('Thinking Budget (tokens)')).toBeNull();
        expect(screen.queryByText('Native OpenAI Tools')).toBeNull();
    });
});
