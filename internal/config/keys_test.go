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

func keysByName(c Config) map[string]KeyInfo {
	out := map[string]KeyInfo{}
	for _, k := range Keys(c) {
		out[k.Key] = k
	}
	return out
}

// CFGKEY-001: no key advertises a default that Defaults() does not use.
//
// Scope, stated honestly: with Default and Current both rendered by one
// accessor, this cannot fail against the current implementation — the
// two sides reduce to the same expression. It is a structural guard
// against ONE future regression: re-introducing a hand-written literal in
// the Default column while Current stays accessor-derived, which is
// exactly the shape that drifted. The test that constrains today's code
// is TestEachKeyReadsItsOwnField below.
func TestAdvertisedDefaultsMatchDefaults(t *testing.T) {
	for _, k := range Keys(Defaults()) {
		if k.Default != k.Current {
			t.Errorf("key %q advertises default %q but Defaults() yields %q",
				k.Key, k.Default, k.Current)
		}
	}
}

// CFGKEY-002: the two keys that had drifted, asserted by name against
// literals.
//
// This is the one assertion with content independent of the accessors:
// it names the expected strings rather than deriving them, so an
// accessor that returned the wrong field for either key would fail here.
func TestPreviouslyDriftedDefaultsAreCorrect(t *testing.T) {
	got := keysByName(Defaults())
	for key, want := range map[string]string{
		"theme":                "claude",
		"update_check.enabled": "true",
	} {
		if got[key].Default != want {
			t.Errorf("key %q advertises default %q, want %q", key, got[key].Default, want)
		}
	}
}

// alternatives maps every settable key to a valid value that differs from
// its default. Used to prove each key's accessor reads its own field.
var alternatives = map[string]string{
	"thresholds.five_hour":         "85",
	"thresholds.seven_day":         "80",
	"strategy.kind":                "balanced",
	"strategy.order":               "a@x.test,b@x.test",
	"auto_switch_on_threshold":     "false",
	"auto_switch_on_rate_limit":    "false",
	"auto_rebalance":               "true",
	"auto_resume":                  "false",
	"auto_message":                 "something else",
	"wait_for_reset":               "false",
	"retry_on_api_error":           "false",
	"notify":                       "false",
	"poll_interval_seconds":        "30",
	"auto_swap_idle_after_seconds": "600",
	"update_check.enabled":         "false",
	"update_check.cadence_hours":   "12",
	"theme":                        "default",
	"attach":                       "true",
	"attach_input":                 "false",
}

// CFGKEY-003: every key's accessor reads that key's own field, and no
// other key's.
//
// This is the assertion deriving Default from Defaults() does NOT give
// us. Because one accessor now renders both columns, a copy-paste error
// — say attach's accessor returning c.AttachInput — corrupts Default and
// Current identically and is invisible to CFGKEY-001.
//
// Setting one key must move exactly one row: its own. A wrong-field
// accessor fails the first check (its row does not move) or the second
// (another row moves with it).
func TestEachKeyReadsItsOwnField(t *testing.T) {
	base := Defaults()
	before := keysByName(base)

	for key, alt := range alternatives {
		t.Run(key, func(t *testing.T) {
			changed, err := Set(base, key, alt)
			if err != nil {
				t.Fatalf("Set(%q, %q): %v", key, alt, err)
			}
			after := keysByName(changed)

			if after[key].Current == before[key].Current {
				t.Errorf("set %q to %q but its Current stayed %q — the accessor reads a different field",
					key, alt, after[key].Current)
			}
			for other := range before {
				if other == key {
					continue
				}
				if after[other].Current != before[other].Current {
					t.Errorf("setting %q also moved %q (%q -> %q) — two keys share one field",
						key, other, before[other].Current, after[other].Current)
				}
			}
		})
	}
}

// CFGKEY-004: the catalogue and the setter agree on the key set, and
// every row is well formed.
//
// Without the coverage half, TestEachKeyReadsItsOwnField could silently
// stop constraining a key that was dropped from `alternatives`.
func TestCatalogueIsWellFormedAndFullyCovered(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range Keys(Defaults()) {
		if k.Key == "" {
			t.Error("a key has an empty name")
			continue
		}
		if seen[k.Key] {
			t.Errorf("key %q appears more than once", k.Key)
		}
		seen[k.Key] = true

		if strings.TrimSpace(k.Description) == "" {
			t.Errorf("key %q has no description", k.Key)
		}
		if _, ok := alternatives[k.Key]; !ok {
			t.Errorf("key %q has no entry in `alternatives`, so nothing checks its accessor", k.Key)
		}
		// Every advertised key must be settable, or the catalogue is
		// telling users about a key `cux config set` rejects.
		if _, err := Set(Defaults(), k.Key, k.Current); err != nil {
			t.Errorf("Set(%q, %q) rejected the catalogue's own current value: %v", k.Key, k.Current, err)
		}
	}
	for key := range alternatives {
		if !seen[key] {
			t.Errorf("`alternatives` names %q, which the catalogue does not list", key)
		}
	}
}
