# LLM providers and request building

Owners: @crspeller, @davidkrauser
Why it matters: every agent turn goes through Bifrost. A request that one
provider or fallback rejects breaks agents for every admin on that provider,
and provider errors can carry raw upstream bodies.
Reference: `bifrost/AGENTS.md`, `docs/providers.md`, `docs/llm_services.md`.

## High

- `outbound-url-unsafe`: builds an outbound HTTP or WebSocket client outside
  Bifrost's standard path without validating admin-supplied URLs, without the
  SSRF dialer, or dialing only the first resolved IP.
- `raw-upstream-error-exposed`: passes a raw Bifrost or provider error to an
  HTTP response, client stream event, audit record or span.
- `credential-in-request-path`: logs, traces or sends a provider API key or
  token anywhere other than the provider request.

## Medium

- `request-shape-change`: changes messages, tool definitions, reasoning or
  thinking settings, max tokens, structured output, prompt caching or native
  tools sent to a provider.
- `fallback-chain-change`: changes what is built per hop versus replayed to
  fallbacks, so a fallback model can receive a request it rejects.
- `token-limit-change`: changes token estimation, context or output limits,
  model-limit detection or their defaults.
- `stream-parsing-change`: changes how streamed deltas, tool calls,
  annotations or usage are parsed.
- `provider-added-or-default-changed`: adds a provider or model, or changes a
  default model, effort or provider setting.
- `realtime-or-transcription`: changes dictation, realtime calls or
  transcription sessions, including what the browser may reconfigure.

## Low

- `model-list-update`: adds model names or metadata with no change to request
  building.
- `refactor-same-request`: moves or renames code and the same request bytes
  reach each provider.

## Focus hints

Anchor on the request builder or error path that changed. In `check`, name the
providers and fallback combinations to try (Anthropic, OpenAI, Azure, Bedrock,
Vertex/Gemini) and what the provider must accept.
