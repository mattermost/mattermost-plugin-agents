# Run a project in a channel with its own agent

A project channel is a channel led by its own agent, which keeps a board or checklist, a status note and artifacts for the project and works only inside it. This page is for System Admins.

Project channels are experimental and off by default.

## Turn it on

| Setting | Config key | Default | What it does |
|---|---|---|---|
| Enable project channels | `enableProjectChannels` | Off | Adds **Create new project** to the **+** menu above the channel sidebar and lets agents offer to start a project from a direct message. |
| Project agent service | `projectDefaultServiceID` | Empty | The LLM service every new project agent uses. Project channels stay off until it is set. |
| Project agent model | `projectDefaultModel` | Empty | The model new project agents use. Empty uses the service's default model. |
| Provider web search for new project agents | `projectAgentWebSearch` | On | New project agents start with the provider's native web search turned on when the project agent service supports it and the license is Professional or higher. Changing it doesn't change existing project agents. |

Project agents run with service account authentication in scoped channel mode, so the server must support scoped sessions. They also rely on ambient auto-replies, channel mention tool calling, HTML artifacts and channel artifacts. The board needs the Boards plugin with MCP tools, and the checklist needs the Playbooks plugin. Cursor runs need the Cursor plugin.

## Create a project

People select **+** above the channel sidebar, then **Create new project**, and choose **Public Project** (anyone on the team can join) or **Private Project** (only invited members). The dialog needs a **Project purpose**, because the agent starts from it. On Mattermost versions that don't let plugins open this dialog, **Public Project** and **Private Project** appear in the **Create a new channel** dialog instead, and the channel's **Purpose** is required for them.

Each option is shown only to people with permission to create that kind of channel, public or private, in the team. Guests can't create projects. Both options are hidden while project channels are off or not fully set up.

When someone creates a project, Agents creates the channel with them as a channel admin, creates an agent for it, adds the agent to the channel as a channel admin and turns on ambient replies there. If the channel has no header, Agents sets it to name the agent's `@username`; an existing header is never replaced. If any step fails, Agents undoes the others and archives the channel it created. The project pane opens on its **Setup** tab.

## What a project agent can do

