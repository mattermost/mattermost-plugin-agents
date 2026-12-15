# pluginmcp

Expose MCP (Model Context Protocol) tools from a Mattermost plugin to the
Agents plugin. `pluginmcp` wraps the [go-sdk MCP server](https://github.com/modelcontextprotocol/go-sdk)
with the namespacing, inter-plugin auth, user-ID and agent-identity
propagation, and async registration that Agents-plugin tool calls require.

Requires Mattermost 11.3 or newer (uses `Plugin.PluginHTTPStream`).

## Install

Until the Agents plugin cuts a release tag with `external/pluginmcp/`
exported, point your `go.mod` at a local checkout:

```go
replace github.com/mattermost/mattermost-plugin-agents/v2 => ../mattermost-plugin-agents
```

## Quickstart

A complete plugin that exposes one tool. The same shape works for any
number of tools, call `AddTool` once per tool from `OnActivate`.

```go
// plugin/plugin.go
package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/external/pluginmcp"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	pluginID    = "com.example.plugin-mcp-demo"
	mcpBasePath = "/mcp"
)

type Plugin struct {
	plugin.MattermostPlugin
	client    *pluginapi.Client
	mcpServer *pluginmcp.Server
}

type WhoAmIArgs struct{}
type WhoAmIOutput struct {
	Username string `json:"username" jsonschema:"Username of the caller"`
}

func (p *Plugin) OnActivate() error {
	p.client = pluginapi.NewClient(p.API, p.Driver)

	p.mcpServer = pluginmcp.NewServer(p.API, pluginmcp.Config{
		PluginID: pluginID,
		Name:     "MCP Demo",
		Path:     mcpBasePath,
		Version:  "0.0.1",
	})

	pluginmcp.AddTool(p.mcpServer, &mcp.Tool{
		Name:        "whoami",
		Description: "Return the calling user's username.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, p.whoami, pluginmcp.WithDefaultPolicy(pluginmcp.ToolPolicyAutoRunInDM))

	return p.mcpServer.Register()
}

func (p *Plugin) OnDeactivate() error {
	if p.mcpServer == nil {
		return nil
	}
	return p.mcpServer.Unregister()
}

func (p *Plugin) ServeHTTP(_ *plugin.Context, w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, mcpBasePath) {
		p.mcpServer.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (p *Plugin) whoami(ctx context.Context, _ *mcp.CallToolRequest, _ WhoAmIArgs) (*mcp.CallToolResult, WhoAmIOutput, error) {
	userID := pluginmcp.GetUserID(ctx)
	if userID == "" {
		return nil, WhoAmIOutput{}, fmt.Errorf("no Mattermost user ID in context")
	}
	user, err := p.client.User.Get(userID)
	if err != nil {
		return nil, WhoAmIOutput{}, fmt.Errorf("get user %s: %w", userID, err)
	}
	return nil, WhoAmIOutput{Username: user.Username}, nil
}

func main() {
	plugin.ClientMain(&Plugin{})
}
```

The tool appears in the Agents admin "Tools" tab as
`com.example.plugin-mcp-demo__whoami`.

## API reference

```go
type Config struct {
	PluginID string // required; must equal plugin.json "id"
	Name     string // human-readable; shown in admin UI
	Path     string // your plugin's MCP endpoint, e.g. "/mcp"
	// ExposeExternal: if true, your tools may be included on the Agents plugin's
	// external MCP aggregate when the server is also Enabled in admin (see below).
	ExposeExternal bool
	// DefaultToolPolicies: optional map of tool name to default internal Agents
	// approval policy ("ask", "auto_run_in_dm", or "auto_run_everywhere").
	DefaultToolPolicies map[string]string
	Version             string // optional; defaults to "0.0.1"
}

type PluginAPI interface {
	PluginHTTP(*http.Request) *http.Response
}
```

- `NewServer(api PluginAPI, cfg Config) *Server`: construct a
  server. `p.API` satisfies `PluginAPI`.
- `AddTool[In, Out any](s *Server, tool *mcp.Tool, handler ..., opts ...ToolOption)`: register
  a typed tool. `In`/`Out` are introspected by the go-sdk to build the
  tool schema. Free function (not a method) because Go doesn't allow
  type parameters on methods. Pass `WithDefaultPolicy(...)` to declare
  the tool's default approval policy for internal Agents use.
- `(*Server).ServeHTTP(w, r)`: `http.Handler` for the MCP endpoint. Wire
  it from your plugin's `ServeHTTP` for requests under `cfg.Path`. It also
  answers the Agents plugin's requests to register again.
- `(*Server).Register() error`: start async registration with the
  Agents plugin. Returns `nil` immediately; retries happen in a
  goroutine until the Agents plugin accepts the registration.
- `(*Server).Unregister() error`: synchronously cancel pending retries
  and POST one unregister request. Call from `OnDeactivate`.
- `GetUserID(ctx context.Context) string`: read the user ID extracted
  by `ServeHTTP` from `X-Mattermost-UserID`. Returns `""` if missing.
- `GetCallSource(ctx context.Context) string`: `CallSourceAgent`
  (`"agent"`), `CallSourceExternal` (`"external"`), or `""`. See
  [Agent identity](#agent-identity).
- `GetAgentBotID(ctx context.Context) string`: the user ID of the acting
  agent's bot account, or `""`.
- `GetConversationID(ctx context.Context) string`: the Agents conversation
  ID, or `""`.
- `GetPostID(ctx context.Context) string`: the agent's response post ID,
  or `""`.

The header names are exported as `UserIDHeader`, `CallSourceHeader`,
`AgentBotIDHeader`, `ConversationIDHeader`, and `PostIDHeader`, for tests
that build requests by hand. Handlers read the values through the getters.

Handler signature for `AddTool` is the go-sdk's
`mcp.ToolHandlerFor[In, Out]`:

```go
func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error)
```

Return `(nil, out, nil)` and the helper packs `out` into a
`CallToolResult`. Return a non-nil `*mcp.CallToolResult` to control the
response yourself (multi-content replies, `IsError`, etc.).

Per-field schema annotations come from `json:` and `jsonschema:` tags:

```go
type EchoArgs struct {
	Message string `json:"message" jsonschema:"The string to echo back,minLength=1"`
}
```

## How it works

`Register` POSTs `cfg` to the Agents plugin's
`/bridge/v1/mcp/register` with backoff (1s, doubling up to 30s) until the
Agents plugin responds 200. There is no attempt limit, because the server
activates plugins in no particular order and the Agents plugin may start
long after yours; `Unregister` stops the retries. The Agents plugin then
issues MCP `tools/list` and `tools/call` requests back through
`PluginHTTP` to your plugin's `ServeHTTP`, which delegates to the go-sdk
streamable HTTP handler in stateless / JSON-response mode (PluginHTTP
buffers the full response, so streaming SSE is not used).

For registration and unregister auth, the Agents plugin treats the trusted
`Mattermost-Plugin-ID` header added by Mattermost inter-plugin RPC as the
canonical plugin identity. The JSON `plugin_id` field is still sent for
compatibility, but it is not trusted for identity.

User-ID flow per call: browser -> Mattermost server (sets
`Mattermost-User-Id`) -> Agents plugin -> `PluginHTTP` (Mattermost adds
`Mattermost-Plugin-ID: mattermost-ai`, Agents adds
`X-Mattermost-UserID` and the [agent identity](#agent-identity) headers)
-> your `ServeHTTP` -> `pluginmcp` checks the plugin-ID header and stashes
the user ID and agent identity in the request context -> your handler
reads them via `GetUserID`, `GetAgentBotID`, `GetConversationID`, and
`GetPostID`.

## Agent identity

Besides the user, the Agents plugin tells your plugin which agent made a
call and which conversation it belongs to, so you can attribute changes to
the agent rather than only to the user it acts for. `ServeHTTP` reads these
headers only after the `Mattermost-Plugin-ID: mattermost-ai` check, so only
the Agents plugin can set them:

| Header | Getter | Value |
|---|---|---|
| `X-Mattermost-MCP-Source` | `GetCallSource` | `agent` for calls made for an Agents agent, including the connection setup and tool listing done for it. `external` for calls made for an external MCP client (Claude Code, Cursor, and so on) through the Agents plugin's MCP endpoint. Absent on connection probes and from Agents versions that predate it. |
| `X-Mattermost-Agent-Bot-ID` | `GetAgentBotID` | User ID of the acting agent's bot account. |
| `X-Mattermost-Conversation-ID` | `GetConversationID` | ID of the Agents conversation the run belongs to. |
| `X-Mattermost-Post-ID` | `GetPostID` | ID of the agent's response post for the run: the reply the agent streams into, which shows the tool call. For a regenerate, a tool approval or rejection, or an answered question it is the post being continued. For a resumed wait it is the new post the agent replies in. Its thread root (`RootId`) is the requesting user's message only when that message started the thread; for a reply in an existing thread, `RootId` is that thread's root. |

When each value is present:

| Run | Bot ID | Conversation ID | Post ID |
|---|---|---|---|
| DM, channel mention, auto-reply, loop-in, search, regenerate, tool approval or rejection, answered question, resumed wait | Yes | Yes | Yes |
| LLM Bridge agent completion with `allowed_tools` | Yes | No | No |
| External MCP client | No | No | No |
| Connection setup, tool listing, admin and startup probes | No | No | No |

Channel summaries run only Agents' built-in channel tools, so they never
call a plugin MCP server.

**A bot ID without a conversation ID is an LLM Bridge completion.** Another
server plugin started the run through the LLM Bridge and chose the user it
runs for, so the user may never have asked the agent anything. Agents
doesn't tell you which plugin started it. If you need attribution linked to
an agent conversation, handle this case on purpose: refuse the write, or
record it with a distinct label such as `bridge`.

The agent fields are set only from the Agents plugin's server-side state,
never from a client's request, and only on a connection that acts for the
same user as the run. Any copies of these headers on an outgoing request are
removed before Agents sets its own. On your side, `ServeHTTP` drops a value
that isn't a Mattermost ID (26 lowercase letters or digits), ignores the
agent fields unless the source is `agent`, and ignores the conversation and
post IDs unless a valid bot ID is present. An empty getter means "no agent
identity": don't invent a fallback, and don't infer the agent from a display
name, a username, or a post's author.

Read the identity only through `GetUserID`, `GetCallSource`,
`GetAgentBotID`, `GetConversationID`, and `GetPostID`. Never read it from
the request's `_meta`, the tool arguments, or the raw headers: external MCP
clients control `_meta` and the arguments, and Agents forwards most of their
`_meta` to your server. Agents drops a caller's `bot_user_id` key from
`_meta`, but don't rely on that.

**Verify the bot before you trust it.** Agents only sets the bot ID on its
own inter-plugin calls, but your plugin must still check that it names a
current Agents agent before recording an action as the agent's, and refuse
the attribution (or the call) when the check fails or errors:

```go
// Authoritative: the agent is configured in Agents and usable by the user.
agents, err := bridgeclient.NewClient(p.API).GetAgents(userID)
if err != nil {
	return fmt.Errorf("verify agent: %w", err) // fail closed
}
if !slices.ContainsFunc(agents, func(a bridgeclient.BridgeAgentInfo) bool { return a.ID == botID }) {
	return errors.New("not an Agents agent the user can use")
}
```

`BridgeAgentInfo.ID` is the agent's bot user ID. A cheaper local check is
`p.client.Bot.Get(botID, false)`, requiring no error, `OwnerId ==
"mattermost-ai"`, and `DeleteAt == 0`: Agents creates every agent's bot
account through the plugin API, which owns it by the `mattermost-ai` plugin
ID, and deactivates the bot when the agent is deleted. Another server plugin
can create a bot with any `OwnerId`, so prefer `GetAgents` when the
attribution matters, and cache the result only briefly.

Store the bot ID, conversation ID, and post ID with your record, never the
bot's display name or username, which can change.

**`ExposeExternal` vs admin `Enabled` / tool policy.** Each registration POST
sends `expose_external` from your `Config`, and that plugin-provided
value controls whether the server is eligible for the external MCP server.
Admins still control the server's `Enabled` state in the Agents system
console, and per-tool policy still applies there as well. `Enabled` and per-tool
settings are preserved across your plugin's re-registration, while
`ExposeExternal` continues to come from the plugin registration payload.

## Constraints and gotchas

**Tool-name sanitization (Bifrost / Anthropic).** `AddTool` prepends
`{pluginID}__` to `tool.Name`, replacing any character outside
`[A-Za-z0-9_-]` with `_` so the final name matches Bifrost's
`^[a-zA-Z0-9_-]{1,128}$`. Sanitization applies only to the
LLM-facing tool-name prefix; routing, registry keys, and the wire
`PluginID` are kept verbatim. If `tool.Name` already starts with the
prefix it is not duplicated.

**`PluginID` must not contain `__`.** The double-underscore is the
namespace separator. `pluginmcp` does not reject it, but a plugin ID
containing `__` parses ambiguously on the Agents side. Use a normal
reverse-DNS ID like `com.example.plugin-foo`.

**`GetUserID` and the agent identity getters are trustworthy only
inside a `ServeHTTP` request.** `ServeHTTP` rejects requests without
`Mattermost-Plugin-ID: mattermost-ai` (Mattermost strips that header on
external requests, so only inter-plugin RPC sees it). The user ID and the
agent identity are then read from their headers and stored under
unexported context keys. External callers can't inject them. Don't add a
second auth gate in your outer `ServeHTTP`, and don't read
`X-Mattermost-UserID` or the agent identity headers directly from headers
in handlers; always go through the getters.

**Registration retries until it succeeds.** The retry goroutine exits on
success, on a permanent error, or when `Unregister` is called. After 15
failed attempts it logs `still unable to register with Agents plugin` once
and keeps going. Permanent non-retriable errors (4xx other than 404/429)
log `registration with Agents plugin failed permanently` and stop.

**The Agents plugin can ask you to register again.** The Agents plugin
remembers every plugin that has registered. When it restarts, or when the
license starts allowing plugin MCP servers, it POSTs to your `Path` with
the `X-Mattermost-Mcp-Reregister` header, and `ServeHTTP` starts another
registration. Plugins built with an older `pluginmcp` don't recognize the
request; the Agents plugin then probes the MCP endpoint and restores the
registration it saved earlier if the endpoint answers.

**Activation order.** The Agents plugin only calls your MCP endpoint once
the server reports your plugin as running, and retries until then. It
checks every 30 seconds for plugins that stopped without `Unregister` (for
example after a crash) and drops their tools until they register again. On
servers older than 12.2, a plugin is reported as running while its
`OnActivate` is still in progress, so the first calls may fail and be
retried.

**Tool-count budget.** Each tool costs ~20-200 schema tokens in every
LLM request. Aim for ~10 tools per plugin, with union-typed args, over
many narrow tools.

**Per-tool default policies and admin overrides.** Admins configure
per-tool enablement and approval policy (`ask`, `auto_run_in_dm`,
`auto_run_everywhere`) for plugin-registered tools from the system
console Tools tab, alongside the server-level enable/disable toggle.

Plugins can declare per-tool default approval policies for internal
Agents use with `pluginmcp.WithDefaultPolicy(...)` on `AddTool` (or via
`Config.DefaultToolPolicies`):

- `ToolPolicyAsk` (`"ask"`, the default when omitted): always asks the
  initiator before running. Use for write tools and sensitive reads.
- `ToolPolicyAutoRunInDM` (`"auto_run_in_dm"`): runs without a prompt in
  a DM with an agent, and asks in channels. Use for caller-scoped read
  tools whose results only return data the requesting user can already
  access.
- `ToolPolicyAutoRunEverywhere` (`"auto_run_everywhere"`): runs without
  a prompt in DMs and channels, skips the channel Share / Keep private
  step, and lets unattended bot runs call the tool. Do not declare
  `ToolPolicyAutoRunEverywhere` without good reason; reserve it for
  tools whose output is safe for every channel member and that enforce
  per-user permissions themselves.

Declared defaults apply when tool-approval policies are licensed
(Enterprise and above) and only until an admin saves an explicit policy
(or after an admin resets the server to defaults). Unlicensed servers
fall back to `ask`. `Annotations.ReadOnlyHint` does not drive runtime
approval policy; still set `ReadOnlyHint: true` on read-only tools for
external MCP clients and System Console read/write grouping.

Approval policies apply only to the user-facing Agents conversation
flow. On the external aggregated MCP endpoint (when `ExposeExternal` is
true), tool availability depends on the server and tool being enabled;
external callers are not gated by `ask` or `auto_run_in_dm`.

## Troubleshooting

- *Tool doesn't appear in the admin Tools tab.* Look for `Connected to
  plugin MCP server <pluginID>` in the Agents plugin log; absence
  indicates `Register()` was never called or kept failing. The retry
  loop logs `still unable to register with Agents plugin` while it keeps
  failing and `failed permanently` on a 4xx.
- *`GetUserID` returns `""`.* Either the request didn't go through
  `pluginmcp.Server.ServeHTTP` (typical in unit tests, inject a
  context yourself) or your outer `ServeHTTP` isn't routing to it.
- *Registration keeps retrying.* Agents plugin disabled, in a crash
  loop, or `cfg.PluginID` doesn't match `plugin.json`'s `id` (the
  Agents plugin returns 403 in that case, which is non-retriable).
