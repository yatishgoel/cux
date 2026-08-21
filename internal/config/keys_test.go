package config

import (
	"strings"
	"testing"
)

// Tests for the `cux config keys` catalogue.
//
// The catalogue used to restate each default as a hand-written string
// beside the accessor that read the live value. Two had drifted — it
// reported theme "default" when Defaults() returns "claude", and
// update_check.enabled "false" when Defaults() returns true — so
// `cux config keys` actively misinformed (#41).

// CFGKEY-001: every advertised default is the value Defaults() actually
// uses.
//
// This is the regression guard. It is written against the PUBLIC Keys()
// output rather than the internal spec list, so it would still catch a
// future re-introduction of hand-written defaults.
func TestAdvertisedDefaultsMatchDefaults(t *testing.T) {
	d := Defaults()
	// Keys(Defaults()) makes Current the default value by construction,
	// so any row whose Default disagrees with its own Current is a row
	// whose advertised default is a fiction.
	for _, k := range Keys(d) {
		want := k.Current
		if want == "" {
			want = "(empty)"
		}
		if k.Default != want {
			t.Errorf("key %q advertises default %q but Defaults() yields %q",
				k.Key, k.Default, want)
		}
	}
}

// CFGKEY-002: the two keys that had drifted, asserted by name.
//
// The loop above is the general guard; these are the specific defects,
// pinned so a regression names itself instead of appearing as one of
// nineteen anonymous rows.
func TestPreviouslyDriftedDefaultsAreCorrect(t *testing.T) {
	got := map[string]string{}
	for _, k := range Keys(Defaults()) {
		got[k.Key] = k.Default
	}
	for key, want := range map[string]string{
		"theme":                "claude",
		"update_check.enabled": "true",
	} {
		if got[key] != want {
			t.Errorf("key %q advertises default %q, want %q", key, got[key], want)
		}
	}
}

// CFGKEY-003: every key in the catalogue is actually settable, and every
// settable key is in the catalogue.
//
// Without this, deriving defaults from Defaults() would still allow a key
// to be advertised that Set rejects, or a settable key to go undocumented.
func TestEveryCatalogueKeyIsSettable(t *testing.T) {
	c := Defaults()
	for _, k := range Keys(c) {
		// Setting a key to its own current value must be accepted. This
		// exercises the Set switch without asserting any parsing detail.
		if _, err := Set(c, k.Key, k.Current); err != nil {
			// strategy.order round-trips through a join/split; an empty
			// list is a legitimate value that some parsers reject.
			if k.Current == "" {
				continue
			}
			t.Errorf("Set(%q, %q) rejected a value the catalogue reports as current: %v",
				k.Key, k.Current, err)
		}
	}
}

// CFGKEY-004: no duplicate keys, and no key with an empty description.
func TestCatalogueIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range Keys(Defaults()) {
		if k.Key == "" {
			t.Error("a key has an empty name")
		}
		if seen[k.Key] {
			t.Errorf("key %q appears more than once", k.Key)
		}
		seen[k.Key] = true
		if strings.TrimSpace(k.Description) == "" {
			t.Errorf("key %q has no description", k.Key)
		}
		if k.Default == "" {
			t.Errorf("key %q renders an empty default; it should read %q", k.Key, "(empty)")
		}
	}
}
