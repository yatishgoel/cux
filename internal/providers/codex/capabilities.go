package codex

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/yatishgoel/cux/internal/provider"
)

// Asking the installed binary what it can do.
//
// # Why this oracle
//
// Phase 0 proposed diffing `codex app-server generate-json-schema` with
// and without --experimental. The installed binary has a better answer:
// `codex features list` prints its own feature table — name, stage, and
// effective state — for 100 features. That is the binary's own account
// of its own surface, which beats inferring one from a schema, and it
// costs 70ms with no network.
//
// # Why only `list`
//
// `codex features enable` and `codex features disable` WRITE config.toml.
// They are siblings of the one subcommand cux may run, and `--enable` /
// `--disable` also exist as options on `list` itself. So the argv is
// built from constants here and never from anything a caller passes;
// see TestTheProbeCanOnlyEverRunFeaturesList.
//
// Verified passive on 0.146.0: a full before/after snapshot of ~/.codex
// (excluding sessions, logs and cache, which Codex writes on its own
// schedule) was unchanged across `features list`, and auth.json stayed
// byte-identical.

// featuresArgv is the only command this file will run.
//
// A var so a test can prove the guard, never to let a caller choose.
var featuresArgv = []string{"features", "list"}

// Stage is where a feature sits in the binary's own lifecycle.
type Stage int

const (
	// StageUnrecognised is the zero value: a stage string this build of
	// cux has never seen.
	//
	// Zero on purpose. A new stage invented by a future Codex must not
	// land on whichever stage happens to be first in this list, and it
	// must not be treated as stable.
	StageUnrecognised Stage = iota
	StageStable
	StageExperimental
	StageUnderDevelopment
	StageDeprecated
	StageRemoved
)

// stages maps what the binary prints. Observed on 0.146.0: stable (33),
// removed (32), under development (30), deprecated (3), experimental (2).
var stages = map[string]Stage{
	"stable":            StageStable,
	"experimental":      StageExperimental,
	"under development": StageUnderDevelopment,
	"deprecated":        StageDeprecated,
	"removed":           StageRemoved,
}

func (s Stage) String() string {
	for name, st := range stages {
		if st == s {
			return name
		}
	}
	return "unrecognised"
}

// Feature is one row of the binary's own table.
type Feature struct {
	Name string

	// Stage is the parsed lifecycle position.
	Stage Stage

	// RawStage is what the binary actually printed.
	//
	// Kept because Stage cannot represent a value this build has not
	// seen, and "cux does not recognise the stage `preview`" is a far
	// more useful thing to be able to say than "unrecognised".
	RawStage string

	// Enabled is the effective state, which is the config's answer, not
	// the lifecycle's.
	Enabled bool
}

// Features asks the installed binary for its feature table.
//
// Read-only: it runs one subcommand that prints and exits.
func Features(ctx context.Context) ([]Feature, error) {
	path, err := resolve()
	if err != nil {
		if errors.Is(err, errNotInstalled) {
			return nil, errNotInstalled
		}
		return nil, err
	}
	out, err := run(ctx, path, featuresArgv...)
	if err != nil {
		return nil, err
	}
	return parseFeatures(out)
}

// parseFeatures reads the whitespace-aligned table.
//
// There is no --json. The columns are separated by runs of spaces and
// the STAGE CONTAINS A SPACE — "under development" is 30 of the 100
// rows on 0.146.0 — so a three-way split silently mis-parses nearly a
// third of the table. The name is the first field, the state is the
// last, and the stage is everything between.
func parseFeatures(out string) ([]Feature, error) {
	var features []Feature
	var malformed int

	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			malformed++
			continue
		}
		enabled, ok := parseBool(fields[len(fields)-1])
		if !ok {
			// Without a trailing true/false there is no way to tell
			// where the stage ends, so the row is not guessed at.
			malformed++
			continue
		}
		raw := strings.Join(fields[1:len(fields)-1], " ")
		features = append(features, Feature{
			Name:     fields[0],
			Stage:    stages[raw], // absent -> StageUnrecognised
			RawStage: firstLine(raw),
			Enabled:  enabled,
		})
	}

	if len(features) == 0 {
		if malformed > 0 {
			return nil, fmt.Errorf("codex: %s printed %d rows and none were readable",
				strings.Join(featuresArgv, " "), malformed)
		}
		return nil, fmt.Errorf("codex: %s printed nothing", strings.Join(featuresArgv, " "))
	}
	// Some readable rows and some not is reported, not silently halved:
	// a caller told "42 features" when the binary listed 100 would draw
	// conclusions from a table it does not know is partial.
	if malformed > 0 {
		return features, fmt.Errorf("codex: %d of %d rows from %s were unreadable",
			malformed, malformed+len(features), strings.Join(featuresArgv, " "))
	}
	return features, nil
}

func parseBool(s string) (bool, bool) {
	switch s {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// Support maps one feature's observed state onto the neutral model.
//
// Deliberately unflattering:
//
//   - stable and enabled is Supported;
//   - stable and disabled is ConfigGated — cux would have it if the user
//     turned it on, which is exactly what ConfigGated means;
//   - experimental and under-development are NOT the stable surface, and
//     a thing that may change or vanish next release is not something to
//     build a swap on. Reported as their own stage, never Supported;
//   - removed is Unsupported;
//   - a stage cux does not recognise is Unresolved, not a guess.
func (f Feature) Support() provider.Support {
	switch f.Stage {
	case StageStable:
		if f.Enabled {
			return provider.Supported
		}
		return provider.ConfigGated
	case StageExperimental, StageUnderDevelopment, StageDeprecated:
		// Present in the binary, not part of what it promises. Config
		// still gates it, so a caller can see it is reachable — but it
		// never reads as Supported.
		return provider.ConfigGated
	case StageRemoved:
		return provider.Unsupported
	case StageUnrecognised:
		return provider.Unresolved
	default:
		// Not reachable today, and deliberately not an optimistic
		// fallthrough: a Stage added without a case here answers
		// "cux could not resolve this", never "supported".
		return provider.Unresolved
	}
}

// Capabilities reports what this installation can do, by name.
//
// Every failure answers Unresolved rather than Unsupported. The two are
// equivalent to a caller deciding whether to act — both are false to
// Has — but they are different sentences to a caller reporting what cux
// knows, and "this binary does not have it" is a lie when the truth is
// "cux could not ask".
func Capabilities(ctx context.Context, want []string) (map[string]provider.Support, error) {
	out := make(map[string]provider.Support, len(want))
	for _, name := range want {
		out[name] = provider.Unresolved
	}

	features, err := Features(ctx)
	if err != nil && len(features) == 0 {
		return out, err
	}

	seen := make(map[string]Feature, len(features))
	for _, f := range features {
		seen[f.Name] = f
	}
	for _, name := range want {
		f, ok := seen[name]
		if !ok {
			// The probe answered and this binary has no such feature.
			// That is a real "no", unlike a probe that never ran.
			out[name] = provider.Unsupported
			continue
		}
		out[name] = f.Support()
	}
	return out, err
}

// Names returns the feature names, sorted, for diagnostics.
func Names(features []Feature) []string {
	out := make([]string, 0, len(features))
	for _, f := range features {
		out = append(out, f.Name)
	}
	sort.Strings(out)
	return out
}
