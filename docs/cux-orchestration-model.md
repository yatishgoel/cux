# The cux orchestration model

Phase 12. What cux owns, what each provider owns, and the words that keep the
two apart.

## The rule

**Unification is not false parity.**

A Claude session and a Codex thread are different things. Claude swaps a
credential under a running session; Codex runs a separate app-server per
isolated home. cux does not have a type that pretends these are the same
operation, and it does not have a column that prints them in one place as
though they were.

What cux unifies is the layer *above*: which workspace, which objective, which
provider is serving it now, and how it got there.

## The layers

```
WORKSPACE          git-verified identity: remote + worktree, or a canonical path
  └─ WORK          a cux-owned objective, and its lineage
       └─ TRANSITION  how one native session gave way to the next
            └─ NATIVE SESSION   the provider's own, with the provider's semantics
                 └─ ACCOUNT      who pays
                      └─ RUNTIME live state, where the provider reports it
```

cux owns the top three. The bottom three are the provider's, and cux holds
*references* to them — never copies of their contents.

## Vocabulary, fixed

| Word | Means | Does **not** mean |
|---|---|---|
| **Session** | a provider-native execution history | anything cux invented |
| **Work** | a cux-owned objective and its lineage | a conversation |
| **Continue** | the *same* native session | anything that starts a new one |
| **Switch account** | same provider, different account, session carried | available for Codex — see below |
| **Handoff** | a **new** native session, given a structured summary | resume |
| **Switch provider** | a handoff across providers | resume |

`work.Kind.ContinuesNativeSession()` answers the question a user is actually
asking — *does the model still know what we said?* — in one place, so no caller
has to infer it from a name. It is **false for every handoff.**

Saying "resumed on account B" when cux in fact started a fresh session and
pasted a summary in is not a wording preference. A user who believes it will not
repeat context they think is already there.

## The three continuity cases

| | Same provider | Same account | Native continuity | cux calls it |
|---|---|---|---|---|
| **A** | yes | yes | yes | `ContinueNative` |
| **B** | yes | no | Claude: yes. **Codex: unproven** | `SwitchAccount` / `Handoff` |
| **C** | no | — | never | `Handoff` |

**Case B differs by provider, and cux does not average them.** Claude's
credential swap carries a session; Phase 11 left Codex cross-account continuity
unproven and #19 unrun, so a Codex work item with a live thread is **pinned**
and nothing may move it on quota grounds.

## Workspace identity

Built from what git can verify, because a path is not an identity:

- the **remote**, normalised, so a repository keeps its identity when it moves
  and two spellings of one URL agree (userinfo stripped — remote URLs sometimes
  carry a token);
- the **worktree**, so two worktrees of one repository are two workspaces: they
  are two places work happens, and merging them attributes one's sessions to the
  other;
- a canonical **path** where there is no git — weaker, and `Git: false` says so
  rather than letting a caller assume.

## What cux stores

A work record is an **index, not a document**: identifiers, one bounded line of
objective a human typed, timestamps, and a bounded lineage. No prompts, no model
output, no tool results.

Phase 13 is where durable project knowledge might live. This is orchestration
identity, and keeping it small is what stops it becoming a transcript store by
accident.

## The handoff envelope

Two halves with different epistemic status, never merged:

- **Verified** — captured by cux from the machine. Branch, HEAD, dirty state,
  changed file **paths**. `Capture` is the only thing that produces one, so a
  receiver's guarantee is not "somebody said this was verified".
- **Asserted** — objective, decisions, negative knowledge, open questions, next
  actions. Written by a model or a human, redacted by cux, and labelled as
  unverified in every rendering.

Bounded, because without limits the objective becomes a design document.
Redacted on the asserted half only, anchored on structural markers rather than
entropy — a scanner that flags commit hashes gets turned off, and then nothing
is scanned. Identified by a content hash, so an envelope mutated after approval
does not match the approval.

**No credential ever travels in one.** The destination chooses its own account,
normally.

## What Phase 12 deliberately does not do

- **No automatic cross-provider fallback.** Claude running out does not silently
  start Codex. cux may say `HandoffSuggested`; a person decides.
- **No automatic movement of an existing Codex thread**, for the reason in case
  B.
- **No shared memory.** Lineage records that three sessions served one
  objective. It does not claim they are one conversation, and it does not keep
  what they said.

---

# The first live cross-provider handoff

Run on 2026-08-31, with explicit approval, against a synthetic workspace so that
nothing about any real project crossed a vendor boundary.

## What was sent

A throwaway git repository was created for the test, so the machine-captured
half is genuinely captured — a real branch, a real HEAD, a real changed path —
while describing nothing that exists.

```
handoff env-1195653619584bd7 (work synthetic-work-1)

VERIFIED by cux, from the machine:
  workspace   001
  branch      handoff-demo
  head        8b4d69fd6d87…
  dirty       true (1 changed file(s), paths only)
  from        claude session synthetic-so…

ASSERTED by the source, and not verified:
  objective   Prove that a cux handoff envelope can carry an objective across providers.
  decisions   …
  not working Native cross-account Codex thread continuity is unproven, so this
              is a handoff and not a resume.
  next        Reply with the objective and this next action, and create no files.
```

Zero redactions, and the content hash matched at build and again immediately
before the turn was sent.

## What happened

The destination — a cux-owned Codex app-server on an active slot — took the
envelope as its opening context and completed one turn:

```
thread/started → turn/started → item/started → agentMessage deltas
→ item/completed → account/rateLimits/updated → turn/completed status=completed
```

It reflected the objective back, and it created no files.

## What was verified afterwards

| | before | after |
|---|---|---|
| native `~/.codex/auth.json` | `0be7a799…` | `0be7a799…` |
| slot 1 `auth.json` | `d83eed6f…` | `d83eed6f…` |
| native credential authenticates | yes | **yes** |
| slot credential authenticates | yes | **yes** |
| `account/chatgptAuthTokens/refresh` requested | — | **never** |

## What it proves, and what it does not

**Proved:** the envelope can be built from machine-captured facts, previewed,
bound to its content hash, sent to a different vendor's runtime, and understood
there. The transition was recorded as a `Handoff`, and
`ContinuesNativeSession()` on it is **false**.

**Not proved, and not claimed:** that the destination *continued* anything. It
did not. It received a summary of a session it has never seen and never will,
which is the entire distinction this phase exists to keep. Calling it a resume
would be exactly the lie the vocabulary was fixed to prevent.
