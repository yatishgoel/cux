// Package codexruntime owns Codex app-server processes and the
// resources that go with them.
//
// # Two transports, and why neither is "the" one
//
// Codex offers both, and Phase 8A established they are not
// interchangeable:
//
//	stdio  newline-delimited JSON. Process lifetime and connection
//	       lifetime are COUPLED -- stdin EOF terminates the server --
//	       so ownership is trivial and there is no socket to secure or
//	       clean up. One client, ever.
//
//	unix   WebSocket. The server outlives any single connection, which
//	       is what multi-client attachment needs, at the cost of a
//	       socket to place, secure, and clean up.
//
// Choosing one here would decide 8G's multi-client question before it
// has been asked, so the runtime carries the transport as a field and
// the caller decides. That is also why Stop is defined in terms of
// OWNERSHIP rather than in terms of closing a stream: closing a stream
// is how you stop a stdio server and is emphatically not how you stop a
// socket one.
//
// # Not Claude's shape
//
// Claude's runtime is one PTY child that ends when Wait returns. A
// Codex app-server may outlive its client, serve several clients, and
// hold threads that belong to none of them. Forcing it into the Claude
// shape would make 8G impossible and would make Stop mean "disconnect",
// which for a socket server it does not.
package codexruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Ownership says what cux is allowed to do to a server.
//
// A type rather than a bool because the dangerous operation --
// terminating a process and unlinking a socket -- must be impossible to
// reach by accident for a server cux did not start. Killing somebody
// else's app-server takes their threads with it.
type Ownership int

const (
	// Unknown is the zero value, and it is deliberately the most
	// restrictive: a runtime whose ownership nobody set may not be
	// stopped. The failure of forgetting has to be the safe one.
	Unknown Ownership = iota
	// CuxOwned means cux started this process and may stop it.
	CuxOwned
	// External means somebody else started it -- a TUI, an IDE, a
	// daemon. cux may connect and must never terminate it or remove its
	// socket.
	External
)

func (o Ownership) String() string {
	switch o {
	case CuxOwned:
		return "cux-owned"
	case External:
		return "external"
	}
	return "unknown"
}

// MayStop reports whether cux may terminate this server and remove its
// resources.
func (o Ownership) MayStop() bool { return o == CuxOwned }

// HomeKind says what a CODEX_HOME is, and therefore what may be done
// with it.
//
// Never inferred from the path's shape: a directory that looks like a
// managed home is not one, and a caller that guessed wrong would be
// guessing about a credential.
type HomeKind int

const (
	// UnknownHome is the zero value, and it is deliberately the most
	// restrictive.
	//
	// The first version made FixtureHome the zero value — the one kind
	// that MAY authenticate — so a Config with the field omitted
	// compiled, ran, and produced a client permitted to send turn/start
	// against a real rotating refresh token. Struct-literal omission is
	// silent in Go and invisible in review.
	//
	// That was exactly backwards from Ownership thirty lines above,
	// which gets it right: "the failure of forgetting has to be the
	// safe one". Review caught the inconsistency in one package.
	UnknownHome HomeKind = iota
	// FixtureHome holds no real credential. Everything is permitted.
	FixtureHome
	// ManagedHome is a cux-managed slot holding a COPY of a rotating
	// refresh token -- a HELD slot. app-server may start and
	// non-authenticating operations may run; an authenticated turn may
	// not, and not because custody is undefined but because it is
	// defined and belongs to somebody else: the native ~/.codex owns
	// that token, and Codex writes a rotation into whichever home
	// refreshes first.
	ManagedHome
	// ActiveSlotHome is a slot Codex itself logged into, in this home.
	//
	// Phase 9 established from the 0.146.0 source that a login writes
	// an independently issued grant into the CODEX_HOME it was given,
	// and that the process refreshes and rewrites only that home. So
	// Codex owns this credential's lifecycle and cux owns the
	// directory; authenticated work is permitted.
	//
	// A caller cannot simply assert this kind: Start requires the slot
	// number too and checks the store's own record says Active. See
	// bindActiveSlot.
	ActiveSlotHome
	// NativeHome is the user's own ~/.codex. A discovery oracle for
	// operations proven not to authenticate, and never cux's production
	// runtime.
	NativeHome
)

func (k HomeKind) String() string {
	switch k {
	case FixtureHome:
		return "fixture"
	case ManagedHome:
		return "managed"
	case ActiveSlotHome:
		return "active slot"
	case NativeHome:
		return "native"
	}
	return "unstated"
}

