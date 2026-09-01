# Phase 16A — What this repository's remote actually does

Characterised at `3024104`, read-only. No GitHub state was mutated.

§1's rule: find out what the remote's rules *are* before writing code that assumes
them. Four of the answers change the design.

---

## The repository

| | |
|---|---|
| Repository | `yatishgoel/cux`, **private**, not a fork |
| Default branch | `main` |
| Viewer permission | **ADMIN** |
| Merge methods allowed | merge commit ✅ · squash ✅ · rebase ✅ |
| Auto-merge | **disabled** (`allow_auto_merge: false`) |
| Delete branch on merge | **disabled** |
| Auth | `gh`, keyring, scopes `gist, read:org, repo, workflow` |

A second account (`Msr789`) is present and failing to authenticate. Irrelevant to
cux and left alone.

---

## Finding 1 — there is no branch protection, and cux cannot see whether there is

```
GET /repos/yatishgoel/cux/branches/main/protection   → 403
GET /repos/yatishgoel/cux/rulesets                   → 403
"Upgrade to GitHub Pro or make this repository public to enable this feature."
```

Both endpoints are unavailable on a private repository on this plan. So:

**`main` is unprotected.** Nothing on the remote would stop a push to it. The viewer
is ADMIN, so nothing would stop a force-push either.

That inverts where the safety lives. §5's rule — *cux never pushes to the integration
target* — cannot lean on the remote refusing; it has to be **cux's own invariant**,
enforced in code and sabotaged. The same applies to force-pushing: §4's
create-only-by-default is the only thing standing between a bug and a rewritten
history.

**Required checks are unresolvable.** §19 anticipated this exactly: when required
checks cannot be read, cux must represent `RequirementUnknown` and **block**, rather
than deciding that whatever checks happen to be green are the required ones. On this
repository that is not a hypothetical fallback — it is the normal path.

## Finding 2 — CI publishes check-runs, and the status API lies by omission

```
GET /commits/<sha>/check-runs → 5 runs, all github-actions, all success
GET /commits/<sha>/status     → {"state": "pending", "total_count": 0}
```

The combined-status endpoint reports **pending** for a commit whose CI finished
successfully forty minutes ago, because this repository publishes **check-runs** and
nothing publishes commit statuses. `state: "pending"` with zero statuses is the
API's way of saying *nobody has reported*, and it is indistinguishable from *the
checks have not started* to anything that reads only that field.

An adapter written against the status API would wait forever and never say why.

§18 asked for this to be settled from evidence rather than assumption, and the
evidence is unambiguous: **normalise on check-runs**, and treat an empty combined
status as *unused*, never as *pending*.

The five checks are `Go`, `Build (darwin/arm64)`, `Build (linux/arm64)`,
`Build (windows/amd64)`, `npm postinstall gate`.

## Finding 3 — squash is the convention, and it is confirmed by data

```
PR #162  head aa331fb…  merge_commit_sha 3024104…  merged
main is now 3024104…
```

The head SHA and the resulting target commit are **different objects**, and
`merge_commit_sha` is the one that landed. That is §33's relationship, observed
rather than assumed:

- Do **not** verify a squash by `target == candidate`. It never will be.
- Verify by: the PR is merged, its head **was** the candidate, and the target now
  contains `merge_commit_sha`.

The last five merged PRs all follow the branch-per-phase convention. Merge method is
recorded as project policy rather than hardcoded, per §30.

## Finding 4 — the remote is full of branches cux does not own

Thirteen remote branches, including `phase2/*`, `codex/*` and `docs/*` from earlier
phases, all still present because `deleteBranchOnMerge` is off.

So a name collision is not theoretical. §3 and §6: an integration branch that already
exists is a **stop**, not something to overwrite, unless cux can show it created it
and knows its expected SHA. And §40: cux deletes nothing it did not create.

---

## Decisions this audit settles

1. **A new `internal/remote` package**, behind narrow capabilities. GitHub does not
   enter `integrate`, `task`, `work` or any provider package (§53).
2. **`gh` CLI with structured JSON**, not the HTTP API. Authentication already works
   through it, the token never passes through cux, and §52 warns against building
   token management. Every call parses `--json`/`--jq` output — never prose.
3. **Check-runs, normalised.** Combined status is read only to notice it is unused.
4. **Required checks default to unknown, and unknown blocks.** On this repository
   that is the only honest answer available.
5. **Create-only push by default**, expected-old-SHA otherwise, and never to a
   protected target — enforced by cux because the remote will not.
6. **Squash verified by `merge_commit_sha`**, never by SHA equality.
7. **Read the remote ref back after pushing.** §8: an exit code is not evidence.

## What Phase 16 must not do

- **Trust the combined status API.** Finding 2.
- **Assume a protected branch will refuse a bad merge.** Finding 1 — nothing will.
- **Use `--admin`.** The viewer has it; that is exactly why it must not be an
  ordinary path (§31).
- **Touch a branch it did not create.** Finding 4.
