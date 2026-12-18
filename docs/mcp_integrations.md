# Connect agents to MCP servers

Connect remote MCP servers so agents can use tools in Jira, GitHub, and other systems, with per-user OAuth or shared service accounts. The built-in Mattermost tools need no setup.

## Tool sources

| Source | Setup | License |
|---|---|---|
| **Built-in Mattermost MCP server** | None. It's embedded and runs every tool as the requesting user. See [Tool reference](mcp_tools.md). | Read-only tools at every level. Tools that change something at Enterprise and above. |
| **Remote MCP servers** | You add them in the Agents settings. | Enterprise |
| **Plugin-registered MCP servers** | Another Mattermost plugin registers a server with Agents. You enable it. | Enterprise |

You can't turn MCP off globally. To limit it, disable individual tools or servers, restrict who can reach a server with an [access policy](access_control.md), or restrict an agent's tool grants on its **MCPs** tab. Below Enterprise, stored remote servers stay visible but can't be added or enabled, and their tools aren't offered to agents.

Everything is under **Agents > Settings > MCP servers**. It has a **Configuration** tab and a **Tools** tab.

## Add a remote MCP server

1. On the **Configuration** tab, select **Add Remote MCP Server**. The dialog has three steps: **Server details**, **Connect**, and **Review tools**.
2. In **Server details**, fill in the server:

   | Setting | Notes |
   |---|---|
   | **Server name** | Required, and different from every other server's name. |
   | **Server URL** | The server's final address. Redirects to a different origin, including an `http` to `https` upgrade, are refused so credentials can't reach another host. |
      | **Direct Messages Only** | Config key `dmOnly`. Off by default. Limits the server to a user's direct message with an agent. See [Limit a server to direct messages](#limit-a-server-to-direct-messages). |
   | **Description** | Up to 500 characters. Tells agents what the integration is for, so they can offer it to people who haven't connected yet. Once the server is saved, **Auto-fill from server** copies the server's own description or instructions, connecting as you with the saved settings. You may need to connect your account first. Review the text and save. |
   | **Headers** | Extra HTTP headers the server needs. They're sent for every user in both authentication modes, so don't put a personal or admin credential here. Saved values show as a mask in **Agents > Settings**; leave one untouched to keep it, or type a new value to replace it. |
   | **Service Account Authentication** | Static headers, such as an API key, for agents that use service accounts. See [Service account authentication](#service-account-authentication). |
   | **OAuth Credentials (Optional)** | **Client ID** and **Client Secret** for servers that need a pre-registered OAuth app, such as GitHub. Leave empty if the server supports automatic registration. |
   | **OAuth authorization parameters** | Config key `authorizationParams`. Optional extra parameters for the OAuth authorization URL. See [Add OAuth authorization parameters](#add-oauth-authorization-parameters). |

3. Select **Save and connect**. Mattermost saves the server and connects to it as you. For an OAuth server, select **Sign in** to complete the provider's sign-in, which connects only your account.
4. In **Review tools**, check each tool's approval policy and select **Accept and save**. Tools are grouped as **Read-only tools** and **Write tools**, and each group and **All tools** has a control that sets every tool in it. Tools the server marks read-only (the `readOnlyHint` annotation) start at **Auto Run (DM)**. All others start at **Ask Every Time**, except tools with a curated default, such as read tools on Atlassian and Figma. Annotations never change how a tool runs until you save a policy.

To save without connecting, select **Skip connecting**, then **Save without connecting**. The page's **Save** button doesn't add the server. Until you review them, the server's tools ask before every run, except for curated defaults for Atlassian, Figma, and the embedded Mattermost server.

To change a server later, select it in the **Remote MCP servers** list, which shows each server's URL, whether it's disabled, and how many of its tools are not reviewed. **Enable Server** is in that dialog. Edits apply immediately.

### Changes that end user sign-ins

These changes remove every user's saved sign-in for the server, and Mattermost warns you before saving:

- Renaming the server.
- Moving it to another host, meaning a different scheme, host, or port. Its tool policies are cleared too.
- Changing the OAuth client ID.
- Resetting OAuth trust for a server that uses dynamic client registration.

Deleting a server also removes its sign-ins. Changing only the URL's path or query, the client secret, headers, service account headers, OAuth authorization parameters, the description, or whether the server is enabled doesn't affect sign-ins. Same-origin URL edits also keep existing agent tool grants and per-user provider preferences. A saved sign-in is only used by the server it was issued for. After a change that ends sign-ins, sign in again and review the tools. Policies you already chose are kept unless the server moved hosts.

Automation must read the configuration with `GET /plugins/mattermost-ai/admin/config` and send it back with `PUT`, keeping each server's `id`. A server sent without its `id` is treated as deleted and added again, which removes its users' saved sign-ins.

Agents connect over Streamable HTTP, and fall back to the older HTTP+SSE transport for servers that only support it. Servers that only run over stdio can't be added.

Write a **Description** for any server whose name doesn't say what it does. The agent is told only your server name, your description, and the tools you've configured, not anything the server reports to other users' connections.

To check a server that doesn't use OAuth, such as an internal server with an API key, finish the dialog, then open the **Tools** tab. The server's tools are listed there. If the list is empty or an error shows, check the **Server URL** and headers. Tool discovery and review connect as you, and don't send **Service Account Authentication** headers, so a server whose API key is only there can't list its tools. A key in **Headers** is sent for every user, so keep a personal or admin credential out of it. For an agent to use the key as a shared credential, put it in **Service Account Authentication** and turn on **Use service accounts for authentication** on the agent.

### Sign in with OAuth

Servers that use OAuth authorize each Mattermost user separately. Connecting in the **Tools** tab authorizes only your own account. Every user connects separately.

- **Callback URL.** The **MCP OAuth Callback URL** on the **Configuration** tab is `https://<your-site-url>/plugins/mattermost-ai/oauth/callback`. Register it as the redirect URI in the remote server's OAuth app.
- **Where users connect.** Users connect from a **Connect** card in the conversation, or from the **Tools** menu in the Agents pane. See [Use tools and approve actions](using_tools.md). The mobile apps can't start OAuth, so users need web or desktop.
- **Discovery.** If the OAuth start URL carries a `resource_metadata` parameter, it's accepted only when its origin matches the **Server URL**. This blocks cross-origin metadata injection.
- **Expired authorization.** If a user's authorization expires or is revoked during a conversation, the agent drops that connection and shows the **Connect** card again instead of failing.

### Reset OAuth trust after a provider change

Agents remembers the OAuth issuer and endpoint origins for each remote server. If the issuer changes or an endpoint moves to a different scheme, host, or port, Agents pauses new sign-ins. Users can copy a message identifying the affected server or use your site's custom **Report a problem** email or link. Disconnecting and reconnecting doesn't reset trust.

1. Verify the change with the provider. If you use a pre-registered **OAuth client ID**, register the app with the new provider and update the client credentials instead.
2. For dynamic registration, open **Agents > Settings > MCP servers**, edit the remote server, and select **Reset OAuth trust**.
3. Select **Save**, then **Save and sign in again**. This ends all users' saved sign-ins for that server. The next sign-in trusts the newly discovered OAuth server and registers a new client. The server name, URL, and tool policies don't need to change.
4. Sign in and review the tools returned by the server. Select **Accept and save** to confirm the tool policies. Let users know they can sign in again.

For automation, keep the `id` and any `oauthTrustID` returned by `GET /plugins/mattermost-ai/admin/config`. Set `resetOAuthTrust` to `true` on the affected server for one `PUT`. Use the returned configuration for subsequent saves. A stale trust ID returns HTTP 409.

### Add OAuth authorization parameters

Some providers need extra parameters on the authorization URL, for example to issue a refresh token. Add them under **OAuth authorization parameters**, or in the server's `authorizationParams` map in the configuration. They're sent only on the authorization request, not on token or refresh requests. Values are stored and shown in clear text, so don't put secrets in them.

| Provider | Parameters |
|---|---|
| YouTrack or Hub | `access_type=offline` |
| Google | `access_type=offline` (add `prompt=consent` to ensure a refresh token is re-issued when re-authorizing an already-consented account) |

```json
{
  "name": "YouTrack",
  "enabled": true,
  "baseURL": "https://youtrack.example.com/mcp",
  "authorizationParams": {
    "access_type": "offline"
  }
}
```

A server can have up to 16 parameters. Every parameter needs a unique name (compared without regard to case, up to 64 bytes) and a non-blank value with no leading or trailing whitespace (up to 1024 bytes). Names can contain only ASCII letters, digits, hyphens, periods, and underscores. Saving fails otherwise, or if a name is one the OAuth flow relies on, compared without regard to case: `response_type`, `client_id`, `redirect_uri`, `state`, `scope`, `code_challenge`, `code_challenge_method`, `resource`, `response_mode`, `request`, or `request_uri`.

Sign-in fails if the provider's authorization endpoint URL already contains a parameter with the same name (compared without regard to case).

A change applies at the next sign-in. Users who are already connected must disconnect and connect again to get it.

### Atlassian MCP server

If users get an authorization error connecting to the Atlassian MCP server, an Atlassian organization admin must allow your Mattermost domain. In [admin.atlassian.com](https://admin.atlassian.com), open **Apps > AI settings > Rovo MCP server**, select **Add domain**, and enter your domain with the path wildcard, such as `https://chat.example.com/**`. The `/**` is required. Site Admin isn't enough, so you need Organization Admin on the organization that owns the Atlassian site. Changes can take a minute or two to apply. See [Atlassian's documentation](https://support.atlassian.com/security-and-access-policies/docs/control-atlassian-rovo-mcp-server-settings/).

To keep Jira links clickable in replies without allowing every domain, add your Atlassian site to **Allowed Link Domains**. See [Secure AI-generated links and HTML](ai_output_security.md).

## Example: connect GitHub

GitHub's MCP server needs a pre-registered OAuth app. GitHub's interface changes often, so use GitHub's documentation for step 1.

1. In GitHub, create an OAuth app for the MCP server. For its redirect URI, use the **MCP OAuth Callback URL** shown on the **Configuration** tab. It looks like `https://<your-site-url>/plugins/mattermost-ai/oauth/callback`. Copy the app's client ID and secret.
2. On the **Configuration** tab, select **Add Remote MCP Server** and set:
   - **Server name** to `GitHub`.
   - **Server URL** to the MCP endpoint in GitHub's documentation. Its host is `api.githubcopilot.com`.
   - **Description** to something like `Search code, read issues and pull requests, and create issues on GitHub.`
   - **OAuth client ID** and **OAuth client secret** to the values from step 1.
3. Select **Save and connect**, then **Sign in** to authorize your own account. Each user still connects their own account.
4. In **Review tools**, check the policies and select **Accept and save**. Tools the server marks read-only are suggested as **Auto Run (DM)**, and tools that change something, such as creating an issue, start at **Ask Every Time**. See [Enable and approve tools](#enable-and-approve-tools).
5. Check the agent's **MCPs** tab. With **Automatically enable all MCP tools** on, which is the default, the agent can use the GitHub tools. Otherwise, grant them there.

A user who asks "Open an issue for the bug in this thread" now sees a **Connect** card the first time. After they connect, the agent finds the issue tool with dynamic tool loading, and the user accepts the call.

## Enable and approve tools

On the **Tools** tab, each server lists its tools. Search filters by server name, tool name, tool description, or retrieval description override (name searches match any length; description searches require at least 3 characters). For each tool you set whether it's enabled and how it's approved. The options are **Ask Every Time**, **Auto Run (DM)**, and **Auto Run (Everywhere)**. Tools are grouped as **Read-only tools** and **Write tools** when the server provides `readOnlyHint` annotations, and **All tools** and each group include controls to enable, disable, or set the approval policy for every tool in that section at once. What approval policies do in direct messages and channels is in [Approval policies](tool_approval.md#approval-policies).

A tool with no saved setting is enabled and set to **Ask Every Time**, except for curated defaults on Mattermost's own tools, Atlassian, and Figma, and per-tool defaults declared by plugin-registered servers. That includes tools a server adds later. When you review a remote server's tools, a tool the server marks read-only (`readOnlyHint`) is suggested as **Auto Run (DM)**, and that suggestion applies only once you save it. On a plugin-registered server, tools run with the default policy the plugin declared (or **Ask Every Time** if none was declared) right away at Enterprise and above. Both remote and plugin servers show how many tools are **Not reviewed**, meaning no administrator has chosen a policy. Open the server's tool list and select **Mark tools as reviewed** to store the shown policy for every unreviewed tool. For remote servers, select **Save** on the page; plugin server changes save immediately. Turning a tool on or off doesn't set its policy. For the built-in Mattermost server and each plugin server, select **Reset to defaults** to clear saved per-tool overrides and return that server's tools to their defaults.

When you add a server at a known host, Mattermost pre-fills policies for its read-only tools. Mattermost's own read-only tools default to **Auto Run (DM)**, except `get_file_link`, `list_incoming_webhooks`, `list_outgoing_webhooks`, `list_agents`, and `list_drafts`, which stay at **Ask Every Time**. The first three expose bypass links or webhook tokens. The same pre-fill covers read tools on Atlassian (`mcp.atlassian.com`) and Figma (`mcp.figma.com`). GitHub (`api.githubcopilot.com`) has no pre-fill. Its read tools are suggested as **Auto Run (DM)** during review, including code scanning, Dependabot, secret scanning, and security advisory reads, so check them before you accept. Tools that change something are never pre-filled.

Expand a tool row to add a **Retrieval description override**. It helps the agent find the tool through dynamic tool loading search, and doesn't change the schema sent after loading. **Refresh Tools** rediscovers tools. **Clear Cache** drops cached tool lists. The tab refreshes by itself after you connect or disconnect an OAuth server.

Approval policy details, including how they behave in channels and below Enterprise, are in [Tool approval and credentials](tool_approval.md).

## Limit a server to direct messages

Some servers return data that not everyone in a channel may see, such as a CRM where each user's connection reaches different records. In a channel, the safeguard is the requester reviewing each tool call and its results before approving or sharing them. A tool set to **Auto Run (Everywhere)** skips that review and shares its results at once. Turn on **Direct Messages Only** on such a server when its results must never reach a channel.

A server limited to direct messages:

- Is available only in a user's own direct message with an agent, including the Agents page. Approval policies on the **Tools** tab apply there as usual.
- Is never connected for channel mentions, channel thread replies, ambient replies, group messages, channel analysis, or LLM Bridge requests from other plugins. Its tools are left out of those requests, so there is nothing to approve or share.
- Is named, with its **Description**, to agents in channels and group messages, so they can tell a user who asks for it to send a direct message instead. The name is shown only for users the server's access policy allows and agents whose MCP allowlist includes it. Other channel members can see the agent's reply, so they can see the server's name.

The setting doesn't stop a user from copying what an agent said in a direct message. In a direct message, an agent can also pass the server's results to other tools, such as posting to a channel, subject to those tools' approval policies. In a channel, an agent can read a user's earlier direct messages with it through built-in Mattermost tools, subject to approval policies and result sharing.

## What an agent can use

The tools an agent sees for a request are the intersection of:

1. The admin's tool enablement and approval policy.
2. The server's [access policy](access_control.md), if any.
3. The agent's grants: **Automatically enable all MCP tools**, or the tools picked on its **MCPs** tab.
4. The user's own provider choices in the **Tools** menu, except for service account agents.
5. Context rules, such as no tools in channels unless **Enable Channel Mention Tool Calling** is on.

Granting a server or tool to an agent never bypasses approval policy. For OAuth-backed servers it also never bypasses the user's permissions on the target system. With service account authentication or a shared credential in **Headers**, every user who can use the agent acts with that credential's access. See [Tool approval and credentials](tool_approval.md). If a disconnected OAuth server exposes no tools yet, you can still turn it on for an agent. The agent gets every tool the server exposes once a user connects.

## Service account authentication

By default, tool calls use the requesting user's credentials: per-user OAuth on external MCP servers, and the user's own identity for Mattermost tools. An agent can instead use **service account authentication**, where external MCP servers get shared credentials you configure. Mattermost and plugin tools still run as the requesting user. It needs an Enterprise license.

Set it up:

1. Open the remote server on the **Configuration** tab. In **Service Account Authentication**, add the headers the server should receive. Put the header name and value in separate fields, for example `Authorization` and `Bearer <token>`, or `X-API-KEY` and the key. Don't repeat the name in the value. Rows with a blank name or value are ignored, and two names that differ only by case are both dropped. Save.
2. In the agent's **MCPs** tab, turn on **Use service accounts for authentication**. System Admins and people with read and write [settings access](admin_guide.md#delegate-settings-access) can.

### Behavior

- External servers get the service account headers instead of per-user OAuth. The server's regular **Headers** are still sent, and on a clash the service account value wins.
- A server without service account headers is left out of the agent entirely. There's no fallback to anyone's personal connection. To offer both modes, use two agents or two server entries.
- Users are never asked to connect, their per-user provider choices don't apply, and the **Tools** menu is hidden for that agent.
- Those agents share one remote connection per agent, keyed to its bot account.

Service account mode flattens permissions on external servers. Every user who can use the agent acts with the shared account's access, and the external system's audit log shows the service account, not the person. Restrict who can use the agent, use one minimally scoped account per integration, and don't reuse an admin's token. Header values are stored in the plugin configuration and visible to System Admins. To trace LLM requests to the requesting user, turn on the [token usage log](observability.md#token-usage-log). Each record covers one LLM request and has the requesting user, the acting identity, and the authentication mode. It doesn't identify the tool or external action, so it can't attribute a specific external action to a person.

## Scoped channel mode

An agent using service account authentication can also run its tools in channels **without asking for approval**, by reading through a short-lived session that the Mattermost server limits to a fixed scope. Turn on **Run tools in channels without asking** in the service account section of the agent's **MCPs** tab. Only system administrators and people with read and write [settings access](admin_guide.md#delegate-settings-access) can change it.

In a channel turn, the agent's Mattermost tools run as the **agent's bot account** on a session that:

- can read the channel the agent was used in, every public channel on that channel's team (even if the team is invite-only), every public channel on a team anyone on the server can join, and any **additional channels** you pick for the agent;
- can read nothing else. Channel and team membership neither add to nor is required for this. The bot's direct messages, group messages, private channels someone added the bot to, channels and teams under an access policy, and public channels on other teams that only some users can join (invite-only, restricted to email domains, or group-synced) are all out of reach. With compliance mode on, both public-channel parts are turned off, and the open-team part is also off when regular users cannot join teams on their own;
- cannot change anything in Mattermost. The only post is the agent's normal reply in the thread;
- lasts for one run of the agent and is revoked when the run ends, or after 30 minutes at most.

Every Mattermost read tool call and opted-in built-in web search call in such a turn runs without the Accept/Reject step and its result is shared in the thread, except questions the agent asks the user, which still wait for an answer. External MCP tools continue to follow their configured tool approval policy: they auto-run in channels only when set to **Auto Run (Everywhere)**, and otherwise still wait for approval. The catalog for those turns contains only read-only Mattermost tools and tools from external MCP servers reached with service account credentials, and of those only the tools named one by one in the agent's MCP tool allowlist. State-changing Mattermost tools, read-only tools that need data a scoped session can never reach (member lists, unread counts, saved posts, user status, and similar), and other plugins' MCP servers are not used. Semantic search and file reads are limited to the same channels. Built-in web search (`WebSearch`) and its URL fetch (`WebSearchFetchSource`) are opt-in per agent: they are offered, and run without asking, only when you pick them under **Built-in tools** on the agent's **MCPs** tab, in addition to **Enable Web Search** being on in the plugin's [web search settings](web_search.md). An agent that does not name them has no built-in web search in channel turns. Provider-native web search is not part of this: it follows the agent's native tool selection and **Allow native web search in channels**. Turns started by a bot post that sets `activate_ai` have nobody to approve tools, so they still run only the tools whose policy is **Auto-run everywhere**. Direct messages with the agent are not affected: they keep using the requesting user's permissions and the usual approval flow.

> **Note:** Scoped replies and shared tool results are visible to everyone in the channel, including guests. Enable scoped mode only where every member of the channel may see content from the team's public channels.

Once the agent is saved, the **MCPs** tab shows what it can actually access in channels: the channels and teams it can read (including which teams count as open and why others do not, and any additional channel that is missing or archived), and which of the tools you picked are used or left out, with the reason. It also lists the built-in tools every scoped run gets (attaching files to the reply, asking the user a question, waiting for async work). It is computed by the server from the same rules channel turns use. It reflects the saved settings and the tools as seen for you; an access policy can narrow them further for the person who triggers the agent.

The session's limits apply only inside Mattermost. External MCP tools act on their own systems with the service account's access there, and can change data if the tool and the service account allow it. What bounds them is the set of tools you name for the agent and the permissions of the service account upstream: name only the tools the agent needs, and give the service account the least access that works, such as read-only credentials.

Requirements, checked when the setting is saved and again on every turn:

- **Use service accounts for authentication** is on. Turning it off also turns this setting off and clears the additional channels.
- **Automatically enable all MCP tools** is off, and every MCP tool is picked by name: a server cannot be granted with all of its tools. A legacy all-tools grant gives the agent none of that server's tools in channel turns.
- **Enable Channel Mention Tool Calling** is on in the plugin settings.
- The person who triggers the agent can read public channels on the channel's team (`read_public_channel`). Guests and members without that permission can't use the agent in channels while the mode is active: the agent doesn't respond, and Bridge calls return `403`.
- A Mattermost server version that can create scoped sessions, and an Enterprise license. The plugin checks this on each server node when it starts; on a server that cannot, the setting cannot be turned on and channel turns of agents that have it run with the usual approval flow.

When a requirement stops holding, channel turns fall back to the requesting user's permissions with the usual approval flow, and live scoped sessions for that agent are revoked on every node. The same happens when you remove an additional channel or a tool from the agent, so a removed tool stops running at once. If the server cannot create a session, the turn runs without MCP tools rather than with anyone else's credentials.

> **Warning:** Content from the additional channels can appear in any channel where the agent is used, including to people who are not members of them. Pick them deliberately. You can only add a channel you can read yourself, including when you have delegated settings access. Saving is refused for a channel you can't read.

For LLM Bridge calls to an agent in scoped channel mode, `channel_id` is required (requests without it return `400`). Allowlisted tools then run on a scoped session for that channel, which `user_id` must be able to read (otherwise the request returns `403`). Unlike channel turns, Bridge requests with `allowed_tools` do not fall back to the requesting user's permissions when a requirement above does not hold: they return `403`. Requests in a DM channel run as `user_id`, as before.

Audit records: each scoped session grant is recorded as `agentScopedSessionGrant`, and each tool call it runs as `agentScopedToolCall`. Both name the user who triggered the run as the actor and carry only IDs (agent, channel, conversation, post, tool name, server kind) and the outcome, never prompts, arguments, results, or the session itself.

## Dynamic tool loading

With **Dynamic tool loading** on, which is the default, an agent doesn't receive every tool schema at once. It sees two helper tools:

- `search_tools` returns up to 8 candidate tools with names and summaries.
- `load_tool` loads one tool's full schema by exact name.

The agent must load a tool before it can run it. A loaded tool stays available for the rest of the conversation, and is restored on later turns if it's still allowed. The helpers run without approval. The loaded tool still follows its own approval policy and permissions. Dynamic loading applies to normal agent conversations. LLM Bridge calls can request tool schemas directly.

This keeps large tool catalogs out of the model's context. Turn it off per agent for models that handle the full list well, or if search results are poor. Dynamic loading controls when schemas are shown. The agent's grants control which tools it may use.

## Plugin-registered MCP servers

Other plugins can register an MCP server with Agents through the LLM Bridge. Registering needs an Enterprise license. See [LLM Bridge](llm_bridge.md). Each registered server appears as a plugin row on the **Tools** tab, where you can:

- Enable or disable the whole server, set per-tool enablement and approval policy, and review unreviewed tools. Changes save immediately.
- Set an access policy and see unreviewed tool counts under **Built-in & plugin servers** on the **Configuration** tab.

Plugins can declare per-tool default approval policies (`ask`, `auto_run_in_dm`, or `auto_run_everywhere`) when they register, which apply at Enterprise and above until an admin saves an explicit policy. Undeclared tools default to **Ask Every Time**. Any explicit policy you save overrides the plugin's default, tools without a saved policy appear as **Not reviewed** until you pick a policy or select **Mark tools as reviewed**, and **Reset to defaults** clears saved overrides for that server.

Your settings are keyed to the plugin ID and survive unregistering and restarts. The plugin controls the server's name and path, and whether it can be exposed on the HTTP endpoint for external clients. You can't change that flag. Tool calls to these servers carry the requesting user's identity, so the source plugin can enforce its own permissions.

## External client endpoint

The same built-in Mattermost tools can be offered to external MCP clients such as Claude Code, Claude Desktop, Cursor, and VS Code. For connecting a client, see [Mattermost MCP server](mcp_server.md). The embedded server that agents use is always on and doesn't depend on this setting.

1. Go to **Agents > Settings > MCP servers**.
2. On the **Configuration** tab, set **Enable Mattermost MCP Server (HTTP)** to **True**, and select **Save**. It takes effect without a restart. The endpoint is `https://<your-site-url>/plugins/mattermost-ai/mcp-server/mcp`.

Then set up the sign-in method your clients use, under **System Console > Integrations > Integration Management**:

- **OAuth 2.0.** Set **Enable OAuth 2.0 Service Provider** to **True**. For clients that register themselves, also turn on dynamic client registration. That endpoint is public and needs no authentication, so anyone who can reach the server can register a client. Read the [dynamic client registration settings](/administration-guide/configure/integrations-configuration-settings#enable-dynamic-client-registration) first. If a DCR redirect URI allowlist is set, the client's redirect URI must match it. Without dynamic registration, create an OAuth app under **Product menu > Integrations > OAuth 2.0 Applications**. On Mattermost Cloud, these settings might not be changeable by workspace admins.
- **Personal access tokens.** Set **Enable Personal Access Tokens** to **True**. By default only System Admins can create them, unless you grant others that permission.

License and limits:

- Turning the endpoint on needs an Enterprise license. State-changing tools need Enterprise too, and without it they're hidden from the tool list and return a licensing message. Read-only tools are available whenever the endpoint is on. Access policies on the built-in and plugin servers need Enterprise Advanced.
- If the license drops below Enterprise, an endpoint that's already on stays on with read-only tools. Turn it off to stop external access.
- Plugin-registered tools appear on the endpoint only when the plugin marks its server for external exposure and you enable that server. A tool whose name collides with a built-in or another plugin's tool is skipped and logged.

Request limits and client-side symptoms are in [Mattermost MCP server](mcp_server.md#troubleshooting).

## Connections and timeouts

Each user has their own connection to each MCP server, except agents that use service accounts, which share one connection per agent. **Connection Idle Timeout (minutes)** closes inactive connections. The default is 30. A lower value frees resources, and a higher one speeds up repeat requests.

## Related

- [Mattermost MCP server](mcp_server.md) for letting external AI clients use Mattermost.
- [Tool approval and credentials](tool_approval.md).
- [Troubleshooting](troubleshooting.md).
