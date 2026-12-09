# mcpserver/AGENTS.md

Scoped instructions for the `mcpserver/` package. Root rules in `/AGENTS.md` still apply; only deviations and package-specific gotchas live here.

## Architecture

### Configuration vs runtime services

- Config structs are declarative — strings, ints, bools only.
- Never put runtime service instances inside a config struct.
- Pass runtime services directly as parameters to constructors.

### Server types and the search service

- **`InMemoryServer`** (embedded in the plugin) and **`PluginMCPHandlers`** (the plugin-hosted `/mcp-server` endpoint) run inside the plugin process and take `searchService tools.SemanticSearchService`, `fileContentService tools.FileContentService`, and `allowStateChangingTools func() bool` directly. The plugin passes `*search.Search` and `*files.Service`. Channel artifacts use `api.MCPChannelArtifacts`, which also runs in process. A nil `channelArtifactsService` leaves the library tools out, as for search and file content; it never falls back to HTTP. Any new plugin-backed capability served by `InMemoryServer` or `PluginMCPHandlers` must call the in-process service directly rather than looping back over HTTP to the plugin's own routes.
- The embedded MCP server requires `SiteURL` to be set on the Mattermost server and uses in-memory transport (no HTTP). On tool name collisions across MCP servers, first-registered wins; later duplicates are skipped with a warning.
- **HTTP / Stdio** (standalone external servers) build `HTTPSemanticSearchService` / `HTTPFileContentService` / `HTTPChannelArtifactsService` internally; they call back to the plugin's `/search/raw`, `/files/content`, and `/channel-artifacts/mcp/{list,get}` routes (the library tools are hidden while the library is off) (`<siteURL>/plugins/mattermost-ai/...`, no `/api/v1` prefix). The paths live in `tools/plugin_http.go`; `api/api_files_test.go` routes requests built by these clients through the real plugin router.
- When proxying external MCP tool calls to downstream plugins (`proxy_tools.go`), detach inbound caller session context and strip caller session `_meta` keys (preserving deadline, cancellation, trace span, and non-session `_meta` keys like progress tokens) so the caller's negotiated protocol version does not leak to older downstream servers.

### Type sharing

- Do not duplicate types from the `search` package inside `mcpserver/tools`. The `SemanticSearchService` interface uses `search.Options` and `search.RAGResult` directly.
- HTTP serialization DTOs (e.g., `httpSearchRequest`, `httpSearchResult` in `search_http.go`) are intentionally separate from domain types and stay in their respective files.
- If you only need a subset of fields, accept the full type and ignore the unused fields rather than introducing a parallel struct.

## Adding a tool

Tools live in `tools/<area>.go` and are registered through `getXTools()` aggregated by `mcpTools()` in `provider.go`. To add one:

1. **Args struct** — define `XArgs` with `json` + `jsonschema` tags. For ID fields use `minLength=26,maxLength=26` when required, `maxLength=26` (with `,omitempty`) when optional. Tag fields that only make sense for local servers with `access:"local"`.
2. **Resolver** — write `func (p *MattermostToolProvider) toolX(mcpContext *MCPToolContext, args XArgs) (string, error)`. The framework decodes args before the resolver runs, so start at the real logic — do not re-decode and do not nil-check `mcpContext.Client` (it is always set). Conventions:
   - Validate IDs with `requireID` / `optionalID` (`requireIDs` for required ID lists).
   - On failure return `"", fmt.Errorf(...)` — the error text is what the model sees, so put any guidance there (the first return value is only used on success). On a non-error "nothing found"/disambiguation outcome, return the guidance as `(text, nil)`.
   - For posts, set AI attribution via `p.stampAIGenerated`; for member listings reuse `p.renderMembers`.
   - Format Mattermost entities through the `format/` package, never `fmt.Sprintf` on model types.
3. **Register** — add `mcpReadTool(p, "x", xDescription, p.toolX)` for a tool that only retrieves data, or `mcpTool(...)` for one that changes state in Mattermost (state-changing tools are available at Enterprise and above; when in doubt, use `mcpTool`), to the relevant `getXTools()`. Add the tool to `expectedToolReadOnly` in `tools/classification_test.go`, and a read-only tool also to `scopedSupportedReadTools` there or to `scopedUnsupportedTools` in `tools/scoped_support.go`, depending on whether the REST routes it calls are allowed for scoped sessions (scoped agents drop the unsupported ones). For read-only embedded Mattermost tools that should auto-run in DMs without prompting on every call, also add the tool name to `mattermostVettedToolConfigs` in `mcp/vetted_tools.go` and bump the expected count in `mcp/vetted_tools_test.go` (`TestSeedVettedToolConfigs`). Gate feature-flagged tools out of `mcpTools()` (and channel-scoped tools out of `llmcontext/` flat + dynamic `search_tools` discovery) when disabled. The constructor infers `XArgs` from the resolver, builds the access-mode schema, and wires the name into the resolver, so each fact is stated once. Put a long description in a package-level `const`.
4. **Test** — table-driven, calling the resolver directly with an `XArgs` value (helpers in `helpers_test.go`).

## Adding a new optional capability

1. Define the interface in `tools/`, reusing types from their source package.
2. For embedded servers: add the parameter to `NewInMemoryServer`.
3. For external servers: add a plugin HTTP endpoint plus an HTTP client implementation that calls it (reuse `postPluginJSON` for the request plumbing).
