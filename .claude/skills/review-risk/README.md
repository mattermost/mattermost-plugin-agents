# Review risk

This folder is the risk policy for pull requests in
`mattermost/mattermost-plugin-agents`. An assessor rates every PR **Low**,
**Medium** or **High** against it, so reviewers spend less time on low-risk PRs
and know exactly where to look on risky ones. It decides how deep a review
goes, not whether code is correct; every PR still needs a human approval.

## How it works

The assessor is the `review-risk` app on Corellia, Mattermost's agent control
plane. Depending on the deployment it assesses every push to an open, non-draft
PR, or only PRs given the `AI/review risk` label. For each head commit it:

1. loads this policy from the head of the **default branch** (`master`), never
   from the PR, so a PR cannot relax the rules it is judged by;
2. maps the changed files to areas with `areas.yaml`;
3. starts an agent that follows the app's shared contract, rates each area
   against its rubric and submits findings anchored on changed lines;
4. validates the submission and computes the PR's tier in code. Any failure
   rates the PR High;
5. when a challenger is configured, starts a second agent on another model that
   upholds or dismisses each Medium and High finding.

The shared contract (tier meanings, how area ratings combine, the escalators,
doubt, anchors, the finding cap and the assessment fields) is the same for every
repository and lives in the app, in
`apps/review-risk/src/workflows/assess/policy/contract.ts` in
mattermost/corellia, not in this folder.

You can get a rough rating before opening a PR: ask an agent to follow
`.claude/skills/review-risk/SKILL.md`, or use `/review-risk` in a tool that
loads skills from `.claude/skills/`.

## Files

| File | What it holds |
| --- | --- |
| `areas.yaml` | The area index (`version: 2`): id, name, owners, rubric, floor and path globs, the `default_rubric` file and the `ignore` list of generated files |
| `general.md` | The rubric for the area `general`: files no area maps (`default_rubric`) |
| `areas/<id>.md` | One rubric per area |
| `SKILL.md` | A local-run guide for people and coding agents. The assessor does not read it |
| `README.md` | This file, for people. The assessor does not read it |

Any change in this folder rates the PR High and needs a review from its code
owners in `CODEOWNERS`. A change takes effect for assessments that start after
it merges to `master`.

## Areas

The areas and their rules come from the code layout and from review feedback
on the 150 most recently merged PRs (October to December 2026): races on turn
and agent state, access checks that went stale or were skipped on replay,
credentials restored for the wrong endpoint, raw content in audit records and
spans, and async state bugs in the webapp drew most change requests.

`access-control` and `untrusted-output` have a `medium` floor, so any
production change there gets a focused review. Every other area has a `low`
floor and relies on its rubric. Production areas use extglobs such as
`!(*_test).go` and `!(*.test).{ts,tsx}` so test files, evals and test
infrastructure map solely to `low-risk-zones` and stay Low (never raising a
PR's tier unless a real secret is committed). A file can match several
production areas (for example `api/api_files.go` is in `access-control` and
`http-api`); each one is assessed.

## Changing the policy

- Unknown keys make `areas.yaml` invalid, and an invalid policy on `master`
  rates every PR High until it is fixed there. Negated globs (`!…` at the
  start) are not allowed, and every glob should match at least one tracked file
  under picomatch with `{ dot: true, nonegate: true }`. `git ls-files '<glob>'`
  does not support picomatch extglobs; check a glob against tracked files with:

  ```sh
  node -e 'const pm = require("./webapp/node_modules/picomatch"); const {execFileSync} = require("child_process"); const files = execFileSync("git", ["ls-files"], {encoding: "utf8"}).trim().split("\n"); const m = pm(process.argv[1], {dot: true, nonegate: true}); console.log(files.filter((f) => m(f)).join("\n"));' '<glob>'
  ```

- Every rubric lists its rules under headings named exactly `## High`,
  `## Medium` and `## Low`; a rule's tier is the heading it sits under. Each
  rule is one list item that starts with a lowercase kebab-case rule id in
  backticks, unique within the rubric, then a colon and the rule.
- Never reuse a rule id for a different rule, and prefer adding a rule over
  rewording one so earlier findings stay meaningful.
