// Package codexstore is the durable record of the Codex accounts cux
// manages.
//
// # Custody metadata, never credentials
//
// A slot says WHERE a credential lives and WHOSE it is. It never
// contains one. No access token, no refresh token, no id token, nothing
// derived from any of them. Phase 6 established that discipline for
// reading Codex; this is the first place cux writes something about a
// Codex account, and the rule does not relax.
//
// # Why not store.State
//
// state.json is rewritten wholesale from a shadow struct on every save,
// is read by every released cux build, and holds Claude's slot
// allocation and the project-to-directory map. Adding a provider field
// there is a migration with a blast radius, and none of it is what
// Phase 7 needs.
//
// This lives under the namespace Phase 4 designed and #58 finally
// creates:
//
//	$BACKUP_ROOT/providers/codex/accounts.json
//
// No released build looks there. Claude's state is untouched. The two
// stores cannot corrupt each other because neither knows the other
// exists.
//
// # Custody is not a boolean
//
// "Added=true" collapses four separate facts, and the difference between
// them is the difference between a slot that works and a slot that logs
// the user out. They are modelled apart — see Custody.
package codexstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providerlock"
)

// storeVersion is the on-disk format. A reader that meets a version it
// does not know refuses rather than guessing: this file points at
// credential material, and a misread pointer is a deletion in the wrong
// directory.
const storeVersion = 1

const storeFileName = "accounts.json"

// ErrSlotMissing means no managed slot matches.
var ErrSlotMissing = errors.New("codexstore: no such Codex slot")

// ErrSlotAmbiguous means the document holds one slot number more than
// once, so naming that number does not name a record.
var ErrSlotAmbiguous = errors.New("codexstore: that slot number is in the store more than once")

// ErrSlotExists means the slot number is already taken.
var ErrSlotExists = errors.New("codexstore: slot already in use")

// ErrAccountAlreadyManaged means this identity is already in a slot.
//
// Returned rather than silently adding a second one. Two slots holding
// one Codex identity means two copies of one rotating refresh token,
// and the loser of that race is permanently logged out — so a duplicate
// is refused and explained, and adopting it has to be an explicit act.
//
// THE SCOPE OF THAT REFUSAL IS ONE accounts.json, and it is worth being
// exact about it because the sentence above reads like a stronger
// promise than the code makes. Every check here — this one, the shared
// home, the slot allocator — runs against the store that was loaded,
// and the provider lock is a file inside the same backup root. A second
// backup root is a second document with a second lock: capture the same
// native login under one HOME, then again under another, and both
// succeed, neither can see the other, and nothing serialises them.
// Review of #114 reproduced it.
//
// That is reachable without an attacker: a service or container with a
// different XDG_DATA_HOME than the login shell, a restored ~/.cux
// mounted alongside the live one, sudo -H, or the synced-between-two-
// machines case this package's own docs cite elsewhere.
//
// Detecting it needs state that outlives any single root — a marker in
// the native home, which this phase is forbidden to write, or a
// fingerprint of the credential itself, which goes stale the moment the
// token rotates and puts credential-derived material in a file that
// deliberately holds none. Neither is free, so the scope is documented
// rather than quietly assumed. Tracked in #122.
var ErrAccountAlreadyManaged = errors.New("codexstore: that Codex account is already managed")

// ErrHomeAlreadyUsed means another slot already owns that directory.
//
// The same catastrophe as a duplicate identity, from the other side:
// two captures into one home means the second overwrites the first, and
// the first account's rotating refresh token is destroyed.
var ErrHomeAlreadyUsed = errors.New("codexstore: another slot already uses that managed home")

// LoginOrigin says where a slot's credential material came from.
//
// It is the field that decides whether a slot may ever authenticate,
// so it is a stated origin rather than something inferred from what is
// on disk. Two auth.json files look identical; what separates them is
// whether Codex issued this one for this home.
type LoginOrigin string

const (
	// OriginUnknown is the zero value. A slot whose origin nobody
	// recorded is not treated as anything better.
	OriginUnknown LoginOrigin = ""

	// OriginCopiedNative is a copy of the machine's native ~/.codex
	// credential, taken by `cux codex add`.
	//
	// The native home is still the owner of that rotating token. The
	// copy is a SECOND holder, and Codex's refresh writes whichever
	// home refreshed first -- so a copy that authenticates can sign the
	// user out of their own Codex. A slot with this origin is never
	// active.
	OriginCopiedNative LoginOrigin = "copied-native"

	// OriginLoggedInSlot means the official `codex login` ran with
	// CODEX_HOME set to this slot's home, and Codex wrote the result.
	//
	// The token was issued by an authorization_code exchange for this
	// home. Codex owns its rotation and writes it back to this home;
	// see docs/adr/codex-refresh-custody.md.
	OriginLoggedInSlot LoginOrigin = "logged-in-slot"

	// OriginExternalTokens is credential material that arrived some
	// other way -- placed by hand, restored from a backup, written by a
	// future import path. Recorded rather than guessed at, and not
	// active.
	OriginExternalTokens LoginOrigin = "external-tokens"
)

