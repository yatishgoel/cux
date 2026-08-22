package provider

// Observation is one thing a consumer noticed, whether or not it could
// be read.
//
// # Why this is not just an Event
//
// A signal's presence and its payload are different facts, and cux acts
// on both separately. The supervisor records that a turn ended from the
// *presence* of a stop, before any decoding — and falls back to a
// default message when a rate-limit payload will not parse, rather than
// ignoring the rate limit.
//
// An Event cannot express that. It has a timestamp the producer supplied
// and a validity rule that rejects a zero one, deliberately: an event
// dated year 1 makes every staleness and idle threshold fire at once. So
// a payload that will not decode has no honest Event, and converting it
// to one anyway would be inventing the very field the failure denied.
//
// Observation keeps the two apart. Kind is always known — it comes from
// which signal arrived, not from its contents. Event is populated only
// when the payload decoded, and Decoded says which case this is so a
// consumer must choose rather than read a zero value as data.
type Observation struct {
	// Kind is what happened. Always set: it is which signal arrived, not
	// anything read out of it.
	Kind EventKind

	// Event is the decoded detail. Zero unless Decoded.
	Event Event

	// Decoded reports whether the payload parsed. False means the thing
	// happened and nothing more is known about it — which is still
	// information, and is why the observation exists at all.
	Decoded bool
}

// Observed reports a decoded event.
func Observed(e Event) Observation {
	return Observation{Kind: e.Kind, Event: e, Decoded: true}
}

// Unreadable reports that a kind occurred with a payload that would not
// parse.
func Unreadable(kind EventKind) Observation {
	return Observation{Kind: kind}
}
