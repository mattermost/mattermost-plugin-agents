// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {LLMBotConfig} from './bot';
import {DictationConfig} from './dictation_panel';
import {EmbeddingSearchConfig} from './embedding_search/types';
import {MCPConfig} from './mcp_types';
import {LLMService} from './service';
import {WebSearchConfig as WebSearchSettings} from './web_search/web_search_panel';

// services/bots: server sends nil Go slices as JSON null.
export type PluginConfig = {
    services: LLMService[] | null,
    bots: LLMBotConfig[] | null,

    // Agents are referenced by immutable bot user ID. The legacy username
    // fields are only read by the server when the matching ID is empty.
    defaultBotUserID: string,
    transcriptBotUserID: string,
    defaultBotName: string,
    transcriptBackend: string,
    telemetryOutput: 'off' | 'logs' | 'otlp' | '',
    openTelemetryEndpoint: string,
    openTelemetryTLS?: boolean,
    openTelemetryHeaders?: string,
    enableTokenUsageLogging: boolean,
    enableCallSummary: boolean,
    allowedUpstreamHostnames: string,
    allowUnsafeLinks: boolean,
    allowedLinkDomains: string,
    enableHTMLArtifacts?: boolean,
    enableChannelMentionToolCalling: boolean,
    enableAmbientAutoReply?: boolean,
    enableRoutines?: boolean,
    routineSettings?: {
        defaultLimits?: {
            maxFiresPerDay?: number | null,
            maxScheduledPerAgent?: number | null,
            minIntervalMinutes?: number | null,
            maxConcurrentFires?: number | null,
        },
        enforceFiresPerDay?: boolean | null,
        enforceScheduledPerAgent?: boolean | null,
        enforceMinInterval?: boolean | null,
        enforceMaxConcurrent?: boolean | null,
    },
    allowNativeWebSearchInChannels: boolean,
    embeddingSearchConfig: EmbeddingSearchConfig,
    mcp: MCPConfig,
    webSearch: WebSearchSettings,

    // Absent on servers that predate dictation; a zero value means disabled.
    dictation?: DictationConfig,

    // Versions of each agent's history to keep; 0 keeps every version.
    agentVersionsToKeep?: number,
}