// MayAuthenticate reports whether requests that act on the account's
// behalf are permitted from this home.
//
// It is CONSULTED, and that is a correction. The first version returned
// false for every kind and was referenced nowhere but its own test —
// review pointed out that an unconsulted gate is worse than no gate,
// because it reads as protection it does not provide. Start now passes
// this into the client, which refuses turn/start, thread/resume and the
// rest when it is false.
//
// A fixture home may: it holds no real credential, so nothing can be
// spent, and 8E's resume mechanics have to be exercisable against a
// fake server. An ACTIVE slot home may, and that is Phase 9's change:
// Codex issued the grant into that home and rewrites only that home, so
// there is no second holder to lose a race with.
//
// A managed (held) home may NOT — it holds a COPY, and the native
// ~/.codex owns what it copied. Nor may the native home, which is a
// discovery oracle and not cux's runtime. Nor may an UNSTATED one,
// which is the zero value.
//
// Still a whitelist, still stated positively: a kind added later does
// not authenticate until somebody adds it here on purpose.
func (k HomeKind) MayAuthenticate() bool {
	return k == FixtureHome || k == ActiveSlotHome
}

// ErrNotOurs means cux was asked to stop a server it does not own.
var ErrNotOurs = errors.New("codexruntime: cux did not start this app-server and will not stop it")

// ErrSocketPathTooLong means the chosen socket path will not fit in a
// unix address.
var ErrSocketPathTooLong = errors.New("codexruntime: the socket path is too long for a unix address")

// sunMax is the conservative budget for a full unix socket path.
//
// macOS sockaddr_un.sun_path is 104 bytes including the terminator, and
// Phase 8A hit the limit for real: the default Codex placement inside a
// cux managed home is 120 characters and died with "path must be
// shorter than SUN_LEN".
//
// 92 rather than 103 because a budget with no margin is one rename away
// from being wrong, and because the failure is a runtime that cannot
// start rather than a test that goes red.
const sunMax = 92

// SocketPath returns where a cux-owned app-server should listen.
//
// NOT under CODEX_HOME. Codex's own default is
// $CODEX_HOME/app-server-control/app-server-control.sock, which for a
// managed home is 120 characters against a 104-byte limit -- so the
// default placement is unusable for exactly the homes cux manages, and
// cux must pass its own path.
//
// The runtime id keeps two servers apart, and the directory is the
// caller's to create at 0700.
func SocketPath(runtimeRoot, id string) (string, error) {
	p := filepath.Join(runtimeRoot, id, "s.sock")
	if len(p) > sunMax {
		return "", fmt.Errorf("%w: %d bytes, budget %d: %s", ErrSocketPathTooLong, len(p), sunMax, p)
	}
	return p, nil
}

// FitsSocketBudget reports whether a full socket path is short enough.
func FitsSocketBudget(p string) bool { return len(p) <= sunMax }

// SocketBudget is the conservative maximum, exported so a test can
// assert against it rather than restating the number.
func SocketBudget() int { return sunMax }

// secureDir creates a directory only this user can enter.
//
// Refuses a symlink rather than following it: a socket directory an
// attacker can redirect is one where they choose who cux talks to.
func secureDir(root, p string) error {
	// A symlink AT the path is refused outright: cux is about to create
	// this directory, so one already there pointing elsewhere is not
	// something to follow.
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("codexruntime: %s is a symlink and will not be used for a socket", p)
	}
	if err := os.MkdirAll(p, 0o700); err != nil {
		return fmt.Errorf("codexruntime: cannot create %s: %w", p, err)
	}
	// And the whole path must resolve inside the root cux controls,
	// which is what catches a redirected PARENT. The first version
	// checked only the final element, so a symlinked parent redirected
	// the socket directory silently — review demonstrated it. Checking
	// AFTER creating also closes the window where a link planted
	// between the check and the chmod made os.Chmod follow it.
	if err := containedIn(root, p); err != nil {
		return err
	}
	return tightenDir(p)
}

// containedIn refuses a directory that does not resolve inside root.
//
// NOT a blanket ban on symlinks, which was the first attempt and was
// wrong: /var is itself a symlink to /private/var on macOS, so refusing
// every symlinked component rejects every legitimate temporary path on
// the platform. The property that actually matters is CONTAINMENT — the
// directory cux is about to put a socket in resolves inside the root
// cux controls — which is the same rule codexstore uses for managed
// homes.
//
// A redirected parent is caught by this: the link resolves somewhere
// else, and somewhere else is not under the root.
func containedIn(root, dir string) error {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("codexruntime: cannot resolve the runtime root: %w", err)
	}
	dirReal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("codexruntime: cannot resolve %s: %w", dir, err)
	}
	rel, err := filepath.Rel(rootReal, dirReal)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("codexruntime: %s resolves outside the runtime root and will not be used for a socket", dir)
	}
	return nil
}

// describeHome is used in diagnostics. It names the KIND, never the
// path: a managed home's path contains an email address.
func describeHome(k HomeKind, home string) string {
	// Only an EXPLICIT fixture gets its path named. An unstated kind is
	// treated like a real one: review pointed out that a managed home
	// defaulted to the zero value would otherwise leak its basename,
	// which contains an email address, into every start error.
	if k == FixtureHome {
		return "fixture home " + filepath.Base(strings.TrimSuffix(home, string(filepath.Separator)))
	}
	return k.String() + " home"
}
