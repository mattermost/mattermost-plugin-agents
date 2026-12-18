# Configure LLM services

An LLM service connects Agents to a model provider: credentials, default model, token limits, fallback, and structured output. Several agents can share one service.

To add a service, go to **Agents > Settings > AI services** and select **Add an AI Service**. Free and Professional licenses allow one service. Enterprise and above allow several. Provider-specific fields are in [Provider configuration](providers.md).

## Service settings

| Setting | Notes |
|---|---|
| **Service name** | A label that appears in the service list and in the agent editor's **AI Service** menu. |
| **Service type** | OpenAI, Anthropic, Google Gemini, Google Vertex AI, AWS Bedrock, OpenAI Compatible, Azure, Cohere, Cohere North, or Mistral. The list also shows Scale AI and asksage (Experimental), but this version of the plugin can't create a connection for either. Agents on Scale AI show as active but every request fails, and agents on asksage show **Inactive**. Use one of the others. |
| Credentials and endpoint | Differ by type. See [Provider configuration](providers.md). |
| **Default model** | The model agents on this service use unless the agent sets its own. For most types the field offers a live list from the provider, and you can type a custom name. |
| **Input token limit** | Maximum tokens sent to the model per request. |
| **Output token limit** | Maximum tokens the model may generate per response. At `0`, Mattermost uses the limit the provider reports for the model, if any. See [Token limits](#token-limits). |
| **Streaming Timeout Seconds** | Timeout for streaming responses. Shown for OpenAI, OpenAI Compatible, Azure, Cohere, Cohere North, and Mistral. When unset, Mattermost uses 5 minutes. |
| **Use Responses API** | OpenAI Compatible and Azure only. See [Responses API](#responses-api). |
| **Fallback Service** | Another service to use when this one fails. Default is **No fallback**. Needs Enterprise Advanced. |
| **Structured output** | How JSON-schema requests are fulfilled. See [Structured output](#structured-output). |

A service is valid only when its required provider fields are filled in (see [Provider configuration](providers.md)). An agent that uses an invalid or deleted service is marked **Inactive** on the Agents page.

## Token limits

**Input token limit** (`tokenLimit`) is a client-side cap. Mattermost trims a request that would exceed it by dropping the oldest messages. It never drops system prompts or the newest message. When no input limit applies, Mattermost does no client-side trimming and the provider rejects oversized requests. Trimming uses the primary service's limit for the whole fallback chain, so a fallback with a smaller context window needs the primary's **Input token limit** set to fit it.

**Output token limit** (`outputTokenLimit`) caps generated tokens per response. When no output limit applies, Mattermost imposes no explicit cap: most providers omit the output limit parameter so the provider's default applies, while Anthropic (and Bedrock Claude models), which require `max_tokens`, use the model's ceiling. An explicit per-request limit still caps every hop in the chain.

Which limit applies:

- When the agent uses the service's default model, a configured limit greater than `0` applies. At `0`, the limit the provider reports for the model applies, if it reports one.
- When an agent overrides the service's default model, the limit the provider reports for the agent's model applies, even when the service configures a limit. If the provider reports none, the configured limit applies.
- Each fallback service uses its own configured **Output token limit**. At `0`, it uses the output limit its provider reports for the fallback's model, if Mattermost has already fetched it. A fallback never inherits the primary service's output limit.

Mattermost detects limits for models whose provider reports them, including OpenAI-compatible servers that publish `max_model_len`, `context_length`, `context_window`, or `max_output_tokens`:

- In the UI, detected fields are filled in, disabled, and marked **Auto-detected from provider**. The two limits are detected separately, so one can be automatic while the other stays editable. For an unknown or custom model, the fields are editable, and Mattermost uses the values you save. If you switch back from an auto-detected model to a custom one, Mattermost restores your earlier manual values.
- At runtime, when a service is configured with `tokenLimit` or `outputTokenLimit` left at `0` (for example through the admin API or Terraform), the server fetches the provider's model list in the background when it loads the service. When both limits are configured and an agent overrides the model, the list is fetched on that agent's first request instead. A request, including its trimming to the input token limit, waits up to 5 seconds for that first fetch, and stops waiting when it's canceled.
- Once the model list loads, Mattermost doesn't fetch it again until the service is reloaded, for example when its configuration changes or the plugin restarts. Until then, a model the list doesn't report a limit for keeps the configured limit. If the fetch fails, Mattermost uses the configured limit and tries again a minute later without holding up requests.
- A fallback's detected output limit is fetched in the background and a request never waits for it. A fallback that answers before that fetch finishes, or during the one-minute wait after a failed fetch, sends no detected output limit.

## Responses API

OpenAI services always use OpenAI's Responses API. Cohere North does too. OpenAI Compatible and Azure services have a **Use Responses API** toggle, on by default. It enables provider-native tools, reasoning controls, and structured output on those endpoints.

Turn it off for an endpoint that only supports Chat Completions. To use OpenAI itself with Chat Completions, create an **OpenAI Compatible** service that points at the OpenAI endpoint and turn **Use Responses API** off, instead of using the **OpenAI** type.

## Fallback services

Set **Fallback Service** on a service to name a backup. A request that fails on the primary is retried on the fallback. The next request tries the primary first again.

- Chains work: A falls back to B, which falls back to C. Each service in the chain uses its own default model, endpoint, and settings.
- A chain with a cycle or a missing service fails visibly when the agent starts.
- A fallback changes only which service answers. It doesn't change user permissions, channel scope, or tool execution.
- Local or on-premises OpenAI Compatible services work as fallbacks, including chat-only endpoints when the primary uses the Responses API.
- Cohere North can be a fallback only for a primary that uses the Responses API and has no provider-native tools enabled. Otherwise the agent fails to start with a configuration error.
- Without an Enterprise Advanced license, a configured fallback is stored but ignored.

### Request format in a chain

Every service in a chain gets the same request format, the Responses API or Chat Completions. The first row that matches the agent's chain decides it.

| Primary service | Condition | Request format |
|---|---|---|
| OpenAI, Cohere North, or OpenAI Compatible or Azure with **Use Responses API** on | Any | Responses API for every fallback, including an Azure fallback with **Use Responses API** off |
| Mistral, or OpenAI Compatible or Azure with **Use Responses API** off | Any | Chat Completions. The agent's provider-native tools aren't sent. |
| Any other type: Anthropic, Google Gemini, Google Vertex AI, AWS Bedrock, or Cohere | An Azure fallback has **Use Responses API** off | Chat Completions. The agent's provider-native tools aren't sent, and the server log names that fallback when the agent starts. See [Native tool limits](web_search.md#native-tool-limits). |
| Any other type | The agent has provider-native tools enabled | Responses API |
| Any other type | A fallback uses the Responses API, and no fallback is Mistral or has **Use Responses API** off | Responses API |
| Any other type | None of the above | Chat Completions |

In a chain on Chat Completions, an OpenAI fallback gets Chat Completions too. OpenAI accepts at most 128 tools there, and a model that only supports the Responses API fails.

A chain on the Responses API can lose all but the first of several tool calls the model makes at once on a Mistral or chat-only OpenAI Compatible fallback. The server log names those fallback services when the agent starts.

## Structured output

Some features ask the LLM for JSON that matches a schema. LLM Bridge callers can also send a `json_output_format` schema. The **Structured output** setting controls how that schema reaches the provider.

| Option | Stored value | Behavior |
|---|---|---|
| **Auto (recommended)** | `auto` or empty | Sends the schema natively only when the provider, model, and API path are known to support it. Everything else, including unrecognized models and custom endpoints, uses the prompt fallback. |
| **Native supported** | `native` | You assert the service accepts a native JSON schema. Use it for custom or OpenAI-compatible endpoints Mattermost can't detect. If you're wrong, the provider rejects those requests. |
| **Prompt fallback** | `prompt_fallback` | Never sends the schema natively. The schema becomes JSON instructions in the prompt. |

The key is `structuredOutputPolicy` on each service. An empty value means `auto`.

Mattermost decides once per request, across the whole fallback chain, because it converts the schema before it picks which service answers. A schema goes out natively only if every service in the chain is known to support it or is set to **Native supported**. If any one needs the prompt fallback, the whole request uses prompt instructions. Marking one service **Native supported** doesn't force native output for a chain that includes a service that can't do it.

This setting is per service and applies to agents and to LLM Bridge calls. The old per-agent structured output setting (`structuredOutputEnabled`) is deprecated and ignored.
