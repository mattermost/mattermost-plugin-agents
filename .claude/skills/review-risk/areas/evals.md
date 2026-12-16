# LLM evals

Owners: @crspeller, @cpoile
Why it matters: evals are the quality gate for prompts, tools and model
defaults. A harness or workflow change that drops failures, or a rubric that
passes for the wrong reason, hides regressions in every later PR.
Reference: `cmd/evalviewer/README.md`, `AGENTS.md` (evals commands).

## High

- `eval-failures-hidden`: makes a failed assertion, crashed or timed-out
  package, missing provider or empty report count as a pass, or resolves an
  earlier failure comment without a verified recovery.
- `eval-secrets-exposed`: lets eval workflows print provider keys or run with
  secrets on code from forks.

## Medium

- `grader-or-rubric-change`: changes grading, rubrics or thresholds of
  existing evals, so the same output may now pass or fail.
- `eval-workflow-change`: changes when evals run (labels, schedules, changed
  paths), which providers and models they use, or how results are posted.
- `harness-change`: changes recording, retries, usage accounting or result
  aggregation.

## Low

- `new-eval`: adds an eval case or fixture without changing existing ones.
- `fixture-update`: updates eval fixtures or expected wording to match an
  intended product change.

## Focus hints

Anchor on the line that decides pass or fail. In `check`, name the failure that
would now go unreported, or the model output that the rubric now accepts.
