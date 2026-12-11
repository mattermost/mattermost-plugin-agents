# Set up dictation

Let users dictate messages with a microphone button in every Mattermost message box. Audio streams from the browser to OpenAI or Azure OpenAI, which transcribes it while the user speaks.

Dictation is experimental and needs an Enterprise license or above. It uses its own transcription service, an OpenAI or Azure service chosen separately from the services your agents use, so a server can run agents on Anthropic and dictation on Azure OpenAI. Users don't need an agent to dictate. On this page, "the provider" means OpenAI or Azure OpenAI, whichever the transcription service uses.

## How it works

1. A user selects the microphone button and allows microphone access.
2. The browser sends its WebRTC connection offer to the plugin. The plugin checks the license, the settings, and the user's access, then creates the transcription session at the provider with the service's API key and the session settings from **Dictation**. With **Use channel context to improve accuracy** on, the session also gets the channel's name and people's names as hints. See [Channel context](#channel-context). The browser never receives an API key or a token.
3. Before answering the browser, the plugin opens its own control connection to the session. The browser then connects to the provider over WebRTC and streams the microphone audio.
4. The provider sends the transcript back to the browser, which types it into the message box at the cursor.

Azure OpenAI only creates sessions with a short-lived token, so for an Azure service the plugin first gets a 10-second token with the API key and creates the session with it. The token stays on the Mattermost Server.

The plugin ends a session when:

- the session's settings change away from the configured ones (transcription model, language, prompt or keywords, turn detection, or session type), for example because a modified client tried to change them;
- the provider reports a failed segment before any segment of the session has transcribed, which happens when the transcription model or Azure deployment doesn't exist. A failure after a segment has transcribed doesn't end the session;
- it has run for 10 minutes;
- the plugin is stopped or restarted.

The user sees that dictation stopped. When the user stops dictating, the browser asks the plugin to end the session, and the plugin hangs it up at the provider. If the plugin's control connection drops for any reason, the plugin hangs up the session too rather than leaving it unwatched.

## Set it up

1. Open **Agents** from the product switcher and select **Settings**. On **AI services**, add an OpenAI or Azure service with an API key and save, if you don't have one. For Azure, set **API URL** to the resource endpoint, such as `https://RESOURCE.openai.azure.com`. The service doesn't need an agent. See [Configure LLM services](llm_services.md).
2. For Azure, deploy a transcription model in the resource, such as `gpt-live-transcribe`. Name the deployment after its model: the name must start with `gpt-live-transcribe`, `gpt-realtime-whisper`, `gpt-transcribe`, `gpt-4o-transcribe` or `gpt-4o-mini-transcribe`, because the plugin configures the session from that name.
3. On **Dictation**, set **Enable dictation** to **True**.
4. Select the **Transcription service**. Only saved OpenAI and Azure services are listed.
5. Check the **Transcription model**, which for Azure is the deployment name, and optionally set a **Language**, then save.

| Setting | Config key | Default | Details |
|---|---|---|---|
| Enable dictation (experimental) | `dictation.enabled` | Off | Shows the microphone button to users who can dictate. Can't be turned on below Enterprise. |
| Transcription service | `dictation.serviceID` | None | The ID of an OpenAI or Azure service. Saving with dictation on fails when the service is missing, isn't an OpenAI or Azure service, has no API key, is an Azure service without an **API URL**, or has an **API URL** that isn't an absolute `http` or `https` URL with only a host and path (no credentials, query or fragment). |
| Transcription model | `dictation.model` | `gpt-live-transcribe` | For OpenAI, the model. For Azure, the name of the deployment, which must start with its model's name. Saving only checks that the name starts with a known model name, not which model the deployment runs, so keep the name and the deployed model in step. `gpt-live-transcribe` shows text while the user speaks. OpenAI has deprecated its earlier transcription models (`gpt-4o-transcribe`, `gpt-4o-mini-transcribe` and `whisper-1`), so don't use them for new setups. |
| Language | `dictation.language` | Empty (detected) | An ISO-639-1 code such as `en` or `de` for the language users speak. |
| Use channel context to improve accuracy | `dictation.useChannelContext` | On | Sends the channel's name and the names of its recent posters and members to the provider as transcription hints. See [Channel context](#channel-context). |

Example configuration, set through `PUT /plugins/mattermost-ai/admin/config` (see [Back up and automate](backup_and_automation.md)):

```json
"dictation": {
  "enabled": true,
  "serviceID": "SERVICE_ID",
  "model": "gpt-live-transcribe",
  "language": "en",
  "useChannelContext": true
}
```

Saving doesn't check that the model or Azure deployment exists. Azure accepts a session for a deployment name that doesn't exist and then fails every segment, so the plugin ends such a session at the first failure, tells the user, and logs a warning. Try dictation once after changing the model.

If the transcription service is later deleted, changed to another type, or the license drops below Enterprise, the button disappears and new sessions are refused. Mattermost never falls back to another service.

### Azure regions and quotas

- `gpt-live-transcribe` and `gpt-realtime-whisper` are offered as Global Standard deployments only, in a limited set of regions. With a Global Standard deployment, audio may be processed in any Azure region where the model is deployed, not only the resource's region. Check Microsoft's region availability for Azure OpenAI before you deploy.
- Azure limits how many realtime sessions a subscription can run at once. Each dictation session counts against that limit.

## Channel context

Transcription models get names wrong when they have no context. With **Use channel context to improve accuracy** on, the browser sends the ID of the channel the user dictates into, and the plugin adds a prompt and keywords to the session with:

- the channel's display name, for public and private channels; direct and group messages send no channel name;
- up to 50 people's names: first the authors of the channel's newest 200 posts, most recent first, then up to 100 of its members. Bots, webhooks, system messages and deactivated users are skipped;
- each person's full name when **System Console > Site Configuration > Users and Teams > Show Full Name** (`PrivacySettings.ShowFullName`) is on, otherwise their nickname or username.

The prompt is capped at 1,000 characters, below the provider's limit of 1,024; names that don't fit are left out, starting from the end of the list. Angle brackets, quotes, line breaks and control characters are removed, and each name is cut to 64 characters.

- The plugin builds the hints only for a channel the user can read. A user who can't read the channel is refused the session.
- If the channel, its posts or its members can't be read, the session starts without any context.
- Only `gpt-live-transcribe` and `gpt-transcribe` take a prompt and keywords. With other models no context is sent. For Azure, this goes by the deployment name, which starts with the model's name.
- The user's browser can see the session's prompt and keywords. They only contain names the user can already see in the channel.
- A session whose prompt or keywords change away from the ones the plugin sent is ended, like any other change to its settings.

## Who can dictate

Every active user who isn't a guest can dictate once it's enabled. Guest accounts, bots and deactivated users can't.

To restrict dictation further, attach an access policy to the transcription service. A policy applies to dictation and to agents on that service. Service access policies need an Enterprise Advanced license with attribute-based access control enabled. On Enterprise, every non-guest user can dictate. See [Policies for each resource](access_control.md#policies-for-each-resource).

Users who can't dictate don't see the button. They aren't told whether the cause is their access or the configuration.

## Network requirements

The plugin talks to the provider to create and end sessions, and each user's browser or desktop app sends audio to the provider itself.

- The Mattermost Server needs HTTPS and WebSocket (`wss`) access to the service's API host: `api.openai.com` unless an OpenAI service sets an **API URL**, or the Azure resource endpoint. It uses the server's proxy settings (`HTTPS_PROXY`). The plugin never connects to link-local, cloud metadata (such as `169.254.169.254`, `fd00:ec2::254` and `100.100.100.200`), multicast or unspecified addresses, whatever the API host resolves to. Behind an outbound proxy, the proxy resolves the host itself, so block cloud metadata endpoints at the proxy too.
- Browsers need WebRTC media traffic to the provider, over UDP or a TCP fallback. For Azure, that includes port 3478 over UDP and TCP to the Azure region of the deployment. Networks where only the Mattermost Server can reach the internet can't use dictation.
- A reverse proxy that adds a `Permissions-Policy` with `microphone=()` blocks dictation. Allow `microphone=(self)` for the Mattermost origin. Mattermost doesn't set this header itself.
- Mattermost must be served over HTTPS (or `localhost`), because browsers only allow microphone access on secure pages.

## Privacy

- Audio goes from the user's device directly to the provider and is processed under your organization's agreement with OpenAI or Microsoft, under the API key of the transcription service. Audio doesn't pass through the Mattermost Server.
- With channel context on, the channel's display name and the names of its recent posters and members go to the provider with each session. See [Channel context](#channel-context). When the provider refuses a session, the server log records its error message, which can quote the session's settings, including those names.
- The plugin's control connection receives the session's events, including the transcript, so it can enforce the session settings. The plugin doesn't log, store or audit that content.
- Mattermost and the plugin don't store audio. Dictated text goes into the message box like typed text, so until the user sends or deletes it, it can be saved as a draft, on the server too when server-synced drafts are on (`ServiceSettings.AllowSyncedDrafts`, the default).
- Starting a dictation session is recorded in the server audit log (`createDictationSession`) with the transcription service ID, the session ID and the channel ID. Names and prompts aren't recorded. See [Audit logging](observability.md#audit-logging).

## Cost and limits

The provider bills transcription to the transcription service's API key or Azure resource.

- Each user can have at most 2 dictation sessions at a time, across every server in a high-availability cluster.
- Each user can start at most 10 sessions in any 60 seconds on each server. Over either limit, starting dictation fails until a session ends or a minute passes.
- The plugin ends each session after 10 minutes, and as soon as its control connection to the provider stops responding (within about a minute). The browser also stops after 30 seconds without speech.
- A session's slot is freed once the plugin has hung it up. If the provider doesn't confirm the hangup after a few retries, or a server stops without ending its sessions, the slot stays taken for up to 11 minutes, and the provider may keep such a session running for up to its 60-minute maximum.

Use a dedicated API key for dictation with a spending limit at OpenAI, or a dedicated Azure resource with a budget. Each session start is audited (`createDictationSession`), and the server log records each session with the user, the service and the configured model.

Dictation isn't included in [token usage logging](observability.md#token-usage-log). Use the provider's usage reporting for the service's API key or resource.

## Limitations

- Only OpenAI and Azure services can transcribe. Azure services authenticate with an API key; Microsoft Entra ID isn't supported.
- Mobile apps don't show the button.
- The button is in the message formatting bar. Users who hide the formatting bar don't see it.

## Troubleshooting

| Symptom | Check |
|---|---|
| No microphone button | Dictation is on, the transcription service is a saved OpenAI or Azure service, the license is Enterprise or above, the user isn't a guest and has access to the service, and the formatting bar is shown. |
| "Microphone access is blocked" | The user denied the browser's permission prompt, or a `Permissions-Policy` header blocks the microphone. |
| "The speech service could not be reached" | The server log has the reason when the provider refused to create the session or the control connection couldn't be opened. Otherwise the browser can't reach the provider over WebRTC. See [Network requirements](#network-requirements). |
| "Dictation can't start right now" | The user already has 2 active sessions, for example in other windows, or started 10 sessions in the last 60 seconds. Stopping dictation in another window frees an active session at once. The start limit clears once fewer than 10 starts fall in the last 60 seconds. A session the plugin couldn't hang up keeps its slot for up to 11 minutes. See [Cost and limits](#cost-and-limits). |
| "You don't have access to dictation" | The license is below Enterprise, the user can't dictate, or, with channel context on, the user can't read the channel. See [Who can dictate](#who-can-dictate). |
| "Dictation is not available right now" | Dictation was turned off, or its transcription service is missing or misconfigured. |
| "Your browser's connection request was too large" | The browser's WebRTC offer was over 64 KiB. Reloading the page usually fixes it. |
| "Your browser didn't start audio processing" | The browser kept its audio engine suspended, so the plugin couldn't hear when the user speaks. Reloading the page usually fixes it. |
| "The connection to the speech service was lost" | The WebRTC connection to the provider dropped. See [Network requirements](#network-requirements). |
| "Dictation stopped at its time limit" | The session reached 10 minutes. Starting again opens a new session. |
| "Dictation stopped because its session settings were changed" | The session's settings changed away from the configured ones, which only a modified client does. The server log records it. |
| "Dictation stopped because the speech service couldn't transcribe your speech" | The provider failed to transcribe a segment before any segment of the session had transcribed. Check that the **Transcription model** exists, or for Azure that a deployment with that name exists in the resource. The server log has a warning for each such session. |
| "Dictation stopped because the Agents plugin restarted" | The plugin was stopped, upgraded or restarted while the user was dictating. |
