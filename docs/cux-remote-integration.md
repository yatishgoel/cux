# Remote integration

Moving a reviewed candidate onto a remote — one boundary at a time.

## The invariant

```
the SHA reviewed
  = the SHA pushed
  = the PR head
  = the SHA whose CI passed
  = the SHA approved for merge
```

If any link differs, integration **stops**. A branch name appears in these types
only as a location, never as an identity: a name can point somewhere else a second
later, and every guarantee attached to it would follow.

## The audit changed where the safety lives

`docs/phase16-remote-audit.md`, read-only, four findings.

**There is no branch protection, and cux cannot see whether there is.** Both the
protection and ruleset endpoints return 403 on a private repository on this plan,
and the authenticated user is **ADMIN**. Nothing on GitHub would refuse a push to
`main`, or a force-push over it.

So *cux never pushes to the target* is **cux's own invariant**, enforced in code and
sabotaged — not something the remote will catch.

**Required checks are unresolvable** for the same reason. `RequirementsKnown`
defaults to `false`, and false **blocks**. Unknown read as *nothing is required*
would mean whatever checks happen to be green satisfy a requirement nobody verified.

**CI publishes check-runs; the status API says "pending" forever.**

```
GET /commits/<sha>/check-runs → 5 runs, all success
GET /commits/<sha>/status     → {"state": "pending", "total_count": 0}
```

An adapter reading the second would wait forever and never say why. cux normalises
on check-runs; commit statuses are still read for remotes that use them, and an
empty list contributes **nothing** rather than a pending.

**Squash is confirmed by data.** PR #162's head was `aa331fb`; `main` became
`3024104`. So a squash is verified by `merge_commit_sha`, never by SHA equality.

## Three boundaries, never bundled

```
cux integrate plan     reads only — the default
cux integrate push     publish the commit to its own branch
cux integrate pr       open a pull request
cux integrate merge    merge it
```

Each asks separately. Approving a push is not approving a pull request; approving a
pull request is not approving a merge.

### Push

- **Create-only by default.** A branch that already exists is a stop, not something
  to write over — the audit found thirteen pre-existing remote branches.
- **Expected-old-SHA otherwise**, as `--force-with-lease=<ref>:<expected>`. Never a
  bare `--force`. The lease is what keeps this from being casual history rewriting,
  and git refuses it if the remote moved — catching a race cux could not see.
- **Never to a protected target.**
- **Verified by reading the ref back.** An exit code is not evidence. A push that
  reported success while the remote holds something else stops integration.
- Re-pushing an identical commit is checked *first*, so retrying after a partial
  failure works rather than being refused forever.

The `git push` arguments live in their own function, because they **are** the safety
property — inline, a sabotage swapping the lease for a bare `--force` survived the
whole suite.

### Pull request

- The **title** comes from the objective a human typed. An agent that writes its own
  title can write a misleading one, and reviewers scan titles.
- The **body** carries machine facts and deliberately omits the author's own
  summary: a PR body is where cux states what it *checked*, and putting an asserted
  account there would dress it as verification.
- The head is bound **immediately**, from what the remote says it is.
- An existing PR is adopted only if head **and** base match.

### Merge

Bound to a **fingerprint** over everything the decision rested on: head, target,
method, check names, check state, whether requirements were knowable, and branch
deletion. Each has a test that changes it and expects a refusal *naming which fact
moved* — "the fingerprint differs" is not something a user can act on.

Then, immediately before writing, the remote is read **again**. And afterwards:

- the PR must report itself merged — an API returning 200 is not integration
- the target must have moved — otherwise nothing landed
- for a squash, `merge_commit_sha` must be what the target now holds

**No `--admin`.** The authenticated user has it, which is exactly why it must not be
an ordinary path: a protected branch refusing a merge is information, and bypassing
it converts that information into silence.

## Ownership

Everything under `cux/candidate/` was created by this flow; everything else was not.
cux deletes nothing it did not create, and the branch name derives from the candidate
id — so two captures of one commit share a branch, and different commits cannot
collide.

## Errors

Eight categories: auth · permission · network · rate limit · protected · moved ·
not found · conflict. **The remote's own text never reaches an error string** —
#101's lesson, applied before it could happen again. The unclassified path is tested
too, because that is where a leak would actually hide.

## Layering

```
integrate  ──▶  (RemoteState, abstract)
propose    ──▶  integrate + remote        the bridge
remote     ──▶  GitHub, via gh
```

`integrate` does not know `remote` exists. No provider package knows either — a code
host is not an AI provider. `internal/updater` is the one exemption, and it is
release distribution (#86), not code integration.

## What is not built

No auto-merge · no CI re-runs · no rebase to make a check pass · no conflict
resolution · no polling loop that merges when CI goes green. Repair is another task
and another candidate.
