package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Merging: the preview, the fingerprint, and the proof afterwards.
//
// # Why a fingerprint
//
// §29. A user approves a merge by reading a preview, and then time
// passes -- seconds while they think, minutes if they get up. In that
// window the PR head can move, the target can advance, a check can go
// red, and the merge they approved stops being the merge that would
// happen.
//
// So the approval is bound to a hash of everything the decision rested
// on. Before merging, cux recomputes it from freshly read facts; if it
// differs, the approval does not apply and a new preview is required.
//
// The alternative -- re-checking each field by hand at merge time -- is
// the same work with one difference: forgetting a field is silent.

// MergePreview is everything a person needs to approve a merge, and
// everything the approval is bound to.
type MergePreview struct {
	// Fingerprint is the hash. An approval names this, not "the merge".
	Fingerprint string `json:"fingerprint"`

	Repo   string      `json:"repo"`
	Number int         `json:"number"`
	URL    string      `json:"url,omitempty"`
	Method MergeMethod `json:"method"`

	// HeadSHA is what would be merged. The candidate's commit.
	HeadSHA string `json:"headSha"`

	// BaseRef and BaseSHA are where it would land, and where that is
	// now. The base SHA is in the fingerprint because §29 says it must
	// be: a target that moved is a different merge.
	BaseRef string `json:"baseRef"`
	BaseSHA string `json:"baseSha"`

	// Checks summarises CI for HeadSHA.
	CheckNames []string `json:"checkNames,omitempty"`
	CheckState string   `json:"checkState"`

	// RequirementsKnown records whether cux could tell which checks
	// were required. In the fingerprint, so an approval given while it
	// was unknown does not survive it becoming known.
	RequirementsKnown bool `json:"requirementsKnown"`

	// DeleteBranch says whether the head branch would be removed.
	DeleteBranch bool `json:"deleteBranch"`

	BuiltAt time.Time `json:"builtAt"`
}

// computeFingerprint hashes everything the decision rested on.
//
// BuiltAt is excluded, for the reason the memory pack and the review
// pack both learned: an identifier that changes on its own can never
// match an approval given a moment earlier, and a guard that always
// fires gets switched off.
func (p MergePreview) computeFingerprint() string {
	h := sha256.New()
	fmt.Fprintf(h, "merge\x00%s\x00%d\x00%s\x00%s\x00%s\x00%s\x00%v\x00%v\x00",
		p.Repo, p.Number, p.Method, p.HeadSHA, p.BaseRef, p.BaseSHA,
		p.RequirementsKnown, p.DeleteBranch)
	names := append([]string(nil), p.CheckNames...)
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00", n)
	}
	fmt.Fprintf(h, "%s\x00", p.CheckState)
	return "mp-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// Matches reports whether a preview still describes what it did.
func (p MergePreview) Matches() bool { return p.Fingerprint == p.computeFingerprint() }

// BuildMergePreview reads the remote now and assembles a preview.
func BuildMergePreview(ctx context.Context, r Reader, slug string, number int, method MergeMethod, deleteBranch bool) (MergePreview, error) {
	pr, err := r.PullRequest(ctx, slug, number)
	if err != nil {
		return MergePreview{}, err
	}
	base, err := r.Branch(ctx, slug, pr.BaseRef)
	if err != nil {
		return MergePreview{}, fmt.Errorf("reading %s: %w", pr.BaseRef, err)
	}
	checks, err := r.ChecksFor(ctx, slug, pr.HeadSHA)
	if err != nil {
		return MergePreview{}, fmt.Errorf("reading checks for %s: %w", short(pr.HeadSHA), err)
	}
	p := MergePreview{
		Repo: slug, Number: pr.Number, URL: pr.URL, Method: method,
		HeadSHA: pr.HeadSHA, BaseRef: pr.BaseRef, BaseSHA: base.SHA,
		CheckNames: checks.Names(), CheckState: checkState(checks),
		RequirementsKnown: checks.RequirementsKnown,
		DeleteBranch:      deleteBranch,
		BuiltAt:           time.Now().UTC(),
	}
	p.Fingerprint = p.computeFingerprint()
	return p, nil
}

