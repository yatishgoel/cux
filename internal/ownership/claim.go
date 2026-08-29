package ownership

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unicode"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/provider"
)

// hostname is a seam: tests need two "machines" without two machines.
var hostname = func() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown-host"
	}
	return h
}

// stillHeld reports whether the root named by a claim still records the
// account, and is what turns a crashed capture into a reclaimable slot
// rather than a permanent lock-out.
//
// Injected rather than imported, because the only thing that can answer
// it is the provider's own store -- and a store package importing this
// one while this one imported the store is a cycle. The consumer wires
// it; see codexcapture.
//
// It must FAIL CLOSED. "I could not read that root" is not "nobody owns
// it": a root on an unmounted volume or behind different permissions is
// still an owner, and treating unreadable as free is how the second
// writer gets created by a missing mount.
type StillHeld func(c Claim) (bool, error)

// Conflicts is conflicts, exported for the one consumer that has to ask
// the same question about a store record.
func Conflicts(a, b Claim) bool { return conflicts(a, b) }

// Session is the ownership domain, held across a multi-step operation.
//
// The lock has to span the WHOLE capture, not just the reservation, and
// that is the fix for the sharpest defect independent review found.
//
// Reserve used to take the domain lock, write, and drop it; the capture
// then ran copy -> verify -> store write while holding only its own
// root's provider lock. But staleness is decided by reading the owning
// root's accounts.json, and that file does not exist until the very end
// of the capture -- while the directory around it already does. So for
// the entire duration of root A's capture, root B judged A's live claim
// STALE and took it. Review reproduced six roots each writing a
// byte-identical refresh token with one claim in the registry: five
// managed credentials that nothing owned, which is precisely the state
// this package exists to make unreachable.
//
// "Reserved but not yet stored" is not a state a store file can
// express, so it is expressed by holding the lock instead.
//
// LOCK ORDER IS ALWAYS DOMAIN THEN PROVIDER. Capture takes the domain
// lock and then codexstore's; removal must do the same, or a capture in
// one root and a removal in another deadlock on each other.
type Session struct {
	r *registry
}

// WithDomain runs fn holding the domain lock for its whole duration.
func WithDomain(fn func(*Session) error) error {
	err := withRegistry(func(r *registry) error {
		if err := fn(&Session{r: r}); err != nil {
			return err
		}
		// Every mutation flushes itself while the lock is still held —
		// see Session.save — so there is nothing left for withRegistry
		// to write, and a session that only read must not rewrite the
		// file at all.
		return errNoWrite
	})
	if err != nil && err == errNoWrite { //nolint:errorlint
		return nil
	}
	return err
}

// save writes the registry while the lock is still held.
//
// Reserve flushes immediately rather than at the end of the session,
// because the claim has to be durable BEFORE the credential is copied.
// A crash between the two must leave a claim with no credential, never
// a credential with no claim.
func (s *Session) save() error {
	dir, _, err := Domain()
	if err != nil {
		return err
	}
	s.r.Version = registryVersion
	b, err := json.MarshalIndent(s.r, "", "  ")
	if err != nil {
		return fmt.Errorf("ownership: marshal: %w", err)
	}
	return atomicfile.Write(filepath.Join(dir, registryFileName), b, 0o600)
}

// Reserve records this root as the owner of an account, or refuses.
//
// EVERY conflicting claim is considered, not just the first.
//
// That is the second defect review found, and it follows from
// conflicts() being deliberately non-transitive: an empty workspace is
// a wildcard, so (X,"") conflicts with both (X,"ws1") and (X,"ws2")
// while those two do not conflict with each other. Acting on the first
// match and returning therefore replaced one claim while leaving a
// second, live conflict in place -- granting a wildcard claim alongside
// a foreign owner, two roots on one refresh lifecycle. It also left the
// registry recording one account twice, which load() then refuses, so
// the domain was bricked for every account in it including the escape
// hatch.
func (s *Session) Reserve(c Claim, held StillHeld) error {
	if err := c.valid(); err != nil {
		return err
	}
	c.Host = hostname()
	c.ClaimedAt = time.Now().UTC()

	// One pass to find every conflict and judge it. Nothing is mutated
	// until all of them have been.
	var replace []int
	for i, existing := range s.r.Claims {
		if !conflicts(existing, c) {
			continue
		}
		if sameRoot(existing.Root, c.Root) {
			// Ours already, possibly from a run that crashed after
			// reserving. Not a second owner.
			replace = append(replace, i)
			continue
		}
		ok, err := stale(existing, held)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s holds %s (slot %d, host %s, since %s)",
				ErrOwnedElsewhere, existing.Root, describe(existing),
				existing.Slot, existing.Host, existing.ClaimedAt.Format(time.RFC3339))
		}
		replace = append(replace, i)
	}

	kept := make([]Claim, 0, len(s.r.Claims))
	drop := map[int]bool{}
	for _, i := range replace {
		drop[i] = true
	}
	for i, existing := range s.r.Claims {
		if !drop[i] {
			kept = append(kept, existing)
		}
	}
	s.r.Claims = append(kept, c)
	return s.save()
}

