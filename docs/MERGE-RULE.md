# Merge rule A: which pull requests the product may merge

The forge calls and the decision are in `internal/forge` and
`internal/mergerule`; the coordinator's launcher calls them in its merge
step (`internal/agent/merge.go`), described under "The merge step" below.

## The rule

The owner's rule of 2026-10-29 (AGENTS.md, "Ownership and boundaries" and
"Delivery"): an ordinary pull request is merged as soon as both reviews are
`READY_FOR_HUMAN_MERGE` at its head and CI is green there. A person merges a
pull request on a sensitive surface and a release preparation.

The product reads the two halves of that rule from two places:

- **Readiness** (the reviews at the head, CI, a draft, an `OWNER-RISK:`
  line) is read by the forge-gates skill's `gates`, the same rules the
  delivery check applies after the merge. The merge step runs it; an
  answer that is not `ready`, or no answer, never merges.
- **The surface** is decided by `mergerule.Decide` at the merge, from the
  pull request's changed files at its head and the project's declared list
  read from the base branch. This document describes that half.

## The declared list

The list is the file `.aicrew/sensitive-paths` on the base branch the pull
request targets. It is read from the base, never from the pull request's
head, so a change cannot loosen the list that judges it. A pull request that
changes the list file is sensitive. The list is used only when its path on
the base branch is a regular file in the repository's tree: a symbolic link
(or a path below one), a submodule, a directory, or an entry whose type the
forge does not state is never followed or read, and makes every pull
request sensitive.

The format is UTF-8 text, one entry per line:

- A blank line, and a line whose first character after spaces is `#`, is
  skipped. A `#` later in a line is not a comment.
- `release FILE REGEX` names the release file and the heading a release
  preparation adds to it. `REGEX` is a Go regular expression matched against
  each line of `FILE`. The list has exactly one release line.
- Every other line is a path, relative to the repository's root, of
  segments made of ASCII letters, digits and `._@+-`, where `*` stands for
  any run of those characters inside one segment. A line covers the file it
  names and, when it names a directory, everything below it; a trailing `/`
  is allowed and changes nothing. Lines are compared in any case. `**`,
  `?`, character classes, a leading `/`, `.` or `..` segments, an empty
  segment and a segment ending in `.` are not lines.

A line that is none of these makes the whole list unreadable, and so does a
list without a release line, without a path line, longer than 64 KiB, or not
UTF-8. An unreadable list, and a base branch without the file, make every
pull request sensitive: a project gets no merges by the product until it
declares a valid list.

Write the lines broad, whole directories, so that a new file of a sensitive
surface is covered without a change of the list. This repository's own list
is `.aicrew/sensitive-paths`, written from the sensitive surfaces AGENTS.md
names.

## The decision

`mergerule.Decide` answers `ordinary` only when all of these hold:

1. The forge listed the pull request's changed files whole, at one head: the
   count the forge reports (GitHub's `changed_files`, Gitea's
   `X-Total-Count`, GitLab's `changes_count`) equals the files read, the
   head did not move while they were read, and the base branch was not
   changed to another branch. That head is the decision's `Head`, and the
   merge names it. New commits on the base branch are not compared: the
   files are the head's change against the merge base, which they do not
   move.
2. The list was read from the base branch and every line of it is valid.
3. Every changed file has a status the decision reads (added, modified,
   removed, or renamed or copied with the path it had), and every changed
   path, and the old path of a renamed or copied file, is a
   valid path (the characters a list line may use, without `*`) and is on
   no line, and none is the list file.
4. The release file, when the change touches it, is read on both sides
   whatever its status (at most 8 MiB each), and the head adds no line
   matching the release heading. Only three pairs are not a release: added
   (missing at the base, a regular file at the head), removed (a regular
   file at the base, missing at the head) and modified (a regular file on
   both). Every other pair, such as the file removed and a directory of its
   name added, or a link on either side, is a release.

Anything else answers `sensitive` or `release`, with a reason that names
what was found or what could not be read. A changed path with a space, a
backslash or a character outside ASCII is never read as ordinary. Another status, or a rename or copy without the path it had, is
sensitive. A release file renamed, copied, or present in another case is a
release.

The known limit: a sensitive file that no line matches is merged as
ordinary. The list decides only which paths are sensitive; what a change
does is read by the two reviews, which stay preconditions of every merge.

## The forge calls

`forge.MergePull` merges by squash, naming the head the decision read:
GitHub's `sha`, Gitea's `head_commit_id`, GitLab's `sha`. The forge then
merges nothing when the head moved, and the call reads the pull request
before the request, refusing a head that is already another, and after it,
returning the pull request only when it reads as merged. Whatever its
error, the caller reads the pull request again before it does anything else.

`forge.PullFiles` reads the changed files page by page. `forge.FileAt`
walks the repository's tree at a ref one directory at a time and says what
the path is: a regular file, a symbolic link, a submodule, a directory, an
entry of a type the forge does not state, or nothing. Only a regular file is
read, by its blob's SHA from the same listing, at most a given length, so a
symbolic link is never followed. GitHub's listing is the git tree, Gitea's
the contents listing with its stated type, GitLab's the repository tree
with each entry's mode.

## The merge step

The coordinator's launcher (`aicrew-agent serve` in a coordinator's home)
reads the team's open attempts at its first tick, every five minutes and
after each turn. An attempt whose result the coordinator accepted, and whose
result is a pull request, is taken one step further at each look. A worker's
launcher has no merge step. The step spends no model turn.