func checkState(c Checks) string {
	switch {
	case len(c.Runs) == 0:
		return "none reported"
	case len(c.Failed()) > 0:
		return "failing"
	case c.Pending():
		return "pending"
	}
	return "passing"
}

// Describe renders a preview for a human to approve.
func (p MergePreview) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "merge #%d into %s of %s\n\n", p.Number, p.BaseRef, p.Repo)
	if p.URL != "" {
		fmt.Fprintf(&b, "  %s\n\n", p.URL)
	}
	fmt.Fprintf(&b, "  method    %s\n", p.Method)
	fmt.Fprintf(&b, "  head      %s\n", short(p.HeadSHA))
	fmt.Fprintf(&b, "  target    %s is at %s\n", p.BaseRef, short(p.BaseSHA))
	fmt.Fprintf(&b, "  checks    %s", p.CheckState)
	if len(p.CheckNames) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(p.CheckNames, ", "))
	}
	b.WriteString("\n")
	if !p.RequirementsKnown {
		fmt.Fprintf(&b, "  required  UNKNOWN — cux cannot read this repository's branch "+
			"protection,\n            so it cannot tell which of those checks are required\n")
	}
	if p.DeleteBranch {
		fmt.Fprintf(&b, "  after     the head branch would be deleted\n")
	}
	fmt.Fprintf(&b, "\n  fingerprint %s\n", p.Fingerprint)
	b.WriteString("  An approval is bound to that fingerprint. If anything above changes\n")
	b.WriteString("  before the merge runs, the approval no longer applies.\n")
	return b.String()
}

// MergeOutcome is what a merge did, after verification.
type MergeOutcome struct {
	Number int         `json:"number"`
	Method MergeMethod `json:"method"`

	// HeadSHA is what was merged -- the candidate's commit.
	HeadSHA string `json:"headSha"`

	// TargetBefore and TargetAfter bracket the change.
	TargetBefore string `json:"targetBefore"`
	TargetAfter  string `json:"targetAfter"`

	// MergeCommitSHA is what landed on the target.
	//
	// For a squash this is a NEW commit, not the head. Observed on this
	// repository: PR #162's head was aa331fb and main became 3024104.
	MergeCommitSHA string `json:"mergeCommitSha"`

	// Verified says cux re-read the remote and the result holds.
	Verified bool `json:"verified"`

	At time.Time `json:"at"`
}

// Merge performs an approved merge and then proves it happened.
//
// # The re-read before, and the re-read after
//
// Before: §48. Time passed between the preview and now, so every fact
// is read again and the fingerprint recomputed. A mismatch stops.
//
// After: §32 and §39. An API returning success is not integration. The
// PR must report merged, the target must have moved, and the result
// must correspond to the head under the method used -- which for a
// squash means checking merge_commit_sha rather than SHA equality.
func Merge(ctx context.Context, r Reader, w Writer, approved MergePreview) (MergeOutcome, error) {
	if approved.Fingerprint == "" {
		return MergeOutcome{}, fmt.Errorf("remote: refusing to merge without an approved " +
			"preview; there would be nothing to check the remote against")
	}
	if !approved.Matches() {
		return MergeOutcome{}, fmt.Errorf("remote: the approved preview does not match its "+
			"own fingerprint (%s); it was altered after approval", approved.Fingerprint)
	}
	if !approved.Method.Valid() {
		return MergeOutcome{}, fmt.Errorf("%w: %q is not a merge method", ErrUnsupported, approved.Method)
	}

	// Everything, again, now.
	now, err := BuildMergePreview(ctx, r, approved.Repo, approved.Number, approved.Method, approved.DeleteBranch)
	if err != nil {
		return MergeOutcome{}, fmt.Errorf("re-reading the remote before merging: %w", err)
	}
	if now.Fingerprint != approved.Fingerprint {
		return MergeOutcome{}, fmt.Errorf("%w: the remote changed since you approved.\n"+
			"  approved  %s\n  now       %s\n%s\nNothing was merged. Look again and approve the new state",
			ErrMoved, approved.Fingerprint, now.Fingerprint, diffPreview(approved, now))
	}

	pr, err := r.PullRequest(ctx, approved.Repo, approved.Number)
	if err != nil {
		return MergeOutcome{}, err
	}
	if !pr.State.Open() {
		return MergeOutcome{}, fmt.Errorf("remote: #%d is %s, not open", pr.Number, pr.State)
	}
	if pr.HeadSHA != approved.HeadSHA {
		return MergeOutcome{}, fmt.Errorf("%w: #%d now proposes %s, not the %s you approved",
			ErrMoved, pr.Number, short(pr.HeadSHA), short(approved.HeadSHA))
	}

	merged, err := w.Merge(ctx, MergeRequest{
		Slug: approved.Repo, Number: approved.Number, Method: approved.Method,
		ExpectedHead: approved.HeadSHA, DeleteBranch: approved.DeleteBranch,
	})
	if err != nil {
		return MergeOutcome{}, err
	}

	// Proof, not the API's word for it.
	after, err := r.Branch(ctx, approved.Repo, approved.BaseRef)
	if err != nil {
		return MergeOutcome{}, fmt.Errorf("the merge reported success but %s could not be "+
			"read back: %w", approved.BaseRef, err)
	}
	out := MergeOutcome{
		Number: approved.Number, Method: approved.Method, HeadSHA: approved.HeadSHA,
		TargetBefore: approved.BaseSHA, TargetAfter: after.SHA,
		MergeCommitSHA: merged.MergeCommitSHA, At: time.Now().UTC(),
	}
	if err := verifyMerged(merged, after, approved); err != nil {
		return out, err
	}
	out.Verified = true
	return out, nil
}

