# Merge rule A: which pull requests the product may merge

Status: **part 1 of 2.** The forge calls and the decision described here
exist in `internal/forge` and `internal/mergerule`, and nothing in the
product calls them yet: after part 1 a person still merges every pull
request. Part 2 gives the coordinator's launcher the merge step (task
`01a186a3-6b24`).

## The rule

The owner's rule of 2026-10-29 (AGENTS.md, "Ownership and boundaries" and
"Delivery"): an ordinary pull request is merged as soon as both reviews are
`READY_FOR_HUMAN_MERGE` at its head and CI is green there. A person merges a
pull request on a sensitive surface and a release preparation.

The product reads the two halves of that rule from two places:

- **Readiness** (the reviews at the head, CI, a draft, an `OWNER-RISK:`
  line) is read by the forge-gates skill's `gates`, the same rules the
  delivery check applies after the merge. Part 2 runs it; an answer that is
  not `ready`, or no answer, never merges.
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
