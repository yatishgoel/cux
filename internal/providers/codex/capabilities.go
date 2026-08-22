package codex

import (
	"context"
	"errors"
	"fmt"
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
	var malformed []int
	var rows int

	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rows++
		fields := strings.Fields(line)
		enabled, ok := false, false
		if len(fields) >= 3 {
			enabled, ok = parseBool(fields[len(fields)-1])
		}
		if !ok {
			// Without a trailing true/false there is no way to tell
			// where the stage ends, so the row is not guessed at.
			malformed = append(malformed, rows-1)
			continue
		}
		raw := strings.Join(fields[1:len(fields)-1], " ")
		features = append(features, Feature{
			// firstLine on BOTH, not just the stage. These strings go to
			// diagnostics, and a name is as good a place to hide an ANSI
			// escape as a stage is; sanitising one and not the other is
			// the hazard closed inconsistently.
			Name:     firstLine(fields[0]),
			Stage:    stages[raw], // absent -> StageUnrecognised
			RawStage: firstLine(raw),
			Enabled:  enabled,
		})
	}

	if len(features) == 0 {
		if len(malformed) > 0 {
			return nil, fmt.Errorf("codex: %s printed %d rows and none were readable",
				strings.Join(featuresArgv, " "), len(malformed))
		}
		return nil, fmt.Errorf("codex: %s printed nothing", strings.Join(featuresArgv, " "))
	}
	// One unreadable row, and it is the first, is a column header — an
	// ordinary thing for a table command to grow. Reporting that forever
	// would have every consumer discard a perfectly good answer because
	// Codex added a caption.
	//
	// Narrow on purpose: only the first row, only when nothing else is
	// unreadable. A genuinely broken first row alongside any other
	// failure is still reported.
	if len(malformed) == 1 && malformed[0] == 0 {
		return features, nil
	}
	// Some readable rows and some not is reported, not silently halved:
	// a caller told "42 features" when the binary listed 100 would draw
	// conclusions from a table it does not know is partial.
	if len(malformed) > 0 {
		return features, fmt.Errorf("codex: %d of %d rows from %s were unreadable",
			len(malformed), rows, strings.Join(featuresArgv, " "))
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

// Support projects one feature's observed state onto the neutral model.
//
// Lossy on purpose, and the loss is recoverable: Feature keeps Stage and
// RawStage, so a caller that needs the difference between "experimental"
// and "removed" reads the Feature. Support answers only the question the
// type exists to answer — how firmly is this established.
//
//   - stable and enabled is Supported;
//   - stable and disabled is ConfigGated. Exactly the documented
//     meaning: turning it on in Codex's config makes it available;
//   - experimental, under development and deprecated are Unsupported.
//     Not because they are absent — they are right there — but because
//     Support records what cux may build on, and the binary does not
//     promise these. A thing that may change or vanish next release is
//     not something to hang a swap on, and an earlier draft that mapped
//     them to ConfigGated said something false twice over: that cux
//     implements them, and that an ALREADY-ENABLED experimental feature
//     is waiting on configuration;
//   - removed is Unsupported;
//   - a stage cux does not recognise is Unresolved, not a guess.
func (f Feature) Support() provider.Support {
	switch f.Stage {
	case StageStable:
		if f.Enabled {
			return provider.Supported
		}
		return provider.ConfigGated
	case StageExperimental, StageUnderDevelopment, StageDeprecated, StageRemoved:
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
		// Last row wins, and it does not matter: Codex prints each
		// feature once. Noted so a future duplicate is a known
		// behaviour rather than a discovered one.
		seen[f.Name] = f
	}
	// "Not listed" only means "genuinely absent" when the whole table
	// was readable. With a partial table, a name's absence may simply
	// be the row cux could not parse — and reporting that as Unsupported
	// is the exact lie Unresolved exists to prevent, produced by the
	// very function whose doc promises otherwise.
	complete := err == nil
	for _, name := range want {
		f, ok := seen[name]
		switch {
		case ok:
			out[name] = f.Support()
		case complete:
			// The probe answered in full and this binary has no such
			// feature. That is a real "no".
			out[name] = provider.Unsupported
		default:
			out[name] = provider.Unresolved
		}
	}
	return out, err
}

// A feature that has been RENAMED is the one change that yields a
// confident falsehood rather than an error: the old name is simply not
// in a fully-readable table, so it reports Unsupported. There is no
// second source to catch it from here. Every other drift — a new stage,
// a reordered or extra column, colour, a translated table — degrades to
// Unresolved or to an outright error.
