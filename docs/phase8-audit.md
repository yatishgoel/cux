# Phase 8 safety audit

**Issue #137. Audited at the merge of #106's slices 8A–8H (#138–#143 and this
change).**

The claim under audit:

> cux can start, drive and observe a Codex app-server without becoming the
> owner of any account's OAuth refresh lifecycle, and without sending an
> authenticated model turn from a home whose custody nobody has established.

As in Phase 7, this separates what is **proven**, what is **structurally
enforced**, and what is **not established** — because the failure this phase
exists to prevent is silent. Codex's refresh tokens rotate and are single-use.
Two holders of one token do not collide loudly; they collide once, and the
loser is signed out permanently, including from the native `~/.codex`.

---

## How the evidence was produced

**Tests** say what must be true; a green suite proves nothing about a property
nobody asserted, so tests are the claim, not the evidence.

**`go run ./scripts/sabotage`** breaks each guard on purpose and requires a test
to notice. A survivor names a claim with no test behind it. Every sabotage must
compile; one that does not is reported inconclusive rather than caught.

**Real-binary probes** run against the vendored `codex-darwin-arm64` 0.146.0 —
never the `codex` on `PATH`, which is a ~50-line Node shim that Phase 6 drew
three wrong conclusions from. Opt-in via `CUX_TEST_CODEX_BIN`, so CI skips.

Phase 8 added a fourth, after review found the method itself was the problem:

**Class-wide probing.** The first classification listed twenty read-only
methods and had verified four. Review found that exactly two of the sixteen
unverified ones were wrong. Sampling is not evidence about a class, so
`appserver.MethodsInClass` exposes a class and two tests put **every** member of
it to a real server. That immediately found two more things nobody was looking
for: the table was keyed on the normalised spelling and so held no record of
what to put on the wire, and `thread/start` — classified authenticating —
succeeds with no credential at all.

---

## Proven

Each of these was established against the real 0.146.0 binary and is asserted
by a test.

- **A cux-started app-server creates no credential.** A fixture home is
  byte-identical afterwards, and no `auth.json` appears.
- **The native `~/.codex` is untouched.** Proven by fingerprinting the whole
  tree — every file's size and mode, every directory's own mtime — not by
  reading the code. Reading proves the calls someone looked at do not write;
  hashing proves nothing does.
- **Every method classified read-only answers a server with no credential.**
  Whole class, not a sample.
- **No method classified authenticating answers one.** Same discipline, other
  direction; it is what found `thread/start`.
- **A managed-home runtime refuses to act on the account's behalf**, and the
  refusal happens in cux before anything reaches the wire. Tests inspect the
  frames the fixture received, not merely the returned error: a refusal that
  arrives after the write is no refusal at all.
- **Connections are not exclusive**, a thread belongs to the server rather than
  to its creator, and `optOutNotificationMethods` filters per connection (8G).
- **`thread/list` and `thread/loaded/list` answer different questions** — disk
  versus server memory — and disagree for every thread that has had no turn.

## Structurally enforced

Not "proven safe" — arranged so the unsafe thing has no code path.

- **`account/chatgptAuthTokens/refresh` and `attestation/generate` are
  reserved.** `Handle` refuses to register an answer for either, rather than
  accepting and ignoring one, so nobody gets a false sense of a working
  integration around the one operation that must not silently work. Matching is
  normalised, after review registered `account/chatgptAuthTokens/Refresh` — one
  capital letter — and had it accepted. `permitted` consults the reservation
  too, so a reserved method is refused outbound as well as inbound.
- **The policy fails closed.** An unlisted method is `ClassUnknown` and
  `ClassUnknown` is refused wherever a real credential is at stake. The first
  version was a deny-list, which for a protocol with ninety client requests
  today means a method Codex adds next release is permitted automatically, with
  nobody having looked at it.
- **The restrictive value is the default.** `HomeKind`'s zero value is
  `UnknownHome`, `Start` refuses it, and `Adopt` refuses a client whose
  `MayAuthenticate` disagrees with the kind. Review found the zero value had
  been `FixtureHome` — the one kind that may authenticate.
- **A refusal cannot be starved.** Handlers run off the reader goroutine so a
  blocking one cannot stop the reader; they are bounded at 32 with the overflow
  refused rather than queued, so a flood cannot outlast the refresh refusal
  either.
