# Configuration, credentials and admin settings

Owners: @crspeller, @edgarbellot
Why it matters: plugin config holds provider API keys, MCP headers and OAuth
client secrets. The admin config API masks them, and a masked value must only
ever be restored for the endpoint it was saved for.
Reference: `docs/admin_guide.md`, `docs/data_handling.md`.

## High

- `secret-exposed`: returns, logs, traces, audits or hardcodes a credential
  (API key, header, OAuth secret, token in a URL path or query) that was
  masked, redacted or secret before.
- `secret-rebound`: lets a saved credential be restored or reused for a
  different URL, server identity, provider or key name than it was saved for.
- `settings-access-widened`: lets a role or delegated user read or change
  settings, credentials or services they could not before.
- `data-egress-default`: turns on by default a setting that sends content
  (channel names, user names, posts, audio) to an outside service, or removes
  the admin's choice.

## Medium

- `existing-setting-changed`: removes or renames an existing setting, changes
  its migration, or changes a default or validation in a way that alters
  behavior for existing installations.
- `config-apply-path`: changes how saved config is applied, propagated to HA
  nodes, or recomputed after license change.
- `admin-ui-credential-handling`: changes how the System Console or Agents
  settings show, edit or clear credentials and their URLs.

## Low

- `new-opt-in-setting`: adds a new opt-in setting with no credential, access or
  data-egress impact.
- `help-text-wording`: setting labels, descriptions and help text.
- `refactor-same-config`: moves or renames config code with the same stored
  and returned values.

## Focus hints

Anchor on the line that masks, restores or returns the value. In `check`, name
the edit sequence that would leak or rebind it (change the URL and keep the
masked key, rename a server, change case of the key name).
