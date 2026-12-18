# Prompts, LLM context and skills

Owners: @crspeller, @nickmisasi
Why it matters: prompt templates, the tool list and formatted Mattermost data
decide what the model sees. A tool that should be hidden, a skill loaded from
stale settings or content from an unreadable channel ends up in every turn.
Reference: `AGENTS.md` (`format/` rule, tool filtering in `llmcontext/`),
`docs/what_agents_see.md`, `docs/skills.md`.

## High

- `hidden-tool-exposed`: changes `llmcontext/` so a tool disabled by feature
  flag, channel type, scope or agent settings appears in the flat tool list or
  in dynamic `search_tools` loading.
- `context-includes-unreadable-data`: puts channel, user, post or file data
  into the model's context that the requester cannot read, or that a scoped
  session does not cover.

## Medium

- `security-instruction-removed`: removes or weakens prompt text that tells
  the model how to treat untrusted content, links or tool results, without a
  code-level guard replacing it.
- `context-assembly-change`: changes what private or scoped Mattermost data
  `llmcontext/` gathers or how it handles lookup errors.
- `skill-loading-change`: changes skill access, storage error handling, or
  which agent or runtime settings `load_skill` reads at call time.

## Low

- `prompt-or-formatter-change`: edits to prompt templates, prompt wording,
  locale or citation instructions, or `format/` output that keep security
  guidance intact and add no unreadable data.
- `refactor-same-context`: moves or renames code with the same context and
  tool list.

## Focus hints

Anchor on the template line or context field that changed. In `check`, name
which entry points use the path and what restricted tool or unreadable data
could reach the model.
