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
- `security-instruction-removed`: removes or weakens prompt text that tells
  the model how to treat untrusted content, links or tool results, without a
  code-level guard replacing it.

## Medium

- `prompt-template-change`: changes a system or user prompt template, its
  variables or the locale and citation instructions.
- `context-assembly-change`: changes what `llmcontext/` gathers (channel,
  thread, user, time, skills) or its error handling.
- `formatter-change`: changes how `format/` renders posts, users, channels or
  members for the model.
- `skill-loading-change`: changes skill catalog, storage, pinning or
  `load_skill` behavior, including which settings are read at call time.

## Low

- `wording-only`: typo or wording fixes in prompts that keep their meaning and
  variables.
- `refactor-same-context`: moves or renames code with the same context and
  tool list.

## Focus hints

Anchor on the template line or context field that changed. In `check`, say
which evals cover the change (or that none do) and which entry points use the
template.
