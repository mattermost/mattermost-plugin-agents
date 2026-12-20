# Routines

Routines run an agent on a calendar schedule without posting on success. Product name: **Routines**. Subtitle: “Run an agent on a schedule.”

Requires **Enterprise**. System-wide enable defaults to **off**.

## System-wide enable

| Setting | Config key | Default |
|---|---|---|
| **Enable Routines** | `enableRoutines` | Off |

When off: create and fire are blocked, and the agent-editor **Routines** tab and product-sidebar **Routines** item are hidden entirely. Stored Routines are kept. Recurring Routines resume when you turn it back on. A one-shot Routine that came due while the setting was off is skipped and disabled, and must be re-enabled manually. Configure it under **Agents → Settings → General**.

Limits live under `routineSettings.defaultLimits` (Recaps-shaped): max fires per day (10), max scheduled Routines per agent (5), min interval minutes (60), max concurrent fires cluster-wide (10). Over limit, a fire is **Skipped** with a reason and the schedule advances.

## Agent editor

Agent managers use the **Routines** tab (sibling of Configuration, Access, MCPs, and Skills) for full create, read, update, delete, enable/disable, and **Run Routine now**.

Each Routine has a title, instructions, time of day, IANA timezone, a Google Calendar–style **Repeat** preset (does not repeat, daily, weekly on a weekday, monthly on the nth weekday, annually, every weekday, or custom days), and a delivery user (DM notify target for failures/skips). Channel delivery is deferred. Optional skill IDs may be pinned for the fire. Time of day is shown and edited using the user’s **Display → Military time** preference (12-hour with AM/PM inside the time field, or 24-hour HH:MM); the server always stores HH:MM.

Enable/disable is a Switch on the Routines list (not on the create/edit form). New Routines are created disabled until you enable them from the list. Disabled Routines do not fire. Enabling recomputes the next run. One-shot Routines disable after a successful fire.

Create and edit open a dialog with its own **Save** (separate from the agent editor footer). When the agent editor was opened as a modal from chat, that dialog stacks above it (nested modal). Add routine stays disabled until the agent has been saved and has an id. On Save, a **silent-run preflight** checks the instructions (and pinned skills) against the agent’s fire-time auto-run tool catalog. If Ask Every Time or missing tools would break a silent fire, the dialog shows the findings and asks you to confirm **Save anyway**. List enable/disable applies immediately. Each row’s **⋯** menu has Edit, **Run Routine now**, **View run history**, and Delete. **Routine history** lists each fire attempt with when it ran, status (succeeded, failed, skipped), and the skip/failure reason in its own column when present. **View log** on a history row opens that run’s agent conversation turns (managers can read the log even when they are not the delivery user). Skips or failures that never started a turn show run metadata without a conversation. **Run Routine now** requires the Routine to be enabled; it advances the schedule like a normal fire.

While a Routine is running, its row shows **Cancel run**. After you confirm, the agent turn stops and the run is recorded in **Routine history** as failed with the reason **Canceled**; the row shows **Canceled** as its last run. The delivery user is not notified, and the schedule is unchanged, so the next run still fires. The run's log keeps whatever the agent did before it stopped. Cancel works from any server in a cluster: the server running the turn stops it within about 10 seconds. If the run finished before you confirmed, you see "This run already finished." Canceling requires the same agent-manager access as editing the Routine and is recorded in the server audit log as `cancelRoutineRun`.

## Product sidebar

**Routines** is a top-level nav item next to Skills. When **Enable Routines** is on (and licensed), everyone with access to the Agents product sees it; the LHS only opens the Routines page (CRUD is not on the nav item).

The Routines page has:

- **Agent routines** — only for System Admins and agent managers. Cross-agent list of agent-owned schedules with full create/edit/enable/delete/run. Creating a Routine picks the agent. The per-agent editor **Routines** tab remains for that agent’s schedules.
- **My routines** — for everyone. Personal (user-owned) Routines will list and CRUD here; until that API ships, the tab shows an empty state (not agent-owned rows).

When **Enable Routines** is off, the nav item is omitted entirely (and drops immediately when the setting is toggled — no page reload).

## How a fire runs

1. JobOnce schedules the next `next_run_at` (cluster-safe). On plugin activate (and every few minutes) the plugin re-enqueues enabled Routines so a missed ScheduleOnce still fires; past-due times run immediately. Managers can also fire immediately via **Run Routine now**.
2. At fire time the worker re-checks system enable, license, Routine enabled, and agent access (fail closed). The Routine’s `agent_id` is the agent config ID from the editor (not the Mattermost bot user ID).
3. It starts a real conversation turn (not the LLM Bridge) **without posting** to the delivery user’s agent DM on success. The system prompt includes authoritative **last successful run** and **next scheduled run** timestamps (Routine timezone) so the model does not invent schedule times. Tools still use DM auto-run policy.
4. Tools follow MCP auto-run policy for DMs (`auto_run_in_dm` / `auto_run_everywhere` / exempt). Anything that would need `ask` is filtered out of the catalog. If a turn still stops on tool approval (or a needed tool is missing), the fire is **Failed** with a reason — never left hanging and never **Skipped**.
5. The model must call `report_routine_result` (`success` or `failed` + reason) before the turn ends. An incomplete goal, a missing report, or an unresolvable tool wait is **Failed** with that reason. **Skipped** is only used for prechecks and load limits (system/license off, Routine disabled, daily/min-interval/capacity caps, channel delivery deferred).
6. Actor is the agent/bot; set `acting_user_id` only when tools need a user identity. That user is re-checked at fire time.
7. On **failure or skip**, the delivery user gets a short DM from the agent with the Routine title and reason. Successful fires and canceled runs stay silent.
8. A run does not survive a plugin restart or server crash. When the plugin starts, and every few minutes after, it marks runs that no server is still working on as failed with the reason **Interrupted by a server restart**, records them in history, and notifies the delivery user. Runs still active on another server in the cluster are left alone.

**Next run** is the next occurrence for the Routine’s recurrence **strictly after** enable/save (or after a fire) in its timezone. There is no separate start date. If today’s slot has already passed or was just consumed by a fire, next run is the following matching occurrence. The default Repeat preset is every weekday (Mon–Fri); a Saturday enable therefore lands on Monday unless you choose a preset or custom days that include the weekend. One-shot (**Does not repeat**) fires once on the next matching day and then disables.

The **min interval** (default 60 minutes) only applies after a **successful** fire. Skipped or failed attempts (for example agent unavailable) do not push an edited soon-slot to the next calendar day. On a development server (`EnableDeveloper` and `EnableTesting` both on), that success min-interval throttle is off so schedules can fire more often while testing; other limits stay enforced.

## Related

- [Manage agents](managing_agents.md)
- [Tool approval](tool_approval.md)
