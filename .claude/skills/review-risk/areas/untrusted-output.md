# HTML artifacts and LLM output rendering

Owners: @crspeller, @edgarbellot
Why it matters: model output is attacker-influenced through prompt injection.
The artifact sandbox, its consent broker and link rendering are what stop that
output from exfiltrating data or phishing the viewer.
Reference: `webapp/AGENTS.md` ("HTML artifact frames"),
`docs/ai_output_security.md`.

## High

- `sandbox-weakened`: adds an iframe `sandbox` or `allow` token, loosens the
  artifact Content-Security-Policy, serves artifact markup outside the
  `Sec-Fetch-Dest: iframe` check, or gives artifact code a same-origin or
  host-window path.
- `broker-trust-change`: changes which messages the artifact broker accepts,
  the per-viewer bridge token, consent prompts for downloads or profile data,
  or the heartbeat that disengages an unresponsive frame.
- `link-allowlist-bypass`: renders a model-generated link, image or citation as
  clickable or auto-loading without the domain allowlist, or widens the default
  allowlist.
- `artifact-file-access`: lets `create_file` or sandbox files read or attach
  content the requesting user cannot access.

## Medium

- `artifact-ux-security`: changes the artifact security notice, consent
  wording, admin help text describing remaining egress paths, or when an
  artifact runs (click to run, deep links, reload).
- `output-rendering-change`: changes how model text, markdown, citations or
  tool results are rendered, without touching the sandbox or allowlist.
- `artifact-lifecycle`: changes artifact frame mount, teardown, focus
  handling or prompt cleanup, where a stale prompt could stay armed.

## Low

- `styling-only`: layout, spacing or copy outside security notices.
- `refactor-same-behavior`: moves or renames code with the same sandbox,
  broker and allowlist behavior.

## Focus hints

Anchor on the attribute, header, allowlist entry or message check that changed.
In `check`, say what a hostile artifact or link could now do (send data out,
navigate, steal focus, trigger a download without consent) and the browser
behavior to confirm in Chromium.
