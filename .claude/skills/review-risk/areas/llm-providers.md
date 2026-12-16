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
- `stream-parsing-change`: changes how streamed deltas, tool calls,
  annotations or usage are parsed.
- `new-provider-integration`: adds a new LLM provider integration or changes
  provider authentication or transport wiring.
- `realtime-or-transcription`: changes dictation, realtime call or
  transcription WebSocket session lifecycle, audio egress, or which session
  settings the browser may reconfigure.

## Low

- `model-and-limit-update`: adds models or updates model metadata, token
  estimation, context or output limits, or default model or effort settings
  with no change to provider auth or request structure.
- `refactor-same-request`: moves or renames code and the same request bytes
  reach each provider.

## Focus hints

Anchor on the request builder or error path that changed. In `check`, name the
providers and fallback combinations to try (Anthropic, OpenAI, Azure, Bedrock,
Vertex/Gemini) and what the provider must accept.
