# Aicrew agent instructions

## Mode

The place of launch sets the mode and the identity, never this file. A
session started in the operator's checkout is standalone. A team member is
started from its agent home and works in a worktree of this repository;
where its home's docs and the project's process set differ from this file,
they decide.

## Start here

Read `docs/START-HERE.md`, `docs/SESSION-STATE.md` if present, and the
pinned AIForge design linked from START-HERE at session start and after
compaction. Verify Git and live task evidence rather than trusting the
handoff. Use the aimem project `aicrew`.

The task board is authoritative for live task state. `docs/BACKLOG-MAP.md`
contains IDs and ownership, not a second status list. Read the selected process
and required skills. A standalone session never joins or resumes a team; a
team member acts on tasks only through its launcher, as its home's ROLES.md
says. Cross-project dependencies must be checked by ID; unknown is not DONE.

## Ownership and boundaries

The task's assignee owns its aicrew changes; aimem prerequisites belong to
the aimem project and its assignees. Reviewing and watching integration is
not implementation.

Merges follow merge rule A (operator decision, 2026-10-29). The architect
session merges an ordinary pull request as soon as the worker's high
review and the external review are both `READY_FOR_HUMAN_MERGE` at its
head and CI is green there. The operator merges a pull request on a
sensitive surface (the list under "Delivery") and a release-preparation
pull request. No other session merges, and no merge happens with a gate
open at the head. In a team the product runs, the coordinator's launcher
applies the same rule itself (docs/MERGE-RULE.md, "The merge step"): it
merges an ordinary pull request of an accepted attempt and leaves every
other one to a person with an escalation. Parallel work across
the two repositories is allowed; within this repository use one work PR at a
time, targeting `main`.

Aimem owns knowledge, tasks, actors and access profiles. Aicrew owns teams,
membership, roles, attempts and delivery. Use direct aimem interfaces, not a
duplicate knowledge API/backlog. Never bypass a prerequisite by embedding an
unreviewed authentication or task-ownership contract. Mocks may prove a draft
but do not establish the real integration contract.

Keep the existing LICENSE (PolyForm Noncommercial 1.0.0). Aimem uses the
same license and licensor; source copied from aimem must keep aimem's
`Required Notice:` line beside aicrew's in LICENSE. Check the terms of any
other source before importing it.

Go is the build language. `docs/DEVELOPMENT.md` records the toolchain,
dependency pinning rules and the exact checks; run them before every push.
CI runs the same checks.

## Files, credentials and handoff

STRICT: `.creds/` contains credentials only. Never put scripts, logs, notes,
binaries, source checkouts or backups there. Temporary/private artifacts go
in gitignored `.work/`; reusable reviewed scripts go in `scripts/`.
Never print secrets, embed them in config/commands, commit local bindings or
fall back from a refused ordinary credential to an admin/checkpoint token.
On a Docker host shared with other projects, keep to the rules in
docs/E2E-PILOT-SIM.md, "On a shared Docker host": one project name, no
anonymous volumes, nothing host-wide, others' leftovers left and reported.
Provider authentication stays in client-supported storage.

The future product's agent-home layout is a design requirement, not something
to install over this development checkout. `repos/`, `worktrees/`, credential
naming and managed initial docs are defined in `docs/WORKSPACE.md`.

In a standalone session, `docs/SESSION-STATE.md` is a local, gitignored
single-writer handoff, at most 50 lines: owner/date, objective, verified
milestones, next, one-line pickup.
Read it after compaction. Take ownership explicitly when starting a task's
work; do not overwrite another active session's handoff. A team member's
handoff is its home's `docs/HANDOFF.md`.
Before stopping, verify first and then record commands/results, limitations
and exact next steps. Keep shared design decisions in reviewed docs and task
comments, not only this host-local file.

## Delivery

Assess READY criteria before claiming. One board task is one pull request
and one commit on main (the repository squash-merges). A task is not cut
finer than S: findings from reviews are grouped per surface into one task,
not filed one task each. L/XL work is split, no finer than M, and only where
a reviewer could not read it whole; reassess a provisional M task if its
scope grew. Take the next task right after a merge: record DONE, with
verify-delivery's evidence, once the CI on the merge commit is green,
without waiting for it before starting. Commit only intentional files on a feature branch;
preserve operator/unrelated work. No release, deployment or token/membership
changes merely because a task was merged. Use commit/body files for multiline
Git metadata on Windows, with UTF-8 and no BOM.

The gates are tiered by size and surface. An XS or S pull request on an
ordinary surface (documents, tests, CI, message texts) gets the worker's
medium pre-push review, the worker's high review at the final head and the
external review. An M pull request, and any pull request on a sensitive
surface, also gets the architect's high review at the final head, where the
architect runs another model than the author. The
sensitive surfaces are the command guard, the installers, aicrewd's routes
and authentication, the store schema and migrations, and wire protocols.
Docs-only changes get the high review too. Request external review with plain `review-this`,
watch and read the result, and never push while `hands-reviewing` is present.
Check whether the external reviewer is installed on this new repository;
a label alone does not prove it is. Report any missing gate instead of
claiming a review. The detailed shared gates follow.

## Review gates

Use the installed oh-code-review skill and read a repository-specific
custom-codereview-guide if present. Pre-push: medium inline, no subagents,
against the final pending changes. Pre-merge: high, including docs-only PRs,
with verified findings, risk and verdict posted on the actual final head.
The second local reader of the machine-wide gates is the architect's high
review, where the architect runs another model than the author, and this
repository asks for it only on M and sensitive-surface pull requests (the
tiers under "Delivery"); on the others, and on every pull request when the
architect runs the author's model, the worker's high review and the
external review are the pre-merge gate.
After a change of your own, high delta review and renewed external review
are required; a base-only update follows the patch-identity rule below.
Max/ultra only on explicit operator request.

A base-only update keeps the verdicts (ai-skills 1.26.0,
[review-gates](https://github.com/BlackVS/aiskills/blob/main/agents/review-gates.md)).
Before and after updating a PR branch from main, compute the patch identity
of your change against its merge base:
`git diff $(git merge-base origin/main <head>) <head> | git patch-id --stable`.
The same identity: post a short delta note naming the old head, the new
head, both identities and the command; do not re-add review-this, restore
WIP or draft, or clear hands-reviewed. The PR stays ready on the existing
verdicts, and CI must still pass on the new head. A different identity (a
conflict resolved with edits, or any change of yours): the full flow, with a
delta review, WIP restored, hands-reviewed cleared and review-this re-added.

Only concrete in-scope BLOCKER findings return a PR to implementation.
FOLLOW_UP findings become separate tasks, not scope expansion. Runtime
assumptions require a safe reproducer before production hardening. Never
claim CI, review or delivery without evidence for that head.

Use plain review-this; never select a reviewer model unless the operator
requests it. Watch the result and read the hands-bot comment at the named
head. hands-reviewed is not a verdict. Never push while hands-reviewing;
after a new source head (not a base-only update with the same patch
identity), clear stale hands-reviewed and re-request review.
Do not hand-edit hands-reviewing or claim the reviewer runs merely because
a label exists. Merges follow merge rule A (under "Ownership and
boundaries"); no automatic release or deployment.

PR text and reviews must omit private hosts, hub names, bindings, credential
names/paths and session URLs, even in quoted logs. At most one line of tool
attribution in reviews. Freeze scope/acceptance/non-goals and review that
scope. Write review bodies to UTF-8 files before posting.