// Release gives up ownership.
//
// Called AFTER the managed credential is gone, which is the mirror of
// Reserve's ordering. Releasing first would leave a window in which the
// credential is still on disk and another root is free to claim it --
// two copies, two claims-in-waiting, one lifecycle.
//
// It removes THIS root's claim, and only falls back to a conflicting
// one when that claim's root no longer exists and no claim of our own
// is present. Review found the first-match version deleting a DIFFERENT
// root's claim -- possible because the wildcard rule means a
// conflicting claim need not be the caller's -- and leaving the
// caller's own behind as a phantom owner.
func (s *Session) Release(c Claim) error {
	if err := c.valid(); err != nil {
		return err
	}
	mine, orphan := -1, -1
	for i, existing := range s.r.Claims {
		if !conflicts(existing, c) {
			continue
		}
		if sameRoot(existing.Root, c.Root) {
			mine = i
			break
		}
		if !rootExists(existing.Root) && orphan < 0 {
			// A claim whose root is gone is nobody's to defend. This is
			// what lets a MOVED root release its own claim: the path it
			// recorded no longer exists, so nothing can match it by
			// identity.
			orphan = i
		}
	}
	i := mine
	if i < 0 {
		i = orphan
	}
	if i < 0 {
		// Either nothing conflicts -- removal has to be repeatable, so
		// that is not an error -- or every conflicting claim belongs to
		// a root that is still there.
		for _, existing := range s.r.Claims {
			if conflicts(existing, c) {
				return fmt.Errorf("%w: it is held by %s, not by this root",
					ErrOwnedElsewhere, existing.Root)
			}
		}
		return nil
	}
	s.r.Claims = append(s.r.Claims[:i], s.r.Claims[i+1:]...)
	return s.save()
}

// Holder returns every claim conflicting with one account.
func (s *Session) Holder(c Claim) []Claim {
	var out []Claim
	for _, existing := range s.r.Claims {
		if conflicts(existing, c) {
			out = append(out, existing)
		}
	}
	return out
}

// Reserve, Release and Holder for callers that need one step only.
//
// Capture does NOT use these: it needs the lock held across the whole
// operation, which is what WithDomain is for.
func Reserve(c Claim, held StillHeld) error {
	return WithDomain(func(s *Session) error { return s.Reserve(c, held) })
}

// Release gives up ownership in a single step.
func Release(c Claim) error {
	return WithDomain(func(s *Session) error { return s.Release(c) })
}

// Holder returns the claim on an account, if there is one.
func Holder(c Claim) (Claim, bool, error) {
	var got Claim
	var found bool
	err := WithDomain(func(s *Session) error {
		if all := s.Holder(c); len(all) > 0 {
			got, found = all[0], true
		}
		return nil
	})
	if err != nil {
		return Claim{}, false, err
	}
	return got, found, nil
}

