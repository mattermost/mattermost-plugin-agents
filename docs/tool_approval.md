# Tool approval and credentials

Only the person who started a conversation can approve an agent's tool calls, and tools run with that person's credentials. This page is for admins and security reviewers. To see what to click, read [Use tools and approve actions](using_tools.md).

## Roles

The **initiator** is the person who mentioned the agent or wrote in a direct message or Agents pane thread. The initiator is the **executor**: tools run as them, unless the agent uses a service account. Anyone else who can read the channel is an **observer**. Observers can't approve, and by default can't see tool arguments or private results. Roles don't change mid-conversation.

## Whose credentials run a tool

An agent runs tools in one of two modes. The mode is a setting on the agent, not a per-call choice.

**Per-user authentication (default).** Tools run as the initiator.

- Mattermost tools use the initiator's user record, channel memberships, and team memberships. They see only what the initiator can see.
- OAuth-backed MCP servers use the initiator's own token. Two people running the same tool can get different results, because they have different scopes. A call can succeed for one and fail with a 401 or 403 for the other. A 401 from an MCP server prompts the initiator to authorize again.
- The agent's bot account never runs third-party tools. It only posts the reply and tool cards.
- For an MCP server without OAuth, the server's own configured credential decides what the call can do. The initiator rule still decides whether the call happens.