- **A second client may never authenticate.** `codexruntime.Connect` is the only
  door to a socket cux did not create, and the `Peer` it returns carries
  `MayAuthenticate: false`. The server on the other end may be the shared
  `codex app-server daemon`, which serves the native home.
- **Ownership is never inferred from a socket.** Existence is not proof, and
  connecting is not proof; peer identity is checked with `LOCAL_PEERPID` on
  darwin and `SO_PEERCRED` on linux. An adopted runtime can never become
  cux-owned.
- **The CLI cannot send a turn.** There is no `cux codex run`, and a test fails
  if one appears.

## Not established

Stated plainly, because a phase that ends by quietly implying more than it
proved is worse than one that ends short.

- **Whether the managed copy is the authoritative OAuth refresh writer.** Phase
  7.5 established that cux prevents duplicate managed copies. It did **not**
  establish this, and the two must not be conflated.
- **Whether starting an app-server against a home holding a real credential
  leaves that credential alone.** Every runtime test uses an empty home.
  Proving it means running it once against a real token, and if the answer is
  no, that run is the harm. This is why `cux codex sessions` reads rollout
  files instead.
- **Which client the server asks to refresh when several are connected.** It
  needs a 401, which needs a turn. cux does not depend on the answer: the
  reservation refuses on every client, so no routing rule makes cux the refresh
  owner. That is the safety property — not knowledge of the routing.
- **What `thread/resume`, `thread/fork`, `turn/interrupt` and `turn/steer` do
  to a session that exists.** Against an empty home they fail on local lookups,
  which says the call reaches Codex and nothing more. They are `ClassUnproven`
  and `provider.Unresolved`, and both names were chosen so a later phase cannot
  relax a neighbouring class and carry them along.

---

## Sabotage results

**93 sabotages: 91 caught, 2 survived, 0 inconclusive.**

Both survivors are Phase 7's, recorded there and unchanged:

| ID | Property | Why it survives |
|----|----------|-----------------|
| S03 | A capture destination cannot be a pre-existing path | Defence in depth. `os.Rename` fails with `ENOTEMPTY` and `Slot.HomePath` refuses a dangling symlink; the check stays because it is the only one that refuses BEFORE a credential is copied. |
| S10 | A managed credential is not world-readable | Same shape: the copy inherits 0600 from the source and the destination directory is 0700. |

A survivor is recorded rather than explained away; where a sabotage shows a
branch to be a *message* rather than a second guard — `CODEXRUNTIME-017` is the
worked example — the row says so and the branch stays, because a clear error
is worth keeping even when a guard behind it already refuses.

### What the first sweep found

The first run reported 3 survivors and 4 inconclusive, and all five differences
were real problems with the audit rather than with the code.

**S39 survived, and it was a genuine gap.** `appserver.New` replaces a nil
`Owner` with `NotOwned` and nothing tested it. Every other test in the file
passes an `Owner`, so forgetting one was exactly the case nobody exercised —
and without the substitution the field stays a nil interface, making the
refusal path the one that panics. `APPSERVER-036` now covers it.

**Four went inconclusive on anchors Phase 8 had moved** — the refresh refusal,
unknown-notification delivery, handlers running off the reader goroutine. An
inconclusive is not a pass: each was repointed at the current code and each
then caught.

**And the sweep found a hole in the harness.** The runner mutates the tree
between its apply and its restore, so anything reading the tree in that window
sees a sabotage as though it were the code. Running the sweep in the background
and committing during it swept `_ = sess.Reserve` into the repository,
disabling the ownership reservation that stops two cux roots capturing one
rotating credential — the exact catastrophe Phase 7.5 exists to prevent. CI
caught it one commit later, with eight roots holding one token. The same window
silently reverted two inventory edits, because the restore is
`git checkout -- .`.

The runner now writes `SABOTAGE-IN-PROGRESS` for the length of a run and
`TestNoSabotageIsInTheTreeRightNow` fails while it exists, so a commit made in
that window cannot pass its own suite (`SAFETY-008`).

---

## What Phase 9 must not inherit

- Do not read `RestartSwap: RuntimeProbed` as an invitation. cux implements no
  Codex restart swap, and whether a captured credential survives the live
  process refreshing is unproven.
- Do not turn `ClassUnproven` into `ClassLocalMutation` because resume and fork
  "look local". That is the exact mistake the class exists to prevent.
- Do not add a capability to `refutedBy` in order to make it `Supported`. The
  resolver cannot upgrade, and the reason is a category error, not a policy.
