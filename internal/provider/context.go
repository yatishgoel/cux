package provider

import "fmt"

// Execution context.
//
// Everything cux does at runtime is done on behalf of exactly one
// provider, and until now nothing said which. The binary was resolved in
// one place and handed downward as a bare string; no code below that
// point could have told Claude from anything else, because there was
// nothing else.
//
// # Where a provider comes from
//
// A wrapper execution acquires its provider at one place — where cux
// decides what it is about to run — and carries it from there.
//
// That is not the same as "cux has one provider boundary", and the
// difference matters. Three other paths reach the swap transaction
// without ever seeing a Context: `cux switch`, `cux force-switch`, and
// `cux hook`, which runs as a separate process. Each derives its
// provider from the stored account instead, through store.Account.Ref.
// Those are the paths that perform the destructive credential write, and
// wiring an adapter here while leaving them on Ref is exactly the
// "correct logic applied to the wrong runtime" failure the verifier
// dispatch exists to prevent. They are named here so the next slice
// cannot mistake this for the whole map.
//
// A fourth site asserts Claude rather than receiving it: signals.ToEvent
// stamps provider.Claude on every neutral event it mints. It has no
// production caller yet, and the slice that gives it one has to take the
// provider from its context instead.
//
// What this type buys is that where a provider IS carried, it cannot be
// absent or invented. cux's swap transaction asks a provider's own
// verifier whether a credential write took effect, and Claude's says yes
// on evidence a runtime caching auth at construction would produce
// identically — so a provider value supplied by whichever code path
// happened to need one can be wrong, undetectably.
//
// # Why this is not a config struct
//
// One field. It is tempting to add the resolved binary, the working
// directory, a logger — cux has all of those to hand at the boundary.
// They are not provider identity, and a context that accumulates them
// becomes the thing every function takes and nothing can be reasoned
// about. If a later slice needs a second field, it can earn its place
// then.
type Context struct {
	// Provider is who this execution is for. The zero value is not a
	// provider and Valid rejects it.
	Provider ID
}

// NewContext builds a context, failing closed.
//
// There is deliberately no constructor that defaults. A caller that does
// not know its provider has a bug, not a default.
func NewContext(id ID) (Context, error) {
	c := Context{Provider: id}
	if err := c.Valid(); err != nil {
		return Context{}, err
	}
	return c, nil
}

// Valid reports why the context cannot be used, or nil.
func (c Context) Valid() error {
	if !c.Provider.Known() {
		if c.Provider == Unknown {
			return fmt.Errorf("execution context: no provider")
		}
		return fmt.Errorf("execution context: unknown provider %q", string(c.Provider))
	}
	return nil
}

func (c Context) String() string { return "execution:" + c.Provider.String() }