// RefreshAuthority says who rotates this slot's refresh token.
//
// Never cux. The type still has to name the possibilities, because
// "cux is not the owner" is only meaningful next to "somebody is".
type RefreshAuthority string

const (
	// AuthorityUnestablished is the zero value: nobody has determined
	// who owns this lifecycle, so nothing may authenticate.
	AuthorityUnestablished RefreshAuthority = ""

	// AuthorityCodexInSlot means the Codex process running against this
	// home owns the rotation, because Codex issued the grant into this
	// home and its AuthManager writes back to it.
	//
	// This is the only value that permits authenticated runtime.
	AuthorityCodexInSlot RefreshAuthority = "codex-in-slot"

	// AuthorityNativeHome means the token here is a copy and the
	// machine's ~/.codex is the real owner.
	AuthorityNativeHome RefreshAuthority = "native-home"

	// AuthorityConflicted means two writers are possible and cux cannot
	// say which wins. Fail closed, and say so.
	AuthorityConflicted RefreshAuthority = "conflicted"
)

// Custody is how far cux has got with one slot's credentials.
//
// Facts, not one boolean, because they fail differently:
//
//   - Captured says bytes were copied. It says nothing about whether
//     they name the right account or still work.
//   - IdentityVerified says the copy was read back and names the account
//     cux thinks it does. A truncated copy, or one taken while Codex was
//     mid-rewrite, fails here.
//   - AccessTokenUsable says the stored token authenticated at
//     VerifiedAt. It goes stale on its own; it is a timestamped
//     observation, not a property.
//   - Origin says where the material came from, and Authority says who
//     rotates it. Together they are what decides whether this slot may
//     authenticate -- see Active.
//
// RefreshOwned is deliberately absent. Phase 9 established that cux
// never owns a Codex refresh lifecycle: the only mode in which a client
// rotates Codex's tokens is entered through account/login/start, which
// cux refuses on every connection. A field that could only ever be
// false is a field somebody eventually sets to true.
type Custody struct {
	Captured          bool             `json:"captured"`
	IdentityVerified  bool             `json:"identityVerified"`
	AccessTokenUsable bool             `json:"accessTokenUsable"`
	Origin            LoginOrigin      `json:"loginOrigin,omitempty"`
	Authority         RefreshAuthority `json:"refreshAuthority,omitempty"`
	// VerifiedAt dates the most recent of IdentityVerified and
	// AccessTokenUsable. It does NOT date one of them specifically:
	// a capture sets it alongside IdentityVerified while leaving
	// AccessTokenUsable false, so a reader of the JSON must take the
	// booleans as saying which fact it belongs to.
	VerifiedAt time.Time `json:"verifiedAt,omitempty"`
}

// Active reports whether this slot may be used for authenticated work.
//
// Every condition, every time, and stated positively rather than as a
// list of disqualifications: a new origin added later is inactive until
// somebody adds it here on purpose, which is the direction a mistake
// should fall.
//
// A HELD slot -- captured, identity verified, useful for inspection and
// status -- fails this. That is the point of the distinction: the two
// were both called "managed" before Phase 9, and the word hid the only
// difference that matters.
func (c Custody) Active() bool {
	return c.Origin == OriginLoggedInSlot &&
		c.Authority == AuthorityCodexInSlot &&
		c.IdentityVerified
}

// Held reports whether cux holds credential material it may not use.
func (c Custody) Held() bool { return c.Captured && !c.Active() }

