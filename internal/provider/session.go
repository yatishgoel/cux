package provider

import "fmt"

// SessionRef names one session on one provider.
//
// Providers mint session identifiers independently, so a raw id means
// nothing on its own: Claude session "abc" and a Codex thread "abc" are
// unrelated, and nothing prevents the strings from colliding. Provider
// plus native id is globally meaningful inside cux; the native id alone
// is not.
//
// This is a primitive, not session management. Nothing here starts,
// resumes, lists, or tracks a session. It exists now because the types
// that will eventually need to refer to sessions across providers — a
// session registry that spans both, a handoff, an attach — cannot be
// added later to a vocabulary that recorded bare strings without
// revisiting every stored id to ask which provider it came from.
type SessionRef struct {
	Provider ID

	// ID is the provider's own session identifier, verbatim. Claude
	// calls it a session id, Codex calls it a thread id; cux does not
	// reinterpret either.
	ID string
}

// Valid reports why the ref cannot be used, or nil.
func (r SessionRef) Valid() error {
	if !r.Provider.Known() {
		if r.Provider == Unknown {
			return fmt.Errorf("session ref: no provider")
		}
		return fmt.Errorf("session ref: unknown provider %q", string(r.Provider))
	}
	if r.ID == "" {
		return fmt.Errorf("session ref: %s session has no id", r.Provider)
	}
	return nil
}

// Key returns the deterministic identity key for this session.
func (r SessionRef) Key() (SessionKey, error) {
	if err := r.Valid(); err != nil {
		return "", err
	}
	return SessionKey(encodeKey(r.Provider, kindSession, r.ID)), nil
}

// SessionKey is a provider-qualified session identity.
type SessionKey string

func (k SessionKey) String() string { return string(k) }

func (r SessionRef) String() string {
	if r.ID == "" {
		return fmt.Sprintf("%s:<no session>", r.Provider)
	}
	return fmt.Sprintf("%s:%s", r.Provider, r.ID)
}
