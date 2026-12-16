# Turn lifecycle, tool approval and streaming

Owners: @crspeller, @nickmisasi
Why it matters: this is where agents decide what to run and post. It is the
most-flagged code in review: races between regenerate, stop, tool approval,
wakeups and stream recovery across HA nodes, and access checks skipped on
paths that replay stored content.
Reference: `conversations/AGENTS.md`, `AGENTS.md` (entry points list under
"Correctness and security"), `docs/tool_approval.md`.

## High

- `tool-auto-run-widened`: lets a tool run without the requester's approval in
  a case that needed it before (new auto-run path, missing policy treated as
  allow, approval skipped on resume, wake or regenerate), or lets someone other
  than the requester approve or answer.
- `replay-without-access-check`: replays stored channel, thread, file or
  meeting content into a turn (regenerate, follow-up, wake, conversation fetch)
  without re-checking the requester's current access to the source.
- `turn-policy-entry-point-gap`: changes a license gate, permission check, or
  tool approval or restriction filter for some turn entry points but not the
  others (DM, @mention, auto-reply, loop-in, regenerate, tool approve or
  reject, ask-user answers, result sharing, search, thread and channel
  analysis, meeting summary, LLM Bridge).
- `requester-data-exposed`: sends tool arguments, results or requester-only
  metadata to onlookers in a shared channel or thread.

## Medium

- `unconditional-state-transition`: writes a turn, claim, reservation,
  approval or stream status without checking the expected prior state, so a
  double click, retry, HA peer or background sweep can overwrite newer state.
- `run-cancellation-change`: changes how stop, regenerate, timeout or plugin
  shutdown end a run, including whether tool calls already started are
  cancelled and whether cleanup can touch a newer run on the same post.
- `recovery-and-wakeup`: changes stream recovery sweeps, heartbeats, wake
  scheduling or resumption after restart, upgrade or node loss.
- `goroutine-or-channel`: adds or changes a goroutine, channel relay or select
  where a send or receive can block forever once the consumer stops.
- `history-conversion`: changes how stored turns, tool calls or content blocks
  are persisted or converted to LLM history in a way that can break existing
  threads or provider message pairing.
- `error-swallowed`: turns a store or API error into an empty, default or
  success result, or reports a cleanup or rollback as done when it failed.

## Low

- `turn-tuning`: routine round-cap, timeout or status tweaks that preserve
  permissions, approval and state guards.
- `progress-and-copy`: progress messages, status text or logging that does not
  change state.
- `tracing-only`: spans and attributes around unchanged logic, with no request
  content in them.
- `refactor-same-behavior`: moves or renames code with the same transitions
  and checks.

## Focus hints

Anchor on the write or check that changed. In `check`, name the interleaving to
verify (for example "regenerate arrives on node B while node A's stream is
finalizing") and the prior state the write should require.