// Slot is one managed Codex account.
type Slot struct {
	Slot int `json:"slot"`

	// AccountID, WorkspaceID and Email are the identity, from Codex's
	// own id_token claims. Provider qualification happens in Ref, so a
	// Claude account carrying the same email can never collide.
	AccountID   string `json:"accountId"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Email       string `json:"email,omitempty"`

	// Home is the managed CODEX_HOME, RELATIVE to the provider root.
	//
	// Relative on purpose: an absolute path baked in at capture time
	// orphans every slot the moment $HOME changes or the tree is moved,
	// and a stored absolute path is also the thing a removal walks.
	// Resolving it against the current root each time keeps both
	// problems away.
	Home string `json:"home"`

	Alias    string    `json:"alias,omitempty"`
	AddedAt  time.Time `json:"addedAt"`
	LastUsed time.Time `json:"lastUsed,omitempty"`

	Custody Custody `json:"custody"`
}

// Ref returns the provider-qualified identity.
func (s Slot) Ref() provider.AccountRef {
	return provider.AccountRef{
		Provider:    provider.Codex,
		AccountID:   s.AccountID,
		WorkspaceID: s.WorkspaceID,
		Email:       s.Email,
	}
}

// HomePath resolves the managed home against the current provider root,
// and refuses one that leaves the accounts directory.
//
// # What this guarantees, and what it does not
//
// It refuses a stored value that is absolute, empty, the accounts
// directory itself, or that traverses out of it lexically. A slot record
// is data on disk that a removal will later walk, so "../../../.codex"
// is not a corner case to tolerate — it is the shape of the attack.
//
// It ALSO refuses a path that exists and resolves, through symlinks, to
// somewhere outside the accounts directory. That check needs the
// filesystem and therefore only applies when the path is there; a
// record naming a home that does not exist yet passes the lexical half
// alone.
//
// So the residual obligation, stated HERE rather than on an unexported
// helper: a caller that is about to DELETE must re-check immediately
// before doing so. Nothing about a check performed now survives a
// symlink created a moment later, and review demonstrated the cost —
// pointing a slot home at a symlink to ~/.codex passed both HomePath
// and Validate, and a removal through it would have destroyed the
// user's real login.
// CacheKey is this slot's key in the usage cache.
//
// Length-prefixed rather than joined with a separator, for the reason
// usage.CacheKeyFor spells out about its own key: join-on-a-separator
// is not injective when the parts may contain the separator, and two
// accounts sharing a cache entry means one slot's reading is read back
// as the other's. Codex ids are uuid- and "user-"-shaped in practice,
// but "in practice" is not a property the cache can rely on, and this
// costs one integer.
//
// The workspace is ALWAYS included, empty or not. Keying an account
// with no workspace differently from the same account with one is the
// walkaround #113 already found on the identity side: the same login
// gets two entries and each looks fresh to the other's staleness check.
func (s Slot) CacheKey() string {
	a := normaliseID(s.AccountID)
	return strconv.Itoa(len(a)) + "\x00" + a + normaliseID(s.WorkspaceID)
}

func (s Slot) HomePath() (string, error) {
	accounts, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		return "", err
	}
	if s.Home == "" {
		return "", fmt.Errorf("codexstore: slot %d records no home", s.Slot)
	}
	if filepath.IsAbs(s.Home) {
		return "", fmt.Errorf("codexstore: slot %d records an absolute home", s.Slot)
	}
	full := filepath.Join(accounts, s.Home)
	if !within(accounts, full) {
		return "", fmt.Errorf("codexstore: slot %d records a home outside the managed root", s.Slot)
	}
	// And where the filesystem can answer, ask it. A symlink passes
	// every lexical check ever written.
	if err := containedOnDisk(accounts, full); err != nil {
		return "", fmt.Errorf("codexstore: slot %d: %w", s.Slot, err)
	}
	return full, nil
}

// containedOnDisk refuses a path that resolves outside base.
//
// Only meaningful when the path exists; a home that has not been created
// yet cannot be resolved, and refusing on that basis would make it
// impossible to record a slot before capturing into it.
//
// The base is resolved too: on macOS /var is a symlink to /private/var,
// so comparing a resolved child against an unresolved base rejects every
// legitimate path under a temp directory.
func containedOnDisk(base, path string) error {
	if _, err := os.Lstat(path); err != nil {
		return nil // not there yet; the lexical check is all there is
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return nil // the base itself is not there yet
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("the recorded home cannot be resolved: %w", err)
	}
	if !within(realBase, realPath) {
		return errors.New("the recorded home resolves outside the managed root")
	}
	return nil
}

// within reports whether child is base or lies under it.
//
// Lexical, on cleaned paths. It does NOT resolve symlinks — that check
// belongs where a real directory is about to be read or deleted, and it
// needs the filesystem. This one exists so a malformed RECORD is caught
// before anything touches disk at all.
func within(base, child string) bool {
	base = filepath.Clean(base)
	child = filepath.Clean(child)
	if child == base {
		return false // the accounts dir itself is not a slot home
	}
	rel, err := filepath.Rel(base, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Store is the whole managed set.
type Store struct {
	Version int    `json:"version"`
	Slots   []Slot `json:"slots"`
}

// Load reads the managed set.
//
// A missing file is an empty store and not an error: no Codex account
// has been added yet, which is the state every machine starts in.
func Load() (*Store, error) {
	s, err := parse()
	if err != nil {
		return nil, err
	}
	if err := s.Check(); err != nil {
		return nil, err
	}
	return s, nil
}

// parse reads the document and refuses only what makes it unreadable:
// bad JSON, or a version this cux does not understand. Everything about
// whether the CONTENTS make sense is Check's business, and Inspect's.
func parse() (*Store, error) {
	path, err := storePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Store{Version: storeVersion}, nil
		}
		return nil, fmt.Errorf("codexstore: read: %w", err)
	}
	var s Store
	if err := json.Unmarshal(b, &s); err != nil {
		// The contents are not echoed. They are cux's own metadata, but
		// they name accounts, and an error is the wrong place for that.
		return nil, fmt.Errorf("codexstore: %s is not valid JSON", storeFileName)
	}
	if s.Version != storeVersion {
		return nil, fmt.Errorf("codexstore: %s is version %d, and this cux understands %d",
			storeFileName, s.Version, storeVersion)
	}
	return &s, nil
}

// Problem is one slot's defect, reported instead of refusing the whole
// document.
type Problem struct {
	Slot int
	Err  error
}

func (p Problem) Error() string { return fmt.Sprintf("slot %d: %v", p.Slot, p.Err) }
func (p Problem) Unwrap() error { return p.Err }

// Inspect loads the store without refusing it, and reports what is
// wrong with each slot separately.
//
// Load is right for every caller that is about to act on the store: a
// document that fails Check describes a state cux must not operate on.
// But it is exactly wrong for the two commands a user reaches for WHEN
// it fails. `list` that says only "accounts.json holds slot 2 twice"
// cannot tell them which slot to fix, and `remove` that refuses to load
// cannot remove the broken slot at all — leaving hand-editing the JSON
// as the only way out, which is the same route that produces aliased
// homes and duplicate owners in the first place.
//
// So the defect is attached to the slot that carries it and the rest of
// the document stays usable. A caller that means to CHANGE something
// still has to reason about the problems; this only makes them visible.
func Inspect() (*Store, []Problem, error) {
	s, err := parse()
	if err != nil {
		return nil, nil, err
	}
	var probs []Problem
	add := func(slot int, err error) {
		if err != nil {
			probs = append(probs, Problem{Slot: slot, Err: err})
		}
	}
	seenSlot := map[int]bool{}
	for i, sl := range s.Slots {
		if seenSlot[sl.Slot] {
			add(sl.Slot, fmt.Errorf("%s holds this slot number more than once", storeFileName))
		}
		seenSlot[sl.Slot] = true
		// Validate already reports an unusable home, so HomePath is not
		// asked again here — doing both printed every bad home twice.
		add(sl.Slot, sl.Validate())
		add(sl.Slot, sl.Custody.check())
		for _, other := range s.Slots[i+1:] {
			if sameAccount(sl, other) {
				add(sl.Slot, fmt.Errorf("%w: it is also slot %d", ErrAccountAlreadyManaged, other.Slot))
			}
			if other.Alias != "" && other.Alias == sl.Alias {
				add(sl.Slot, fmt.Errorf("alias %q is also on slot %d", sl.Alias, other.Slot))
			}
		}
		if existing, ok := s.sharingHome(sl, sl.Slot); ok && existing.Slot > sl.Slot {
			add(sl.Slot, fmt.Errorf("%w: slot %d resolves to the same directory", ErrHomeAlreadyUsed, existing.Slot))
		}
	}
	return s, probs, nil
}

// Repair is Mutate for a document Check would refuse.
//
// It exists for exactly one reason: removing a broken slot must be
// possible. Mutate loads through Load, so a store with two slots
// claiming one account cannot be opened at all — and the command that
// would fix it is the command that cannot run.
//
// The safety this gives up is real, so it is not given up quietly: a
// caller here is responsible for whatever it writes back, and nothing
// re-validates on save. Use it to make a store better, never to add to
// one that is already wrong.
func Repair(change func(*Store) error) error {
	lk, err := providerlock.Provider(provider.Codex)
	if err != nil {
		return err
	}
	defer lk.Unlock()

	s, err := parse()
	if err != nil {
		return err
	}
	if err := change(s); err != nil {
		return err
	}
	return s.save()
}

// Check refuses a store that already violates the invariants.
//
// Add and Replace compare a CANDIDATE against the set; neither notices a
// set that arrived broken. Review showed what that costs: a file holding
// one slot number twice loads silently, Get returns the first, Replace
// rewrites only the first, and Remove hands a home to delete while a
// second record survives pointing at a different one.
//
// A file like that is not hypothetical — a hand edit, a half-restored
// backup, or ~/.cux synced across two machines all produce it. Refusing
// is the same rule the version check already states: this file points at
// credential material, and a misread pointer is a deletion in the wrong
// directory.
func (s *Store) Check() error {
	seenSlot := map[int]bool{}
	for i, sl := range s.Slots {
		if err := sl.Validate(); err != nil {
			return fmt.Errorf("codexstore: %s holds an unusable record: %w", storeFileName, err)
		}
		if err := sl.Custody.check(); err != nil {
			return fmt.Errorf("codexstore: %s, slot %d: %w", storeFileName, sl.Slot, err)
		}
		if seenSlot[sl.Slot] {
			return fmt.Errorf("codexstore: %s holds slot %d more than once", storeFileName, sl.Slot)
		}
		seenSlot[sl.Slot] = true

		for _, other := range s.Slots[i+1:] {
			if sameAccount(sl, other) {
				return fmt.Errorf("%w: slots %d and %d", ErrAccountAlreadyManaged, sl.Slot, other.Slot)
			}
		}
		if existing, ok := s.sharingHome(sl, sl.Slot); ok && existing.Slot > sl.Slot {
			return fmt.Errorf("%w: slots %d and %d", ErrHomeAlreadyUsed, sl.Slot, existing.Slot)
		}
		if sl.Alias != "" {
			for _, other := range s.Slots[i+1:] {
				if other.Alias == sl.Alias {
					return fmt.Errorf("codexstore: alias %q is on slots %d and %d",
						sl.Alias, sl.Slot, other.Slot)
				}
			}
		}
	}
	return nil
}

// save writes the managed set atomically.
//
// Atomic because a half-written store is worse than none: it points at
// credential directories, and a truncated one either loses a slot cux
// created — orphaning a managed home nothing will ever clean up — or
// gains a partial record a removal might walk.
// UNEXPORTED, so Mutate is the only way to write. Mutate argues that
// "the caller must lock" is a rule which holds until somebody writes the
// second caller — leaving Save exported would have made that argument
// and then left the footgun beside it. Review found exactly that gap:
// s, _ := Load(); s.Add(x); s.Save() is the lost update Mutate exists to
// prevent, spelled out in three lines.
func (s *Store) save() error {
	path, err := storePath()
	if err != nil {
		return err
	}
	if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
		return err
	}
	s.Version = storeVersion
	sort.Slice(s.Slots, func(i, j int) bool { return s.Slots[i].Slot < s.Slots[j].Slot })

	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("codexstore: marshal: %w", err)
	}
	// 0600: this file names accounts and points at credential homes.
	return atomicfile.Write(path, data, 0o600)
}

// Get returns one slot.
func (s *Store) Get(slot int) (Slot, error) {
	var found []Slot
	for _, sl := range s.Slots {
		if sl.Slot == slot {
			found = append(found, sl)
		}
	}
	switch len(found) {
	case 0:
		return Slot{}, ErrSlotMissing
	case 1:
		return found[0], nil
	}
	// Ambiguous, so nobody gets a slot. Check refuses to LOAD a document
	// holding one number twice, but Repair opens one deliberately, and
	// returning the first match there meant a destructive command acted
	// on whichever record happened to be earlier in the file. Review
	// showed the confirmation prompt printing BOTH accounts and the
	// removal then deleting the first — a user who meant one lost the
	// other.
	return Slot{}, fmt.Errorf("%w: %s holds slot %d %d times",
		ErrSlotAmbiguous, storeFileName, slot, len(found))
}

// FindByRef returns the slot holding an identity.
//
// Matched on the provider-qualified KEY, not on the email. Two Codex
// accounts can share an email across workspaces, and an email is
// something a user can change — matching on it would make one account
// silently become another.
func (s *Store) FindByRef(ref provider.AccountRef) (Slot, bool) {
	want, err := ref.Key()
	if err != nil {
		return Slot{}, false
	}
	for _, sl := range s.Slots {
		got, err := sl.Ref().Key()
		if err != nil {
			continue
		}
		if got == want {
			return sl, true
		}
	}
	return Slot{}, false
}

// conflicting returns a slot that would end up sharing a refresh
// lifecycle with the candidate, ignoring one slot number.
//
// Stricter than key equality, and it has to be. AccountRef.Key includes
// the workspace, so account X with workspace W and account X with NO
// workspace produce different keys — and a record with an empty
// workspace is exactly what a malformed or hand-edited capture of the
// same login looks like. Keying alone therefore lets one account into
// two slots, which is the two-refresh-owners catastrophe.
//
// What is legitimately two accounts: the same chatgpt_user_id in two
// DIFFERENT non-empty workspaces. Phase 0 established that one stored
// login carries exactly one workspace and switching requires re-login,
// so those are two separate logins with two separate refresh tokens.
//
// So the rule is: same account id conflicts, UNLESS both workspaces are
// present and differ.
func (s *Store) conflicting(cand Slot, ignoreSlot int) (Slot, bool) {
	for _, sl := range s.Slots {
		if sl.Slot == ignoreSlot {
			continue
		}
		if !sameAccount(sl, cand) {
			continue
		}
		return sl, true
	}
	return Slot{}, false
}

// sameAccount reports whether two records would share a refresh
// lifecycle.
//
// Normalised, not byte-exact. Review admitted a second slot for one
// account six ways — "USER-ABC", a trailing space, a leading space, a
// non-breaking space, and case or spacing differences in the WORKSPACE.
// That last group is the sharper half: a cosmetic difference there was
// read AFFIRMATIVELY as "two workspaces, so two refresh tokens, this is
// fine", which is the permissive direction on the one question that must
// never be answered permissively by accident.
//
// Folding case could in principle merge two genuinely distinct accounts
// whose ids differ only in case. That is vanishingly unlikely for
// opaque provider identifiers, and the failure it would cause — cux
// refusing to add a second account — is recoverable. The failure it
// prevents is not.
func sameAccount(a, b Slot) bool {
	if normaliseID(a.AccountID) != normaliseID(b.AccountID) {
		return false
	}
	wa, wb := normaliseID(a.WorkspaceID), normaliseID(b.WorkspaceID)
	if wa != "" && wb != "" && wa != wb {
		return false // two workspaces, two logins, two refresh tokens
	}
	return true
}

// normaliseID folds the differences that cannot distinguish two real
// provider identifiers.
func normaliseID(s string) string {
	return strings.ToLower(strings.TrimFunc(s, unicode.IsSpace))
}

// sharingHome reports a slot whose managed home resolves to the
// candidate's.
//
// The same catastrophe as two slots holding one identity, reached from
// the other side: two captures both write <home>/auth.json, the second
// overwrites the first, and the first account's rotating refresh token
// is destroyed. It is also a deletion primitive — removing one slot
// takes the directory the other is still using.
//
// Two comparisons, because neither alone is enough.
//
// When both directories exist, the filesystem is asked directly:
// os.SameFile compares device and inode, so it sees through a symlink,
// through a case difference on a case-insensitive volume, and through
// the NFC/NFD spellings macOS normalises between. An earlier version
// compared only strings while its comment claimed it resolved paths;
// review of #114 put two slots onto one directory with a symlink
// INSIDE the accounts root, and two more using the two Unicode
// spellings of one macOS directory name. Both passed Add and Check.
//
// When a directory does not exist yet the filesystem has no answer, and
// the lexical comparison carries it. That is the normal case during a
// capture — the candidate home has not been created — and it is why
// samePath still folds case where the platform does.
func (s *Store) sharingHome(cand Slot, ignoreSlot int) (Slot, bool) {
	want, err := cand.HomePath()
	if err != nil {
		return Slot{}, false // an unusable home is Validate's business
	}
	for _, sl := range s.Slots {
		if sl.Slot == ignoreSlot {
			continue
		}
		got, err := sl.HomePath()
		if err != nil {
			continue
		}
		if sameDir(got, want) {
			return sl, true
		}
	}
	return Slot{}, false
}

// sameDir reports whether two paths name one directory.
//
// The filesystem is the authority when it can answer: os.SameFile
// compares device and inode, which is the only comparison that is right
// about symlinks, case-insensitive volumes and Unicode normalisation at
// the same time. Stat (not Lstat) deliberately follows links — a slot
// home that IS a symlink to another slot's home is precisely the case
// this has to catch.
//
// When either path is missing there is nothing to compare, and the
// lexical fallback applies.
func sameDir(a, b string) bool {
	fa, err := os.Stat(a)
	if err == nil {
		if fb, err := os.Stat(b); err == nil {
			return os.SameFile(fa, fb)
		}
	}
	return samePath(a, b)
}

// samePath compares two cleaned paths, case-insensitively where the
// platform is.
//
// Windows folds case and strips trailing dots and spaces, so "x", "X",
// "x." and "x " are one directory there and four strings here.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// check refuses a custody record that claims something it cannot have.
//
// The facts are only worth keeping apart if they are trusted, and
// they are read from a file a user can edit and a sync tool can merge.
// Review of #114 loaded a store claiming refreshOwned with captured
// false — cux holding a credential it never took — and nothing objected.
//
// The implications run one way: nothing can be verified, usable or
// owned unless it was captured, and a token cannot be known usable
// unless the identity on it was checked. VerifiedAt has to accompany a
// verification; a bare timestamp with nothing verified is a record of
// something that did not happen.
//
// This is not a security boundary — a hostile editor can write a
// consistent lie just as easily. It catches the corruption and merge
// damage that produce impossible combinations, which is the same job
// the duplicate-slot check does.
func (c Custody) check() error {
	if !c.Captured && (c.IdentityVerified || c.AccessTokenUsable || c.Origin != OriginUnknown) {
		return errors.New("custody claims a credential that was never captured")
	}
	if c.AccessTokenUsable && !c.IdentityVerified {
		return errors.New("custody claims a usable token on an unverified identity")
	}
	if !c.VerifiedAt.IsZero() && !c.IdentityVerified && !c.AccessTokenUsable {
		return errors.New("custody carries a verification time but verified nothing")
	}
	if c.VerifiedAt.IsZero() && (c.IdentityVerified || c.AccessTokenUsable) {
		return errors.New("custody claims a verification with no time")
	}
	// Origin and Authority must agree.
	//
	// Not decoration: a store that says "this came from a copy of the
	// native home" and "Codex in this slot owns the rotation" is
	// claiming the one combination that authorises authenticated work
	// on a credential whose owner is somebody else's home. That is the
	// duplicate-writer catastrophe with a tidy record in front of it.
	switch c.Origin {
	case OriginLoggedInSlot:
		if c.Authority != AuthorityCodexInSlot && c.Authority != AuthorityConflicted {
			return errors.New("custody says the slot was logged into but does not say Codex owns its refresh")
		}
	case OriginCopiedNative, OriginExternalTokens:
		if c.Authority == AuthorityCodexInSlot {
			return errors.New("custody claims Codex owns a refresh lifecycle for credentials it did not issue into this home")
		}
	case OriginUnknown:
		if c.Authority != AuthorityUnestablished {
			return errors.New("custody names a refresh authority for material of unknown origin")
		}
	default:
		return errors.New("custody names an origin cux does not recognise")
	}
	return nil
}

// FindByAlias returns the slot with an alias.
func (s *Store) FindByAlias(alias string) (Slot, bool) {
	if alias == "" {
		return Slot{}, false
	}
	for _, sl := range s.Slots {
		if sl.Alias == alias {
			return sl, true
		}
	}
	return Slot{}, false
}

// NextSlot returns the lowest unused slot number.
//
// Codex's own numbering, independent of Claude's. Sharing an allocator
// would make removing a Claude account renumber a Codex one.
func (s *Store) NextSlot() int {
	used := make(map[int]bool, len(s.Slots))
	for _, sl := range s.Slots {
		used[sl.Slot] = true
	}
	for n := 1; ; n++ {
		if !used[n] {
			return n
		}
	}
}

// Add registers a slot.
//
// Refuses a duplicate identity rather than adding a second record for
// it. Two slots holding one Codex account means two copies of one
// rotating, single-use refresh token — and the loser of that race is
// permanently logged out of their real Codex. Detect, explain, and let
// the caller decide.
func (s *Store) Add(sl Slot) error {
	if err := s.WouldAccept(sl); err != nil {
		return err
	}
	s.Slots = append(s.Slots, sl)
	return nil
}

func (s *Store) checkAlias(sl Slot, ignoreSlot int) error {
	if sl.Alias == "" {
		return nil
	}
	for _, existing := range s.Slots {
		if existing.Slot != ignoreSlot && existing.Alias == sl.Alias {
			return fmt.Errorf("codexstore: alias %q is already slot %d", sl.Alias, existing.Slot)
		}
	}
	return nil
}

// Replace updates an existing slot in place.
//
// Runs the SAME duplicate check Add does, ignoring the slot being
// replaced. The first version did not, and that was a hole straight to
// the catastrophe this store exists to prevent: rewriting slot 2 to
// carry slot 1's identity produced two slots holding one Codex account —
// two copies of one rotating, single-use refresh token — with Add's
// guard never consulted. Verified before the fix; a test pins it now.
func (s *Store) Replace(sl Slot) error {
	if err := sl.Validate(); err != nil {
		return err
	}
	if existing, ok := s.conflicting(sl, sl.Slot); ok {
		return fmt.Errorf("%w: it is slot %d", ErrAccountAlreadyManaged, existing.Slot)
	}
	if existing, ok := s.sharingHome(sl, sl.Slot); ok {
		return fmt.Errorf("%w: slot %d already uses that home", ErrHomeAlreadyUsed, existing.Slot)
	}
	if err := s.checkAlias(sl, sl.Slot); err != nil {
		return err
	}
	for i := range s.Slots {
		if s.Slots[i].Slot == sl.Slot {
			s.Slots[i] = sl
			return nil
		}
	}
	return ErrSlotMissing
}

// Remove drops a slot from the record.
//
// Record only. Deleting the managed home is the caller's job and a
// separate, more careful operation — see #115.
func (s *Store) Remove(slot int) (Slot, error) {
	for i, sl := range s.Slots {
		if sl.Slot == slot {
			s.Slots = append(s.Slots[:i], s.Slots[i+1:]...)
			return sl, nil
		}
	}
	return Slot{}, ErrSlotMissing
}

// Validate refuses a record that could not be acted on safely.
func (s Slot) Validate() error {
	if s.Slot <= 0 {
		return fmt.Errorf("codexstore: slot %d is not a valid slot number", s.Slot)
	}
	// A Codex identity must carry the account id. AccountRef.Valid
	// accepts an email-only ref, but that leniency exists for Claude
	// accounts recorded before uuids were stored — Codex has no such
	// history, and keying on email means the account silently becomes a
	// different one when the user changes it.
	if s.AccountID == "" {
		return fmt.Errorf("codexstore: slot %d names no Codex account id", s.Slot)
	}
	// Surrounding whitespace and control bytes cannot be part of a real
	// provider identifier, and they are how one account gets recorded
	// twice under two spellings.
	for name, v := range map[string]string{"account id": s.AccountID, "workspace id": s.WorkspaceID} {
		if v == "" {
			continue
		}
		if strings.TrimFunc(v, unicode.IsSpace) != v {
			return fmt.Errorf("codexstore: slot %d's %s has surrounding whitespace", s.Slot, name)
		}
		if strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return fmt.Errorf("codexstore: slot %d's %s contains a control character", s.Slot, name)
		}
	}
	if err := s.Ref().Valid(); err != nil {
		return fmt.Errorf("codexstore: slot %d: %v", s.Slot, err)
	}
	if _, err := s.HomePath(); err != nil {
		return err
	}
	return nil
}

func storePath() (string, error) {
	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, storeFileName), nil
}

// Mutate runs a change under the Codex provider lock.
//
// Load-mutate-Save is read-modify-write, and without exclusion two cux
// processes adding accounts concurrently both read the same store, both
// append, and the second Save silently discards the first's slot —
// leaving a managed home on disk that no record points at, which
// nothing will ever clean up. The slot number allocator makes it worse:
// both would pick the same next slot.
//
// The lock is taken here rather than left to callers, because "the
// caller must lock" is a rule that holds until somebody writes the
// second caller.
//
// The provider lock, not an account lock: this rewrites the whole
// document, so it is not one account's business.
//
// It is an advisory flock, which a network filesystem may implement as
// a no-op. The argument that this is survivable is load-bearing enough
// to write down: two unserialised captures both pick the same slot
// number and therefore the same home directory name, so the second
// rename fails rather than overwriting. The worst case is a failed
// capture, not two records over one credential.
func Mutate(change func(*Store) error) error {
	return MutateThenExpose(change, nil)
}

// MutateThenExpose is Mutate with a second phase that runs AFTER the
// store has been written and BEFORE the lock is released.
//
// It exists because of the ordering a capture needs, and the ordering is
// the whole point. A capture stages a credential in a temporary
// directory and then makes it live by renaming it into place. If it
// renames first and saves second, a failed save leaves a managed home
// holding a live, rotating refresh token that no record points at —
// invisible to every command cux has, and permanently blocking a
// re-capture of that account, since the destination now exists. Both
// independent reviews of #114 found and reproduced exactly that.
//
// So `expose` runs last. The failure it can produce is a record naming a
// home that was never created: visible in `list`, removable, and holding
// no credential at all. Neither ordering is atomic — but one fails
// toward an invisible live credential and the other toward a dangling
// record, and only one of those is recoverable by a user who cannot see
// the problem.
//
// This also survives process death, which a rollback cannot: killed
// between save and expose yields the dangling record, not the orphan.
//
// It is not the caller's job to undo a failed expose. The record stays,
// and that is deliberate — it is the only durable evidence that the
// capture happened at all.
func MutateThenExpose(change func(*Store) error, expose func() error) error {
	lk, err := providerlock.Provider(provider.Codex)
	if err != nil {
		return err
	}
	defer lk.Unlock()

	// Loaded INSIDE the lock. Loading outside and mutating inside is the
	// same lost update with extra steps.
	s, err := Load()
	if err != nil {
		return err
	}
	if err := change(s); err != nil {
		return err
	}
	if err := s.save(); err != nil {
		return err
	}
	if expose == nil {
		return nil
	}
	return expose()
}

// WouldAccept reports whether Add would take this slot, without adding
// it.
//
// Exists so a capture can refuse BEFORE it creates a directory or copies
// a credential. Discovering a duplicate after the copy means rolling
// back a credential file that should never have been written, and every
// rollback is a chance to delete the wrong thing.
//
// It is the same set of checks Add runs, in the same order, deliberately
// sharing the code rather than restating it: two copies of a duplicate
// rule are two rules, and the one that drifts is the one that lets a
// second refresh owner in.
func (s *Store) WouldAccept(sl Slot) error {
	if err := sl.Validate(); err != nil {
		return err
	}
	if _, err := s.Get(sl.Slot); err == nil {
		return fmt.Errorf("%w: slot %d", ErrSlotExists, sl.Slot)
	}
	if existing, ok := s.conflicting(sl, 0); ok {
		return fmt.Errorf("%w: it is slot %d", ErrAccountAlreadyManaged, existing.Slot)
	}
	if existing, ok := s.sharingHome(sl, 0); ok {
		return fmt.Errorf("%w: slot %d already uses that home", ErrHomeAlreadyUsed, existing.Slot)
	}
	return s.checkAlias(sl, 0)
}
