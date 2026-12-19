# Merge rule A: which pull requests the product may merge

The forge calls and the decision are in `internal/forge` and
`internal/mergerule`. aicrewd calls them in its merge job
(`internal/server/mergejob.go`), described under "The merge on the hub"
below. A member's launcher merges nothing.

## The rule

The owner's rule of 2026-10-29 (AGENTS.md, "Ownership and boundaries" and
"Delivery"): an ordinary pull request is merged as soon as both reviews are
`READY_FOR_HUMAN_MERGE` at its head and CI is green there. A person merges a
pull request on a sensitive surface and a release preparation.

The product reads the two halves of that rule from two places:

- **Readiness** (the reviews at the head, CI, a draft) is read by the
  hub's gate check (DEVELOPMENT.md, "The hub's gate check"), from the
  forge with the project's forge identity and from the board through the
  hub's peer reads. An answer that is not `merge`, or no answer, never
  merges.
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

## The merge on the hub

aicrewd's merge job runs every five minutes, as aicrewd's own reconciler,
and spends no model turn. A member's launcher, the coordinator's included,
merges nothing and holds no merging credential.

The job takes every running attempt whose latest result the coordinator
accepted, naming the head it reviewed ("The accept's head" in
DEVELOPMENT.md), and asks the hub's gate check about it. The gate check's
answer decides:

