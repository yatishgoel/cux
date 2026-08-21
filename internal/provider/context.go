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
// # One boundary, named
//
// A provider enters the system at exactly one place — where cux decides
// what it is about to run — and travels from there. It is not re-derived,
// not defaulted downstream, and not inferred from the shape of the work.
//
// That matters because the alternative is not "a bit untidy". cux's swap
// transaction asks a provider's own verifier whether a credential write
// took effect, and Claude's says yes on evidence a runtime that caches
// auth at construction would produce identically. A provider value that
// could be silently supplied by whichever code path happened to need one
// is a provider value that can be wrong, and being wrong there is
// undetectable.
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
