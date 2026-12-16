# Webapp

Owners: @crspeller, @matthewbirtch
Why it matters: the webapp is the largest surface by review volume. Most
findings are async state bugs (stale responses, unmount, stop and reconnect
races), accessibility, and copy or component choices that design reviews
correct.
Reference: `webapp/AGENTS.md`.

## High

- `client-side-only-guard`: relies on the webapp to hide or block an action
  the server does not also enforce, or sends data to a new server route that
  carries credentials or private content.
- `host-contract-break`: changes the host editor contract types or snapshot,
  a registered host component or plugin registry call in a way that breaks
  against supported Mattermost server versions.

## Medium

- `async-state-change`: changes loaders, websocket handlers, streaming state,
  timers or dictation flows where a superseded response, unmount, remount,
  reconnect or stop can leave stale or lost state.
- `user-flow-change`: changes what a user can do or see in an existing flow
  (agent chat, tool approval cards, agent settings, sidebar, RHS, slash
  commands).
- `accessibility-change`: changes keyboard operation, focus handling, ARIA
  labels or roles, or replaces a compass-ui component with a hand-rolled
  interactive element.
- `redux-or-client-change`: changes Redux state shape, selectors or the API
  client used by several components.

## Low

- `visual-only`: styling, spacing with compass tokens, icons or layout with
  no behavior change.
- `copy-change`: user-facing text through `react-intl`, with matching e2e
  locators updated.
- `refactor-same-behavior`: moves or renames components with the same
  behavior.

## Focus hints

Anchor on the effect, handler or state update that changed. In `check`, name
the sequence to try (switch channels mid-request, stop during streaming,
reload during a prompt, keyboard-only use) and what should remain on screen.
