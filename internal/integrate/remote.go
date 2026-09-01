package integrate

import (
	"fmt"
	"time"
)

// The remote's view, kept at the edge.
//
// §31: GitHub must not become the core domain. A repository with no
// remote still has candidates, verification, review and an integration
// decision -- everything in this package works without any of the
// below, and RemoteState is simply absent.
//
// Nothing here talks to GitHub. This is the SHAPE of what a remote
// adapter would report, so the decision logic can weigh it without
// knowing whose API produced it.

// RemoteStage is where a proposal is on the remote.
type RemoteStage string

const (
	// RemoteNone: no pull request exists.
	RemoteNone RemoteStage = "none"

	RemoteDraft  RemoteStage = "draft"
	RemoteOpen   RemoteStage = "open"
	RemoteMerged RemoteStage = "merged"
	RemoteClosed RemoteStage = "closed"
)

// CIStage is what the remote's own checks say.
type CIStage string

const (
	CIUnknown CIStage = "unknown"
	CIPending CIStage = "pending"
	CIPassed  CIStage = "passed"
	CIFailed  CIStage = "failed"
)

// RemoteState is a proposal's state on the remote.
type RemoteState struct {
	Stage RemoteStage `json:"stage"`

	// Number is the pull request's number, when there is one.
	Number int    `json:"number,omitempty"`
	URL    string `json:"url,omitempty"`

	// HeadSHA is the commit the REMOTE thinks is being proposed.
	//
	// The most important field here. §49 lists "PR head differs from
	// reviewed SHA" as an attack, and this is how it is detectable: if
	// a push moved the branch after review, the remote's head is not
	// the candidate's, and everything reviewed was about something
	// else.
	HeadSHA string `json:"headSha,omitempty"`

	// BaseRef is the branch the remote would merge into.
	BaseRef string `json:"baseRef,omitempty"`

	CI CIStage `json:"ci"`

	// CISHA is the commit the CI result is about.
	//
	// Separate from HeadSHA because CI lags: a fresh push has a head
	// with no result yet, and reading the previous commit's green tick
	// as this commit's is §35's "CI passed yesterday".
	CISHA string `json:"ciSha,omitempty"`

	// Mergeable is the remote's own assessment, when it offers one.
	// nil means it did not say.
	Mergeable *bool `json:"mergeable,omitempty"`

	FetchedAt time.Time `json:"fetchedAt"`
}

// HeadMatches reports whether the remote is proposing this exact
// candidate.
func (r *RemoteState) HeadMatches(head string) bool {
	return r != nil && r.HeadSHA != "" && r.HeadSHA == head
}

// CIFreshFor reports whether the remote's CI result is about this exact
// commit.
func (r *RemoteState) CIFreshFor(head string) bool {
	return r != nil && r.CISHA != "" && r.CISHA == head
}

// Describe renders remote state for a human.
func (r *RemoteState) Describe() string {
	if r == nil {
		return "no pull request"
	}
	s := string(r.Stage)
	if r.Number > 0 {
		s = fmt.Sprintf("#%d %s", r.Number, r.Stage)
	}
	if r.CI != CIUnknown {
		s += fmt.Sprintf(", CI %s", r.CI)
	}
	return s
}
