# Webapp

Owners: @crspeller, @matthewbirtch
Why it matters: the webapp is the largest surface by review volume. Real
user-facing regressions concentrate in async state races (stale responses,
unmount, stop and reconnect), tool-approval or destructive action controls, and
host compatibility; lint and Jest cover styling, a11y and types.
Reference: `webapp/AGENTS.md`.

## High

- `client-side-only-guard`: relies on the webapp to hide or block an action
  the server does not also enforce, or sends credentials or private content to
  an unauthenticated or third-party endpoint.

## Medium

- `async-state-change`: changes loaders, websocket handlers, streaming state,
  timers or dictation flows where a superseded response, unmount, remount,
  reconnect or stop can leave stale or lost state.
- `approval-or-destructive-ui`: changes tool approval cards, delete or reset
  confirmations, or access-control editors where a user could approve or
  trigger an unintended action.
- `host-contract-break`: changes a registered host component, `window.*` host
  global usage, or plugin registry call in a way that can break against
  supported Mattermost server versions.

## Low

- `ui-and-flow-updates`: routine UI components, user flows, styling, layout,
  icons, copy, accessibility tweaks, or Redux and API client additions without
  async state races or security impact.
- `refactor-same-behavior`: moves or renames components with the same
  behavior.

## Focus hints

Anchor on the effect, handler or state update that changed. In `check`, name
the sequence to try (switch channels mid-request, stop during streaming,
reload during an approval prompt) and what should remain on screen.
