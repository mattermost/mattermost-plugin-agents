---
name: review-risk
description: Assess how much human review a mattermost-plugin-agents pull request needs, rating each affected area Low, Medium or High against the repository's risk policy and pointing at the changed lines that need a reviewer. Use when assessing a PR's review risk, or before opening a PR to see how it will be rated.
---

# Review-risk assessment, run locally

This is for a local run before you open a PR. A Corellia assessment does not
read this file: the `review-risk` app gives its assessor the shared contract in
its prompt and this policy through its own tools.

1. **Refresh `origin/master` and load the policy from it, never your working
   tree.** Run `git fetch origin master` first so the policy comes from the
   latest default branch. A PR is judged by the policy on the default branch,
   not by one it changes. Read `areas.yaml`, `general.md` and every
   `areas/<id>.md` with
   `git show origin/master:.claude/skills/review-risk/<file>`.
2. **Read the contract.** What each tier means, how the PR's tier is computed
   and how to assess an area are the same for every repository, and live in
   the app, not here: `apps/review-risk/src/workflows/assess/policy/contract.ts`
   in mattermost/corellia.
3. **Map the files.** Drop files on the `ignore` list, assign each remaining
   changed file to every area whose `paths` match it, and put files no area
   matches in the area `general`, rated against `general.md`.
4. **Assess.** Read the PR diff from the merge base (`git diff origin/master...HEAD`)
   so upstream-only commits on `master` are not treated as reversions, and rate
   each area against its rubric as the contract says, never below the area's
   `floor`. Do not build, install or run anything.
5. **Report in prose.** For each area give its tier and why, then the changes a
   reviewer should look at with file and line ranges, then the PR's tier and the
   reason. Submit nothing and post nothing.
