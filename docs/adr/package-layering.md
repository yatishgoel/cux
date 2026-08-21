# Package layering for provider seams

**Status:** accepted, Phase 5
**Enforced by:** `internal/inventory/architecture_test.go` (ARCH-001..003)

## Context

Phase 4 introduced `internal/provider`, a package of neutral vocabulary
with no internal imports. Five packages below the orchestrators import
it — `paths`, `store`, `usage`, `signals`, `switcher`.

That makes it a leaf, and it has to stay one. Any import out of
`provider` into another internal package is an instant cycle with at
least one of its dependents. The `paths → provider` edge is the sharpest:
`paths` is imported by most of the tree, so `provider → paths` would
cycle with nearly all of it.

Phase 5 puts Claude behind capability seams. Investigation found four
cycles that are each one line of code away, and every one of them looks
reasonable at the moment somebody writes it:

1. **The runtime cycle.** `wrapper` needs a `Runtime`; the Claude
   adapter needs the process primitives `wrapper` owns. One line in
   `wrapper` constructing its own adapter closes it.
2. **The verifier-dispatch cycle.** `switcher.VerifierFor` hands out
   Claude's verifier. Moving that verifier to the adapter, while the
   table stays in `switcher`, closes it.
3. **The store-provenance cycle.** `store.Account.Ref` answers "which
   provider". Resolving that by asking an adapter closes it.
4. **A registry inside `provider`.** Not merely undesirable —
   unimplementable. It would turn the leaf into a root while five
   packages below still import it.

## Decision

```
provider          imports nothing internal, ever
providers/<id>    may import anything below the orchestrators,
                  but never an orchestrator
cmd/cux           the only package that may import both an adapter
                  and an orchestrator
```

Orchestrators are `wrapper`, `hooks`, `monitor`, and `switcher`: the
packages that decide *what* should happen. Adapters decide *how*, for one
provider.

Capability interfaces are defined **at their consumer**, not in
`provider`. Five of the seven Phase 5 capabilities have exactly one
consumer, which is where Go convention puts them anyway; the two with
several consumers are the ones worth arguing about, and that argument
belongs in the slice that introduces them rather than being pre-decided
here.

## Consequences

`wrapper` cannot construct its own Claude adapter. Something above both
has to wire them, and `cmd/cux` is that something. This is the cost of
the rule and it is deliberate: a supervisor that builds its own provider
is a supervisor with one provider.

Process and PTY primitives move out of `wrapper` into a package below it,
because both `wrapper` and the adapter need them and duplicating the
orphan-reaping logic — on the exact path that otherwise leaves stray
processes attached to a user's terminal — is worse than a package.

`store.Account.Ref` stays a pure function of stored bytes. It is the only
place an absent provider becomes Claude, and it must not learn to ask
anyone.

## Rejected

**A constructor registry in `provider`.** Cycle 4 above, and separately:
a provider that registers itself at init time is a provider whose absence
cannot be tested. A provider must be named in a switch by a human, which
makes an unregistered one a compile-visible omission rather than a
runtime surprise.

**Interfaces in `provider` for symmetry.** The package doc says it names
things rather than describing behavior, and the moment it holds an
interface whose signature mentions another package's type, it is no
longer a leaf. Where a shared contract genuinely has several consumers,
the shared thing can be a *type* — as `SwapOutcome` already is — without
being an interface.
