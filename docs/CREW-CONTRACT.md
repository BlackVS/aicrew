# Aicrew membership, identity link and execution-store contract

Status: proposed design for review (task crew-contract). Nothing here is
implemented; it fixes semantics for the implementation tasks listed at the
end. Endpoint shapes, wire encoding, storage schema, service authentication
and migration remain separate implementation reviews. Updated 2026-09-25.

Parent contracts, pinned:

- [AIForge split](https://github.com/BlackVS/aimem/blob/2b068c1b8f9f499fbae304c3ab6dab0be2dd509d/docs/DESIGN-AIFORGE.md)
- [Verified identity and session context](https://github.com/BlackVS/aimem/blob/2b068c1b8f9f499fbae304c3ab6dab0be2dd509d/docs/DESIGN-AIFORGE-CONTEXT.md)
  (the "context contract")
- [Task reservation and dependencies](https://github.com/BlackVS/aimem/blob/2b068c1b8f9f499fbae304c3ab6dab0be2dd509d/docs/DESIGN-AIFORGE-RESERVATIONS.md)
  (the "reservation contract")
- [Agent workspace convention](WORKSPACE.md)

If this document and a parent contract disagree, the parent wins and this
document is wrong.

## What aicrew stores and what it never stores

Aicrew's store is the authority for agents and their verified identity links,
teams, memberships, roles, sessions and generations, execution capacity,
offers and attempts, process pins recorded on attempts, the team inbox, audit
and its own request receipts. It also keeps each attempt's handoff, the
worker's session doc as the worker's launcher pushed it ("The attempt's
handoff"): a text aicrewd stores and serves back, and never reads.

Aicrew never stores or decides: task content, task state, dependencies or
history (aimem task authority); the task reservation (aimem, reservation
contract); resource grants or knowledge (aimem, context contract); any
credential secret (workspace convention). Where an aicrew record needs one of
these, it holds a stable reference and, at most, the last value it observed,
marked as observed. An observed value never authorizes anything.

## Identities and readable names

| Record | Stable key | Readable label |
| --- | --- | --- |
| Agent | aicrew agent ID, issued by aicrew | agent label (workspace convention) |
| Linked actor | (hub ID, aimem user ID), verified by the context contract's one-time proof | aimem display name, as observed |
| Team | (aicrew service ID, team ID) | team name |
| Team project | (hub ID, stable aimem project ID) | project name, as observed |
| Task reference | (hub ID, aimem task ID) | task title, as observed |
| Session | (aicrew service ID, session ID, generation), per the context contract | none |

- An agent has at most one linked actor. Linking follows the context
  contract's proof flow and binds by (hub ID, user ID), never by name, URL,
  repository or model. Re-linking an agent to a different user is an
  operator-authorized rebind that first reconciles active work.
- Labels may change and may repeat. Any lookup by label must resolve to
  exactly one stable key or be refused; a label never merges two records.
- Model, client, client version and declared capabilities are profile data
  on the agent. They are changeable, are copied into audit for each action,
  and never authorize anything.
- One agent corresponds to one agent home (one installation), which holds one
  individual aimem credential per hub.

## Teams, projects and roles

A team names one hub, by the alias of its aimem block, and has one aimem
team access profile there, as the context contract describes. aicrewd
creates and names that profile itself through the peer operation
`team.register`, keyed by the team's ID; the hub's operator grants it
projects.

**The team record** is the team's ID, name, revision, hub, the outcome of its
last registration, and a snapshot of its grants:
- each granted project with its repository (kind, URL, host, access) and
  selected process pin;
- the state the hub answered (`enabled`, `disabled`, `not_registered`);
- when the read was sent.

aicrewd refreshes the snapshot with `team.read` on a regular interval and
at every offer and claim. A read sent earlier never replaces one sent
later. `team show` and the inbox's project scope read the snapshot.

**The project set** is the hub's grants, nothing else: aicrew keeps no list
of its own. Whether the team may read or write a project is decided by
aimem from the profile's live grants on every request.

**Offers and claims read live.** An offer and an independent claim each
read the team's grants from its hub, once, before anything begins; the
snapshot is never the answer for them:
- `409 project_not_granted`: the hub does not grant the team the task's
  project, the task is on another hub, or the team names no hub;
- `503 hub_unavailable`, retryable with `Retry-After`: the hub did not
  answer, refused the read, or its block has no `team.read` credential.

Either way no attempt begins and nothing reaches the worker or aimem. A
replay of an offer or a claim reads the hub again.

Membership is an (agent, team, role) record created or changed only by the
operator, or by redeeming an operator-issued invitation (crew-onboarding).
Team roles grant no aimem authority and no administration of aicrew.

| Role | May, within aicrew | May not |
| --- | --- | --- |
| Coordinator | offer work to a named worker, withdraw offers, review submitted results, request stop, send messages | edit membership or grants; widen any authority; mark work DONE without the project's delivery evidence |
| Worker | accept or decline offers addressed to it, report progress, block, submit results, confirm stop, send messages | claim tasks directly while its capacity is attached to an aicrew attempt; act on another worker's attempt |
| Independent worker | claim an eligible task for itself through the aimem reservation contract, then run it as its own attempt | offer work to others or manage members |

A team has at most one active coordinator session at a time. A team-wide
coordinator generation advances whenever a coordinator session starts,
resumes or ends. An offer carries the coordinator generation it was issued
under. An offer that has not been accepted when that generation is
superseded can no longer be accepted; releasing its hold follows open
question 1.

## Sessions and generation fencing

A session is one running team context for one member, as in the context
contract. A membership has at most one active session. The session's
generation advances on resume, credential rotation rebind, role change,
leave, membership removal and operator stop. Every aicrew mutation names the
session ID and generation; a stale generation is refused with `context_stale`
and changes nothing. A session that its launcher never used is replaced by the
same agent's next entry ("A session is confirmed by its token").

- **Liveness is informational.** Heartbeats and suspected disconnects are
  reported to observers, but never free capacity, withdraw accepted work or
  release an aimem reservation.
- **Leave** is refused with `work_outstanding` while the member has an offer,
  attempt or unresolved request. After reconciliation, leave ends the session
  and advances its generation.
- **Resume** revalidates identity and context online (context contract),
  then carries accepted work forward under the new generation. Pending offers
  to the resumed worker are not carried forward: they can no longer be
  accepted, and the coordinator withdraws and may re-issue them.
- **Receipt replay** rechecks current authorization and the current
  generation before returning an earlier result, so an old session cannot
  learn more than a current one.
- **A step begun before a resume** is the same agent's own step, and its
  resumed session recovers it under the same key. A token-driven begin's
  idempotency covers only its intent: the operation, the attempt or scope,
  and the request. It does not cover the acting session or generation. So
  the same agent's current session replays it, while the fenced
  generation's token replays nothing.

  A pending step gets a replacement proof for the current generation, and
  only if the resumed session still acts the step by the rule of the step's
  fact kind (Coordination facts). That is rechecked in the replacement's
  own transaction, where the write commits.
  - A pending independent claim is the claiming session's own, so its
    recorded generation moves with the resume.
  - A coordinator's resume moves the team's coordinator generation. So its
    pending offer, the worker's pending acceptance of that offer, and its
    own finalize as the accepting coordinator are refused. The coordinator
    withdraws and re-offers instead (D-ebb9-3).
  - The same key with another request is still `409
    idempotency_conflict`.

## Session introspection (aimem → aicrew)

Aimem admits a team-mode request only after asking aicrew, online, whether
the request's aimem-scoped handle names a current aicrew session
(identity.v1 §3 in aimem's `DESIGN-AIFORGE-IDENTITY-WIRE.md`). Aicrew serves
that question at `POST /v1/crew/introspect` on its HTTPS service; the
registered endpoint is the full https URL of this route.

- **Handles.** Aicrew issues a handle (`acs1_` followed by 43 base64url
  characters, 256 random bits) to a session's own agent, at the session's
  current generation. It is bound to the agent's linked aimem hub, this
  service, the session and that generation, and lives at most 15 minutes.
  Issuing again for the same session and generation is the refresh: the
  handles it replaces stay valid for at most 60 more seconds, never past
  their own expiry. A handle is active only while its session is active at
  its generation, so a resume, rotation, role change, leave, removal or
  operator stop makes every handle of the session inactive at once, with no
  separate revocation. The client receives a first handle when it starts,
  resumes or re-proves a session. Aicrew stores only a handle's digest.
- **Credential.** Aimem authenticates with an introspection credential that
  aicrew issues (`aicrew_introspect_` followed by 256 random bits in hex).
  It is bound to one aimem hub, lives at most 366 days, and aicrew stores
  only its digest; the bearer exists once, in the file the operator's
  command creates privately for it. At most two are active per hub, so a
  rotation overlaps: issue a second, move aimem to it, revoke the first.
  Only the operator issues, lists or revokes one.
- **Request.** The body is `{version, hub_id, nonce, handle}` and at most
  4 KiB. The version is required as `1` both in `X-Aimem-Identity-Version`
  and in the body; otherwise aicrew answers `400 unsupported_version` and
  evaluates nothing. A missing, unknown, revoked or expired credential gets
  `401 peer_unauthenticated`, a credential bound to another hub
  `403 peer_forbidden`, and any other malformed request
  `400 invalid_request`. Refusals use the context contract's envelope and
  never echo the request.
- **Answer.** An active handle gets `200` with `{nonce, active: true,
  service_id, hub_id, identity: {user_id, token_id}, agent_id, team_id,
  role, session_id, generation, handle_expires_at}`. Every value comes from
  aicrew's own state: the session's role, the token the session is bound
  to (which must still be the agent's linked token), and the time the
  handle stops being active. Every other state, unknown, expired, replaced,
  ended, fenced by a generation change, another hub or service, or a
  malformed handle, gets `200` with `{nonce, active: false}` and no reason.
  Introspection reads one snapshot and changes nothing: it never ends a
  session, frees capacity or stands in for a stop or a leave.

## Coordination facts (aimem → aicrew)

Before it commits a coordinated reservation step, aimem asks aicrew, online,
whether the step's coordination proof names a fact that is still true
(coordination.v1 in aimem's `DESIGN-AIFORGE-COORDINATION-WIRE.md`, as amended
by C5-w3 at aimem `0dd404a`; its fixtures are unchanged at `a9b9b6f`). Aicrew serves that question at
`POST /v1/crew/coordination`, on the same origin as introspection.

- **Proofs.**
  - Each step that needs a fact gets an `acp1_` proof (256 random bits). It
    is issued in the transaction that starts the step's intent, and it is
    bound to that one intent: the operation, the acting session and
    generation, the attempt and the request key. The six steps are the offer
    claim, the transfer on accept, the release of an offer never accepted,
    the independent claim, the finalize and the stop release.
  - A holder's `update` needs no proof.
  - A proof lives at most 15 minutes and ends when its step settles.
  - Aicrew stores only a proof's digest.
  - The proof travels only in the step's `coordination_proof` and in
    aimem's question. It never appears in an answer, a receipt, a log or a
    refusal.
- **Credential.**
  - Aimem uses its introspection credential. An introspection credential
    permits `crew.introspection`, `crew.coordination`, or both.
  - A credential without `crew.coordination` gets `401
    peer_unauthenticated` here, exactly like an unknown one.
  - A credential issued before coordination existed permits introspection
    only. Rotating it gives aimem one that permits both, which is the
    default for a new issue.
- **Request.**
  - The body is `{version, hub_id, nonce, proof}`, at most 4 KiB.
  - The version must be `1`, both in `X-Aimem-Coordination-Version` and in
    the body. Otherwise the answer is `400 unsupported_version`, and nothing
    is evaluated.
  - A credential bound to another hub gets `403 peer_forbidden`, and any
    other malformed request gets `400 invalid_request`. Refusals use the
    context contract's envelope.
- **Answer.**
  - An active proof gets `200` with `{nonce, active: true, service_id,
    hub_id, fact}`.
  - `fact` carries the kind, the operation and the task, the `k1_` digest of
    the step's request key, and the acting member (user, agent, team, role,
    session and generation). It also carries the references the kind
    requires: the offer and attempt references, the intended worker of an
    offer, the process pin, and the evidence digest. `expires_at` is
    truncated to the second.
  - Every value comes from one snapshot of aicrew's current state, never
    from the proof alone.
  - Every other state gets `200` with `{nonce, active: false}`, with no
    reason. That includes an unknown, expired, ended or superseded proof, a
    session that ended or moved to another generation, a changed role or
    membership, a moved coordinator generation, a withdrawn acceptance, and
    another hub.
  - A step reconciling after a lost reply still answers, because the member
    may retry the same key while the proof lives.
- **Process pin.**
  - `offer`, `accepted_attempt` and `independent_claim`, the steps that
    start work, carry `process: {repo, commit, manifest}`. It is aicrew's
    recorded pin, copied verbatim with no normalization, because aimem
    compares it byte for byte with the project's current selection before
    it commits, and refuses a mismatch with `process_mismatch`. No other
    kind carries a pin.
  - Aicrew records a pin only in the hub selection's forms:
    - a Git URL of at most 512 bytes, starting with `https://`, `ssh://` or
      `git@`, with no whitespace, quote or leading `-`;
    - the full 40-character lowercase commit;
    - a clean relative manifest path of at most 256 bytes that stays inside
      the repository, and is not `..`.
  - A pin recorded in any other form answers inactive, never malformed.
- **Evidence digest (C5-w3).**
  - `accepted_for_finalization` carries `evidence_digest`, and no other
    kind does. It is `e1_` and the unpadded base64url SHA-256 of the
    finalize's `terminal_evidence`: for each reference in order, the 4-byte
    big-endian length of its UTF-8 bytes, then the bytes. Nothing is
    normalised.
  - It covers exactly the references the finalize sends aimem: the
    confirmed delivery's, in their confirmed order, or the one-shot path's,
    then the attempt's identity reference ("Confirmed delivery").
    aimem recomputes it in the committing transaction and refuses a
    mismatch with `evidence_mismatch`.
  - A finalize whose recorded evidence cannot be read answers inactive.


An identity proof completes only when aimem vouches for the receipt the
client obtained. Aicrew redeems it with aimem's
`POST /v1/identity/peers/{service_id}/redemptions` (identity.v1 §2), as the
store's verifier (`internal/verifier`).

- **Peer.** Aimem is named by its https origin and trusted only through the
  configured binding: a CA-issued certificate for the origin's DNS name, or
  a SHA-256 pin of its public key, which then replaces the chain check.
  Plain HTTP, trust on first use and disabled verification cannot be
  configured. Aicrew authenticates with the redemption bearer that aimem
  issued it, read on every call from a file only its owner can read.
- **Request.** The body is `{hub_id, challenge_id, receipt}`, with the
  version header and an `Idempotency-Key` of `k1_` and the unpadded
  base64url SHA-256 of the store's full request key; the raw key never
  leaves aicrew. Malformed IDs or a malformed receipt are refused before
  anything is sent.
- **One attempt.** At most 10 s, no retry, no redirect, no proxy and no
  connection reuse; a reply body over 16,384 bytes is refused unread. The
  store's same-key retry is the recovery: aimem answers an identical
  request with its recorded outcome.
- **Answer.** Only a `200` that echoes this request's key, service and
  challenge, names the requested hub and an active token, and carries
  well-formed IDs yields an identity; a replay is accepted like the
  original. Anything else is an error, never a partial identity.
- **Failures** carry a code and whether a same-key retry may succeed. Aimem's
  refusal codes keep identity.v1's table: `rate_limited`,
  `request_in_progress` and `identity_unavailable` are retryable; the rest
  are not. A transport failure, timeout, unreadable or unrecognized reply
  leaves the outcome unknown and is the retryable `identity_unavailable`. A
  `200` that does not answer the request is `invalid_reply`, not retried.
  No error carries the bearer or the receipt.

## Session tokens

Aicrew issues no persistent agent credential (`docs/ONBOARDING-CONTRACT.md`,
model point 1): an agent proves its aimem identity afresh whenever it enters
or resumes a team session, and receives a short-lived session token for that
session.

- **Entry.** The agent asks for an agent challenge, obtains an aimem receipt
  for it with its individual credential, and enters a team, or resumes its
  own active session, with the receipt. Aicrew redeems the receipt
  ("Receipt redemption") and requires the linked identity; a new aimem
  token ID for the same user is a rotation. Before asking aimem it checks
  that the entry could succeed (membership and no active session but one
  that the entry replaces, or the agent's own active session). One
  transaction then consumes the challenge, applies the rotation, starts or
  resumes the session, and issues a token and a first aimem-scoped handle. A
  failed or unavailable verification changes nothing.
- **Token.** `ast1_` followed by 43 base64url characters (256 random bits),
  stored as a digest only. It lives at most 8 hours and is never refreshed:
  after that the agent resumes with a new proof. It is valid only while its
  session is active at the generation it was issued for, the session is
  bound to the agent's current aimem credential and the agent is still a
  member, so leave, stop, removal, resume, re-proof and rotation end it with
  no separate revocation. A handle issued under it never outlives it.
- **Authority.** The token authorizes its own session's handle refresh and
  leave, nothing else. Leave keeps its rules, `work_outstanding` included.
  A token is never a handle and never the introspection credential, and
  neither of those is ever a token; each has its own prefix and table. Aimem
  never receives the token.
- **Lost replies.** An entry retried with the same key and exactly the same
  input (challenge, team or session, service and receipt) before the
  challenge's deadline returns the recorded session with a fresh token and
  handle, and revokes those of the lost reply, in one transaction. It never
  starts a second session. The same key with any other input is an
  idempotency conflict; after the deadline, or once the session's generation
  has moved on, the retry is refused and the agent enters again with a new
  proof. A handle refresh or a leave is retried with the same key: a
  refresh replay returns the metadata without a handle, and a leave replay
  returns the recorded session although the leave ended the token.

## Client session API

`aicrewd` serves an agent's client these routes over its TLS listener. They
call only the store operations that authenticate by an aimem proof, a
session token or an invitation code; no route reaches an operation that
trusts a caller it is given, and a test enforces that.

| Route | Authentication | Purpose |
| --- | --- | --- |
| `POST /v1/crew/challenges`, JSON `{"agent_id"}` | none; rate-limited | Issue a challenge. Reply: `challenge_id`, `hub_id`, `service_id`, `expires_at`. |
| `POST /v1/crew/token`, form-encoded | the proof, or the session token | RFC 8693 exchange: entry, resume or handle refresh ("Standards mapping"). |
| `POST /v1/crew/invitations/begin`, JSON `{"code"}` | the invitation code; rate-limited | Begin redeeming an invitation. Reply: `challenge_id`, `hub_id`, `service_id`, `expires_at`. |
| `POST /v1/crew/invitations/complete`, JSON `{"code", "challenge_id", "receipt"}` | the invitation code and an aimem receipt; rate-limited | Complete it. Reply: `agent_id`, `team_id`, `role`, `hub_id`, `user_id`, `created`, `rebound`, `rotated`; no secret. |
| `GET /v1/crew/session` | `Authorization: Bearer` session token | The token's session, hub, user and token ID and expiry, `paused`, the operator's pause in force for the member (the team's or its own; absent when none), and `attempt`, the member's newest attempt as its worker that is not closed (`id`, `state`, `phase`, `task`, `branch`, `base_commit`, `process` {`repository`, `commit`, `manifest`} and `repository` {`kind`, `url`, `access`, `default_branch`}; `phase`, `branch` and `base_commit` are absent when empty, and `process` and `repository` when the attempt recorded none; the attempt is absent when there is none), which the turn loop reads for a worker's continuation. The launcher also sends it right after an entry, as the first use of the token ("A session is confirmed by its token"). Changes nothing else. |
| `POST /v1/crew/session/leave`, empty body or `{}` | `Authorization: Bearer` session token | Leave under the leave rules. |
| `POST /v1/crew/attempts` | `Authorization: Bearer` session token | Begin an offer ("Attempt steps"). |
| `POST /v1/crew/attempts/{id}/accept`, `/decline`, `/withdraw` | `Authorization: Bearer` session token | Begin an acceptance or a withdrawal, or record a decline. |
| `POST /v1/crew/attempts/claim` | `Authorization: Bearer` session token | Begin an independent claim. |
| `GET /v1/crew/attempts` | `Authorization: Bearer` session token | The team's open attempts (every state but `closed`), oldest first, for its current coordinator to reconcile when its session starts; any other member is refused `role_forbidden`. Each: `id`, `state`, `phase`, `task`, `worker_agent_id`, `worker_label`, the `coordinator_generation` an offer was made under, `offer_expires_at`, `stale` (an offer made under an earlier coordinator generation), `expired`, `declined`, `next_action`, `handoff_updated_at`, when the worker last pushed the attempt's handoff (absent when it has none), and `latest_result`, the attempt's latest submitted result (absent before a submit): its `result_seq`, which the review, confirm-delivery and finalize steps take, its `ref`, its `kind` (`pull_request` when the reference is the attempt's watched pull request, else `reference`), and for a pull request the `head` aicrewd last observed on it. Reply: `coordinator_generation`, `attempts`. |
| `POST /v1/crew/attempts/{id}/stop`, `/confirm-stop`, `/release` | `Authorization: Bearer` session token | Request or confirm a stop, or begin the stopped attempt's release. |
| `POST /v1/crew/attempts/{id}/answer`, JSON `{"text"}` | `Authorization: Bearer` session token | The team's current coordinator answers the worker's blocked report ("Answer"). |
| `POST /v1/crew/attempts/{id}/review`, `/confirm-delivery`, `/finalize` | `Authorization: Bearer` session token | Review the latest result, confirm its delivery, or begin finalizing it as `DONE`. |
| `POST /v1/crew/attempts/{id}/work` | `Authorization: Bearer` session token | Begin, or supersede, the holder's work update: block, submit or resume. |
| `POST /v1/crew/attempts/{id}/settle` | `Authorization: Bearer` session token | Settle a step through aimem's read scope. |
| `POST /v1/crew/steps/end`, empty body or `{}`, with the begin's `Idempotency-Key` | `Authorization: Bearer` session token | What became of the step begun under that key ("Attempt steps", "The end of a step"). |
| `POST /v1/crew/attempts/{id}/handoff`, JSON `{"handoff"}`; `GET` the same path | `Authorization: Bearer` session token | Replace, or read, the worker's handoff kept on its attempt ("The attempt's handoff"); the attempt's worker only. Reply: `attempt_id`, `updated_at`, and on a read `handoff`. |
| `GET /v1/crew/inbox?limit=N` | `Authorization: Bearer` session token | Deliver the member's oldest unacknowledged messages, at most N (1 to 100, default 20) and at most 128 KiB of JSON (always at least one), and record the delivery of those returned ("Inbox, receipts and audit"). Reply: `messages`. |
| `POST /v1/crew/inbox/ack`, JSON `{"ids"}`, with `Idempotency-Key` | `Authorization: Bearer` session token | Acknowledge messages delivered to the member. Reply: `acknowledged`, `already`. A message never delivered to it is `409 message_not_delivered`. |
| `GET /v1/crew/inbox/pending` | `Authorization: Bearer` session token | The member's unacknowledged visible messages, oldest first and at most a page, by `id`, `seq`, `kind` and `attempt_id`, without their text and without recording a delivery: the launcher's wake-up waits on it, and only the inbox read delivers. While the operator pauses the team or the member, it lists none and names the pause in `paused`, so the wake starts no turn. Reply: `pending`, and `paused` when one is in force. |
| `GET /v1/crew/projects` | `Authorization: Bearer` session token | Every project granted to the team (`hub_id`, `project_id`, `repository {kind, url, access}` or `null` when the hub binds none, and `toolchain`, the name of the development toolchain the operator selected for the project with `aicrew team toolchain`, absent when none), read from the hub first, else from the grants snapshot: what a member learns of its team's projects; its launcher records them in the home at each session start. Members read their team's projects, never edit them. Reply: `projects`. |
| `GET /v1/crew/requirements` | `Authorization: Bearer` session token | The team's granted projects with the repository the hub binds to each (`hub_id`, `project_id`, `repository {kind, url, access}`), from the grants snapshot: what a member's home verifies ("Capabilities"). Reply: `projects`. |
| `POST /v1/crew/capabilities`, JSON `{"capabilities"}` | `Authorization: Bearer` session token | Record the member's capabilities, replacing its earlier report ("Capabilities"). Reply: `reported_at`. |
| `POST /v1/crew/pause-obeyed`, JSON `{"paused_at"}` | `Authorization: Bearer` session token | The launcher, between turns, obeys the pause of `paused_at` ("The pause a member obeys"). aicrewd keeps it in memory only when it names the pause in force for the member, and the team state shows its receipt time as `pause_obeyed_at`. Reply: `{}`, whether recorded or not. |
| `POST /v1/crew/team-name`, JSON `{"client"}` | `Authorization: Bearer` session token | Ensure the hub name of the caller's own membership through the hub's `team.names` ("A member's hub name"). Reply: `name`, `address`, `state`, `created`. |
| `GET /v1/crew/capabilities` | `Authorization: Bearer` session token | The team's current members with their last reports (`agent_id`, `label`, `role`, `reported_at`, `capabilities`), for planning who can take a task. Reply: `members`. |
| `GET /v1/crew/escalations[?after=ID]` | `Authorization: Bearer` session token | The open (unanswered) escalations the member sees, oldest first. The team's coordinator sees every one in its team; any other member sees only those it raised. The list is paged, 20 to a page. `next`, when present, is the `after` of the following page; an `after` that names no escalation of the team is refused `invalid_request`. Each item carries `id`, `task`, `attempt_id`, `category`, `urgency`, `question`, `coordinator_agent_id` and `created_at`, without the context, options or answer, so a page stays within the launcher's reply bound. The coordinator reads every page before raising another escalation. Reply: `escalations`, `next`. |
| `POST /v1/crew/escalations`, with `Idempotency-Key` | `Authorization: Bearer` session token | Raise an escalation, as the team's current coordinator ("Escalations"). Reply: the escalation. |

- **Entry and resume.** The exchange names the proof type, this service as
  `audience`, the `challenge_id`, and either `team_id` (enter) or
  `session_id` (resume). The reply carries the session token
  (`access_token`), the session, and the first aimem-scoped handle as the
  extensions `aimem_handle` and `aimem_handle_expires_in`. A handle refresh
  names the session token, the session's aimem hub as `audience` and the
  handle type; a replay of a refresh key is refused as `refresh_replayed`,
  and the client refreshes again with a new key.
- **Retries.** Every route but the status read requires an
  `Idempotency-Key`. An entry whose identical request (same key) is still
  running is refused at once with the retryable `request_in_progress`,
  never answered after the original commits, which would revoke what the
  original returns. The client therefore retries only after abandoning the
  earlier attempt, and keeps the secrets from the latest request it sent.
- **Refusals** carry the context contract's envelope (`code`, `message`,
  `retryable`, `next_action`, `correlation_id`); on the token endpoint they
  also carry RFC 6749's `error` and `error_description`. That includes the
  refusals made before a route's handler runs: a method the path does not
  serve is `405 method_not_allowed` with `Allow`, and a declared body over
  the service's limit is `413 request_too_large`, both with `error:
  invalid_request` on the token endpoint. There, a refused
  subject token or an exchange the policy will not honour
  (`challenge_invalid`, `proof_invalid`, `credential_inactive`,
  `identity_mismatch`, `identity_link_required`, `role_forbidden`,
  `context_stale`, `invalid_token`) is `400 invalid_request`, as RFC 8693
  §2.2.2 requires; `session_active` and `coordinator_active` are `409` with
  the same error. On the session routes an
  invalid token is `401` with `WWW-Authenticate: Bearer
  error="invalid_token"`, and `work_outstanding` and `idempotency_conflict`
  are `409`. Everywhere, `rate_limited` is `429` with `Retry-After`, and
  `request_in_progress` and `identity_unavailable` are the retryable `503`.
  No next action points to personal credentials, and no refusal or log line
  carries a receipt, token or handle.
- **A JSON body names each field once, in the exact spelling.** A body in
  which any object, a nested one too, names a field twice or spells one in
  another case is `400 invalid_request` and changes nothing, whatever the
  values are. This holds on every route of aicrewd that takes JSON: these,
  the operator API's and aimem's two. An escape inside a key is read first, so
  `"\u0069d"` is `id`. A member route and an operator route answer `The body
  names a field twice, or spells one in another way.`; a body that also has
  an unknown field or a value of another type gets the refusal for that. The
  other routes keep their one text for a malformed request. `aicrew-agent
  step` and `aicrew-agent escalate` send the body that the member's model
  wrote, so a model can meet this refusal and corrects its body.
  `aicrew-agent` itself refuses such a body of a reservation step (`offer`,
  `claim`, `accept`, `withdraw`, `work`, `release`, `finalize`), with the same
  code and sentence and before it reads, fills, records or sends anything: it
  writes some of these bodies again to add to them, which would hide a
  repeat from aicrewd. It does not know the routes' fields, so a body that
  also has an unknown field gets this sentence from it.
- **Rate limits,** in memory per `aicrewd`: 10 challenges and 20 exchanges a
  minute per client address, and 6 handle refreshes a minute per session.
  An IPv4 client is one address; an IPv6 client is its /64, so cycling
  addresses inside one allocation gains nothing. Each limiter tracks at
  most 4,096 clients. To admit a new one into a full table it drops only
  clients whose budget has refilled completely, which loses nothing; while
  every tracked client is still spending, a new client is refused as
  `rate_limited` until one has refilled. A flood of new addresses therefore
  never restores anyone's budget: at worst it keeps new clients out for one
  minute.
- **Disclosure.** The challenge route refuses an unknown and an unlinked
  agent ID alike, but a challenge it issues confirms that the ID is a
  linked agent. That is accepted: agent IDs are random, and the route is
  rate-limited.
- **Configuration.** Entry, resume and invitation completion need the
  `aimem` section of the service's configuration (the hub's origin, TLS
  trust and the redemption bearer file); without it they are refused as
  `aimem_unconfigured`, and the other routes work.
- **Invitation redemption** ([onboarding contract](ONBOARDING-CONTRACT.md),
  "Redemption"). The code and the aimem receipt travel only in the JSON body:
  never in the path, the query, a header, a log line, an audit record or a
  refusal. Each route takes its key in the `Idempotency-Key` header, as the
  other routes do: the begin's key is the redemption key, the completion's
  the completion key, with the contract's retry rules. The refusals are the
  envelope's:
  - `invitation_invalid` (`403`) is the one non-disclosing answer for an
    unknown, malformed, expired, revoked, redeemed or locked invitation;
    next action: ask the operator for a new invitation;
  - `challenge_invalid` (`400`): begin again with a new key;
  - `proof_invalid`, `credential_inactive` and `identity_mismatch` as at
    entry;
  - `identity_already_linked` (`409`, one aimem user links to one agent) and
    `role_conflict` (`409`, role changes are operator operations): ask the
    operator;
  - `work_outstanding` (`409`) for a rebind while the agent has open work;
  - for a rebind, the refusals of the hub's disable ("Removing a member and
    moving an agent"): `rate_limited`, `name_outcome_unknown`,
    `team_names_unsupported`, `team_names_no_credential`,
    `hub_not_configured`, `hub_peer_refused` and `hub_refused_request`. The
    message says that the agent was not moved; the same completion can be
    repeated;
  - `request_in_progress` and `identity_unavailable`, the retryable `503`.

  **Limits:** 10 begins and 20 completions a minute per client address,
  with the limiter above. **Refusal counter:** each refusal on these two
  routes adds to an in-memory total per code, and the log line of every
  refusal carries its code's running total. A line holds only the route, the
  code and the count: never an invitation code, key, digest or address.

### Attempt steps

Under D4(a) aicrewd never mutates a reservation. The acting member's own
aimem connection sends each mutation, and aicrewd confirms the outcome
through aimem's read-only reservation scope. So every reservation step is
two calls, begin and settle: the offer family, the independent claim, the
work updates, the stop release and finalize.

The session token alone names the agent, its session and its generation.
The store authenticates the token again inside every command, replays
included, so an ended or resumed session's token begins nothing. Every
begin needs an `Idempotency-Key`; settle does not.

- **Begin.**
  - `POST /v1/crew/attempts`: the coordinator offers a task to a named
    worker. The body carries:
    - `worker_agent_id`;
    - `task`, as `hub_id`, `project_id` and `task_id`;
    - `expected_revision`;
    - `repository`, as `kind`, `url`, `access`, `default_branch`,
      `base_commit` and `branch` ("The attempt's repository");
    - `process`, as `repo`, `commit` and `manifest`;
    - `instruction_digest` and `expires_at`;
    - `dependency_evidence?`: `[{task_id, state, revision}]`, the
      coordinator's client's read of the task's dependencies ("Cross-project
      references"), at most 64, distinct, each `DONE` with a positive
      revision. Anything else is `400 invalid_request`. aicrewd records it
      in the offer's audit and verifies nothing with it.

    The pin and the digest are the coordinator's ("Process pins").
  - `/{id}/accept`: the offer's worker accepts. The body carries the
    `instruction_digest` the worker verified, which must equal the offer's.
  - `/{id}/withdraw`: the team's current coordinator releases an offer that
    was never accepted, whether withdrawn, declined or expired. The body is
    empty or `{}`.
  - `POST /v1/crew/attempts/claim`: an independent member claims a task in
    a project its team's hub grants for itself. The body carries `task`,
    `expected_revision`, `repository` ("The attempt's repository"),
    `process` and `instruction_digest`, all the claimer's ("Process
    pins"). The claim's
    fact carries the pin. `Location` names the new attempt.
  - `/{id}/release`: the holder of a stopped attempt, after its own
    confirmation, releases the task. The body is `{target, blocker?}`, with
    the target `READY`, or `BLOCKED` with a blocker. The step carries the
    `stopped` fact.
  - `/{id}/finalize`, with `{result_seq}`: the holder, or the coordinator
    from the session and generation that recorded the acceptance, finalizes
    the accepted result as `DONE`. The body names the result only. The
    finalize needs the confirmed delivery of that result ("Confirmed
    delivery"), and its terminal evidence is that record's, never the
    finalizer's. The step carries the `accepted_for_finalization` fact.
  - `/{id}/work`, with `{intent, detail?}`: the holder's work update.
    - `intent` is `block` (with the blocker as `detail`), `submit` (with
      the result reference) or `resume`.
    - A committed `submit` records the attempt's next result, numbered from
      1, and its lifecycle message names that number and the reference:
      `<worker> submitted a result for task <task> (result_seq <n>): <ref>`.
      The number is fixed when the step begins, since an attempt has one
      pending step at a time.
    - A committed `block` keeps its blocker on the attempt until the
      attempt leaves the blocked phase; the operator's team state shows
      it. It wakes the team's coordinators with one message that names the
      blocker and the attempt's last observed pull request ("Event
      delivery"); the block's broadcast to the team leaves them out.
    - The member's client adds a submitted result's reference to the
      task's `candidate_refs` with the note
      `aicrew attempt <id> by member <agent>`, naming the attempt and the <!-- doc-check: skip -->
      submitting member. A resend of the same reference with the same note
      adds nothing.
    - It is a fenced update of the holder's own hold, with no coordination
      fact, so it has no proof. Like every aimem mutation it advances the
      hold's fence by exactly one: aicrew confirms a committed update only
      at the next fence and records it, so the holder's later steps send it,
      and a delayed update under the old fence is refused.
  - A begin records the intent and the capacity it needs, as "Ordering
    across the two stores" requires. It answers `200` with coordination.v1's
    begin response: `{operation, request_key, expected_revision,
    reservation_id?, fence?, holder?, coordination_proof}`.
    - For an offer or a claim, `Location` names the new attempt.
    - Some steps also carry the values the member sends aimem with them
      (D-b1b-2). No other step carries them:
      - a stopped attempt's release carries `target_state`, `reason` and
        `blocker?`;
      - a finalize carries `target_state: DONE`, `reason` and
        `terminal_evidence` (the confirmed delivery's references, then the
        attempt's identity reference), and `evidence?`: the same entries as
        `{kind, ref}`, in the same order, the identity reference as `text`.
        `evidence` is not sent to aimem. The launcher refuses a finalize
        whose `evidence` refs differ from `terminal_evidence` in value or
        order, before it calls aimem. When the task's content names no
        `evidence_refs`, the launcher writes the delivery's entries there,
        without the identity reference: a URL `reviewed_head`,
        `human_merge` or `post_merge_ci` as a `commit`, `pr` or `ci`
        reference, any other entry as `url` or `text` by its shape, each
        noted with its delivery kind and the attempt. A response without
        `evidence` (an older aicrewd) gives every entry `url` or `text` by
        its shape. A task that names evidence of its own keeps it;
      - a work update carries `intent`, `target_state`, and `blocker` or
        `result_ref`.
    - A work update's answer has no `coordination_proof`.
    - The member sends exactly that request to aimem.
    - The proof appears only in this answer.
  - **Retried begin.** A retry with the same key and the same input, while
    the step is pending, gets a replacement proof for the same step and
    request key. The earlier proof ends at once, so aimem refuses it if it
    is still on its way. A work update has no proof, so its retry answers
    the same step. A retry after the step settled is refused: `409
    step_settled` if it committed, and `409 attempt_state` if it did not.
    - **After a resume.** The same holds for a retry from the same agent's
      resumed session. The input is the step's intent, without the acting
      session and generation.
    - **In a new session.** A begin key is its agent's in every session. An
      offer or a claim sent again from a session that the agent entered
      anew begins no second attempt: it is refused with `409
      attempt_state`, whether the first one is pending or settled. The
      agent learns what became of it with "The end of a step". A launcher
      from before that route does not ask: after a lost reply and then a
      new session, it keeps its record of the step until it is upgraded.
    - **The replacement proof** names the current generation. It is issued
      only while that session still acts the step by its fact kind's rule,
      checked in the replacement's transaction: otherwise `403
      attempt_forbidden`, and nothing is issued ("Sessions and generation
      fencing").
  - **Superseding a stuck update** (D-b1b-4 (a)). aimem may refuse an update
    without moving anything, for example for authorization or validation.
    Then no evidence ever settles it (see Settle below). The holder may give
    the pending update a new request key: `/{id}/work` with `{intent,
    detail?, supersedes}`.
    - `supersedes` names the pending update's key, and the intent and
      detail repeat the update's own.
    - The update is unchanged: the same expected revision and fence. So
      aimem's revision check lets at most one of its keys commit.
    - Every key is an alias of the one step: settling under any of them
      settles it, and each keeps the step's outcome.
    - A step supersedes at most 8 keys; the next supersede is refused with
      `409 supersede_limit`. Settling the step then takes at most one hold
      read and 9 receipt reads.
- **Decline.** `/{id}/decline`, with an empty body or `{}`: the offer's
  worker declines.
  - It is local: there is no step and no proof. The coordinator then
    withdraws the offer.
  - The reply is the attempt: `id`, `state`, `declined`, `stop`,
    `close_reason`, and `process_verified_receipt` once aimem verified its
    pin.
- **Stop.** Local steps, with no step and no proof, each answering with the
  attempt:
  - `/{id}/stop`, with `{reason}`: the team's current coordinator requests
    the stop of a running attempt. The worker never requests its own stop.
  - `/{id}/confirm-stop`, with an empty body or `{}`: the worker confirms,
    from its current session, with no step in flight.
- **Answer.** `/{id}/answer`, with `{text}`: the team's current
  coordinator answers a worker's blocked report. It is local, with no step
  and no proof, and answers with the attempt.
  - The attempt must be the coordinator's team's, running and blocked; the
    worker never answers its own report. Any other caller, another team's
    coordinator included, is refused `attempt_forbidden`, and an attempt in
    another phase `attempt_state`.
  - `text` is non-blank UTF-8 of at most 12 KiB as JSON encodes it (its
    escapes counted), so that the event and the worker's message carry it
    whole (`invalid_request` otherwise). The route's body may be that plus
    256 bytes.
  - aicrewd journals it as an `attempt.answered` event in the same
    transaction. Its key is the request's idempotency key, so a replay
    journals nothing more. The default `answer-wake` subscription wakes the
    worker with one `action.needed` message whose `answer` subject carries
    the text ("Event delivery").
- **Review.** `/{id}/review`, with `{result_seq, decision, head}`: the
  team's current coordinator accepts the latest submitted result, or returns
  it for rework. It is local, and no member reviews its own result. An
  accept names `head`, the full commit SHA the coordinator reviewed; a
  rework names none. aicrewd reads the attempt's pull request with the
  project's forge identity before it records the accept, and refuses it
  (`accept_refused`) when the pull request is at another head, is closed,
  or is not known, and answers `forge_unavailable` when it cannot read it.
  For a project with no forge identity set it records the accept with no
  head and says so in the answer's `note` (DEVELOPMENT.md, "The accept's
  head").
- **Confirmed delivery.** `/{id}/confirm-delivery`, with `{result_seq,
  evidence}`: a team member confirms that the accepted result was delivered.
  It is local, and it is audited.
  - `evidence` is a list of `{kind, ref}`: the `reviewed_head`,
    `human_merge` and `post_merge_ci` of the current development process,
    with at most 15 references.
  - A finalize carries those references and then one more, which aicrew
    adds: `{kind: text, ref: "aicrew attempt <id> by member <agent>"}`,
    naming the attempt and its worker. aimem keeps it with the task's
    terminal evidence, and the evidence digest covers it, so a finalize
    carries at most 16. The one-shot path's evidence has the same cap and
    the same last reference. A finalize refuses a confirmation recorded with
    more references as `delivery_unconfirmed`, and the delivery is confirmed
    again.
  - Each reference is of a shape aimem accepts as terminal evidence, so a
    confirmed set is never refused for it at finalize: valid UTF-8, not
    blank, at most 256 bytes, with no control character but tab, newline
    and carriage return, and no bidirectional override. The one-shot path's
    evidence follows the same rules.
  - aimem also refuses secret-shaped text, which aicrew does not mirror: a
    confirmation whose reference looks like a secret is refused by aimem at
    finalize, and is then confirmed again.
  - aicrewd queries no forge. The confirming member gathers the evidence,
    and aicrew records it, bound to the accepted result and to the
    confirming agent, session, generation and time. A coordinator's
    launcher gathers it itself with the verify-delivery skill ("A
    coordinator's delivery check").
  - Today the confirming member is the team's current coordinator, who is
    not the attempt's worker. That rule is one predicate, so a dedicated
    verifier role would change only it.
  - A confirmation of the same result replaces an earlier one while no
    finalize is in flight. Rework or a stop voids it with the acceptance.
  - Evidence that no member confirmed unlocks nothing: a finalize refused
    for it is `409 delivery_unconfirmed`.
- **Settle.** `/{id}/settle`, with `{request_key, outcome, code?}`.
  - Any member of the attempt's team may settle, so another member can
    settle for one whose client went offline.
  - `outcome` is the member's report, and it is only a hint. It is
    `committed`, `refused` (with aimem's refusal `code`) or `unknown`.
  - **A committed receipt** in the read scope, under any proof issued for
    the step (a replaced one included), applies the transition. The answer
    is `200`, with `settled: true`, `outcome: committed` and the attempt.
  - **A refused or unknown report** voids the step at once: its proofs end,
    so aimem refuses any late use of them.
  - **Not committed.** The step settles as not committed (`200`, `outcome:
    not_committed`) only when the read scope still shows no receipt, for
    lookups started at least 10 s after all the step's proofs ended or
    expired.
  - **Pending.** Until then, the answer is `202`, with `settled: false` and
    `Retry-After`, and the client settles again. That includes a
    `committed` report the read scope does not show yet.
  - **`worker_paused`** is in the answer of a committed offer that still
    waits (`offered`, not declined and not expired) while a pause holds its worker at
    that moment: `team` for the team's pause, which wins, or `member` for
    the worker's own. It is absent otherwise, and in every other step's
    answer. The operator's reason is not repeated. A pause that comes after
    the answer is not told. When aicrewd cannot read the pause, the offer
    is committed all the same: the answer has no `worker_paused`, and
    aicrewd logs the error. An older client ignores the field.
  - Settling a settled step reports its outcome again.
  - **A work update** has no proof, so it follows coordination.v1's
    proofless rule instead:
    - A committed receipt by key, under any of the step's keys, applies it.
    - Nothing is voided, and no report changes anything.
    - A `none` becomes final (`not_committed`) only when the read scope's
      hold status shows the hold's fence or task revision past the
      request's, and the receipts are read after that observation.
    - Until then the step stays pending, however long. Superseding it is
      the way out.
  - Without a configured read scope (`read_token_file`), every settle
    answers `202`: no report is ever trusted.
- **The end of a step.** `POST /v1/crew/steps/end`, with an empty body or
  `{}` and a begin's `Idempotency-Key`: the agent asks what became of the
  step it began under that key, in any of its sessions. A client needs it
  when the answer to a begin was lost and the begin's replay is refused.
  - `{"state": "not_begun"}`: the agent began no step under the key. The
    same transaction closes the key: every begin of that agent under it, in
    any session, is refused with `409 key_closed` from then on, one that was
    already on its way included. Asking again answers the same.
  - `{"state": "pending", "attempt_id", "request_key", "operation"}`: the
    step is not settled. The client settles it. A key of a work update that
    a later one superseded is pending as long as the update is.
  - `{"state": "settled", "attempt_id", "request_key", "operation",
    "outcome", "worker_paused"?}`: the step settled, with the `outcome` and
    the `worker_paused` that its settle answers.
  - Only `not_begun` writes anything.
  - aicrewd reads no receipt of another agent; an agent is answered only
    about its own key. A step that another agent began under an equal key is
    neither shown nor changed, and that agent's begins under it go on.
  - Two steps of an agent can stand under one key in two ways. A store that
    an earlier aicrewd wrote can hold an offer or a claim begun in two
    sessions. And a client can use one key for two different begins, of two
    operations or of one operation on two attempts: each begins its own
    step. `aicrew-agent` makes a new key for each step. In both ways the
    pending step is answered, else the newest that committed, else the
    newest.
  - A begin without a pending state and without a recorded outcome, which
    no command makes, is `404 step_unknown`. No answer and no refusal
    repeats the key.
  - An aicrewd without this route answers `404` with the code `not_found`.
    The client then keeps what it knows of the step.
- **Refusals** use the envelope above. The step routes add these codes to
  the session API's:
  - `403 attempt_forbidden`: not the session's team, or not its role for
    this step;
  - `409 task_busy`: this service already has an open attempt on the task,
    in any team;
  - `409 project_not_granted`, `409 repository_mismatch`, `409
    capability_missing` ("Capabilities") and the retryable
    `503 hub_unavailable` at an offer or a claim ("Teams, projects and
    roles", "The attempt's repository");
  - `409` for `agent_busy`, `attempt_state`, `offer_expired`,
    `offer_declined`, `offer_stale`, `instruction_mismatch`,
    `delivery_unconfirmed`, `supersede_limit`, `step_settled` and
    `key_closed` (begins only: "The end of a step");
  - `404 step_unknown`: no step of the attempt has that request key;
  - the retryable `503 outcome_unknown`, with `Retry-After`: the read scope
    did not answer, or showed a receipt that is not the step's.
- **Paths.** An attempt ID is 1 to 128 characters from `[A-Za-z0-9._:-]`,
  starting with a letter or digit. Any other path is `404`. The log names
  the route template, never the ID.

### Reconciliation by aicrewd

With a read scope configured, aicrewd settles the steps members left
pending, and closes attempts whose reservation aimem closed outside aicrew,
with no member online (crew-execution b3b). It acts only on the read scope's
answers, as its own reconciler caller.

- **The reconciler's authority.** No route ever acts as the reconciler, and
  its audit records name it. It may settle a pending step and close an
  attempt as recovered, and nothing else: it never begins a step, reviews,
  confirms a delivery or writes to aimem. Every other command refuses it.
- **Settling.** The reconciler settles by the rules of Settle above, but
  with no member's report, so it voids nothing, and a member still sending
  the step is never cut off.
  - It settles committed only on a committed receipt for that exact step:
    by one of its proofs, or an update's request key. So a finalize is
    recorded as finalized only on its own receipt, never because the task
    is `DONE` in aimem, which other routes such as an admin recovery also
    reach.
  - It settles not committed only when the scope's rules make a `none`
    final: every proof of the step ended or expired at least 10 s earlier,
    or, for an update, the hold's fence or revision was observed past the
    request's.
- **The recovered closure.** An open attempt holding a reservation, with
  no step pending, closes as `recovered` only when the hold status answers
  `closed` for exactly its reservation, with a `closing_fence` greater than
  the fence aicrew confirmed. It records aimem's `closed_by`, the closing
  fence and the time; the attempt's capacity is free again. `none`, `held`,
  another reservation's closure or an unchanged fence leave it open. The
  rule is checked again inside the closing transaction.
- **Nothing on time alone.** A read that fails, is refused or is malformed
  settles and closes nothing, however long it lasts.
- **Progress across windows.** A step's settle reads one lookup per proof,
  or per key of an update. A lookup whose `none` is final is recorded as the
  step's scan progress and not read again: a proof's, when read at least
  10 s after the proof ended or expired; an update key's, when read after
  the hold's fence or revision was seen past the request. So a step with
  more lookups than a read window finishes across windows and restarts,
  whatever its kind. Proofs are read newest first, since only the newest can
  still be live.
- **Bounded work per step.** An update step reads at most its hold and 9
  keys (the supersede cap). A proof-backed step reads its proofs that are
  not yet final: in practice the newest, and those replaced in the last
  10 s.
- **Pacing.** A round runs every 15 s and takes every candidate, a pending
  step or a hold, least recently checked first (pending steps first among
  equals). A candidate whose scan the budget interrupts counts as checked:
  it goes to the back of the line and resumes from its recorded progress,
  so no candidate holds the head of the queue across windows. A candidate
  the budget refuses before its first read was not checked, and keeps its
  place: rounds that run with the budget spent move nothing behind the
  scans that spent it. Its reads
  stay within 30 in any rolling minute, half of the read credential's 60,
  the rest being left to members' settles. When aimem answers
  `rate_limited` or `request_in_progress`, the loop pauses for aimem's
  `Retry-After`, and at least one round.

### Working in a team session: a fresh conversation

A team session belongs to one conversation, never to the machine. The
client (`aicrew-agent run`, or `aicrew-agent session start`;
`docs/DEVELOPMENT.md`) starts it, and aimem binds it, like this:

1. `POST /v1/crew/challenges` for the agent.
2. `aimem identity proof --peer <service_id> --hub-id <hub_id> --challenge
   <challenge_id>` writes the receipt into a pipe.
3. The entry exchange returns the session token, kept in the client's
   memory only, and the first handle.
4. `aimem team-session open --service <service_id> --team <team_id>
   --session <session_id>` reads the handle from stdin; the client sets
   `AIMEM_TEAM_SESSION` for that agent process only.
5. Before the handle expires, a refresh exchange returns a new one for
   `aimem team-session refresh`, on stdin. When aimem cannot reach the hub
   to verify it, the client may give aimem the same new handle again; a
   further refresh exchange does not extend the old handle's 60 seconds.
6. To finish, reconcile any open work through aicrew, then
   `POST /v1/crew/session/leave` and `aimem team-session close`.

`aicrew-agent run` does all of this around one agent client (Claude Code
or OpenCode), which it starts as its child in the agent home with
`AIMEM_TEAM_SESSION` set in that child's environment only; the client's
`aimem mcp` inherits it (observed for both clients). When the client exits,
the launcher leaves, keeping the session instead if the member still has
open work. Ctrl-C and SIGTERM stop the client on every platform. If the
launcher itself is killed, Linux and Windows stop the client with it. macOS
cannot: a client that outlives a killed launcher keeps running, but its
handle is no longer refreshed, so aimem refuses its team tools within the
handle's lifetime of at most 15 minutes, and the next run resumes the
session under a new generation, which ends the old handle at once.

The client drives attempt steps through its launcher, not with the session
token: `aicrew-agent step OP` asks the launcher of `AICREW_AGENT_HOME`
over a Unix socket in the agent home's private `state/` directory. The
launcher begins, sends through aimem's member CLI, and settles each
reservation step, keeping a nonsecret record of each step in flight until
it settles (`docs/DEVELOPMENT.md`, "Driving steps"). Neither the token nor
a proof crosses the socket.

Start a new conversation for team work rather than switching an existing
personal one. When the context fails, the conversation stops dependent work
and follows the refusal's next action: resume with a new proof, or ask the
operator. The session token dies after 8 hours, and a restarted client
resumes with a new proof. aimem's team access comes from the session's team
profile only, never from personal grants (aimem's context contract).

## Standards mapping

The identity flows follow OAuth 2.0 where a standard fits, so that a
standard authorization server can later issue aicrew's tokens without
changing what clients hold.

- **Session entry is an RFC 8693 token exchange.** The exchange endpoint
  (served by the client session API, form-encoded as the RFC requires) takes
  `grant_type=urn:ietf:params:oauth:grant-type:token-exchange`, the aimem
  proof receipt as `subject_token` of the aimem-proof-receipt type below,
  this aicrew service as `audience`, and
  `requested_token_type=urn:ietf:params:oauth:token-type:access_token`. The
  reply uses the RFC's `access_token`, `issued_token_type`,
  `token_type=Bearer` and `expires_in`. Handle refresh is a second exchange:
  the session token is the `subject_token` (the RFC's access-token type),
  the aimem hub is the `audience`, and the requested and issued type is the
  aimem-handle type below, with `token_type=N_A` because a handle is not an
  OAuth access token (RFC 8693 §2.2.1).
- **Token-type identifiers** are absolute https URIs in a namespace the
  project owns, as RFC 8693 allows any absolute URI. They identify; nothing
  fetches them. A move to a standard authorization server keeps them or
  maps them in its configuration. Each is defined under its own heading
  below, which is the URI's anchor.
- **Deliberate differences from RFC 8693.**
  - There is no client authentication. The agent is a public client; the
    single-use receipt, bound by aimem to this service and one challenge, is
    what authenticates it.
  - Entry carries an `Idempotency-Key`. OAuth has no idempotent retry, but
    a lost reply must not spend a second proof.
  - The team, the session to resume and the challenge travel as extension
    parameters, because an entry selects a session as well as a token.
- **Introspection follows RFC 7662's semantics.** The caller is the resource
  server authenticated by its own credential; `active` is the one field
  every answer has; an inactive answer carries no other field and no
  reason. identity.v1 fixes the deliberate differences: a JSON request, the
  presented value named `handle`, a `nonce` and version fields binding the
  answer to one call, and identity.v1's field names instead of `sub`, `aud`,
  `exp` and `client_id`. A later identity.v2 could add the RFC names beside
  them.
- **Opaque reference tokens.** No JWT or self-contained claim is issued: the
  holder of a token or handle learns nothing from it, and a resource server
  asks its issuer. A standard server can issue such tokens and answer
  introspection for them.
- **No OAuth library.** `ory/fosite` is a whole authorization-server
  framework with its own client, session and storage model, which would
  duplicate the store's receipts, generations and fencing; `go-jose` serves
  JWT, JWS and JWE, which opaque tokens do not need; `golang.org/x/oauth2`
  is a client library for a later client of a standard server. The standard
  library's random source, SHA-256 and constant-time comparison suffice,
  as for handles. The choice is revisited if aicrew adopts a standard
  authorization server.

### token-type-aimem-proof-receipt

`https://github.com/BlackVS/aicrew/blob/main/docs/CREW-CONTRACT.md#token-type-aimem-proof-receipt`
identifies an aimem proof receipt (`amr1_` and 43 base64url characters,
identity.v1) for an aicrew challenge: single-use, and valid at most 60 s.

### token-type-aimem-handle

`https://github.com/BlackVS/aicrew/blob/main/docs/CREW-CONTRACT.md#token-type-aimem-handle`
identifies an aimem-scoped session handle (`acs1_` and 43 base64url
characters; "Session introspection"), whose audience is one aimem hub.

## Execution capacity

Each agent has exactly one execution capacity across all its teams and
projects. The capacity is taken in aicrew's store when an offer is created,
or when an independent worker records its claim intent, and is released only
after the attempt reaches a terminal state and the aimem reservation has been
released or finalized. Capacity is keyed by agent, not by session, so a
resumed or rotated session keeps the same slot and two teams cannot both
reserve one agent. A uniqueness rule in the store enforces it; a busy agent
cannot receive an offer.

Aicrew tracks capacity only for aicrew attempts. A person or standalone agent
working outside aicrew is arbitrated by the aimem reservation alone.

## Attempts and the aimem reservation

An attempt is aicrew's execution record for one task and one worker. It holds
the task reference, worker agent, offering coordinator (if any), state, its
repository (below), process pin (below), result reference, and the aimem
reservation ID and fence last confirmed by a receipt. The attempt is never a
second task authority: aimem decides who holds the task.

### The attempt's repository

An offer and an independent claim name the repository the work happens in,
as `repository: {kind, url, access, default_branch, base_commit, branch}`.
- `kind` (`github`, `gitea` or `gitlab`), the https clone `url` and
  `access` (`read` or `write`) are the hub's, bound to the task's project
  (`aimem project repo set`). The offer's or claim's live team read
  compares them with the hub's answer: another value, or a project the hub
  binds no repository to, is `409 repository_mismatch`, and nothing begins.
- `default_branch` and `base_commit` are the offering coordinator's (or the
  claimer's), read from the forge with its own credential; `branch` follows
  the attempt-branch rule.

All six are recorded on the attempt when it is created and never change for
its lifetime: a repository the hub binds later changes nothing recorded, and
the next offer must name the new one. The attempt's view and the offer's
announcement carry them.

### Capabilities

A member's capabilities are what its home verified on each forge host: the
account its credential authenticates as there, and each repository the team
requires, with the access the forge itself reports for it
(`capabilities: [{host, kind, account, repositories: [{url, access}]}]`, at
most 32 hosts of 256 repositories each). `write` stands for what a member's
work needs: the token may push, open a pull request, and label and comment
on it. Where the forge states explicitly that the token lacks a right a
write needs (on Gitea a refusal naming `write:repository` or `write:issue`;
on GitHub a classic token's scope header that names at least one scope and
neither `repo` nor, on a public repository, `public_repo`), the account's
`write` is reported as `read`. Where the forge's answer shows neither, the token's
rights are not checked and the account's access is reported as it is
(docs/BRING-UP.md, "What `check` reads of the token").
- The member's launcher reads the team's requirements, verifies them with
  the home's own credentials, and reports them at its session's start and
  whenever `aicrew-agent check` asks it to; each report replaces the last.
- aicrewd stores them per agent as **planning facts**: they authorize
  nothing, the forge enforces each token, and a missing capability never
  blocks the member's home or its other work.
- **At an offer**, after the live team read and the repository check, aicrewd
  refuses an offer whose worker's last report did not verify the offer's
  repository at the offer's access or higher (`write` covers `read`):
  `409 capability_missing`, naming the host and the access. Nothing begins.
  An independent claim is not checked: the claimer verifies with its own
  credential, and the worker's own check is the last guard at accept.

### Blocked attempts

An open attempt is **blocked** while its team's hub no longer grants the
attempt's project (`grant_revoked`), or holds no enabled profile for the team
(`profile_disabled`). The block is a condition beside the attempt's state,
`blocked: {reason, since}` in its view, not a state of its own:
- aicrewd sets and clears it from every team read it records, at offers,
  claims and the refresh ("Teams, projects and roles"); a read that fails
  changes nothing;
- each block and each end of one is announced to the team with a lifecycle
  message, so the coordinator and the worker are told;
- a read that grants the project again ends the block, and so does the
  attempt's closure;
- every step of the attempt's state goes on as before: aimem decides each
  of the team's operations, and aicrewd never releases or touches the hold.
  The operator re-grants, or the attempt is closed under the coordination
  contract's rules.

### The attempt's handoff

A fresh turn continues from the worker's session doc, its home's
`docs/HANDOFF.md` (docs/DESIGN-TURNS.md, section 3). The home is a cache:
the member's canonical state is on aicrewd. So the attempt keeps the doc
(store schema 37, one row per attempt, apart from the attempt's own row):
- `POST /v1/crew/attempts/{id}/handoff` with the member's session token and
  `{handoff}` replaces the doc. Only the attempt's worker may push, and
  only while the attempt is running with no stop requested; otherwise the
  push is refused with `attempt_state`, and the launcher keeps its local
  copy. The doc is at most 32 KiB of UTF-8 text without NUL, in a body
  within the server's body bound; the launcher redacts it and keeps it
  within both before it sends it. The reply is `{attempt_id, updated_at}`.
  A push is no step: it takes no Idempotency-Key, and a push sent twice
  leaves the same doc.
- `GET /v1/crew/attempts/{id}/handoff` returns `{attempt_id, handoff,
  updated_at}` to the attempt's worker in any state of the attempt, with
  neither `handoff` nor `updated_at` when it has none. The launcher reads it
  only when its home has no copy of the doc: a new home of the same member
  on another host.
- Any other member, and an attempt that does not exist, is answered
  `no_attempt`, so a member learns nothing of another's attempts.

aicrewd reads nothing in the doc, journals no event for a push and sends no
message: the doc is the worker's memory, not a report. The status reply
does not carry it, so a poll stays small.

Who else sees it:
- **The coordinator** sees when it was pushed, not its text: each open
  attempt of `GET /v1/crew/attempts` carries `handoff_updated_at`, absent
  when the attempt has none, and the coordinator's brief and
  `aicrew-agent attempts` print it with the attempt.
- **The operator and an architect** read the doc on the operator API with
  `GET /v1/admin/attempt/handoff?id=ATTEMPT` (`aicrew attempts handoff`):
  `{attempt_id, team_id, handoff, updated_at}`, in any state of the
  attempt, with an empty `handoff` and no `updated_at` when it has none.
  An unknown attempt is `404 not_found`. The team state's open attempt
  carries `handoff_updated_at` too.

### The turns' costs

The turn loop checks the attempt's and the day's budgets before a turn
(DESIGN-CONTROL-PLANE.md, section 3.4). Their totals are on aicrewd, so a
member that moves to a new home keeps its spend (store schema 38, one row
per turn). This is the first part of the turn report of increment A4,
with the fields the budgets need.
- `POST /v1/crew/turns` with the member's session token and `{id,
  attempt_id, cost_usd, cost_source}` records the turn, named as the turn
  record in `logs/turns.jsonl` names it. `attempt_id` is left out for a
  turn outside an attempt, and must otherwise name an attempt the member
  is the worker of, in any state; any other is answered `no_attempt`.
  `cost_usd` is from 0 to 10000, and `cost_source` a short lower-case
  word such as `price_list`. Three words say that a turn ended without the
  client's result: `lower_bound` (it cost at least `cost_usd`), `not_known`
  (`cost_usd` is the turn's budget, counted in place of a cost that is not
  known) and `no_call` (no model call, so 0). The reply is the turn as recorded. A report
  is idempotent by the turn's id: a report of a turn already recorded for
  the member is answered with the recorded turn and counts nothing; one
  recorded for another member is refused with `invalid_request`. A report
  takes no Idempotency-Key.
- A turn counts on aicrewd's UTC date when its report first arrives, for
  the member that sent it, and on its attempt.
- `GET /v1/crew/turns/totals[?attempt_id=ID]` returns `{day, day_usd,
  attempt_id, attempt_usd}`: the member's total on aicrewd's date now and,
  when the read names an attempt of which the member is the worker, that
  attempt's total. The launcher reads it only when its home's state has no
  figure for the day or for the attempt.

The launcher reports a turn after it ends, and one that it did not see end
(it was killed or crashed) when it starts again. A report that does not reach
aicrewd stays in the home's `state/turns.json` and is sent again before
the next turn; the home keeps the last 50 such reports and drops older
ones with a log line. A report refused with `invalid_request` or
`no_attempt` is dropped with a log line; any other refusal keeps it. An
aicrewd older than these routes answers both `not_found`: the launcher
then checks the budgets against its home's own figures and keeps the
reports for an upgraded aicrewd.

### A member's hold

The launcher holds its member, giving it no turn, while the attempt's or
the day's budget is spent, the provider's limit is reached, the
client's login is missing or expired (DESIGN-CONTROL-PLANE.md, 3.3 and
3.4), or turns in a row left the same messages unacknowledged
(DEVELOPMENT.md, "Turns that leave their messages unacknowledged"). It
reports each such hold to aicrewd, which keeps the member's current hold
(store schema 40, one row per member, and the holds it told), shows it
in the team state and tells the team's coordinators.
- `POST /v1/crew/holds` with the member's session token and `{kind,
  attempt_id, spent_usd, limit_usd, next_check, reset_at, command,
  messages, turns, summary, stuck_since}` records the hold. `kind` is one
  of:
  - `attempt_budget`: `attempt_id` names the attempt, which must be one
    the member is the worker of (any other is answered `no_attempt`);
  - `daily_budget`;
  - `provider_limit`, with `reset_at` when the provider gave one;
  - `needs_login`, with `command`, how the client logs in again (at most
    512 bytes);
  - `unacknowledged`, with `messages` (1 to 10 distinct message ids the
    last turn was admitted with), `turns` (how many turns in a row left
    them unacknowledged, 1 to 10000; the launcher sends the smaller of
    its count and 10000), `summary` (the last turn's summary: the model's own text,
    redacted by the launcher, at most 1024 bytes of UTF-8 on one line
    with no control character, so it is safe in a coordinator's brief and
    on the operator's terminal; it may be empty) and `stuck_since` (when
    the count began). It names no attempt.

  Only the budgets carry `spent_usd` and `limit_usd` (from 0 to 1000000),
  and only `unacknowledged` carries `messages`, `turns`, `summary` and
  `stuck_since`; anything else is refused `invalid_request`.
  `next_check` is when the launcher looks again: the next UTC day for the
  daily budget, an hour later for an attempt's, the reset time or the
  backoff's end otherwise. A body of `{"kind": ""}` alone clears the hold.
  The reply is `{hold, announced}`: the member's hold now (none after a
  clear), and whether this report told the coordinators. A report takes
  no Idempotency-Key.
- **Once per hold.** A hold's identity is its kind with the attempt for an
  attempt's budget, aicrewd's UTC date for the daily budget, and for the
  provider's limit or a missing login the attempt with the reset time, or
  with the date when there is none. An unacknowledged hold's identity is
  its `stuck_since`: from the count's start to its clear it is one hold,
  so a set that grew or a further turn refreshes the row and tells no
  one, and the hold's message cannot loop between a coordinator and the
  held member. aicrewd keeps the identities it told
  per member: at most 100, none last reported more than 7 days ago, since
  an identity carries its attempt or its day. A report of a told identity
  refreshes the row (the amounts and the next check) and sends nothing,
  also when the hold was cleared or another hold came in between, as a
  probe turn that hits the provider's limit again. A new identity writes one
  lifecycle message to the team's active coordinators, the member itself
  aside, naming the member, the amount and the limit or the reset or the
  command, or the messages, the turns and the last summary, and the next
  check. A coordinator's own hold is kept and tells
  no one.
- **The event.** A spent budget, an attempt's or the day's, is also
  journaled as a `budget.spent` event about the member, with the member
  and the hold as its payload. No default subscription handles it; a
  release's subscription file may name it.
- **The team state** (`GET /v1/admin/team-states`, `aicrew status`) shows
  a member's current hold as `hold: {kind, attempt_id, spent_usd,
  limit_usd, next_check, reset_at, command, messages, turns, summary,
  stuck_since, since, spent_note}`; a cleared hold is not shown.
  `spent_note` is a budget's hold's: how many of the turns reported for its
  attempt, or for the member's day, cost at least what is counted, and how
  many have a cost that is not known, with what is counted for them. It is
  absent when every cost is exact. The hold's message to the coordinators
  ends with the same sentence. aicrewd works it out from the turns'
  `cost_source`; the launcher does not send it. The output is JSON,
  so a summary reaches the terminal escaped.

The launcher reports a hold when it changes, and clears it when it admits
a turn again, but for an unacknowledged hold, which only the member's
acknowledgement of a message the count began with, or a pause, clears. A
message the count began with that leaves the pending read for another
reason, such as a project grant withdrawn, clears it as an
acknowledgement does. A hold that is only the launcher's own, the backoff after a
failed turn or a check of the budgets whose totals aicrewd did not answer,
is not reported. A report that does not reach aicrewd stays in the home's
`state/turns.json` and is sent again at the next tick; one refused with
`invalid_request` or `no_attempt` is dropped with a log line: an aicrewd
older than the `unacknowledged` kind refuses it so, and the launcher
still holds its member. An aicrewd
older than the route answers `not_found`: the launcher says once that the
coordinators are not told, and the hold stays its own.

#### A coordinator's delivery check

After the hub or a person merged an accepted result, the coordinator's launcher
checks the delivery and takes the confirm-delivery step itself (task
01a1fa19-19a4); a turn cannot, since its settings deny any command that
names the home's credentials. Nothing of aicrewd's routes changes.
- **What starts a check.** An `action.needed` message with a `pull`
  subject whose `needs` hold `merged`, for an attempt that
  `GET /v1/crew/attempts` lists in phase `accepted` with a latest result
  whose reference is that pull request. The check is bound to that result:
  its pull request and its `result_seq`, compared again with the listed
  result before each read. A merge notice of another pull request starts
  no check and goes to a turn as it is, with one brief line naming the
  accepted result's reference, so the coordinator escalates it if the
  merge is the delivery; a check whose attempt was since
  accepted with another result ends. A pull request merged while its
  attempt is still open but not accepted (a merge before the review) is
  remembered: its turn's brief says the check starts once the result is
  accepted, the launcher reads the open attempts every 30 seconds (not the
  forge) and starts the check when the attempt is listed accepted with
  that pull request, and forgets it when the attempt leaves the list.
  The merge notice in the inbox is the only start: the launcher reads no
  attempt's pull request on the forge. An accepted attempt whose merge
  notice was acknowledged before its coordinator's launcher had the check
  (a turn of an earlier release's home acknowledged it) gets no check,
  and nothing else starts one.
  The launcher reads the message once, at first sight, with the inbox
  read the brief makes (`GET /v1/crew/inbox`, up to 100 messages); the
  pending list names a message's kind but not its subjects. That read
  raises the message's delivery count, which only the brief's "delivered
  N times" shows: no limit, hold or rule in aicrewd or the launcher
  decides on it. Each message is classified once. A read that fails, or a
  page that does not list the message, holds it from turns for up to five
  ticks and reads it again; after that it goes to a turn as an ordinary
  message, and that turn's brief names it as not read by the launcher, so
  a merge notice among such messages is escalated.
- **Which messages are deferred.** A message whose subjects are all such
  `pull` subjects needing only `merged`. While the check runs it is kept
  from the turn gate, from the count of unacknowledged turns and from the
  brief. Any other message, a mixed one, a person's or a member's note
  about the same attempt included, goes to a turn as before; a mixed one
  still starts the check, and its turn's brief says the check is the
  launcher's. The check is the attempt's, not the message's: a turn that
  acknowledges a mixed message does not end it.
- **The check.** The launcher runs the home's installed
  `verify-delivery/verify_delivery.py` (from `.claude/skills`, then the
  client's user directory) with `python3 -I`, or `python -I`, the first
  found on PATH. The argument list is fixed: `--pr URL`, and on Gitea
  `--forge gitea --api-base https://HOST/api/v1`, on GitLab `--forge
  gitlab`, with `--review-author local=` the attempt's worker's forge
  account (from the team's capability reports) and the coordinator's own
  (either may post the local review), and `external=` the forge entry's
  `external_reviewer` (join's `--reviewer`). No shell; the home's
  `state/` directory as the working directory; an environment of `PATH`,
  the one token file variable (`GITHUB_TOKEN_FILE`, `GITEA_TOKEN_FILE` or
  `GITLAB_TOKEN_FILE`, naming the credential's file), `SSL_CERT_FILE` when
  the launcher has one, and `SYSTEMROOT` on Windows, which the
  interpreter needs there. The token's value is in no argument and no log
  line. A run is bounded by two minutes and 1 MiB of output.
- **The schedule.** The first read is at first sight, then 2, 5 and 10
  minutes later and every 15 minutes, for a day at most. A new message
  naming the attempt gives one more read at once, also after the day.
- **The answers.**
  - `confirmed` counts only with exit code 0 and evidence: the launcher
    records the confirm-delivery call, its body and a request key of the
    attempt and result, before it sends it; it sends that same call on
    every try and after a restart, so aicrewd answers a repeat as a replay
    and announces the confirmation once. A repeat after a session resume is
    answered as an idempotency conflict (the session's generation is part
    of the step's input); a receipt exists only for a committed call, so
    the launcher takes the conflict on its own key as the confirmation. A
    call aicrewd did not answer, or
    answered as retryable, goes again on the schedule within the day. Once
    aicrewd recorded it, the launcher records that, then acknowledges the
    attempt's deferred messages (none, after a mixed one); a launcher
    stopped between the two acknowledges after its restart. A confirm
    aicrewd refuses for good goes to a turn once with the refusal, and is
    not repeated.
  - `pending` (exit code 4) gives no turn; after a day it goes to a turn
    as not confirmed with that reason.
  - `not_confirmed` (exit code 3), or a fault of the check itself (no
    interpreter, no script, exit code 2, a timeout, output that does not
    parse or is over the bound, any other exit code or verdict), goes to
    a turn once, with the failed checks or the reason in the brief, and
    the launcher reads on every 15 minutes until the day is over. The
    answer wakes a turn of its own when no message is pending. It counts
    as handed over only after a turn that ran on its brief (finished, cut
    by its own budget or stopped by its time limit) and whose brief
    carried the launcher's delivery lines whole: the brief records where
    it wrote them and whether its bound's cut came after them. A turn that
    ran on the launcher's own wake, with nothing pending, and did not get
    them whole uses that wake: the lines start no turn again by
    themselves, and wait for a turn a message starts. The lines come
    before the messages, each with its action first, and any pull request
    URL last: a check's line names the action and the reason before the
    pull request and the failed checks, a merge notice of another pull
    request names the action and the accepted result's reference before
    the merged URL, and unread messages are named in lines that the
    brief's line bound keeps whole. A turn that ends on the provider's
    limit, fails, needs a login or is interrupted by a restart leaves it
    to the next turn. Later briefs say it was handed over and when, and
    ask nothing. A run the
    launcher's own stop ends (a service restart) records nothing: the
    check reads again after the restart. A cause
    repaired outside, such as a re-run CI job, is then confirmed without
    a turn. A Gitea or GitLab check without the external reviewer's
    account is not confirmed with a reason that names
    `forge.HOST.external_reviewer`.
- **The turn's part.** The coordinator escalates a check that is not
  confirmed with its reason, and acknowledges the attempt's messages. It
  does not run the check.
- Only a coordinator's launcher checks; a worker's defers nothing. The
  team state does not show a pending check; the launcher's log has each
  read as `delivery check`, with the verdict.
- **The order of steps after the merge.** The coordinator's launcher
  confirms the delivery (`confirm-delivery`). aicrewd announces it with a
  lifecycle message, "LABEL confirmed the delivery of result N of task
  T.", to every active member of the team but the one that confirmed, so
  the worker gets it and the coordinator does not. The worker finalizes
  its accepted result on that message (`finalize`, with that result). The
  coordinator may finalize instead, only from the session and generation
  that recorded the acceptance (ROLES.md: "if the worker has not"). Before
  this check, one coordinator turn took both steps; now the confirm is the
  launcher's, and the finalize is usually the worker's.
- **A confirmed delivery the worker never finalizes.** Nothing moves
  it. The attempt stays `running/accepted`, with its delivery recorded.
  aicrewd's list of pending merges no longer names it, since its delivery
  is the accepted result, and an accepted attempt never counts as
  stalled. The confirmation's message does not reach the coordinator, so
  no message and no tick of its launcher gives the coordinator a turn for
  it. When the worker's turns on that message fail, the message stays
  unacknowledged, and the worker's count of unacknowledged turns reports
  a hold, as for any message. A worker turn that acknowledges the message
  without finalizing leaves no sign.
- **On an upgraded home.** The home's guidance and settings are managed
  files, which only `aicrew-agent join` writes (BRING-UP.md, "Upgrading a
  member"). A coordinator's home upgraded without the rerun keeps the
  earlier release's guidance, which tells its turns to run the check, and
  its settings lack the rule that keeps a turn from editing the skills:
  the product does not detect this yet, beyond `check`'s notice on the
  deny rules of `.claude/settings.json`.

### The pause a member obeys

A pause stops a member's next turn, not the one it runs (aicrew task
01a28a37-d681). The launcher's turn loop is one goroutine, and a turn runs
inside a tick, so a tick that reads a pause runs between turns, and every
later tick reads the pause again before it starts a turn. Such a tick, in
the loop's backoff as well, tells aicrewd the pause it obeys:
- `POST /v1/crew/pause-obeyed` with the member's session token and
  `{paused_at}`, the pause's own `paused_at` as the pending read and the
  session status name it (RFC 3339, at most 1 KiB of body, no other
  field). A missing, null or zero time, or one that does not parse, is
  refused `invalid_request`. aicrewd answers `{}` whether or not the time
  names the pause in force for the member (the team's first, else its
  own), compared as an instant; it records the report only when it does.
- aicrewd keeps, in memory only, one report per member: the pause's time
  and its own receipt time, the first for that pause. A restart forgets
  it until the next tick reports again, and a resume or a new pause makes
  it stale with no clearing call, since it is read only against the pause
  in force.
- The team state (`GET /v1/admin/team/state`) shows the receipt time as
  the member's `pause_obeyed_at` while the pause it names is in force and
  the member's session is open, and nothing otherwise: a member that left
  shows none, whatever it reported before. The pause's time is never
  echoed back. A report that
  names no pause in force leaves no trace.
- The launcher bounds each report to 2 seconds, and a report that fails
  changes nothing but its log, each kind once in a row: an aicrewd without
  the route (`not_found`, "upgrade aicrewd"), a refusal, or no answer in
  time. It never admits a turn. Only the tick's pause branches report;
  nothing a turn's steps reach calls the route.

`aicrew member pause --wait` and `aicrew team pause --wait` read the
field (BRING-UP.md, "Pause and resume"): idle when every member it names
shows `pause_obeyed_at`, unknown at the bound otherwise, never idle by
default. It answers only from its last read: when that read failed, every
member is unknown. A read starts only before the bound.

### A member's hub name

A member's name on the hub is registered by aicrewd, never by the member
(aimem docs/DESIGN-agent-messaging.md, section 10.2; aicrew task R3). The
hub registers it only with a redemption this service made for the member's
hub user within the hub's window of 15 minutes, so aicrewd keeps, with each
session, the id of the redemption that entered or resumed it (schema 44),
replaced at every entry and resume. It is read only for this route and is
never part of an answer, a record or a log.

- `POST /v1/crew/team-name` with the member's session token and
  `{client}`, the client the member runs in aicrew's words: `claude` or
  `opencode` (at most 1 KiB of body, no other field). Any other value is
  refused `invalid_request` before the hub is asked. aicrewd maps it to
  the hub's word (`claude` is `claude-code`). The hub checks the client on
  every ensure and stores it at the first: a later ensure with another
  client changes nothing, so a home joined for both clients keeps the
  client of its first ensure.
- aicrewd forms the rest from the session alone: the team and the agent
  of the token, the agent's label, the session's role and the session's
  redemption. No field of the request chooses another membership. It
  asks the team's hub (`PUT .../team-names/{team_id}/members/{agent_id}`)
  with the binding's one peer credential, within the client's call
  budget. It writes only its record of the name and the rights
  ("Who may write to whom"); a pause changes nothing.
- One act at a time works on an agent's hub name: an ensure, a removal or a
  rebind ("Removing a member and moving an agent"). An ensure that waited
  reads its session again before it asks the hub, so it is refused when the
  other act ended the session. A member that hangs up does not end the
  ensure. An ensure that gets no turn in time is refused
  `request_in_progress`, and the hub was not asked.
- The answer is the name, its address, its state and `created`, which
  says whether this ensure registered it. A repeat answers the same name:
  the hub keys it by the service, the agent and the team, and reads the
  label and the team's name only at the first ensure.
- Refused before the hub is asked: `hub_not_configured` (the team names no
  hub of aicrewd's configuration), `team_names_no_credential` (a binding
  of per-operation files, which cannot carry `team.names`: move it to one
  peer credential with `aicrew hub add`), `redemption_absent` (a session
  entered before schema 44: resume it with a new proof).
- Refusals the hub gives, as the member is told them:
  `team_names_unsupported` (the hub's aimem has no `team.names`, or it is
  not on the credential's list: go on without a name), `redemption_unknown`
  (the redemption is older than the hub's window: resume, then ensure),
  `user_disabled`, `owner_mismatch` (the name belongs to another hub
  user), `name_taken` and `name_invalid` (with the hub's text),
  `name_disabled`, `team_not_registered` (the hub has no profile of this
  service for the team, or one its administrator made without a name:
  `aicrew team register`), `profile_disabled`, `hub_peer_refused` (the hub
  refused aicrewd's peer credential), `hub_refused_request` (a defect of
  aicrewd), and `rate_limited`, `request_in_progress` and
  `identity_unavailable`, with the hub's Retry-After.
- `name_outcome_unknown`: the hub did not answer, or answered something
  aicrewd does not know. The hub may have registered the name; ensure
  again, since a repeat answers the same name.

Every retryable refusal of the route (`rate_limited`, `request_in_progress`,
`identity_unavailable`, `name_outcome_unknown`) answers the same next
action: repeat the ensure after Retry-After, or after a short wait without
one. The route takes no Idempotency-Key and issues no secrets, so nothing of
the request is kept between the tries. The hub's Retry-After is kept for
aicrewd's own calls for rights ("Who may write to whom"). No refusal changes the member's session, its token or its generation.

The launcher (`aicrew-agent run` with its `--client`, and `aicrew-agent
serve` as `claude`) asks the route once after each entry and each resume,
once aimem is bound to the session, and never on a handle refresh.
`aicrew-agent session start` does not ask it. The start waits for these
steps, each within its own bound, and the client then starts whatever they
answered. The answer is logged:
the name, or the refusal's code and next action. `team_names_unsupported`,
`team_names_no_credential` and an older aicrewd's `404 not_found` are said
once per run, since the member goes on without a name. Every other refusal
is logged at each start and resume, which ensure again
(`internal/agent/teamname.go`).

A named limit: the launcher asks only at an entry or a resume, never when
aicrewd's binding changes. A member that started while its aicrewd's
binding could not carry `team.names` (`team_names_no_credential`) gets its
name at its next start or resume, not when the binding moves to one peer
credential. The operator moves the binding before the members start, or
restarts them after the move (DEVELOPMENT.md, "Moving a hub to one peer
credential").

After a name is ensured, a `claude` launcher makes the name's key and
binds its home to it with the home's own aimem, under the hub user token
the home stores. It does this only when the home's `.claude/settings.json`
denies a turn both `Read(/aimem/names/**)` and `Edit(/aimem/names/**)`
(`agent.NameKeyDenyRules`). The key file is `aimem/names/aicrew/NAME.key`
in the home, and the steps are `aimem names hub key NAME --key-file`, then
`aimem names bind hub:NAME --key-file --dir HOME`. An existing key file is
replaced only when `aimem names hub show NAME` prints exactly `key: none` or
`key: revoked`. A key the hub shows as `gen N` is kept, and so is one whose
state cannot be read. An `opencode` launcher makes no key or binding: the
home's deny rules bind only Claude Code's tools.

`aicrew-agent join` ensures the name too, once the home's check passes, so
that a home has its name before its member first starts
(`internal/agent/joinname.go`). When the home records no session, join
enters one of its own (a new proof), asks the route for the home's client
(`claude` when the home is for it), makes the key and the binding under the
same deny rule, and leaves. A join that installs the skills does this in the
skills' conversation, so it enters once. Beside a session the home records,
join uses no proof of its own and asks nothing: the member's launcher
ensures at its next start. Nothing before the entry stops the join: a
session record join cannot use (another agent's, one without aimem's
binding or without the team's record, or one it cannot read), aicrewd's
`session_active`, or an entry that fails. join's own entry, also the one for
the skills' conversation, starts no challenge, no proof and no new entry
after 60 seconds, and then counts as failed; the launcher's entry has no such
limit. While an entry's answer is lost, join repeats that entry with the same
key until its challenge expires, since aicrewd answers a committed entry only
so. A request already sent is not cut, so join's entry ends at the latest one
request's own timeout after that. If no answer says what became of the entry,
aicrewd may hold a session the home does not record; the agent's next entry
replaces it ("A session is confirmed by its token"). The report says so, and
names the operator's command for an older aicrewd, which refuses that entry
with `session_active` ("Ending a member's session"). None of these stops the
join's other steps, the service's among them. The report's status is what the
home's last contact with aicrewd says (BRING-UP.md, step 9), and only a refused
entry, `entry_refused`, exits 1. In all of these the report
prints `hub name: not ensured by this join:` with the reason, and the step
where a person has one, before check's own `hub name:` section, which reads the
home's record and may show the name of an earlier ensure. With `--json` the
same is in `hub_name` (`state`, `detail`, `session`). Two failures after
the entry stop the join with a reason, and the home stays joined:

- `name_not_ensured`: no name, because the route refused it or did not
  answer, or because aicrewd finally refused the read of the team's projects,
  which join makes between its entry and the name. A rerun of join enters
  anew and asks again; a repeat answers the name a first registration
  committed.
- `session_not_left`: the name was ensured, and the session join entered
  was not left. The name, the key and the binding stay; the step is
  `aicrew-agent session leave --home HOME`, then a rerun.

The three refusals after which a member goes on without a name
(`team_names_unsupported`, `team_names_no_credential`, `not_found`) do not
stop the join, and a failed key or binding step does not either: the report
says it, and the launcher's next start tries the step again.

Each ensure, the launcher's or join's, writes its outcome to
`state/hub-name.json` in the home by a temporary file and a rename: the name
and address or the refusal's code and next action (`no_answer`, or
`http_502` and the like for an answer without a usable code: none, a blank
one, or one with control characters or over 300 bytes), what the key step did,
and when the last binding step succeeded, or aimem's line when it failed.
Every string is one line of at most 300 bytes, control characters removed.
`aicrew-agent check` reports it under "hub name" with the key file's state,
reads only the home, and never blocks on it. It says what aicrew did, not
what aimem holds: a binding removed by hand afterwards is not seen.

### The home's local aimem service

A turn's delivery entries (`aimem deliver`) and its tools `send` and `find`
reach the hub only through aimem's local service on the home's own socket,
`aimem/aimem.sock`. `aicrew-agent serve` runs that service, `aimem serve`, as
its child for as long as it runs (`internal/agent/homeservice.go`). No unit
or task of its own is installed for it. Nothing about it stops the member:
without the service a turn has no messages between hub names and works as
before.

The service alone does not open the way between two members. Who may write
to whom is the team's table ("Who may write to whom", below).

**When it runs.** Only in a home that has a bound hub name: the last ensure
succeeded in its binding step, or an earlier one left the name's key file.
This is read again every 10 seconds while no service runs, so a name that
comes at a later resume brings the service without a restart. `aicrew-agent run` runs none.

**Its environment.** The launcher's own, without any `AIMEM_*` variable, plus
the home's `AIMEM_STATE_DIR` and `AIMEM_SOCKET`, and with `HOME` and
`USERPROFILE` set to the home's `aimem` directory. aimem fills missing
variables from the account's `~/.config/aimem/env`. On the account of a hub
that file names the hub's listener address and token, and a member's service
that read it would open the hub's port.

**The check.** The launcher asks `GET /v1/health` on the socket and waits at
most 2 seconds. The answer counts only with status 200, the home's own state
root and aimem 0.28.0 or later, the first release that delivers a team
conversation's messages. This minimum is not the product's own
(`supported.json`): an older aimem runs the member, without messages. A build
without a release version is accepted. While the service runs it is asked
every 10 seconds.

**What the launcher does in each state:**

| State | The launcher |
| --- | --- |
| nothing listens, with or without a socket file left behind | starts the service |
| a service that answers and that this launcher did not start | uses it and never stops it; starts its own when that one is gone |
| a listener that serves another state root, is older than 0.28.0, or does not answer | starts none and logs the reason; a person stops that process |
| the socket path is over the system's limit (107 bytes on Linux and Windows, 103 on macOS) | starts none; the home needs a shorter path |
| the home's aimem is older than 0.28.0, or is not found | starts none; an upgrade or install is seen at the next try |
| the service refuses to start, or dies | logs how it ended and aimem's last line, and starts it again |
| the service fails three checks in a row; after a start they count once it has answered or a minute has passed, so one that never answers is stopped about 80 seconds after its start | stops it, waits for its end, and only then starts another |

The wait before another try is 1 second, doubled each time to at most 5
minutes, and returns to 1 second once the service has answered for a minute.
The tries have no end, by design: each state above ends only by the step
named, and the member's turns and its session go on meanwhile. The log has
one line for each change of state or reason, not one for each try. The end of
a running service is logged about a second after it, because a stop that
reaches the launcher and the service together (systemd) can end the service
first; if the launcher stops within that second, nothing is logged.

**The start and the stop.** The first turn waits at most 3 seconds for the
service. At the launcher's stop, and when its team session ends, no service starts any more, the turn loop
ends first, and then the service, while the session is left: SIGTERM, 10 seconds, a kill, and at most 5
seconds more for its end. On Windows, where a process gets no SIGTERM, the
stop is a kill at once. A launcher that is killed outright takes the service
with it on Linux (the parent-death signal) and on Windows (the job object).

**Named limits:**

- On macOS a service outlives a launcher that was killed outright, until a
  person stops it. The next launcher uses it as one it did not start, and
  `check` prints it as answering.
- After an upgrade of aimem the running service keeps the old version until
  the member's launcher is restarted. `check` prints the version that
  answers.
- An `aimem_command` that names a script which runs aimem as its own child,
  rather than replacing itself (`exec`), leaves that aimem running on Linux
  and macOS after a stop: the launcher stops the process it started.

`aicrew-agent check` asks the same question and starts nothing. Its answer is
the last line of the "hub name" section, and `hub_name.service` in the JSON
(`state`, `version`, `reason`, `next_action`). It never blocks on it:

- `local aimem service: answering (v0.28.0)`;
- `local aimem service: not answering: REASON; STEP`;
- `local aimem service: not running: ...` when the member itself does not
  run, since its start brings the service;
- `local aimem service: not expected: ...` in a home without a bound hub
  name, or one that is not in turns mode.

### Who may write to whom

Members are different hub users, and the hub lets a name write first to
another user's name only by a right that the recipient's side gives. aicrewd
gives and withdraws these rights for the team's members, through the hub's
`team.names` operation, by the team's table of directions
(`internal/store/directions.go`, `internal/server/directions.go`). The side
that opened a conversation needs the right for every message it sends there;
a reply in a conversation that the other side opened needs none. The table is about
messages between hub names only; the inbox and its messages do not depend on
it.

**A direction** has two ends, the sender's and the recipient's, and is on or
off. An end is `coordinator` (the members in that role), `all` (every
member), `member:AGENT` (one member, by agent ID or label) or `name:HUBNAME`
(one hub name outside the team, as the sender only). `coordinator -> all` is
on until the operator turns it off, and no other direction is on by itself.
The operator reads and changes the table with `aicrew team mail
show|on|off`.

**The rights** are the union of what the directions that are on stand for,
over the team's present members whose hub name aicrewd knows, never a name
to itself. aicrewd learns a member's name when its launcher ensures it. So
a member that joins, returns or is removed changes the rights and not the
table: a direction that names a removed member stays recorded, says so, and
applies again when the member is added again; one that has the member's hub
name as a `name:` sender is turned off by the removal or the rebind instead
("Removing a member and moving an agent"). A rebind drops aicrewd's record
of the agent's names, so the rights to and from them are withdrawn.
Turning one direction off
withdraws a right only when no other direction that is on asks for it.

**How they reach the hub.** One worker in aicrewd makes every call, one at a
time, withdrawals first, and reads the table again right before each one. It
runs at aicrewd's start, after each ensure, each change of a direction, each
removal and each rebind, and once a minute, but makes no call in the first
minute after the start. It
makes at most 30 calls a minute to one hub, half of what the hub admits for
the operation, so that the launchers' ensures have the rest; the first
minute keeps that bound through a restart. A right is recorded in aicrewd's
store before the call that gives it, so that a lost answer or a stop leaves a
record: the call is repeated while the direction is on, and the right is
withdrawn when it is off. After an ensure, the rights to and from that
member's name are given again.

- A hub that does not answer ends the pass for its own teams only, and is
  asked again at the next one.
- A hub that refuses the credential or the operation is left alone for one
  minute, then twice as long after each refusal, at most 30 minutes.
- A hub that gives a time (`Retry-After`) gets no call for a right before it,
  whether it gave the time to a call for a right or to a member's ensure. The
  time is kept in aicrewd's store, and neither a change of a direction, a
  restart nor a shorter time given later shortens it. A member's ensure is
  passed on all the same, and the hub answers it itself.
- A refusal of one right waits in the same way and holds up no other. The
  hub's `name_not_found` completes a withdrawal.
- A change of a direction ends aicrewd's own waits, those after a refusal.
  Turning a direction on that is on, or off one that is off, ends none. A
  restart of aicrewd ends those after a refusal of the whole hub.

An ensure answers its member whatever becomes of the rights. A change of a
direction is recorded first, then waits at most 8 seconds for the pass that
applies it; the command exits 0 once the change is recorded, and its text
says whether the hub has taken it.

**Limits.**
- `applied` means that the hub accepted aicrewd's last call. The hub has no
  read of the rights, so a right that a member's own hub user gives or
  withdraws (`aimem names hub allow`) is not seen, and aicrewd withdraws
  only the rights it recorded.
- `off` ends the sender's messages in the conversations it opened, and not
  its replies in those that the other side opened.
- The hub does not say whether a sender's name exists, so a misspelled
  outside name is accepted. A present member's name is refused, for `off` as
  for `on`, since `member:` names the member. An outside name that a member
  of the team receives later keeps its direction until it is turned off, or
  until the member is removed or its agent rebound. While the member has the
  name, it is not turned on again as `name:`; `member:` names it.
- A member's hub name changes only by an operator's act outside aicrew's
  commands: another service ID, another hub, or a name removed on the hub.
  The hub's calls name the recipient by its membership, so aicrewd cannot
  withdraw a right to the old name. It drops its record of those rights,
  logs both names once, and gives the rights for the new name. Where the old
  name is still active on the hub, the hub's administrator disables it.
- With an aimem hub older than 0.29.0 a long exchange can be held, and only
  the hub's administrator releases it.

## A session is confirmed by its token

An entry that aicrewd committed and whose answer never arrived leaves a
session that the member's home does not record and nobody holds. The launcher
repeats the entry for as long as its challenge lives (5 minutes), and aicrewd
answers the repeat. After that, only a new entry can help.

So every session starts **unconfirmed** (`sessions.confirmed`, store schema
46, one-way: an older aicrewd refuses the store). The first request that
carries its valid session token confirms it, once and for good: only a
launcher that received the entry's answer has the token.

| The agent's session in the team | Its launcher repeats the entry within the challenge | A new entry of the agent, from any host | A request with the session's valid token |
| --- | --- | --- | --- |
| none | makes the session | makes a session, unconfirmed | (there is no token) |
| unconfirmed | the same session with fresh secrets, still unconfirmed | **ends the session and makes a new one**, in one transaction | confirms it, then does what it asks |
| confirmed, its token not at its end | the same session with fresh secrets | `session_active`; nothing changes, the challenge is not used up, and aimem is not asked | does what it asks |
| confirmed, its token at its end or past it | `challenge_invalid`: the challenge ended long before | **ends the session and makes a new one**, in one transaction ("A session that no launcher renewed") | (the token is not valid: `invalid_token`) |
| ended | `context_stale` | makes a session, unconfirmed | `invalid_token`; nothing is confirmed |

- **What counts as the token.** Every route that takes the session token, in
  the `Authorization` header or in the form of the handle refresh, whatever
  the route then answers. A request that is turned away before its token is
  read, such as a handle refresh over the limit of its address (`429`),
  confirms nothing. The repeat of an entry, a resume, a proof, an
  introspection by the hub and a read by the operator do not count. A resume
  neither sets nor clears the mark.
- **One place.** aicrewd confirms before the route's handler runs. When the
  confirmation cannot be written, the request is refused with the retryable
  `identity_unavailable` and nothing of it happens. No operation of the store
  acts for the token of an unconfirmed session, so a route that left the
  confirmation out would refuse every such request.
- **Two launchers of one agent.** The first whose token reaches aicrewd keeps
  its session. The entry checks the mark again in its own transaction, so a
  session confirmed while the entry's proof is redeemed stays, and the entry
  is refused `session_active`. A launcher whose session was replaced gets
  `invalid_token`, exits, and enters anew when its service starts it again;
  if the other one is at work it is then refused, and asks again until the
  other one's session has ended (DEVELOPMENT.md, "serve does not exit").
- **The launcher** uses the token right after its home recorded the session
  and before it asks aimem (`GET /v1/crew/session`), so a session can be
  replaced only for a moment after its entry. If aicrewd refuses the token, the
  session was replaced and the start fails. If aicrewd does not answer three
  times, or refuses the request for another reason, the launcher goes on, and
  its next request confirms. If any later request of the start (the hub name,
  the open attempts, the team's projects) is answered `invalid_token`, the
  start fails too: `run` starts no client, `serve` no turn loop, and `session
  start` reports no success. After its start a launcher whose session was
  replaced learns it at its next handle refresh, about 10 minutes after its
  entry at most; until then aicrewd refuses its requests.
- **The home's record** (`state/aicrew-session.json`) is written and removed
  only while it names the session that the launcher last read or wrote there,
  compared under the record's lock; a missing record may be written. A
  launcher that finds another session there leaves it, uses no token and
  ends, so the home's next start resumes the session that won. A launcher
  whose home cannot record a new session drops the session and its token, and
  the agent's next entry replaces it.
- **An older launcher.** A launcher of release 0.13.0 or older sends no
  confirming request. Its first use of the token is the first other request
  of `serve`, soon after the entry, or for `aicrew-agent session start` of a
  member that is no coordinator the first renewal of the handle, about 10
  minutes after it. A second copy of the agent that enters in that time takes
  the session over.
- **Only the same agent.** A coordinator's unconfirmed session still keeps
  another coordinator agent out with `coordinator_active`.
- **What the replaced session leaves**, here and in the next section, is what
  "Ending a member's session" says under "What the member worked on stays".
  Its end is the event
  `member.changed` with the change `ended`, whose `actor` is `session:` and
  the ID of the session that replaced it; the entry's audit row names the
  replaced session as `replaced`.
- **What the operator sees.** The member's `state` is `unconfirmed`, however
  long ago it entered, and its session carries `unconfirmed: true`.
- **The upgrade** counts every session that is there as confirmed, so no
  member at work can be replaced by it. A member that is locked out at that
  moment comes back as the next section says.

This covers one lost answer, or one link that is away for any time, before
the launcher used its token. The next section covers a launcher that used its
token and whose home then lost the record of the session.

### A session that no launcher renewed

A launcher that is gone for good (its host is lost, or its home was restored
from an older copy) leaves a confirmed session that no home records. aicrewd
cannot tell it from a member at work, until the session's token ends. A token
lives 8 hours, and a launcher at work renews it 10 minutes before its end: it
resumes the session with a new proof and gets a new token. So once the last
token has ended, **no launcher renewed the session**, and a new entry of the
same agent, with a valid proof, replaces it.

- **At the end.** At its end exactly a token is no longer valid, and from that
  same moment an entry replaces its session. Before it, the entry is refused
  `session_active` as beside any member at work.
- **How long it takes.** The session's token ends at most 8 hours after the
  lost launcher last renewed the session or entered. A launcher under its
  service then enters at its next try, and between two tries it waits at most 5
  minutes. The entry itself, with its challenge and proof, comes on top, and
  takes longer when the hub is slow or away. A launcher that a person started
  with `aicrew-agent run` ends at the refusal, and a person starts it again.
  The operator's command ends the session earlier ("Ending a member's
  session").
- **Which end counts.** The latest end of all the tokens issued for the
  session. A change of the agent's aimem credential makes its tokens invalid
  at once, but its launcher is at work and resumes the session, so the change
  alone lets no entry replace it; neither does the new credential of the entry
  itself. A session without a recorded token, or with an end that aicrewd
  cannot read, is not replaced.
- **Where it is decided.** Before the proof, so that aimem is not asked about
  an entry that is refused, and again in the entry's transaction. An entry
  whose session was renewed while its proof was redeemed is refused
  `session_active`: the proof is used up at the hub, the challenge is not, and
  aicrewd records nothing.
- **A launcher that still lives.** It can miss the end: cut off from aicrewd or
  the hub for the last 10 minutes, on a host that slept, or on one whose clock
  is more than 10 minutes behind aicrewd's. It resumes the session when it can
  again, after any time, unless another launcher of the same agent entered
  before. Then it is told that its session ended: one that wakes for its
  scheduled resume is refused `context_stale` alone, and one that wakes to
  refresh its handle is refused `invalid_token` first and `context_stale` when
  it then resumes. Either one ends its running turn and exits. When its service
  starts it, its entry is refused `session_active`, as any second launcher's,
  while the other one is at work.
- **What does not change.** Nothing ends a session by time alone: without a
  new entry it stays, and the launcher whose home records it resumes it. A
  coordinator's session keeps another coordinator agent out
  (`coordinator_active`), whatever its token's age. A pause neither keeps such
  an entry out nor ends with it.

## Ending a member's session

`aicrew member end-session --team-name TEAM --agent MEMBER` (the operator's
`POST /v1/admin/member/end-session`) ends a present member's active session.
The member stays in the team, with its hub name and its rights.

**What it is for.** A confirmed session whose launcher is gone, and which the
member's home does not record (a home restored from an older copy, or moved to
another host), keeps the member out: every entry is refused `session_active`
until the session's last token has ended, at most 8 hours ("A session that no
launcher renewed"). This command ends the session at once, and the refusal
names it. A session that was entered and never used needs no command ("A
session is confirmed by its token").

**Which session.** The command reads the team's state, prints the member's
active session (its ID, its start and when aicrewd last heard from it), and
sends that ID. The route ends the session it is given and never chooses one:

| The named session | Answer |
| --- | --- |
| is the member's active one | `ended: true` |
| has ended, and the member holds no other | `ended: false`; nothing changes, and the command exits 0 |
| has ended, and the member holds another | `409 revision_conflict`; the other one stays |
| is unknown, or another member's or team's; the agent is no present member | `404 not_found` |
| is absent, empty or `null` | `400 invalid_request` |

One run ends only the session it showed. A repeat reads the state anew and ends
the session the member holds then, which can be one it has just entered. So
after a lost answer or a conflict, look first: `aicrew team state` shows the
member's session. Repeat the command only if its ID is still the one to end.
An end is the event
`member.changed` with the change `stopped`; its `actor` is the operator
credential, which does not say which person used it.

**A session that a launcher holds is ended too.** aicrewd cannot tell for
certain that nobody holds it: a session last heard from less than 30 minutes
ago shows as `working`. A launcher whose
session was ended can do nothing in the team from then on. It finds out when
it next renews its session's handle, within about 10 minutes; it then ends its
running turn and exits, and enters anew when its service starts it again. A
restart of the service does the same at once.

**What the member worked on stays:**
- A running attempt stays running and keeps its task. The member's next
  session continues it. A requested stop stays requested.
- An offer that the member had not accepted becomes stale, as after any change
  of its session: the coordinator withdraws it and offers the task again.
- Ending a coordinator's session makes its open offers stale. The workers'
  running attempts go on. A result that the session accepted and did not
  finalize is finalized by the member that holds the attempt; the
  coordinator's next session may not, as after any resume.
- A claim that an independent member's session began and that has not settled
  is not carried on by the next session. It settles by what the hub says.
- A step on its way to the hub is refused there and settles as refused. A work
  update that the hub refused without moving anything stays pending until its
  holder supersedes it ("Superseding a stuck update").

**What it is not.** Removing the member also ends the session, but the member
is then out of the team until it is restored or invited again.

## Removing a member and moving an agent

`aicrew member remove --team-name TEAM --agent MEMBER` (the operator's
`POST /v1/admin/member/remove`) removes a member. A rebind invitation moves
an agent to another aimem user (`docs/ONBOARDING-CONTRACT.md`). Both end the
use of the member's hub name, and both follow one order:

1. **Check.** Open work refuses the act (`work_outstanding`): an attempt the
   agent works on that is not closed, or, as coordinator, an offer that does
   not run yet. So does, for a rebind, everything else the store would
   refuse. The hub is not asked.
2. **Disable.** aicrewd asks the hub to disable the name of the membership,
   and goes on only when the hub answers that the name is `disabled`, or that
   it has no name for the membership. A rebind does this for every
   membership of the agent in a team that names a hub, memberships removed
   earlier included. A team without a hub has no name to disable. A rebind to
   the user the agent already has disables nothing.
3. **Commit.** One transaction checks the work again, then removes the
   membership or replaces the link, and ends the sessions. It also turns off
   every direction of the team whose sender is `name:` with the member's hub
   name, so that the name's rights do not outlast the membership; the operator
   can turn one on again. The name is the one the hub answered to the disable
   and the one aicrewd recorded; when the hub has none and none is recorded,
   there is nothing to turn off. From here the member's next request is
   refused.
4. **Rights.** The worker of "Who may write to whom" withdraws the rights to
   and from the name.

The hub keeps the disabled name for its membership and gives it to nobody
else. The name's own ensure enables it: a member added to the team again
under the same aimem user gets the same name back, enabled, at its launcher's
next entry. Another agent with the same label in the same team is refused
`name_taken`, so a replacement needs another label. After a rebind the new
user's ensure is refused `owner_mismatch`, since the name belongs to the
earlier user, and the member works without a hub name.

**One act at a time.** aicrewd holds the agent for the whole act, so that an
ensure either ends before the disable or finds its session ended after the
commit. Acts on other agents do not wait. A caller that hangs up, the
operator or the member's join, does not end the act: aicrewd reads the hub's
answer and commits or refuses as it would have. The hold is in aicrewd's
memory and ends with it.

**What a refused act leaves.**
- A hub that answers neither `disabled` nor that it has no name for the
  membership refuses the act. aicrewd's store is unchanged, except for the
  time that a refusal gave (`Retry-After`): the member stays, or the link and
  the invitation stand. The
  hub may have disabled the name all the same when its answer was lost.
- Work offered between the disable and the commit refuses the act with
  `work_outstanding`: the member stays, and its name stays disabled.
- One refusal refuses the whole rebind. The names it had disabled before stay
  disabled, also those of the agent's other teams.
- aicrewd stopped between the disable and the commit leaves the same state.

In each of these, the next ensure by the member's launcher, at its next entry
or resume in that team, enables the name again, unless the hub's
administrator has disabled it as well. The act can be repeated at
any time, and a repeat disables again. The refusal's text says when a name
stays disabled.

**A repeat for a removed member** changes nothing in aicrewd's store,
disables the name again and says what the hub answered
(`already_removed: true`). The route takes agent IDs only. The command also
takes a label, but only that of one present member while no removed member of
the team had the same: a repeat by label could otherwise remove a
replacement.

**A named limit: a late ensure.** aicrewd can stop waiting for an ensure
that the hub has received and not yet finished. When the hub finishes it
after the disable, the name is active again although the member is removed.
No new conversation with the removed member can be opened by a team member,
since the rights are withdrawn. The removed member can still write, under
that name, in the conversations that the coordinator opened. The hub's
administrator sees the name's state with `aimem names hub show`. The repair
is the removal repeated by the agent's ID, which disables the name again.
After a rebind it is to remove the member and invite the new user again.
aicrewd does not repeat the disable by itself.

**A named limit: another team's direction.** A team of the same hub whose
operator allowed the name as an outside sender keeps that direction and its
rights: the act changes the member's own team only, and for a rebind the teams
of the agent. The operator turns it off there with `aicrew team mail off`.

**A named limit: a removal repeated after a return.** The command that a
removal prints for a repeat names the agent, not that removal. Once the agent
is a member again, by a restore or an invitation, the command removes it again.

**A team does not move to another hub**: `aicrew team register --hub` with a
hub other than the team's is refused, so no name is left on an earlier hub.
aicrew has no command that retires a team; the names of its members are
disabled by removing the members.

## Bringing a removed member back

`aicrew member restore --team-name TEAM --agent MEMBER` (the operator's
`POST /v1/admin/member/restore`) makes a removed member of the team a member
again, with the role it had. It takes the operator's credential alone, no code
and no proof: the agent's link to its aimem user still stands, so the member's
own home proves itself at its next entry, as it did before the removal.

**One transaction.** aicrewd changes the kept membership and nothing else, and
asks the hub nothing. A restore interrupted before the commit leaves the agent
removed; one whose answer was lost leaves it a member. A repeat completes the
first and changes nothing after the second (`already_member: true`). It holds
the agent as a removal does ("One act at a time"), so aicrewd runs the two one
after the other: a removal that runs ends before the restore changes anything.

**What follows by itself.** The member's launcher enters, its ensure has the
hub enable the name of the membership, and the worker of "Who may write to
whom" gives the rights again. Until then the hub refuses a right to the
disabled name (`name_inactive`), which `aicrew team mail show` says; the
ensure ends that wait.

**A named limit: a late disable.** aicrewd can stop waiting for the disable of
a repeated removal that the hub has received and not yet finished; that repeat
is refused with `name_outcome_unknown`. When the hub finishes it after the
ensure of the returned member, the name is disabled although the member is in
the team.
- **Until then:** the member stays in session and its work in the team goes on.
  The hub refuses messages to the name, and those the member sends under it.
  `aicrew team mail show` does not say it of a right that the hub had taken:
  it shows the hub's answer to aicrewd's last call. The hub's administrator
  sees the name's state with `aimem names hub show`.
- **What ends it:** the member's next ensure, which enables the name. The
  launcher asks for it after each entry and each resume, and never at a
  handle's refresh. A launcher in session resumes before its session token
  ends, at most 8 hours after its last entry or resume.
- **What brings it earlier:** a restart of the member's service, which enters
  or resumes at its start. `aicrew member end-session` brings a new entry too,
  once the launcher has found its session ended, within about 10 minutes, and
  its service has started it again.

aicrewd does not ask the hub to enable the name by itself.

**What comes back, and what does not.**

| What | After the restore |
| --- | --- |
| The role, the agent ID, the label and the agent's link | as they were |
| The hub name | the same, enabled at the member's next entry |
| Directions with `coordinator`, `all` or `member:` | apply again as they stand |
| Directions whose sender is `name:` with the member's hub name | stay off; for a member the sender is `member:` |
| The session and its tokens | ended; the member enters a new one |
| Attempts and offers | none that would have refused the removal can exist; attempts a coordinator had offered and that run stay the team's |
| Messages it had not acknowledged | delivered at its next turn |
| Messages to the whole team during its absence | were not addressed to it |
| The member's own pause | in force; the answer has it (`paused`), and the team's (`team_paused`) |

**The label.** Another agent can have got the removed member's label
meanwhile. The hub gives a name to the membership that registered it first and
to no other, so whichever of the two had the name keeps it, and the other's
ensure is refused `name_taken`: neither gets the other's name or rights. The
route takes agent IDs only. The command takes a label too, when one agent of
the team has or had it, and otherwise lists the agent IDs.

**Refused.** An agent that never was a member of the team is `not_found`; an
absent or empty ID, or one longer than 256 bytes, is `invalid_request`.
Another act on the agent that does not end in time is `request_in_progress`.
None changes anything.

**Beside an invitation.** The invitation of a removed agent into a new home is
unchanged (`docs/ONBOARDING-CONTRACT.md`). A code redeemed after the restore is
accepted when it names the role the member has, and refused `role_conflict`
otherwise. A restore after the code was redeemed finds a member and changes
nothing.

**Limits.** The restore does not change the member's role, and does not ask
the hub whether the member's aimem user still exists, is enabled or has the
team's grants: a member without them stays out, and its own `aicrew-agent
check` says why. Two coordinators can be members at once; only one can be in
session (`coordinator_active`).

## Ordering across the two stores

The two services share no transaction, so every step that touches the
reservation follows one rule:

1. **Record intent locally first.** Aicrew commits the intended transition,
   the capacity it needs and a stable idempotency key in one local
   transaction.
2. **Call aimem** with that key, the expected task revision and the current
   reservation ID and fence.
3. **Commit the confirmed result locally.** Aicrew records the aimem receipt,
   the new fence and the new attempt state, together with audit and any
   lifecycle message.

For every step, step 2 is the acting member's ("Attempt steps"):
- the begin route returns the request;
- the member's own aimem connection sends it;
- settle learns the outcome from aimem's read scope, never from the
  member's report.

The store keeps its one-shot operations, which call aimem through a
mutating port, as internal test paths. No route reaches them, and they are
deleted in crew-execution b3 (D-b1b-6).

After a lost reply, aicrew queries the receipt with the same key and never
retries with a fresh key. While the receipt is unresolved, the attempt is
`RECONCILING` and no further transition is sent. Only a committed receipt
for the pending request and the expected hold, or a refusal that is not
retryable, is a known outcome. A transport error, a timeout, a retryable
refusal and a receipt that does not match the request are all unknown: the
attempt keeps the worker's capacity and reconciles. A reservation's
`coordination_proof` grants nothing by itself: aimem asks aicrew about it
before committing ("Coordination facts").
When the two stores disagree, aicrew conforms to aimem. For a member-driven
step, "aimem shows" means what the read scope shows for the step's proofs,
and "not committed" is known only once the read scope still shows nothing
10 s after those proofs ended. For a work update, "not committed" is known
only once the hold's fence or revision is seen past the request's, and its
keys still show nothing when read after that.

| Aicrew shows | Aimem shows | Resolution |
| --- | --- | --- |
| intent recorded, call not committed | no hold | close the intent; release local capacity |
| intent recorded, call committed | hold for this attempt | complete the local transition from the receipt |
| attempt active | no hold visible to the caller, or another holder's hold | stay open with the capacity; report; operator recovery. A status read is not evidence that this hold was released: the caller may only have lost sight of it |
| no attempt | hold naming an aicrew reference | operator recovery; never adopt or release it automatically |
| any | unreachable or unresolved | stay `RECONCILING`; report; send nothing |

### Lifecycle

| Step | Aicrew state | Aimem reservation operation |
| --- | --- | --- |
| Offer to a named worker | `OFFERING` → `OFFERED` | Claim with an external holder referencing the offer, under the coordinator's verified context. The coordinator's client sends it. |
| Accept | `ACCEPTING` → `RUNNING` | Transfer from offer to attempt, to the worker's verified context; the fence advances. The worker's client sends it. |
| Decline, withdraw or offer expiry | → `CLOSED` | Release under the current fence; the task returns to `READY`. The coordinator's client sends it. |
| Independent claim | `CLAIMING` → `RUNNING` | Claim with an external holder referencing the attempt, under the worker's own verified context. The claimer's client sends it. |
| Block | `RUNNING` → `BLOCKED` | Fenced work mutation recording the blocker; hold kept, its fence advanced by one. The holder's client sends it. |
| Submit result | `RUNNING` → `SUBMITTED` | Fenced work mutation to task `REVIEW`; result reference recorded; hold kept, its fence advanced by one. The holder's client sends it. |
| Review: return for rework | `SUBMITTED` → `RUNNING` | The worker, as holder, makes the fenced work mutation back to `IN_PROGRESS` when it resumes; the hold is kept, its fence advanced by one |
| Review: accept result | `SUBMITTED` → `ACCEPTED` | none; acceptance is not delivery |
| Finalize after human merge | `ACCEPTED` → `FINALIZED` | Finalize `DONE` with the confirmed delivery evidence as terminal evidence. The finalizer's client sends it. |
| Stop | `STOP_REQUESTED` → `STOPPED` → `CLOSED` | Release to `READY`, or `BLOCKED` with a recorded blocker, after the worker confirms the stop. The holder's client sends it, under the `stopped` fact. |
| Operator recovery | any → `CLOSED` | Recovery release or finalize by an authorized principal in aimem; aicrew closes the attempt only once aimem can report this reservation closed (see Recovery) |

The reservation contract lets only the current holder mutate a held task,
and only the holder or an authorized recovery principal release it. Finalize
needs the current reservation ID and fence with an authenticated actor and
context, or the recovery path. Before transfer the holder is the
coordinator's offer; after it, the worker's attempt. So the coordinator sends
offer-stage releases, and the worker sends work mutations and stop releases.
This contract assumes the holding worker also sends the finalize; whether the
reviewing coordinator may, and which principal acts when the holder cannot,
are listed under open questions.

An offer can be accepted only while the team's coordinator generation is
the one it was made under; after a coordinator change, the current
coordinator releases or re-issues it. An offer is also bound to the
worker's session context when it was issued. If the worker had an active
session then, acceptance must come from that session at that generation, so
a resume, a credential rotation or a replacement session makes the offer
unacceptable, as "Sessions and generation fencing" requires for resume. If
the worker had no active session then, only the first session the worker
starts after the offer may accept it, and only at that session's first
generation. Aicrew numbers each member's sessions in a team in the order
they start and records on the offer the latest number at issue, so a
resume, a credential rotation or a replacement session never makes such an
offer acceptable again. An offer whose eligible session cannot be
established, such as one issued before this history was recorded, cannot
be accepted; the coordinator releases and re-issues it. A refused
acceptance changes nothing:
the hold and the worker's capacity stay until the coordinator's release is
confirmed.

Aicrew tells the coordinator when an offer has gone stale, since nothing
else would. The notice is a lifecycle message to the team's coordinators.
It names the attempt, the task and the worker, and says to withdraw the
offer and offer the task again. Its arrival wakes the coordinator. It is
written in two cases:
- **A coordinator session starts or resumes.** In the same transaction,
  aicrew writes one message for each offer still outstanding (`offered`)
  that was made under an earlier coordinator generation.
- **An acceptance is refused `offer_stale`.** Aicrew writes the message in
  a transaction of its own after the refusal, and only once per attempt, so
  a worker retrying the acceptance does not repeat it. No message is written
  if the coordinator was already told about that offer. The refusal itself
  still records nothing. A worker's decline is recorded in
aicrew and releases nothing: the coordinator releases the offer's hold. An
expired offer cannot be accepted, and expiry releases nothing by itself.

The worker starts work only in `RUNNING`, that is, after aimem has confirmed
the transfer or claim. It works in a worktree created from the attempt's
recorded base commit (workspace convention). A submitted result is immutable;
rework produces a new result on the same attempt. An offer may expire; a
running attempt never does. Aicrew's accepted result is not merge evidence
and never marks a task `DONE` by itself; no merge, release or deployment
follows automatically.

**Results, review and finalize.** Submitted results form an append-only
history per attempt; none is ever changed. The team's current coordinator,
including a successor, reviews the latest result: accepting it records that
exact result and the reviewing session and generation; returning it for
rework clears the acceptance, so a later result needs its own review. No
member reviews its own result, even after becoming the coordinator. A
coordinator may finalize only from the session and generation that
recorded the acceptance, so a successor, or a coordinator after a resume,
reviews the result itself first; succession alone is not review. The
holder may finalize its own accepted result. Finalizing as `DONE` needs the
delivery evidence the project's process requires; for the current
development workflow, the reviewed head, the human merge and post-merge CI.
A team member confirms that evidence for the accepted result ("Confirmed
delivery" under "Attempt steps"), and the finalize's terminal evidence is
that confirmed record, never what the finalizer sends. Aicrew queries no
forge. Neither a reference, nor aicrew recording it, nor aimem storing it
proves that the referenced check passed: the confirming member vouches for
it. There is no cancellation shortcut:
cancelling belongs to the stop and recovery flow.

**Stop.** The team's current coordinator, including a successor, or the
operator requests the stop of a running attempt in any work phase before
finalize, with a reason; the worker cannot request its own stop, even
after becoming the coordinator. The
request is local: it sends nothing to aimem, and the hold and the worker's
capacity stay. A requested stop cannot be withdrawn and voids a recorded
acceptance, returning the result to submitted; while it stands, no work
update, review or finalize is accepted. A step already in flight settles or
reconciles by the usual rules and never clears the stop; a finalize in
flight keeps its acceptance, and if aimem did not commit it the acceptance
is voided then. Only the worker confirms the stop, from its current session
with no step in flight. Nothing else confirms it: not elapsed time, a lost
connection, a coordinator change, or the worker's session being resumed or
replaced, so an unconfirmed stop stays requested indefinitely, with its
hold and capacity. After confirming, the worker, as holder, releases the
task to `READY`, or to `BLOCKED` with a blocker, through the ordinary step
ordering; the attempt closes and the capacity is freed only when aimem
commits the release. A lost reply is reconciled by the receipt for the same
key; a call that was not committed, or a final refusal, leaves the attempt
stopped with its hold and capacity.

**Recovery.** Aicrew sends no recovery mutation: the recovery principal
acts in aimem. Aicrew closes an attempt only on the known outcome of its
own request (a committed receipt, or a claim aimem refused or did not
commit); a status read never closes one. Until the reservation contract can report
that this exact reservation closed with its fence advanced (an aimem
follow-up for the recovery work), an attempt whose hold was released
outside aicrew stays open with the capacity for operator recovery.

**Independent claim.** Only a member with the independent role claims, from
its own active session at its current generation, and only a task in one of
the team's projects; a worker receives work by offer and a coordinator
offers it. The claimer supplies the task reference, its expected revision,
the base commit and branch, the project's selected process pin, and the
digest of the instructions it verified, which must match the pin. aimem
compares the expected revision and the pin with its own state when it
commits, so neither is trusted before then ("Process pins"). Recording the claim takes the claimer's one
execution capacity, so a member busy in any team cannot claim, and a
member with a claim cannot be offered work anywhere. Aimem is then asked to
claim the task with an external holder that names this exact attempt,
under the claimer's own verified context. A committed claim runs the
attempt at once. A final refusal, such as a task another holder already
holds, or a call that was not committed, closes the attempt and frees the
capacity; any other outcome keeps both and reconciles by receipt. A claimed
attempt has no coordinator. From then on it follows the same rules as any
running attempt: the claimer works as holder, the team's current
coordinator reviews (a claimer never reviews its own result, and with no
coordinator a submitted result waits), the holder or the reviewing
coordinator finalizes, and a stop is requested by the coordinator or the
operator and confirmed by the claimer.

**Task content.** Aicrew's commands carry only the fields aicrew owns: the
step's intent and target state, a blocker, a result reference, a reason and
delivery references. The integration adapter reads aimem's current task,
keeps every other field, and sends the complete content with the expected
revision and the reservation fence. A revision conflict is refused, never
overwritten: the attempt keeps its phase, reconciles its revision from its
hold status while no request is pending, and sends a new request. A pending
request is never changed.

## Process pins

When an offer is created, or an independent claim is recorded, aicrew
records the process pin on the attempt: the process repository, commit and
manifest, plus a digest of the role instructions the worker will receive. The worker receives and verifies that
pin before accepting; if the pinned assets or required skills are
unavailable, it declines with that reason instead of improvising. A running
attempt keeps its pin even if the project later selects a different process.
If the selection changes between offer and accept, acceptance is refused and
the offer is withdrawn and re-issued under the new pin; a recorded pin is
never updated. A matching instruction digest shows the worker has the
recorded instructions, not that it read or understood them. On the offer
route, the coordinator supplies the pin and the digest (D-b1(a), D-b1a-3):
- When aimem commits, it compares the pin in the offer's and the
  acceptance's coordination facts with the project's current selection, and
  refuses a different one as `process_mismatch`. So a stale pin never takes
  or moves a hold.
- The digest is not authoritative: a wrong one can only make acceptance
  fail.

**The instruction digest** is `sha256:` followed by the lowercase hex
SHA-256 of the process manifest's exact bytes at the pinned commit
(`git show <commit>:<manifest>`), with nothing normalized. The coordinator
computes it for an offer, and the worker computes it again from its own clone
before accepting; equal digests show both read the same manifest. The offer's
announcement carries the pin and the digest with the base commit, branch and
expiry, so the worker reads them from its inbox ("Inbox, receipts and
audit").

The independent claim works the same way: the claimer supplies the pin and
the digest, and the claim's fact carries the pin for aimem to compare.

A pin supplied by a member is unverified input until aimem commits a claim
under it (D-b1b-1). The attempt then records that committed claim receipt as
`process_verified_receipt`: the offer's claim for an offered attempt, and the
independent claim for a claimed one. An attempt whose claim was refused or
never committed keeps no verified receipt. So does an attempt recorded
before schema v16.

Every audit record carries the attempt's pin. The steps that start work
carry the pin in their coordination fact, so aimem confirms it is still the
project's selection when the hold is taken ("Coordination facts").

## Inbox, receipts and audit

Each team has one durable, ordered message log with a monotonic sequence.

- **Scope.** A message is either team-wide or scoped to one project the
  team's hub grants it. A project-scoped message is readable only while the
  team's grants snapshot holds that project; a revoked grant hides it from
  ordinary reads and keeps it for audit, and a new grant shows it again. A
  message for a project the snapshot does not hold is refused. Because every member of a team uses the same aimem
  profile, project scope within a team is not a per-member grant check;
  knowledge access itself stays in aimem.
- **Recipients** are fixed at send time. A team-wide message goes to every
  other active member; a directed message goes to one named active member.
  A message to its sender, or one with no recipient, is refused. A member
  who joins later does not receive earlier messages. A member who is removed
  receives nothing sent while it is out; if it is added again, it still has
  the messages addressed to it that it never acknowledged.
- **Current session.** Sending, reading and acknowledging all require the
  caller's own active session at its current generation. A stale
  generation, an ended session, a removed member or a changed role is
  refused with `context_stale`, and the refusal changes nothing.
- **Delivery is not receipt, and there is no client cursor.** A read returns
  the caller's oldest unacknowledged messages, in sequence order and in
  bounded pages, and records a delivery on each. Acknowledgement names
  explicit message IDs that were delivered to the caller; acknowledging an
  undelivered or foreign message is refused, and acknowledging twice is a
  no-op. Because every read starts at the oldest unacknowledged message, a
  message delivered but not acknowledged, even across a restart, is
  delivered again, and neither a page size nor the order of
  acknowledgements can skip it. A client that wants the next page
  acknowledges the current one.
- **Idempotent send.** A sender's idempotency key and input digest make a
  retried send return the original message, while the sender's session is
  still at the generation it sent from.
- **Text** is stored exactly as sent: 1 to 16 KiB of valid UTF-8 that is not
  blank. The store does not rewrite text or judge its style.
- **Lifecycle messages** that announce an offer, acceptance, submission,
  review, stop or recovery are written in the same local transaction as the
  transition they announce. Each names the attempt it announces
  (`attempt_id`), so a worker learns an offer's attempt ID from its own
  inbox, with nothing relayed; a member's own message names none. The
  offer's announcement also carries the offer (`offer`: `repository
  {kind, url, access, default_branch, base_commit, branch}`, `process
  {repo, commit, manifest}`, `instruction_digest` and `expires_at`), from
  which the worker verifies the pin and starts its worktree in the
  repository; no other message carries one. The announcements of a block
  and of its end ("Blocked attempts") name the attempt and its task.
- **Attempt announcements are team-wide.** The announcements of an
  attempt's transitions, from its offer to its close, carry no message
  project, so the members they go to (every active member but the sender,
  or for a worker's block report every one but the worker and the
  coordinators) read them whatever projects the team's grants snapshot
  holds. Each carries its sender (`sender_agent_id` and `sender_profile`,
  empty when aicrewd announces with no member actor, such as a released
  offer, a finalization or a change of the hub's grant), its time, the
  attempt (`attempt_id`) and the task (`task {hub_id, project_id,
  task_id}`). Its text names the task as hub/project/task in a fixed
  wording, with any result number and the free text a member wrote: a
  worker's block or submit detail, a stop's reason, or the blocker of a
  stopped task released as BLOCKED. An offer's announcement also carries
  the offer above. A team is one circle of trust for the course of its
  attempts: a project grant closes the board, not these announcements, so
  a member who must not see a project's attempts is not kept in a team
  that works it. Other lifecycle messages go only to the members their
  sections name, such as the coordinators for a stale offer's notice. An
  operator's note (`aicrew member nudge`) goes only to the one member the
  operator names.
- **Reading over the session API.** A member reads its inbox with
  `GET /v1/crew/inbox` and acknowledges with `POST /v1/crew/inbox/ack`, as
  its session token's session and generation ("Client session API"); its
  client does so through the launcher with `aicrew-agent inbox`.
- **Questions never assign work.** Only the offer and claim transitions
  above create an attempt. Wake-up hints from client adapters are
  best-effort; the inbox stays authoritative.

Every aicrew mutation commits, in one local transaction, its state change,
receipt, audit record and any lifecycle message. Receipts are keyed by
(actor, operation, scope, key) with an input digest: an exact retry returns
the original result, and a changed input under the same key is a conflict.
A command that asks aimem before its transaction, such as an identity proof
or an invitation completion, holds its key while it runs: an identical retry
that arrives meanwhile waits and then returns the original's result, or is
evaluated anew if the original committed nothing. A wait that passes
aicrew's bound ends with the retryable `request_in_progress`; one the caller
cancels, or whose deadline passes, ends with the caller's own cancellation.
Neither changes anything.
Audit records hold the linked actor IDs, agent, session and generation,
profile snapshot (model and client), process pin, task and attempt
references and receipt, and never a secret, session handle or proof.

## Escalations

The coordinator never talks to a human. A question it cannot settle within
its role goes to the architect as an escalation
(`docs/DESIGN-CONTROL-PLANE.md`, section 7.5), and the answer comes back to
the coordinator's inbox. aicrewd's store is the record. A task comment is
only its mirror, and a comment without a recorded answer authorizes nothing.

**The request,** `POST /v1/crew/escalations` with an `Idempotency-Key`:
- **Who raises it:** only the team's current coordinator session; any other
  role is `403 role_forbidden`.
- **Its fields:**
  - `task {hub_id, project_id, task_id}`, which must be in a project the
    team's grants snapshot holds, or it is `409 project_not_granted`;
  - `attempt_id`, optional: the team's attempt on that task;
  - `category`, one of OPERATOR-SEAT's thirteen: `architecture`, `wire`,
    `security`, `risk`, `merge`, `deploy`, `scope`, `cross_repo`, `intent`,
    `process`, `implementation`, `environment` or `retry`;
  - `question`, at most 1 KiB;
  - `context`, optional, at most 8 KiB;
  - two to four `options {option, consequence}`, each at most 512 bytes;
  - `recommendation`, at most 1 KiB;
  - `blocked`, optional: an active member's agent ID, other than the
    coordinator;
  - `urgency`: `now`, `today` or `next_session`.
- **Refusals:** a request that breaks a rule is `400 invalid_request`, with
  a message naming the rule.
- **Retries:** a retry with the same key answers the original while the
  session is current.
- **Reply:** the escalation, with its `id` and `created_at`.

**The answer,** on the operator API (DEVELOPMENT, "The operator API"):
- **Who answers:** the operator credential, or an **architect credential**:
  - an `aar_` bearer that aicrewd issues and keeps only as a digest;
  - 90 days at most, and revocable;
  - it reaches the three escalation routes and two reads, the merges
    (`GET /v1/admin/merges`), the team states
    (`GET /v1/admin/team-states`) and an attempt's handoff
    (`GET /v1/admin/attempt/handoff`), and nothing else. Every other operator
    route compares its bearer with the operator credential alone and
    answers `401`.
- **Its fields:** `{id, decision, rationale}`. The decision is at most
  1 KiB, the rationale at most 4 KiB.
- **Once only:** an escalation is answered once. A second answer is
  `409 escalation_answered`.
- **Who answered:** `answered_by` names the operator or the credential
  (`operator:...` or `architect:<credential ID>`).

**The message.** The answer's transaction also writes one lifecycle
message, so it is delivered with the answer or not at all.
- **Recipients:** every active coordinator of the team, not only the one
  that raised the request, since a coordinator that joined later goes on
  from the decision, and the `blocked` member while it is still an active
  member.
- **What it names:** the task and the attempt, if any.
- **What it carries:** `escalation {id, category, question, decision,
  rationale}`, and text naming the escalation and the decision.
- **What wakes the member:** it is an ordinary inbox message. Under the
  turns model, the launcher's wake sees it in `GET /v1/crew/inbox/pending`
  and starts the member's turn, whose trigger names the message; the turn
  reads and acknowledges it. The pilot simulation's case E1 shows this for
  both recipients, the coordinator and the blocked worker
  ([E2E-PILOT-SIM.md](E2E-PILOT-SIM.md), "The escalation case").

**Records.** An escalation's record holds:
- the team and the coordinator's agent and session;
- the request as sent;
- the answer and who gave it.

The audit records the request and the answer, as every command.

## Board changes

A member acts when a message lands in its inbox. So that a task that
becomes READY on the board wakes the coordinator, aicrewd reads each hub's
board feed (aimem's `board.read`, identity.v1 "Board feed";
`docs/DESIGN-CONTROL-PLANE.md`, A1). It announces the changes a
coordinator must react to as `board.changed` messages
(DEVELOPMENT, "Board wake").

**The read.**
- **The credential:** the hub binding's one peer credential
  (`peer_token_file`), or in a binding before it the `board.read`
  credential (`board_read_token_file`).
- **When:** every reconcile tick, from the cursor aicrewd stored, at most 4
  pages a tick.
- **Recording:** each page is recorded in one transaction: its changes as
  `board.changed` events in aicrewd's journal, with their deliveries, and
  the cursor to read on from. The page is recorded only if the stored
  cursor is still the one it was read from. So a change is announced once,
  across restarts, and two reads never both record.
- **Delivery:** a task's announcement is written once its changes have
  been quiet for 30 seconds ("Event delivery", below), so changes of one
  task close together are one message.

**What is announced.** For each change of a task, to each team granted the
task's project on that hub:
- the change is announced when the task became READY, or when the team
  has an attempt for the task (offered, running, or closed);
- a change one of aicrew's own steps made is not announced. Each committed
  step of an attempt keeps the task revision it made (schema 28), so every
  step counts, not only an attempt's last;
- a project's changes from before aicrewd first saw it granted are
  history, and are not announced. That is aicrewd's first read, which has
  no cursor, a project granted later, and the whole feed after a hub
  restore (`cursor_ahead`), when the cursor is dropped.

**The message.** It is an `action.needed` message of the team, to the
team's active coordinators at that moment, with one `board` subject
("Event delivery").
- **What it names:** the project and the task.
- **What it carries:** `board {revision, from, to, at,
  required_capability}`: the revision that set the state, the state before
  it (`""` for the task's creation), the state it set, that revision's time
  on the hub, and the task's required capability then, if it has one.
- **Its text** is built from those fields alone, never from the task's
  content: "Task T of project P moved from BACKLOG to READY on the board
  (revision R)." When the team has an attempt for the task, the text adds
  "The team has an attempt for it."
- **Visibility:** as every message that names a project, it is visible
  while the team's grants snapshot holds the project.
- **What wakes the coordinator:** the current keep-alive loop wakes it on
  this message, as on any other. Once headless turns exist, the message
  starts its turn (A3).

**Limits.**
- A change made in a project before aicrewd first sees it granted is not
  announced.
- A step whose settlement lands after the tick that read its change can be
  announced once, which is harmless.
- A team with no active coordinator when the change is read is not told.
  A coordinator session that starts or resumes later is told the READY
  tasks, as below.

**READY tasks at a coordinator's start** (pilot finding #17). An
announcement is written once. A coordinator that acknowledged it in a turn
that could not act, and then restarted, would have nothing in its inbox to
start a turn. So:
- **The states:** every recorded page also keeps each task's latest state
  on the board, history included, in the same transaction as the cursor. A
  later page that names an older revision of a task does not move it back.
  A `cursor_ahead` reset drops the hub's states with the cursor.
- **The message:** when a coordinator session starts or resumes, in the
  same transaction, aicrewd writes one lifecycle message for each project
  the team is granted that has READY tasks with no open attempt of the team
  (any attempt not closed is open). It goes to the team's coordinators,
  names the project, and lists the tasks by ID, at most 50 and then a count
  of the rest: "At this coordinator session's start, 2 tasks are READY on
  the board in project P with no open attempt of the team: T1, T2." No
  message is written when there are none. A worker's session writes none.
- **When:** at each start or resume of a coordinator session. A member
  resumes when its launcher starts, and again shortly before its session
  token's 8-hour ceiling. A READY task the coordinator leaves unoffered is
  therefore listed again at most once per ceiling.
- **At a close** (task 01a23fdc-02b1): the transaction that closes an
  attempt that held a member writes the same message, with another lead.
  The closed attempt's own project gets "Attempt A of task T closed
  (REASON), so its worker W is free, 1 task is READY on the board in
  project P with no open attempt of the team: T2." Every other project gets
  "A worker of the team, W, is free, ...". A message is visible while the
  team's grants hold its project, so it names nothing of another project:
  only the worker, a member of the team. While a pause holds the worker,
  its own or the team's, the message does not call it free: the leads are
  "Attempt A of task T closed (REASON), and its worker W was paused at that
  moment, ..." and "A worker of the team, W, has no open attempt and was
  paused at that moment, ...". Such a close is an offer released
  after a withdraw, a decline or its expiry, a stop's release, a finalize,
  or a recovered close. An offer's expiry closes nothing by itself: the
  coordinator's withdraw does. The message never lists the closed attempt's
  own task. After a decline or a withdraw that task can still be READY, and
  naming it would offer it again to the worker that let it go, round after
  round. When nothing else waits, nothing is written and no turn is spent. A
  claim aimem refused closes an attempt that never held its member, and
  writes none. The close and its message commit together, and the same
  close seen again writes nothing more. A coordinator whose session starts
  after such a close also gets the start's list, which may name the same
  tasks. When both are on the first page of its inbox (20 messages by
  default), one turn reads them, and the second list costs no turn of its
  own; with more pending, the later one comes in a later turn. A coordinator
  that acknowledged the close's list and then restarts is told the tasks
  again, which is the one turn per start that the start's list already
  costs.
- **The upgrade:** schema 31 drops the stored cursors and makes every
  granted project's changes until then history. The feed is read again from
  its start, which fills the states and announces nothing again. A
  coordinator that starts before that read is done is told only the tasks
  read so far.

## Forge events

A member acts when a message lands in its inbox. So that a review, CI or a
merge on an attempt's pull request wakes the member, the attempt's pull
request is watched, and a change becomes a `forge.event` message (a minimal
A6 of `docs/DESIGN-CONTROL-PLANE.md`; DEVELOPMENT, "Forge events"). A
background script the member starts to wait for the forge never wakes it:
only a message ends the Stop hook's wait.

**Who reads the forge.** aicrewd holds no forge credential and reads no
forge. The member's own launcher reads the pull request with the home's
forge credential for the repository's host, the credential `forge pr` uses.

**The report.** `POST /v1/crew/pulls`, with the member's session token,
carries one observation of a pull request:
- `host` and `repository`: the forge host and the repository's path, as the
  member's checkout names them;
- `number`, `url`, `state` (`open`, `closed` or `merged`), `head` (the head
  branch) and `head_commit`;
- `labels`, `checks` (the head commit's CI: `none`, `pending`, `success` or
  `failure`) and `comments` (how many it carries);
- `automations`, the names of the automations in the launcher's effective
  set that run, every entry but a disabled one (increment 2d-d, "Automation
  runs" below): the transitions the launcher performs itself. Omitted when
  the launcher could not read its set;
- `pre_push`, when a declared check failed at the head's `after-push`
  point ("Automation runs", below): the command in words, its `exit`, its
  `output` (bounded, `cut` when cut) and `others`, the names of the other
  checks that failed there. The launcher sends it with every observation
  at the head while the failure stands; an observation at the head without
  it means a run there passed.

The route takes a body of at most 64 KiB; the launcher cuts an observation
to it. aicrewd matches it to the member's running attempt whose repository (host,
and path without regard to case) and branch are the pull request's. A pull
request that is none of the member's running attempts' is refused with
`no_attempt`. The answer names the attempt, whether the observation was the
baseline, what changed, and the event journaled, if any (`event_id`). The
message follows when the event is delivered ("Event delivery", below):
changes of one pull request close together are one message carrying all
of them.

**When the launcher reports.**
- Every `aicrew-agent forge pr` command (open, show, label, comment)
  reports the pull request it acted on, read after the command, and prints
  whether it is watched. That report is the baseline: the member has just
  seen it.
- While the member waits for its inbox (the Stop hook's wait), the launcher
  reads each watched pull request at the wait's start and every 60 seconds
  after, and reports it. A pull request refused with `no_attempt`, or
  reported merged or closed, is no longer watched. The list is the home's
  `state/pulls.json`, at most 20 entries, and holds no secret.

**Automation runs.** The launcher also runs the process's automations at
the pull request's extension points as it observes them (DEVELOPMENT,
"Workflow scripts": `after-push`, `after-ci`, `ci-failed`, `gates-green`,
`before-submit`, `after-merge`), once per edge, and the scripts subscribed
to `forge.changed` once per observation that changed the pull request
(task 05cf), and remembers the fired edges and the last observed labels,
checks conclusion, comment count and newest comment time in the home's
`state/points.json`, which holds no secret and no comment body. A
declared command runs in the attempt's worktree with the client's
environment, and receives no credential through its environment or
through git: the clone's credential helper is reset for its process, so
network git at a point fails by design, the command itself is never the
helper command, and a command whose arguments name `credential.helper`,
`core.askPass` or `GIT_ASKPASS` is refused as a failed run. The code it
runs has the member's OS-user access, as a worker turn's code does. It
reports
each run with `POST /v1/crew/automations` and the member's session token:
the attempt, a run ID, the point or `events` (the event kinds the run was
for, `forge.changed`; a report names one or both, and the shape with a
point alone, which launchers before task 05cf send, stays accepted), the
entry's name, source and commit, its
script or command, the pull request and head, whether the head was a
base-only update, the outcome (`handled`, `turn` with the turn's kind and
content and, when the turn carries one, the base update's `conflict`
(increment 2e: `base`, `files`, at most 50, and `hunks`, at most 16 KiB;
a report without it stays accepted), or `failed` with the error), a
command's exit status and the
run's steps, bounded. aicrewd keeps one row per attempt and run ID
(schema 36): a report sent again is recorded once and journals nothing.
A run of an attempt that is not the member's running attempt is refused
with `no_attempt`. The event is `automation.run`; a failed run wakes the
team's coordinators, a turn the worker, a handled run no one ("Event
delivery"). A script's `submit(url)` (increment 2d-c) is the holder's own
work step, `{intent: submit, detail: url}`, sent by the launcher with the
member's session token once the script ended without failing and after
the `before-submit` point ran, so aicrewd sees no difference from a
submit the member's turn sends; `label()`,
`ready()` and `rerun()` act on the forge with the member's credential,
and `state/points.json` remembers the heads whose failed jobs were
re-run, once per head, also when the branch comes back to one. A declared command at `after-push` that exits nonzero is not a
failed run but the check's verdict on the head: the run is reported as
handled with its exit, and the failure reaches the worker through the
observation's `pre_push` (increment 2d-b), as the `pre_push` need of the
pull request's `action.needed` message, which holds while the failure
stands at the head and clears at a head where the checks pass.

**The content.** When a watched pull request's status changes so that a
decision may be due (CI concluded, or its comments changed), the launcher
also reads its content and reports it with the observation (increment 1c):
the newest external review at the head (`[hands-bot review] reviewed at
head SHA`) with its author, verdict and body, the failed checks with their
log excerpts or why there is none, and the passed checks. Without a new
read, the content reported before stands.

**The failed check.** A `pre_push` in the observation is news when the
facts at the head held no such failure, and the worker's `action.needed`
message then carries it in its subject's `pre_push` field with the text
showing the command, the exit and the output (the output cut to 5 KiB in
the message). The need clears, even one still queued, at a new head or at
an observation of the head without it. From the third consecutive head
failing the same command (a run that passes at a failing head ends the
count, and so does a head that never fails), the message goes to the team's
coordinators as well as the worker, and its text names the count; the
subject is the same.

**What needs a decision.** aicrewd keeps the last observation and content
of each attempt's pull request (schemas 30 and 35). The first observation
of a pull request, or of a new one for the attempt, is recorded and
announces nothing. A later one that differs is recorded and journaled as
one event, so a change is journaled once however often it is reported. It
needs a decision when it is one of:
- `review`: the external review at the head asks for changes (its verdict
  is not `READY_FOR_HUMAN_MERGE`), once per review;
- `ci`: the CI of the head failed, once per head commit;
- `gates`: both gates are green at the head: the external review there is
  `READY_FOR_HUMAN_MERGE` and the CI of that head passed. It is the worker's
  cue to mark the pull request ready and submit, and is sent only when the
  observation's `automations` lack `gates-green`: with that release default
  in the launcher's set (increment 2d-d), the launcher marks the pull
  request ready and submits the attempt itself, and the worker learns of
  the submit through the attempt's lifecycle message; a process that
  disables the default keeps the wake;
- `merged`, `closed` or `reopened`.

A change that needs none of these (a label added or removed, CI starting
or passing without a READY review, a READY review while CI runs, a comment
that is no review) is recorded and journaled, and wakes no one.

**The message.** A change that needs a decision becomes an `action.needed`
message ("Event delivery").
- **Recipients:** the attempt's worker. The team's active coordinators too
  when the change bears on a submit: the attempt's result is submitted, or
  the pull request was merged or closed.
- **What it carries:** its `action.subjects` hold one `pull` subject with
  `needs`, the pull request as observed (`pull`: number, URL, state, head,
  labels, checks, comments, and every change in words), and the content
  the needs call for: `review` (the body, at most 5 KiB as encoded, marked
  `cut` when longer), `failed` (each failed job with its excerpt, the
  excerpts sharing 5 KiB) or `passed`. A message with one pull subject also
  carries the pull request as `forge`, as before.
- **Its text** holds the same content in words, each body and excerpt
  indented under its heading, so `aicrew-agent inbox` shows it and the
  worker needs no forge read to act.
- **Pauses:** as every message, it waits in the inbox while the member or
  its team is paused.

**Limits.**
- Nothing is read while no launcher runs for the worker's home, or while
  the member works in a turn: the next wait reads the current state, and a
  change made meanwhile is announced then.
- Changes between two reads are announced together; a label added and
  removed between them is not seen.
- A comment the worker posts with `forge pr comment` or `forge pr review`
  is in its baseline and is not announced; one it posts another way is.

**Reading the content.** The message carries what the decision needs.
`aicrew-agent forge pr show --pr N` prints the rest, with the member's
own credential: the head commit's checks, a failed job's log excerpt of at
most 8 KiB where the forge offers the log (or why there is none), and the
comments with their authors and bodies, a review header at the head marked
as such (DEVELOPMENT, "Pull requests with the member's credential"). A
member reads the forge no other way.

## Event delivery

Board changes and forge events are journaled by aicrewd and delivered by
its event core (`docs/DESIGN-TURNS.md`, 12.4; DEVELOPMENT, "The event
core"). The routing is the subscription file embedded in the release.
- **When:** a queue (one subscription, one team, one task or pull request)
  is delivered once its events have been quiet for 30 seconds, or its
  oldest has waited 2 minutes. aicrewd looks every 5 seconds.
- **What:** one `action.needed` message per delivery, to the members the
  events name, as the team is at that moment: a burst of changes about one
  subject wakes a member once. Subjects due at the same tick for the same
  members are one message, whose `action.subjects` list each (`pull`,
  `blocked`, `board`, `automation`, `review_pickup`, `answer`) with its
  content and whose text holds each in turn. An `automation` subject
  carries the runs (`runs`) that woke the member: for the coordinators a
  failed run with its error and steps, for the worker a run that asks for a turn, with the turn's kind
  and content.
  A pull subject's `pre_push` field is the declared check that failed
  after the push (increment 2d-b: the command, its exit, its output and
  the other failed checks' names). An automation subject's `conflict`
  field is the conflict in the update from the base that the run's turn
  carries (increment 2e: the base, the files and the hunks, bounded), and
  the subject's text names the base and the files.
- **Across restarts:** an event waits in the journal until it is
  delivered; a delivery and its message are one transaction.
- **Failures:** a delivery that fails three times in a row is parked, and
  the team's coordinators get one message naming it. Parked events are
  kept and replayed by a release that changes the subscriptions.
- **aicrewd's own changes** are journaled too: an attempt's phase change,
  a member's session starting, resuming or ending, a stored deadline
  passing, and a coordinator's answer to a blocked report. Of these, three
  wake anyone:
  - a worker's blocked report wakes the team's coordinators;
  - a review pickup's deadline wakes the team's coordinators, not the
    worker. It is a pull request whose `review-this` has waited 30 minutes
    at its head with no `hands-reviewing` and no external review there; its
    `review_pickup` subject carries the pull request and the wait (`wait`:
    pull, URL, head, since), once per head and request;
  - the coordinator's answer ("Answer") wakes the attempt's worker; its
    `answer` subject's text carries the answer.
- **Automation runs** at the extension points (`automation.run`, "Forge
  events") wake the team's coordinators when the run failed and the
  worker when it asks for a turn.

## Cross-project references

- A team may span several projects on one hub. Multi-hub teams are out of
  scope for the first pilot.
- Task, dependency and evidence references carry the hub ID and stable
  aimem IDs, never a copied task.
- Dependencies are evaluated by aimem when the reservation is claimed
  (reservation contract). Before an offer, the coordinator's client reads
  them over its own aimem connection, to avoid a useless offer:
  - a dependency it cannot read counts as open: unknown is not DONE;
  - an open dependency refuses the offer locally with `dependencies_open`,
    before anything is recorded or begun;
  - otherwise the offer's begin carries the evidence of that read (each
    dependency's ID, state and revision), which aicrewd records in the
    offer's audit. A recovered offer resends the evidence it began with.

  That read never makes a task eligible: aimem's refusal at the claim wins.
- A coordinated or independent claim needs the task READY, and only the
  coordinator triages, with aimem's `triage_task` (PILOT-1-FOLLOWUPS §5).
  The same read before an offer refuses a task in any other state locally,
  with `task_not_ready` and that next action, before anything is recorded
  or begun. When aimem itself refuses a claim with `task_not_ready`:
  - the step's answer names the refusal and the triage next action;
  - the step settles as not committed, as every refused step does. The
    attempt's `close_reason` and `last_refusal` name the refusal code the
    acting member reported when it voided the step (`claim task_not_ready`),
    whether the member or the reconciler settles it. That code names the
    reason; the read scope still decides the outcome;
  - an independent claim closed this way posts a lifecycle message to the
    team. Its claimer is the actor, so the coordinator receives it and the
    claimer does not.
- A reference to another hub is display-only and can never satisfy a claim.
- Removing a project from the team does not release running work; it blocks
  new offers for that project and leaves existing attempts to be finished or
  stopped explicitly.

## Carried forward from the legacy team design

The legacy aimem team code and three superseded planning tasks are
reference, not architecture. This contract keeps their proven invariants:
session generations and a single active coordinator; one reserved attempt
per worker, now per agent across projects; receipt-keyed idempotency with an
input digest; delivery recorded separately from explicit acknowledgement;
lifecycle messages in the transition's transaction; liveness that never
frees work. It changes three known weaknesses: capacity is per agent rather
than per project-local session; process pins live on the hub-side attempt
rather than in checkout-local state; and receipt replay rechecks the current
generation. It drops the old model's project-local teams, hub-and-project
tokens and checkout-bound state.

Any later adapter permission feature (a supervisor answering a client's
permission prompts) is out of scope here. When designed, it must bind each
decision to session, generation, request, exact operation and scope and
policy revision; it may only allow, deny or escalate within delegation the
operator already gave; and it never approves a merge, release or production
action.

## Open questions for the aimem reservation API review

These follow from combining the parent contracts. The first two are not
decided here; the third has since been decided:

1. Which principal releases an offer-stage hold when the worker declines or
   the offer expires while no coordinator session is active, or after the
   coordinator generation that created the offer was superseded. Until
   decided, such offers stay held and visible until an active coordinator or
   an authorized recovery principal releases them; capacity stays taken.
2. Whether finalize for an external hold may be sent by the reviewing
   coordinator's context, or only by the holding worker or recovery.
3. Decided (C4 decision 3; the reservation fixture's independent-worker
   claim): an independent worker's claim uses an external holder that names
   its aicrew attempt, not a standalone hold.

## Deferred

| Question | Owner |
| --- | --- |
| Wire API, transport, schema, migrations | each implementation task's own review |
| Proof, session handles, introspection, service credentials | aimem context contract implementation |
| Reservation API shape and fault tests | aimem reservation API task |
| Knowledge access for team contexts | aimem knowledge access matrix |
| Client wake-up adapters | crew-claude, crew-opencode |
| Backup, restore and store migration procedure | first store implementation task |

## Proposed implementation split

Each item is an existing aicrew task; its acceptance criteria are refined to
cite this contract only after it merges. Each needs its own READY assessment
and exact-head review, and each is expected to be M or smaller.

1. **crew-core** (`01a0d6d7-1a60`): the aicrew store with agents, linked
   actors (against a fake verifier until the aimem proof exists), teams,
   project sets, memberships, roles, sessions, generations, a single active
   coordinator, receipts and audit. Tests: stale generation, concurrent
   resume, label ambiguity, replay after generation change, operator-only
   membership changes.
2. **crew-messages** (`01a0d6d7-1acd`): inbox, cursors, delivery versus
   acknowledgement, idempotent send, project scope and lifecycle messages.
   Tests: restart recovery, duplicate send, acknowledgement of undelivered
   IDs, project removal.
3. **crew-execution** (`01a0d6d7-1aad`), proposed split in two:
   a. local attempt state machine, capacity and reconciliation table against
      a fake aimem reservation service;
   b. integration with the real aimem reservation API once it exists.
   Tests: two teams competing for one agent's capacity, lost reply at each
   reservation step, offer versus coordinator change, stop without
   disconnect release, recovery paths in the disagreement table.
4. **crew-context** (`01a0d6d7-1aa2`): session entry, resume and leave on the
   verified context, including `work_outstanding` refusal.
5. **crew-onboarding** (`01a0d6d7-1a81`): invitation redemption creating the
   membership and running the identity proof.
6. **crew-observer** (`01a0d6d7-1b18`): read-only roster, capacity, attempts
   and inbox delivery state.

Tests use isolated fixtures only. No live team, credential or project is
touched before the first pilot task.