// List returns every claim in the domain.
func List() ([]Claim, error) {
	var out []Claim
	err := WithDomain(func(s *Session) error {
		out = append(out, s.r.Claims...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ForceRelease removes a claim regardless of which root holds it.
//
// The escape hatch, and it exists because everything else here refuses
// when it cannot prove something. An owner cux cannot read is an owner,
// not an absence -- otherwise an unmounted volume silently frees
// somebody else's credential -- and the cost of that choice is that a
// user CAN reach a claim nothing will clear.
//
// It loads LENIENTLY, which the strict path cannot. Review pointed out
// that every ErrRegistryUnreadable fails before the callback runs, so
// the one repair tool did not cover the states cux could reach: a
// registry recording one account twice was refused by load(), which
// bricked the domain for every account in it including this. Reserve no
// longer produces such a registry, but a hand edit, a synced home or an
// older build still can, and a repair tool that cannot open a damaged
// file is not a repair tool.
//
// Claims it cannot validate are DROPPED rather than kept, and the count
// is reported, because a claim cux cannot parse is one it can never
// honour either.
func ForceRelease(c Claim) (Claim, bool, int, error) {
	dir, _, err := Domain()
	if err != nil {
		return Claim{}, false, 0, err
	}
	if err := prepareDomain(dir); err != nil {
		return Claim{}, false, 0, err
	}
	lk, err := lockfile.Acquire(filepath.Join(dir, lockFileName), lockTimeout)
	if err != nil {
		return Claim{}, false, 0, fmt.Errorf("ownership: %w", err)
	}
	defer lk.Unlock() //nolint:errcheck

	r, dropped, err := loadLenient(dir)
	if err != nil {
		return Claim{}, false, 0, err
	}
	var removed Claim
	var found bool
	kept := make([]Claim, 0, len(r.Claims))
	for _, existing := range r.Claims {
		if !found && conflicts(existing, c) {
			removed, found = existing, true
			continue
		}
		kept = append(kept, existing)
	}
	r.Claims = kept
	r.Version = registryVersion
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return Claim{}, false, 0, fmt.Errorf("ownership: marshal: %w", err)
	}
	if err := atomicfile.Write(filepath.Join(dir, registryFileName), b, 0o600); err != nil {
		return Claim{}, false, 0, err
	}
	return removed, found, dropped, nil
}

// errNoWrite tells withRegistry the callback only read.
var errNoWrite = fmt.Errorf("ownership: read-only")

func (c Claim) valid() error {
	if !c.Provider.Known() {
		return fmt.Errorf("ownership: a claim needs a known provider, got %q", c.Provider)
	}
	if normalise(c.AccountID) == "" {
		return fmt.Errorf("ownership: a claim needs an account id")
	}
	if c.Root == "" || !filepath.IsAbs(c.Root) {
		return fmt.Errorf("ownership: a claim needs an absolute root, got %q", c.Root)
	}
	// Control characters, the way codexstore.Slot.Validate rejects them.
	//
	// The registry is a plain JSON file in the passwd home: the same
	// trust level as accounts.json, which the CLI's own sanitiser calls
	// "the declared hostile input". Review forged a fake "Copied ..."
	// success line inside a refusal message using a newline and an
	// escape sequence in a claim's host. Refusing them here is the half
	// that stops such a claim being READ back at all.
	for _, f := range []string{c.AccountID, c.WorkspaceID, c.Root, c.Host} {
		for _, r := range f {
			if unicode.IsControl(r) {
				return fmt.Errorf("ownership: a claim field holds a control character")
			}
		}
	}
	return nil
}

func describe(c Claim) string {
	if c.WorkspaceID == "" {
		return string(c.Provider) + " account " + c.AccountID
	}
	return string(c.Provider) + " account " + c.AccountID + " in workspace " + c.WorkspaceID
}

// rootExists reports whether a recorded root is still on this machine.
//
// Lstat, so a dangling symlink counts as absent rather than as an owner
// cux cannot read.
func rootExists(root string) bool {
	_, err := os.Lstat(root)
	return err == nil
}

// sameRoot compares two backup roots the way the filesystem would.
func sameRoot(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

// stale reports whether a claim's owner has gone away.
//
// Fail closed on every uncertainty. An unreadable root is an owner, not
// an absence -- the alternative is that unplugging a volume silently
// frees somebody else's credential.
func stale(c Claim, held StillHeld) (bool, error) {
	if held == nil {
		return false, nil
	}
	if !rootExists(c.Root) {
		// The owning root is gone. That is the strongest evidence there
		// is that nobody holds this — stronger than an empty store —
		// and it does not depend on the host, because a root path that
		// does not exist here names nothing here.
		//
		// Review found the previous ordering terminal: a renamed host,
		// a DHCP hostname change, or a container (fresh random hostname
		// every run) made a claim permanently unreclaimable even with
		// its root demonstrably gone.
		return true, nil
	}
	if c.Host != "" && c.Host != hostname() {
		// A claim that arrived inside a synced home directory, whose
		// root still exists here. The path means something else on this
		// machine, so this machine cannot judge it.
		return false, nil
	}
	ok, err := held(c)
	if err != nil {
		return false, nil
	}
	return !ok, nil
}

// prepareDomain creates and tightens the domain directory.
func prepareDomain(dir string) error {
	// 0700: the registry names accounts and root paths. It holds no
	// credential, and it is still nobody else's business.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("ownership: cannot create the ownership domain: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("ownership: cannot secure the ownership domain: %w", err)
	}
	// A lock file left loose by an earlier version is tightened too.
	lockPath := filepath.Join(dir, lockFileName)
	if fi, err := os.Stat(lockPath); err == nil && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(lockPath, 0o600)
	}
	return nil
}

// loadLenient opens a registry the strict path would refuse, dropping
// what it cannot use. Only ForceRelease may use it.
func loadLenient(dir string) (*registry, int, error) {
	r, err := load(dir)
	if err == nil {
		return r, 0, nil
	}
	path := filepath.Join(dir, registryFileName)
	fi, statErr := os.Lstat(path)
	if os.IsNotExist(statErr) {
		return &registry{Version: registryVersion}, 0, nil
	}
	// A symlink, a directory, or an oversized file is not something to
	// repair in place: rewriting through it would write wherever it
	// points. Those stay refused.
	if statErr != nil || !fi.Mode().IsRegular() || fi.Size() > maxRegistry {
		return nil, 0, err
	}
	b, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, 0, err
	}
	var raw registry
	if json.Unmarshal(b, &raw) != nil {
		// Unparseable. There is nothing to selectively repair.
		return nil, 0, err
	}
	kept := make([]Claim, 0, len(raw.Claims))
	dropped := 0
	for _, c := range raw.Claims {
		if c.valid() != nil {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	return &registry{Version: registryVersion, Claims: kept}, dropped, nil
}

// withRegistry runs change under the domain lock, saving only if it
// asks to.
func withRegistry(change func(*registry) error) error {
	dir, _, err := Domain()
	if err != nil {
		return err
	}
	if err := prepareDomain(dir); err != nil {
		return err
	}
	lk, err := lockfile.Acquire(filepath.Join(dir, lockFileName), lockTimeout)
	if err != nil {
		return fmt.Errorf("ownership: %w", err)
	}
	defer lk.Unlock() //nolint:errcheck

	r, err := load(dir)
	if err != nil {
		return err
	}
	if err := change(r); err != nil {
		if err == errNoWrite { //nolint:errorlint
			return errNoWrite
		}
		return err
	}
	r.Version = registryVersion
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("ownership: marshal: %w", err)
	}
	return atomicfile.Write(filepath.Join(dir, registryFileName), b, 0o600)
}

// load reads the registry, refusing anything it cannot trust.
func load(dir string) (*registry, error) {
	path := filepath.Join(dir, registryFileName)

	// Lstat, not Stat. A symlinked registry is a claim store somebody
	// else controls: reads answer from wherever it points and writes go
	// there too, so a planted link both hides existing owners and
	// redirects new claims.
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return &registry{Version: registryVersion}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRegistryUnreadable, err)
	}
	// A MESSAGE, not a second guard, and saying so is the point: the
	// regular-file check below already refuses every symlink, because a
	// symlink's Lstat mode is not regular. Sabotage confirmed the suite
	// stays green with this removed. It stays because "it is a symlink"
	// tells a user what to look for and "not a regular file" does not.
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: it is a symlink", ErrRegistryUnreadable)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: it is not a regular file", ErrRegistryUnreadable)
	}

	// Bounded, the way codex.maxAuthFile bounds the credential read.
	// The registry is a plain file in the passwd home and an unbounded
	// read of an adjacent file is treated as a defect elsewhere in this
	// repo; a claim is ~200 bytes, so this is thousands of accounts.
	if fi.Size() > maxRegistry {
		return nil, fmt.Errorf("%w: it is larger than the %d bytes cux will read", ErrRegistryUnreadable, maxRegistry)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRegistryUnreadable, err)
	}
	var r registry
	if err := json.Unmarshal(b, &r); err != nil {
		// The contents are not echoed: they name accounts.
		return nil, fmt.Errorf("%w: it is not valid JSON", ErrRegistryUnreadable)
	}
	if r.Version != registryVersion {
		return nil, fmt.Errorf("%w: it is version %d and this cux understands %d",
			ErrRegistryUnreadable, r.Version, registryVersion)
	}
	for i, c := range r.Claims {
		if err := c.valid(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrRegistryUnreadable, err)
		}
		// Pairwise, not by key: "same account" is not an equivalence
		// relation once an empty workspace is a wildcard, so a map
		// cannot express it. Two owners already recorded for one
		// account is the state this file exists to prevent — refuse
		// rather than pick one.
		for _, other := range r.Claims[i+1:] {
			if conflicts(c, other) {
				return nil, fmt.Errorf("%w: it records %s twice", ErrRegistryUnreadable, describe(c))
			}
		}
	}
	return &r, nil
}

// ClaimFor builds a claim from an account reference.
func ClaimFor(ref provider.AccountRef, root string, slot int) Claim {
	return Claim{
		Provider:    ref.Provider,
		AccountID:   ref.AccountID,
		WorkspaceID: ref.WorkspaceID,
		Root:        root,
		Slot:        slot,
	}
}
