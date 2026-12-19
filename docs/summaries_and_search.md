# Summaries and AI search

Summarize a thread, channel, or unread messages with an agent, and search Mattermost with AI. Summaries need Professional and AI search needs Enterprise. The agent works only with content you can already read, and results open in the Agents pane in a private conversation.

## Summarize a thread

1. Hover over a message in the thread and select the **AI Actions** icon.
2. Choose the agent at the top of the menu if you have more than one.
3. Select **Summarize Thread**, **Find action items**, or **Find open questions**.

**React for me** in the same menu picks an emoji that fits the message and adds the reaction as you. It works at any license level.

## Summarize a channel

**Ask Agents about this channel** is a button in the channel header. Select it, choose an agent under **GENERATE WITH:**, and then choose **Summarize unreads**, the last 7 or 14 days, or **Select date range to summarize**. You can also type your own question about the channel, for example "What decisions were made here?" or "List open action items with owners".

To summarize only what's new, scroll to the **New Messages** line in a channel with unread messages, select **Ask AI**, and choose **Summarize new messages**, **Find action items**, or **Find open questions**.

Summaries of new messages and `/summarize-channel` read at most the last 14 days and the 500 most recent messages in that time. Older unread messages aren't included.

If **Ask Agents about this channel** fails with an error about MCP tools, ask your admin.

### Summarize from the message box

Use the `/summarize-channel` slash command:

```text
/summarize-channel --period 3d --bot @assistant
```

- `--period` accepts hours (`5h`), days (`3d`), `1w`, or `2w`. Anything else falls back to 24 hours. The default is 24 hours.
- `--bot` names the agent. Without it, Mattermost uses the workspace's default agent, not the agent you selected in a picker.

## Search with AI

AI search is an experimental feature. The agent runs several searches and reads the surrounding threads before it answers.

1. Select the Mattermost search bar and choose the **Agents** button. If you have several agents, pick one under **SEARCH WITH**.
2. Ask a question or enter search terms, for example "what did we decide about the new product launch?"
3. The agent answers in the Agents pane and cites the posts it used with links. Reply in the thread to ask a follow-up.

To ask about the channel you're viewing, type `/ask-channel` followed by your question. The command always uses the workspace's default agent. The agent searches that channel first and then, if the answer isn't there, other content you can access. When the answer comes from another channel, it tells you which one.

### Search behavior

- Searches run as you. The agent can't find content you can't access.
- By default the agent uses keyword search. If your admin set up semantic search, it also finds related content that doesn't contain your exact words.
- The agent needs access to the built-in Mattermost tools. If it says it can't search, ask your admin.
- If no relevant posts turn up, the agent says so instead of answering from general knowledge.