**Service account authentication.** External MCP servers get shared credentials, while Mattermost and plugin tools still run as the initiator. The initiator still approves each call. See [Service account authentication](mcp_integrations.md#service-account-authentication).

**Scoped channel mode.** An agent in this mode runs its named tools in channels without approval, on a read-only Mattermost session limited to the channel, every public channel on the channel's team (even an invite-only one), public channels on open teams, and admin-picked channels. The session limit doesn't cover named external MCP tools, which act with the service account's access. A project channel's agent still asks before tools that always ask, such as starting Cursor runs or changing its own setup, and leaves those tools out of turns nobody is present to approve. Bot-triggered turns still run only tools set to auto-run everywhere, except for a project channel's agent, whose bot-triggered turns keep the tools on its project allowlist other than tools that always ask. See [Scoped channel mode](mcp_integrations.md#scoped-channel-mode).

## Approval policies

Admins set a policy for each tool on the **Tools** tab of the MCP settings. The agent's tool grants decide what the agent may use. They never change the policy.

| Policy (Agents settings label) | Stored value | Behavior |
|---|---|---|
| **Ask Every Time** | `ask` | The initiator must accept every call, in direct messages and channels. |
| **Auto Run (DM)** | `auto_run_in_dm` | Runs without a prompt in a direct message with the agent. In channels it asks. |
| **Auto Run (Everywhere)** | `auto_run_everywhere` | Runs without a prompt in direct messages and channels. |

A tool with no stored setting is enabled and set to `ask`, except for curated read-only defaults (Mattermost, Atlassian, and Figma) and per-tool defaults declared by plugin-registered servers at Enterprise and above. Tools are off in channels unless an admin turns on **Enable Channel Mention Tool Calling**, which is experimental. See [Control agents in channels](channel_settings.md). Per call, the server decides like this:

| Conversation | Policy `ask` | Policy `auto_run_in_dm` | Policy `auto_run_everywhere` |
|---|---|---|---|
| Direct message | Ask | Run | Run |
| Channel | Ask | Ask | Run |

Some tools have no policy:

- `search_tools` and `load_tool`, the dynamic loading helpers, always run without approval.
- The built-in `CreateFile` tool always runs without approval, because it only attaches a file to the agent's own reply. `wait_for_async_work`, which schedules the agent's own follow-up, does too.
- The built-in `SaveChannelArtifact` and `RemoveChannelArtifact` tools change the channel artifact library, so they ask for approval. The exception is a project channel's own agent, which runs them in its project channel without asking. See [Channel artifacts](channel_artifacts.md#agents-and-the-library) and [Project channels](project_channels.md).
- The agent setup tools `get_my_config`, `update_my_instructions`, `set_my_display_name`, `disable_my_tools`, and `complete_setup` run without approval in the requester's own direct message while they are present. `update_my_config`, which can give the agent more access, always asks for approval. Changes are saved as versions that can be restored. `complete_setup` only records that setup is complete and creates no version. Setup turns also leave out the agent's other tools and provider-native tools. See [Set up an agent by chatting with it](managing_agents.md#set-up-an-agent-by-chatting-with-it). In a project channel's setup thread they run without approval for people who can manage the channel's roles, and nobody else gets them. See [Project channels](project_channels.md).
- `AskUserQuestion` always waits for the user's answer.
- The built-in web search tool (Brave or SearXNG) always asks. Native provider web search runs inside the provider, so it has no approval card.

### Choose a policy

- Use **Ask Every Time** for any tool that writes data, sends notifications, costs money, or returns something the initiator shouldn't see without consent. It's the safe default.
- Use **Auto Run (DM)** for read-only tools whose results are fine in a private conversation but might leak context in a shared channel. Examples: search the initiator's own mail, list their calendar. Mattermost seeds its own read-only tools at this level.
- Use **Auto Run (Everywhere)** only for read-only tools whose results are safe for every channel member, and that enforce per-user permissions themselves. Tools that call external APIs rarely qualify. Results of these tools are shared with the channel at once, with no per-call privacy choice.
- A policy only decides whether the user is asked. Limit what a tool can do with OAuth scopes and least-privilege service accounts.

### Policies below Enterprise

Setting a policy that runs tools automatically needs an Enterprise license. Below Enterprise, Mattermost's own tools use the product defaults described in [Connect agents to MCP servers](mcp_integrations.md#enable-and-approve-tools), and every other tool asks. A stricter policy you stored earlier still applies, and a disabled tool stays disabled. Remote MCP tools don't run at all below Enterprise.

## Approval rules

- Only the initiator can accept or reject a pending call. The server checks that the clicking user is the conversation's recorded initiator and rejects any other request before a tool runs. An admin can't approve someone else's call. Admins control approval only by setting the tool's policy.
- A pending call that nobody answers stays pending. It never approves itself or moves to someone else, and nothing runs. Starting a new conversation creates a new initiator.
- A reply can mix automatic and pending tools. Automatic ones show an **Auto-approved** badge. Pending ones keep **Accept** and **Reject**. When several calls are pending, **Accept all** and **Reject all** follow the same initiator-only rule.
- No other channel member, channel admin, or System Admin can approve. For an OAuth-backed MCP server, a call fails if the user's token is missing or rejected, and never falls back to the bot or a shared credential.

## Share or keep private

In a channel, after an approved call returns, the initiator chooses **Share** or **Keep private**. See [Use tools and approve actions](using_tools.md#share-or-keep-private-channels-only). Admin-relevant facts:

- The decision is recorded once, and there's no unshare.
- Tools set to **Auto Run (Everywhere)** skip this step and are shared immediately.
- Direct messages skip it, because only the initiator is there.

## What observers see

| Observers see | Observers don't see |
|---|---|
| The agent's written reply | Tool arguments, which are replaced by a placeholder while a call is pending or kept private |
| The tool name | The result of any tool the initiator kept private |
| An **Auto-approved** badge | Working **Accept** and **Reject** buttons |
| The follow-up built from shared content | Anything the agent wrote from private results that would reveal them |

## Automated triggers

A post written by a bot, plugin, or OAuth app has no human who can approve.

- Webhook posts never trigger an agent. Bot and plugin posts do only when they set the `activate_ai` post property.
- A bot post that sets `activate_ai` can start a channel turn. With channel tool calling on, Mattermost removes every tool except those set to **Auto Run (Everywhere)** and the built-in helpers. A project channel's agent is the exception: it keeps the tools on its project allowlist, except tools that always ask. With channel tool calling off, an ordinary agent's run has no tools, and a project channel's agent doesn't run at all. See [Project channels](project_channels.md).
- Any other automated post starts a run with no tools.

There's no path where a bot approves its own call. To let an automated flow use a tool, set that tool to **Auto Run (Everywhere)** after a security review, or keep a person in the loop.

## Audit

In-channel approvals are recorded in the server audit log as `toolCallApproval` and `toolResultApproval`, with identifiers only. See [Monitor Agents](observability.md#audit-logging).
