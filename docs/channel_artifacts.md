# Save agent-built apps to a channel library

Channel members can save an interactive HTML app or a Markdown document an agent wrote to the channel's Channel artifacts panel, reopen it later, and keep versions. This page is for System Admins.

The library is experimental. It stores references, not copies: each saved version points at the message and file the agent posted. The app stays available only while that message and file exist, and follows the message's retention.

## Turn it on

Turn on **Enable HTML artifacts** first. The library is off until you also turn on the setting below.

| Setting | Config key | Default | What it does |
|---|---|---|---|
| Enable channel artifacts (experimental) | `enableChannelArtifacts` | Off | Shows the Channel artifacts panel and save controls, and lets agents list and read saved artifacts. Needs `enableHTMLArtifacts`. |
| Max artifacts per channel | `channelArtifactsMaxPerChannel` | 50 | Saving past the limit fails with "limit reached". |
| Versions to keep per artifact | `channelArtifactVersionsToKeep` | 20 | Saving a new version removes the oldest version records beyond this number. The current version is never removed. |

All three are under **Agents > Settings > General**.

## Who can do what

Anyone who can read the channel can open its saved artifacts. Changing the library follows the channel bookmark permissions, so custom permission schemes apply:

| Action | Permission |
|---|---|
| Save an artifact, or an agent saves one | Add bookmarks (`add_bookmark_public_channel` or `add_bookmark_private_channel`) |
| Rename, add a version, restore a version | Edit bookmarks |
| Remove an artifact or a version | Delete bookmarks |

Libraries exist only in public and private channels. Direct and group messages have none: the panel and save control are hidden there, the agent tools aren't offered, and the routes answer "not found". Archived channels are read-only. System admins have these permissions in every channel.

## What can be saved

Only HTML files (`.html`, `.htm`) and Markdown files (`.md`, `.markdown`) attached to a post written by one of Agents' own bots, in the same channel, and no larger than 5 MiB or the server's maximum file size if that's smaller. A person's attachment can't be saved. Each artifact has one format, shown as a badge in the panel, and every version of it keeps that format. HTML artifacts open in the same sandboxed viewer as HTML artifacts in posts. Markdown artifacts open in a reader that renders them like a message and runs no script. Saving the same content twice in a channel is refused and points at the existing artifact.

## Where the content lives

The library keeps a row per artifact and one per version, with the post ID, file ID, SHA-256, and size. It never stores the content.

- **Reads follow the source file.** To open, render, download, or let an agent read an artifact, Agents reads the file from the source post under the viewer's session. The file's download policy applies, including attribute-based access policies, and a denial fails closed: the artifact looks missing. The stored SHA-256 is checked on every read, and a mismatch makes the version unavailable.
- **Deleting or expiring the source makes the artifact unavailable.** If the post or file is deleted by a user, by message or file retention, or by a channel purge, the entry stays listed and is marked unavailable. Nothing is deleted automatically. Restoring an unavailable version fails.
- **Removing from the library only deletes rows.** Removing an artifact or a version, and pruning old versions, never deletes the post or file.
- **Channel deletion.** Rows for a permanently deleted channel are removed by the data retention job and when the plugin starts. Archived channels keep their library.

Back up the library with the plugin's database tables. See [Back up and automate](backup_and_automation.md).

## Agents and the library

Agents can read the library with the `list_channel_artifacts` and `get_channel_artifact` tools, which are read-only. See [Mattermost MCP tool reference](mcp_tools.md#channel-artifacts). The tools aren't offered while the library is off, or to an agent request that isn't in a public or private channel. While they are offered, the agent's instructions mention the library, so you can ask for a saved page without naming a tool, for example "What's the go/no-go deadline in our cutover runbook?" or "Add a comms lead row to the runbook page and save it."

Agents can also manage the library directly with two built-in tools:

- `SaveChannelArtifact` saves a document as a new artifact, or as a new version of an existing one. The agent sets `format` to `html` (the default) or `markdown`. Given content, it posts that content to the channel as a message from the agent, with the file attached, and records that message as the version. It can also record an HTML or Markdown file already attached to one of the agent's posts in the channel. An existing artifact keeps its format.
- `RemoveChannelArtifact` removes a library entry.

Both tools ask for approval by default, unless an integration that runs the agent, such as a project channel, lets the agent save without asking. They work only in the channel the request came from. They aren't offered in direct or group messages, and the read tools aren't offered there either. The requesting user must hold the matching bookmark permission, and the server checks it on every call. When a tool saves a file that is already attached to a post, it reads that file under the requesting user's file download policy. If the user's session isn't available, or the policy denies the file, the save is refused. Content the agent writes itself needs no session, so a turn nobody is attending, such as a scheduled wake-up, can still save it. When the requesting user's session is available, the saved file is also checked against their download policy. An agent in [scoped channel mode](mcp_integrations.md#scoped-channel-mode) gets none of these tools in channel turns, because those turns run tools without asking. See [Approve tool calls](tool_approval.md).

Because each save through `SaveChannelArtifact` posts a message, the message is visible to everyone in the channel and follows the channel's retention. If the library then refuses the save, for example because identical content is already saved or the channel's library is full, the agent removes the message it just posted.

## Audit records

Saves, renames, restores, and removals from the web app, and changes an agent makes, emit audit records with the channel, artifact, and version IDs. Records never contain titles or HTML.
