# Permissions, ABAC and scoped access

Owners: @crspeller, @edgarbellot, @nickmisasi
Why it matters: agents read channels, files and posts on a user's behalf. A
missed or stale check lets one user's agent read or act on data that user cannot
see, and every LLM entry point inherits the mistake.
Reference: `AGENTS.md` ("Correctness and security"), `conversations/AGENTS.md`
for re-checking access on replay, `docs/access_control.md`.

## High

- `permission-check-weakened`: removes, narrows, reorders after use, or makes
  optional a channel, team, file, post, agent or settings permission check, an
  ABAC policy evaluation, or a license gate.
- `fail-open`: on a lookup miss or error (user, bot, agent, policy, license,
  session, channel), allows access, falls back to a default or the first match,
  or treats an error as "allowed" or "not restricted".
- `scope-escape`: lets a scoped session, scoped run or channel-scoped agent
  reach a channel, team, user or tool outside its scope, or mints a scoped grant
  without checking the requester's current access to each channel and file it
  covers.
- `file-policy-bypass`: reads, serves or registers file content without the
  requesting user's session and file-download policy, for example through a
  server-level `GetFile` or `GetFileInfo`.
- `identity-confusion`: decides who acts from a name, display name or
  `post.UserId` instead of a verified ID, or lets a requester act as another
  user, bot or service account.

## Medium

- `stale-access-decision`: reuses an access decision or a fetched channel,
  post or file object across a slow step (network, LLM, batch of lookups)
  where it can change before the access is used.
- `new-gated-surface`: adds a route, tool, setting or entry point whose
  permission or license check is new code, even when it reuses existing
  helpers.
- `policy-mapping-change`: changes how ABAC attributes, role or settings-access
  grants, or license tiers map to allowed actions without weakening an
  existing check.
- `access-error-shape`: reveals whether a denied channel, post, file or agent
  exists, or changes the HTTP status code returned on denial.

## Low

- `tracing-only`: spans, logs or metrics around an unchanged decision, with no
  denied content or credentials in them.
- `error-wording`: clearer denial message wording that keeps the same status
  code and reveals no resource existence.
- `refactor-same-decision`: moves or renames access code and every caller
  reaches the same decision for the same inputs.

## Focus hints

Anchor on the line that grants or skips access. In `check`, name the input that
reaches the wrong decision (a missing session, a private channel, a deactivated
bot, an unlicensed server) and the entry points that call this path: DM, @mention,
auto-reply, regenerate, tool approval, search, analysis, meeting summary and LLM
Bridge.