// verifyMerged checks the remote actually did what was asked.
func verifyMerged(pr PullRequest, target BranchRef, approved MergePreview) error {
	if !pr.Merged && pr.State != PRMerged {
		return fmt.Errorf("remote: #%d does not report itself merged; an API result is "+
			"not integration", pr.Number)
	}
	if pr.HeadSHA != approved.HeadSHA {
		return fmt.Errorf("%w: #%d merged %s, not the %s that was approved",
			ErrMoved, pr.Number, short(pr.HeadSHA), short(approved.HeadSHA))
	}
	if target.SHA == "" {
		return fmt.Errorf("remote: %s could not be read after the merge", approved.BaseRef)
	}
	if target.SHA == approved.BaseSHA {
		return fmt.Errorf("remote: %s is still at %s, so nothing landed",
			approved.BaseRef, short(approved.BaseSHA))
	}
	// The method decides what "landed" looks like.
	//
	// §33: for a squash the head is not the target, and demanding
	// equality would fail every correct merge. What is checkable is
	// that the commit the remote says it created is the one now on the
	// target.
	if approved.Method.PreservesHeadSHA() {
		return nil // a merge commit; the head remains reachable
	}
	if pr.MergeCommitSHA == "" {
		return fmt.Errorf("remote: #%d reports no merge commit, so cux cannot tell "+
			"what landed on %s", pr.Number, approved.BaseRef)
	}
	if pr.MergeCommitSHA != target.SHA {
		return fmt.Errorf("%w: the merge produced %s but %s is at %s. Something else "+
			"landed in between", ErrMoved, short(pr.MergeCommitSHA),
			approved.BaseRef, short(target.SHA))
	}
	return nil
}

// diffPreview names what changed between two previews.
//
// So a refusal says which fact moved, rather than only that the hashes
// differ -- which a user cannot act on.
func diffPreview(was, now MergePreview) string {
	var b strings.Builder
	add := func(label, a, c string) {
		if a != c {
			fmt.Fprintf(&b, "  %-9s %s → %s\n", label, a, c)
		}
	}
	add("head", short(was.HeadSHA), short(now.HeadSHA))
	add("target", short(was.BaseSHA), short(now.BaseSHA))
	add("checks", was.CheckState, now.CheckState)
	add("method", string(was.Method), string(now.Method))
	if was.RequirementsKnown != now.RequirementsKnown {
		fmt.Fprintf(&b, "  %-9s %v → %v\n", "required", was.RequirementsKnown, now.RequirementsKnown)
	}
	if a, c := strings.Join(was.CheckNames, ","), strings.Join(now.CheckNames, ","); a != c {
		fmt.Fprintf(&b, "  %-9s %s → %s\n", "check set", a, c)
	}
	return b.String()
}