- **`merge`**: the job records the decision, sets the hub's own check
  (`hub-gate`, bound to the hub's GitHub App) green at the head, and
  checks in one store transaction that the accept, the head and the result
  still stand and that no stop and no step of the attempt is pending. Only
  then it records `requesting` and asks GitHub to merge by squash at that
  head. The outcome is read back from the forge, never taken from the
  call's answer; a refused call is read back and tried once more, and a
  head gets at most two calls.
- **`person`**: no call. The pull request is left for a person with one
  escalation of category `merge`, urgency `today`, to the team's
  coordinator, that names the gate and its sentence. A person sees it in
  `aicrew escalations list --open`.
- **`fail` or `unknown`**: the job waits and asks again at its next look.
  After a day it leaves the pull request for a person, with what it waited
  on.

The job merges only on GitHub: on Gitea and GitLab the gate check never
answers `merge`, and every pull request there goes to a person. It also
leaves a pull request for a person, with the reason code in the
escalation's context, when the attempt names no repository the hub reads
(`repository`), when the repository is not on GitHub (`forge_kind`), when
the project's GitHub forge identity cannot be used at the merge itself
(`identity`), when the
head moved during three looks in a row (`head_moving`) and when two calls
did not merge (`merge_failed`); the gate's own answers are `person`,
`gate` (a refusal of the check itself) and `waiting`. A project without any
forge identity is the gate's answer: G1 answers `person` with the sentence
that the operator sets the identity with `aicrew forge-identity set` and
that a person merges until then, so the record's code is `person`.

The job keeps its records in aicrewd's store (`merge_jobs`), one per
accepted result, and writes each one before a forge action whose answer
could be lost:

- Every look at a known pull request reads it from the forge before
  anything else, in every state: a pull request a person merged or closed
  while the job waited is recorded as such, never asked about again. A
  record found in `requesting` after a restart gets no second call without
  a read between them. A look that ends on a forge action that failed
  counts as waiting: a read of the pull request or of the head's place in
  the base, a read, set or withdrawal of the hub's check, or a read of the
  default branch. The state stays, no call is made, and after a day the
  pull request is left for a person (`waiting`) with a pending withdrawal
  kept on the record. The day counts from the first such look and is
  cleared when the record enters the decision from a wait, never by a gate
  check that passes again.
- The facts a read-back rests on are recorded before the act, never
  rebuilt after it. The accept records the pull request the hub read the
  head on, and a later report of the worker's launcher does not change it
  for that accept. That number is the one the gate check, the authors its
  internal reviews may not come from and the job read: the authors of a
  pull request are the workers of its task and of every attempt accepted
  on it or that last reported it. Being an author takes a READY away and
  nothing else: an author's `RETURN_TO_IMPLEMENTATION`,
  `REVIEW_COULD_NOT_RUN` or other verdict at the head counts as any other
  writer's, and an owner-risk mark on an author's READY leaves the pull
  request for a person. A launcher's report can add an author, so it can
  only make G8 and G9 stricter (docs/DESIGN-HOST-BOUNDARY.md, 12.2). The job reads the account the hub merges under before
  its call and writes it with the call; for a GitHub App that is the login
  GitHub gives the App, read with the App's own key. An account that
  cannot be read makes no call, and the look counts as waiting.
- `merged` is written only from a read-back, and merged means merged into
  the repository's default branch, the only base the gate check passes. A
  pull request closed with its head in the default branch, a head merged
  through another pull request or pushed by a person, is merged too, never
  "not merged"; a pull request merged into another branch is not, and the
  look goes on to the gate check. A merge at another head than the one the
  job decided on is recorded with the head that was merged
  (`pull_other_head`). A merge is the product's only when the job made a
  call and the account written with it merged it.
- Before a merge call the job reads the hub's check at the head and sets
  it again when it is not green: a recorded intent is not a set check.
- The hub's check stays set only while a look shows that the accept stands
  and that its pull request is open at the decided head. Anything else
  withdraws it before any other read: a pull request read merged, closed or
  open at another head, a look that could not read it, a pull request left
  for a person, and an accept that no longer stands, where the withdrawal
  comes before the pull request is read at all. The reads that decide the
  outcome (the default branch, the comparison) come after it, and one that
  fails leaves the outcome pending with the check withdrawn or its
  withdrawal pending. It is withdrawn after a merge too, since the check
  belongs to the commit and another pull request with that head would find
  it green. The intent to withdraw stays in the record until a read shows
  the check is not green, and a merged or closed record's look ends with
  that withdrawal. A merged or closed record keeps its state while its
  withdrawal is tried again; that is not counted. Once it is final, a look
  reads nothing more for it.
- A left record keeps reading the pull request until it is merged or
  closed, and records who merged it, also while its withdrawal fails. That
  holds on GitHub, at a look that can use the project's GitHub identity:
  while none can be used, whatever the record was left for, it reads the
  merge back once the operator sets one with `aicrew forge-identity set`.
  On Gitea and GitLab the record reads no pull request back: it stays
  `left`, and the delivery check records a person's merge. The
  escalation's option "merge it yourself" says which of the two records it.
- An accept that read no pull request (one without a forge identity) is
  left for a person at the record's first look, with one escalation, which
  may give the number the worker's launcher reported, named as its report.
  The record names no number and no head, takes none from a later report
  and reads no pull request back: it stays `left` until the attempt ends,
  and a person's merge is recorded by the delivery check. A new accept of
  the result that reads a pull request puts its number on the record, which
  is then read back as any left one. The merge call needs the accept's own
  number.
- A record whose accept no longer stands is withdrawn and dropped.

After the merge the delivery check runs as for a person's merge: aicrewd's
message that the pull request was merged starts it in the coordinator's
launcher.

### Before the product merges for a project

The product merges nothing for a project until the things below are in
place. The first group is set once for each project, before the members'
launchers are upgraded to the release that removed the launcher's merge.
The second group is what each task and its pull request need. The gate
check's G1 to G14 need nothing else: G4, G5, G13 and G14 read the pull
request and the attempt as the product leaves them.

Once for each project, before the launchers are upgraded:

1. The project's forge identity, the hub's GitHub App for the project:
   `aicrew forge-identity set --project PROJECT --forge github --host
   github.com --kind github-app --app-id N --installation-id N
   --secret-file KEY.pem` (DEVELOPMENT.md, "The hub's forge identities").
   G1 reads it.
2. The project's repository in aimem, the GitHub repository the work
   happens in (`aimem project repo set`). The coordinator's offer names it,
   and G2 and G3 compare the attempt's repository with it.
3. The hub's binding with one peer credential, which G7 to G10 read
   through: `aicrew hub add NAME --config aicrewd.json --base-url URL
   --tls-trust-mode MODE --tls-trust-value VALUE --cred-dir DIR` with a
   directory that holds `aimem-peer.token`, then a restart of aicrewd
   (DEVELOPMENT.md, "Binding a hub" and "Moving a hub to one peer
   credential"). The hub's aimem issues that file from its release with
   credential lists, 0.24.0, by a rerun of `aimem identity peer
   provision` with the first provisioning's arguments.
4. The required check on the base branch: a rule on the project's default
   branch that requires the check `hub-gate` from the hub's App, for
   every account, the repository's owner too, with no bypass, which G6
   reads. Every other check the rule requires names its application.
5. A valid declared list, `.aicrew/sensitive-paths`, on that branch, which
   G12 reads ("The declared list", above).
6. The project's review gates record in aimem, which G7 reads from the
   team read; the hub's aimem carries it there from 0.23.0. It is one of
   `aimem project gates set --project PROJECT --external required
   --reviewer ACCOUNT`, which names the forge account of the external
   reviewer, or `aimem project gates set --project PROJECT --external
   none`. Which reviews each pull request needs follows from it (item 9).
7. The team's review roles and its workers' identities. The hub's
   administrator gives the roles with `aimem identity team role-set`: with
   `none`, at least one member that holds the reviewer or architect role
   and is not an author; from size M up, under either record, a member
   that holds the architect role. The authors are the workers of the
   task's attempts and of every attempt accepted on the pull request or
   that last reported it, each by the aimem user its join linked; a
   worker without one makes G8 and G9 unknown under either record. An
   author's READY is never counted; its other records at the head count
   as any other member's.

For each task and its pull request:

8. Each task's typed size, which G10 reads, and G9 from M up. The
   coordinator sets it in its team conversation with `aimem task size`
   (triage) before it offers the task: triage refuses a size while a team
   holds the task, so it cannot be set or changed during the attempt. The
   hub's aimem and the coordinator's aimem client have it from 0.23.0.
9. The reviews at the head, by the review gates record:
   - `required`: the named reviewer's review comment on the pull request,
     READY_FOR_HUMAN_MERGE at the head named by its full SHA (G7). G8 is
     then not a gate, so a task of size XS or S needs no internal review
     record. From size M up, G9 needs an architect's review record READY
     at the head.
   - `none`: G7 is not a gate. G8 needs an internal review record READY at
     the head from a member that holds the reviewer or architect role and
     is not an author. From size M up, G9 needs an architect's review
     record READY at the head and, besides it, a counted READY of another
     user: one user holding both roles gives one review, not two.

   A member writes a review record with `aimem task review add` (verdict
   READY_FOR_HUMAN_MERGE, the head's full SHA) in its team conversation,
   before the coordinator's accept. The hub and the member's aimem client
   have review records from 0.21.0.
10. CI at the head: at least one check run other than `hub-gate` that
    completes with success, which G11 reads.

Without each, the gate check answers:

| Missing | Gate | Answer | The pull request |
| --- | --- | --- | --- |
| 1, the forge identity | G1 | `person`, with the sentence that names `aicrew forge-identity set` | left for a person at once |
| 2, the repository in aimem | (offer), G2 | the coordinator's offer is refused `repository_mismatch`; a binding removed or changed after the offer is `person` at G2 | no attempt is made, or left for a person at once |
| 3, the one peer credential | G10 | `unknown`, "the hub binding has no task.read credential: move it to one peer credential (aicrew hub add)"; G8 and G9 are `unknown` too when the binding cannot read reviews | waits, and after a day is left for a person with that sentence |
| 4, the required check | G6 | `person`: no rule that applies to the branch requires `hub-gate` bound to the hub's App | left for a person at once |
| 5, the declared list | G12 | `person`: "sensitive", because the base branch declares no `.aicrew/sensitive-paths` or the list is unreadable | left for a person at once |
| 6, the review gates record | G7 | `unknown`: "the project's review gates record is not set", or the record is not in a form the hub reads | waits, and after a day is left for a person |
| 7, a reviewer outside the authors, with `none` | G8 | `person`: "no holder of the reviewer or architect role in the team is outside the authors: a person merges" | left for a person at once |
| 7, a worker's linked aimem user | G8, G9 | `unknown`: "an author of the pull request has no verified aimem identity, so no internal review can be counted" | waits, and after a day is left for a person |
| 8, the size | G10, G9 | `unknown`: "the task has no size set", and G9 "the task's size is not known, and no architect review is counted at H" | waits, and after a day is left for a person |
| 9, the external review, with `required` | G7 | `fail`: no external review from the named account names the head, or the review's own sentence when it names an older head, an abbreviation or another verdict | waits, and after a day is left for a person |
| 9, the internal review, with `none` | G8 | `fail`: "no internal review is counted at H" | waits, and after a day is left for a person |
| 9, the architect review, from size M | G9 | `fail`: "the task is SIZE: an architect review at H is required", or, with `none`, that the only counted reviews are one user's | waits, and after a day is left for a person |
| 10, CI | G11 | `fail`: "no CI result at H yet" | waits, and after a day is left for a person |

A gate that answers `person` decides over one that answers `unknown` or
`fail`, so a project that lacks the list and the binding is left at once
on G12 and never waits on G10. On Gitea and GitLab a person merges every
pull request: the launcher's merge on Gitea is removed with the launcher's
merge step.