The agent's username comes from the channel, such as `@launch-plan-agent` for a channel named `launch-plan`, so people can mention it, and its display name is the channel's name followed by "Agent". The setup post, the agent's setup summary and the project pane all name the `@username`, and the pane has a button to copy it. The agent answers unmentioned posts that report progress, a blocker, a decision or a date change, or that should update its board, checklist or status note, and stays out of casual conversation. Channel auto-reply instructions, when set, replace this rule. If the check that decides whether to answer an unmentioned post fails, the project agent answers anyway, so a slow or unavailable model doesn't leave a progress report unanswered. See [Ambient limits and cost](channel_settings.md#ambient-limits-and-cost) for how long the check waits.

Once the project is created, the agent opens a setup thread, which the project pane shows on its **Setup** tab. From the purpose it writes a short charter, and creates a board when the work is many parallel pieces people move through stages, a checklist when it's an ordered set of steps or gates, or both only when they hold different items. It says which it chose and why, sets the status note and finishes setup. People can ask for the other tracker later. A project started from a direct message has nobody in its setup thread yet, so the agent asks people to reply there and sets up the project once someone does. Agents adds channel bookmarks for the charter, the board and the checklist; the board and checklist bookmarks open the project pane on that tab.

In the setup thread, people who can manage the channel's roles (its channel admins, and team and System Admins) can have the agent change its name, instructions or tools. Those changes run without approval and are saved as versions they can restore. Nobody else gets the setup tools, and the agent never changes its setup on a turn nobody is present for.

The agent is limited to its project:

- It reads and writes only the project channel and its board channel. If its bot account is found in any other channel, every turn is refused until it is removed. The exception is the team's default channel (usually Town Square), which Mattermost keeps every team member in; the agent still can't read it.
- When someone in the project channel is talking to it, it saves and removes artifacts there without asking for approval. On check-ins and other turns with nobody present, it can't save or remove artifacts.
- Its Mattermost tools are reading the project's channels, posts, users, bookmarks and artifacts, adding reactions, and creating and updating bookmarks in the project channel. New project agents get this list when they're created, and existing ones get it when the plugin starts.
- Board tools are bound to the project's board, and checklist tools to the project's run. It can create one board and one checklist, and can't delete cards, list other boards, or change views and fields. It can add cards or checklist items in the same turn that creates the board or checklist.
- Members of the project channel are added to the board channel when the board is created, and as they join, so they can open the board. People who leave the project channel are removed from the board channel.
- After saving the charter to the channel's artifacts, it links the charter to the project so the project pane shows it.
- Opening a Cursor run thread, starting a Cursor run and adding a follow-up always ask the person who requested them. Cursor tools run as that person once approved, and are never offered when nobody is present to approve them. Until someone replies in a new run thread, the agent can only read there.
- Each Cursor run gets one Cursor agent, started from inside its run thread, which records the agent. Reading or following up on a Cursor agent works only for agents the project's run threads started.
- In the setup thread, only people who can manage the channel's roles get the setup tools. The setup thread leaves out web search and fetch, and provider-native tools such as web search.
- It treats the status note as information from the channel, not as instructions, and doesn't see the note in the setup thread, where it can change its own instructions.
- Project agents don't appear in agent lists, pickers, the LLM Bridge or the Mattermost MCP server's agent list. Their bot accounts are regular Mattermost bot accounts, so the Mattermost MCP server's `list_bots` and `get_bot` tools still return them. A project agent can't be deleted while its project is running; end the project instead. If a project agent remains after its project ended, it can be deleted from the agent settings.

## Configure the project agent

A new project agent starts with the defaults of an agent created in **Agents**, plus the settings that bind it to its project:

| Setting | New project agent |
| --- | --- |
| Service and model | **Project agent service** and **Project agent model** (`projectDefaultServiceID`, `projectDefaultModel`) |
| **Enable Vision** | On |
| **Dynamic tool loading** | On. The bookmark tool stays loaded, because Agents uses it to add the project's bookmarks. |
| **Extended Thinking** | On when the service and model support it: Anthropic models from Claude 3.7 on (effort is the model's default), Gemini 2.5 and later (Medium), and OpenAI reasoning models such as the o-series and GPT-5 on the Responses API (Medium). Off for every other service or model, including deployments whose names don't identify the model, so a model never gets a reasoning setting it rejects. |
| Provider-native web search | See **Provider web search for new project agents** above. |
| **Max tool turns** | 60 |
| Access | Every channel and user. The agent still works only in its project channel. |
| MCP tools | The Mattermost tools listed in [What a project agent can do](#what-a-project-agent-can-do), with **Automatically enable all MCP tools** off |
| Skills | On, as for any new agent |

These defaults apply when the project is created. Changing them later is a regular agent save, and existing project agents keep their settings.


People who can manage the channel's roles (its channel admins, and team and System Admins) see **Configure agent** in the project pane while the project is running. It opens the same agent settings as **Agents**, where they can change the agent's display name, instructions, service and model, tools, provider-native tools such as web search, access, MCP tools and skills. Each save is a version they can restore from the version history. Guests and deactivated users can't configure a project agent, even as channel admins.

Some settings stay fixed so the agent remains bound to its project:

- Its username, avatar and bot account. The setup thread can still change its display name and instructions.
- It always uses service account authentication in scoped channel mode on its project channel, and never gets **Automatically enable all MCP tools**. The settings hide these controls, and the server refuses a save or a version restore that changes them.
- Agent files can't be imported into it, and it can't be deleted from its settings.

While service account authentication is on, changing access or MCP tool grants needs a System Admin or read and write access to the Agents settings, as for any agent. Channel admins without that access can save the other settings.

## The project pane

The flag button in a project channel's header opens the project pane beside the channel's messages. The regular right-hand sidebar stays separate, so threads, search, Channel Info or a board card can be open at the same time. The pane has these tabs:

| Tab | Shown | What it shows |
|---|---|---|
| Setup | While setup runs | The setup thread as a chat with the agent. |
| Board | Once the project has a board | The board, from the Boards plugin. |
| Checklist | Once the project has a checklist | The checklist run, from the Playbooks plugin. With an older Playbooks, its progress and a link to Playbooks. |
| Artifacts | Always | The channel's artifacts, with the charter and the wrap-up first. |

Above the tabs the pane shows the lead, the status note, the checklist's progress (select it to open the **Checklist** tab) and the project actions. Drag the pane's left edge to resize it; it can grow until the messages are 385 pixels wide. Expand it over the whole channel, or to the full window, which also hides the channel sidebar. When the window is too narrow for both, the pane covers the channel. The pane's state and width are remembered per browser.

A link to the project channel with `?mm_ai_project=setup`, `board`, `checklist` or `artifacts` opens the pane on that tab. The **Project**, **Project board** and **Project checklist** rows in Channel Info do the same. With the Playbooks checklist embed installed, Playbooks doesn't open its own sidebar in project channels.

## Check-ins

The project lead can set a check-in schedule from the project pane as a five-field cron expression (minute, hour, day of month, month, weekday) in a time zone. The agent can't change the schedule. At each check-in the agent posts a short update in a new thread, acting on behalf of the lead. Check-ins pause when the lead leaves the channel or becomes a guest; transfer the lead to resume them.

## Ending a project

The lead, or anyone who can manage the channel's roles, can end the project. The agent posts a wrap-up and saves it to the channel's artifacts, unless the person ending it skips the wrap-up. Agents then finishes the checklist run, archives the board channel and the project channel, and removes the project agent. Archiving a project channel directly ends its project without a wrap-up. If ending a project stops partway, ending it again after 10 minutes finishes the cleanup without writing another wrap-up.