It merges only when all of these hold, read in this order:

1. The home has a forge credential for the pull request's host, and the
   URL is a pull request in that forge's dialect (`/pull/N` on GitHub,
   `/pulls/N` on Gitea).
2. The pull request is of the repository the hub binds to the attempt's
   project (host, path and forge kind), with the binding's access `write`,
   read live from aicrewd before the pull request itself is read. The
   attempt's result reference can be a text a worker's turn wrote, so this
   check, not the reference, holds the merge to the project. Any other
   access, or none, is left for a person; projects that could not be read
   are read again at the next look.
3. The forge is GitHub or Gitea, where both reproducers (a merge naming a
   stale head merges nothing; a tag named as the base does not shadow the
   branch) were observed. On any other kind a person merges.
4. This launcher did not ask the attempt to stop. aicrewd's list of open
   attempts shows no requested stop, and a stop may be asked of an accepted
   attempt, so the launcher notes every stop in the home
   (`state/stops.json`) before it asks for it and keeps the note whatever
   the answer. A noted attempt, or a note file that cannot be read, is
   never merged.
5. The pull request's author is the attempt's worker's account on the host.
6. The external review's author is configured for the host (agent.json's
   `external_reviewer`, set by `join --reviewer HOST=ACCOUNT`) and is
   neither the worker's account nor this home's. `gates` runs on every
   forge kind with explicit authors: the local review is the worker's or
   this home's, the external one only that account's. Without explicit
   lists GitHub's checker would trust any collaborator, the worker's account
   included, as the external review's author.
7. The installed forge-gates is from ai-skills 1.50.0 or later, as the
   installer's record `.ai-skills.json` beside the skill says: its version,
   and its `skills` list naming `forge-gates`. The installer writes the
   version of the run and the skills that run installed, so a run that
   installed other skills leaves an older forge-gates under a newer version;
   a record without the list or without the name is an unrecorded checker. Earlier
   releases answer `ready` for a pull request with an `OWNER-RISK:` line,
   and their answer has the same shape as a later one's, so only the record
   can tell them apart. A home with an older or unrecorded skill set gets no
   merges by the product until the operator upgrades the skills there; the
   escalation names the version found and the version needed.
8. `gates` answers `ready`, with an exit code that matches its status, a
   full 40-character head and a base branch.
9. `mergerule.Decide` answers `ordinary` at the same head `gates` answered
   for, and the pull request still has that head.
10. The pull request's base is the repository's default branch, as `gates`,
    the decision and the forge all name it.

Then the step reads the open attempts again and goes on only while the
attempt is still accepted with the same result and reference. It records
the stage `requesting` and the head in the home's `state/turns.json`
(`merges`, by attempt), and only after that record is written asks the
forge to merge by squash at that head into the approved base. The forge
client reads the pull request just before the call and makes no call when
the head or the base differs. It records the
merge only after it read the pull request back as merged; a merge by the
home's own account after its request is the product's, any other merge is
recorded as another account's. Whatever the answer, the pull request is
read again before another merge call, and a head gets at most two calls.
After a restart, a record in `requesting` is read back first. A record in
`requesting` whose attempt is no longer accepted (sent back, stopped or
closed), or whose result was replaced by a newer one, is only read back: a
merge or a close is recorded, and otherwise the record is dropped; no merge
call is made for it.

What waits, with no message: CI pending, the external review in progress
(`hands-reviewing`), and a head that moved between the reads. A decision
that names no head (the changed files could not be read, a head that moved
during that read included) is left at once; the allowance of three reads is
for a decision whose head differs from the other reads. A wait longer
than a day, a head that moved during three reads in a row, and every other
answer are left for a person: no merge call, and one escalation of category
`merge`, urgency `today`, with the key `merge:<attempt>:<result>:<head>:<reason>` (`unknown` for a head not yet read),
so a repeat is a replay, and a new accepted result of the same attempt
raises its own escalation even at the same head. The reasons: `reviews`, `ci`, `draft`, `owner_risk`,
`sensitive`, `release`, `checker`, `base`, `author`, `repository`,
`forge_kind`, `credential`, `reviewer`, `stopped`, `head_moving`,
`merge_failed` and `waiting`. A
person sees them in `aicrew escalations list --open`. A pull request merged
or closed by anyone else is recorded as such and needs nothing.

After the merge the delivery check runs as for a person's merge: aicrewd's
message that the pull request was merged starts it.

A left record is final for its result: the step does not look at it again
until the attempt has a new result, however long that result stays
accepted. A record is removed only when its attempt is no longer accepted
or its result was replaced. In a team, the accept comes after both
reviews: with `gates-green` in the worker's set the launcher submits only
once the worker's review and the external one are READY at the head and CI
is green there, and where a process disables it the worker submits when its
gates are green. So at the step's first look the reviews are normally READY,
and `reviews` means a returned or stale review, which needs rework and a new
result anyway.

The stated limits: the team's members may share one forge account, and the
forge then cannot tell the worker from the coordinator; and the checker's
files: a turn's file tools cannot change the checker, and the deny list
refuses a plain shell write to the skill directories (WORKSPACE.md, "Deny
rules"), but that is a first line against a mistake, not a boundary: a shell
command can get past it. The boundary is the host's setup, in which the
member's system user cannot write the skill directories; it is a separate
task, required before the first run of a team in which the product merges.
