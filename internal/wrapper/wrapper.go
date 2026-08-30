// Package wrapper runs `claude` as a child process and orchestrates
// the v0.2 hook-driven swap flow:
//
//   - Claude Code's Stop / SessionStart / PostToolUseFailure hooks
//     write per-wrapper signal files via the `signals` package.
//   - The wrapper polls those signals while claude is alive.
//   - Threshold swaps wait for the next Stop signal, which fires only
//     after the turn's transcript has been flushed.
//   - Manual /switch and rate-limit swaps request a clean Claude exit
//     as soon as their signal is observed; at hard usage limits Claude
//     may not produce another Stop event.
//   - On exit the wrapper performs the swap and relaunches claude
//     with `--resume <session_id>`, so the conversation continues on
//     the new account.
//
// Stop gating remains the right behavior for proactive threshold swaps,
// while rate-limit and manual slash-command swaps must not depend on a
// future model turn that may never happen.
package wrapper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/config"
	"github.com/yatishgoel/cux/internal/history"
	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/ptyhost"
	"github.com/yatishgoel/cux/internal/registry"
	"github.com/yatishgoel/cux/internal/signals"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/strategy"
	"github.com/yatishgoel/cux/internal/switcher"
	"github.com/yatishgoel/cux/internal/usage"
	"golang.org/x/term"
)

const (
	envWrapped    = "CUX_WRAPPED"
	envWrapperPID = "CUX_WRAPPER_PID"

	pollInterval = 100 * time.Millisecond
	// How long the supervisor is willing to wait for a conversation
	// record to settle before relaunching. How the provider decides it
	// HAS settled — the stability window and poll interval — went with
	// the transcript layout in #62.
	transcriptWaitTimeout = 2 * time.Second
	resumeRetryExtraWait  = 500 * time.Millisecond
)

// crlfWriter translates \n to \r\n so wrapper narration renders
// correctly while the terminal is in raw mode for the PTY host.
type crlfWriter struct{ w io.Writer }

func (c crlfWriter) Write(p []byte) (int, error) {
	out := bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n"))
	if _, err := c.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// pending captures the reason the wrapper has decided a swap is needed.
// trigger is the user-facing label that ends up in the swap history;
// explicitTarget is the target requested by /switch (empty otherwise,
// meaning "rotate per strategy"); fromUsage captures the active
// account's usage at the moment the swap was decided so the history
// entry can record it.
type pending struct {
	trigger        history.Trigger
	reason         string
	explicitTarget string
	resumeMessage  string
	retryOnly      bool               // relaunch the same account; no swap
	fromUsage      usage.AccountUsage // best-effort snapshot
	fromKey        string             // cache key of the seat live when the swap was decided; lets a rate-limit swap tell "another session already moved us" from "still on the exhausted seat"
}

// Run executes the wrapper loop. argv is the args passed to the agent on
// the first launch (anything after `cux`); subsequent launches are
// `--resume <session_id>` until a clean exit.
//
// rt starts each attempt. It is constructed by the caller rather than
// resolved here, because choosing a runtime means choosing a provider,
// and that dispatch belongs at the one boundary allowed to know both the
// supervisor and the adapters. The supervisor is handed one and never
// asks which it is.
func Run(pctx provider.Context, rt Runtime, ss Sessions, es EventSource, argv []string, w io.Writer) (int, error) {
	// The provider arrives from the one boundary that establishes it and
	// is validated again here rather than trusted. A zero Context is what
	// a struct literal produces, and a supervisor that ran anyway would
	// be running for nobody.
	if err := pctx.Valid(); err != nil {
		return 1, err
	}
	// A nil runtime is a dispatch that fell through — the shape a
	// fail-open default would produce. Refusing here means the failure
	// is a message rather than a panic partway into a launch.
	if rt == nil {
		return 1, fmt.Errorf("wrapper: no runtime for provider %q", pctx.Provider)
	}
	if ss == nil {
		return 1, fmt.Errorf("wrapper: no session support for provider %q", pctx.Provider)
	}
	if es == nil {
		return 1, fmt.Errorf("wrapper: no event source for provider %q", pctx.Provider)
	}

	cfg, _ := config.Load() // garbage-config doesn't fail the wrapper; we just use defaults

	pid := os.Getpid()
	if err := os.MkdirAll(signals.Dir(), 0o700); err != nil {
		return 1, fmt.Errorf("wrapper: mkdir signals: %w", err)
	}
	// Wipe any leftover signals from a crashed prior run that
	// happened to have the same PID. PIDs recycle.
	signals.CleanupForPID(pid)
	defer signals.CleanupForPID(pid)
	defer os.Remove(paths.ReplayFlagFile(pid))
	if err := writeWrapperPID(pid); err != nil {
		fmt.Fprintf(w, "cux: warning: cannot publish wrapper pid: %v\n", err)
	}
	defer cleanupWrapperPID(pid)
	// Heartbeat: self-report what this wrapper is doing so that
	// `cux sessions` (and remote surfaces reading the same registry)
	// can show every concurrent session at a glance.
	// Which provider this process is. Recorded before the first
	// heartbeat so every registry write carries it, rather than relying
	// on one stamp surviving a read-modify-write.
	registry.SetProvider(pctx.Provider)
	registry.UpdateSelf(func(e *registry.Entry) { e.State = registry.StateRunning })
	defer registry.RemoveSelf()
	// Sweep entries left by wrappers that crashed or were killed, so the
	// sessions directory doesn't accumulate dead PIDs on a long-lived,
	// many-terminal machine (issue #39). Best-effort; never blocks launch.
	registry.PruneDead()

	// Attachable sessions: when stdin is a real terminal, run claude on
	// a wrapper-owned PTY and serve mirrors on a Unix socket. The PTY
	// outlives individual claude launches, so attached viewers ride
	// straight through account swaps. Non-TTY stdin (pipes, CI) keeps
	// the plain inherit-stdio path untouched.
	var host *ptyhost.Host
	if cfg.Attach && term.IsTerminal(int(os.Stdin.Fd())) {
		_ = os.MkdirAll(paths.AttachDir(), 0o700)
		// Crashed wrappers leave their sockets behind; sweep the dead
		// ones so attach surfaces never probe endpoints that can't answer.
		registry.ReapStaleAttachSockets()
		if h, err := ptyhost.New(paths.AttachSock(pid), cfg.AttachInput); err == nil {
			host = h
			defer host.Close()
			if old, rawErr := term.MakeRaw(int(os.Stdin.Fd())); rawErr == nil {
				defer func() { _ = term.Restore(int(os.Stdin.Fd()), old) }()
			}
			go host.Pump()
			// Wrapper narration ("cux: …" lines) goes to the real
			// terminal (raw mode needs CRLF) and to attached viewers.
			w = io.MultiWriter(crlfWriter{os.Stdout}, host.BroadcastWriter())
			registry.UpdateSelf(func(e *registry.Entry) { e.Attachable = true })
		} else {
			fmt.Fprintf(w, "cux: attach disabled: %v\n", err)
		}
	}

	// lastManualTarget holds the email the user explicitly switched to
	// within this wrapper session. Threshold auto-switch is suppressed
	// while the live account matches this value, so a manual choice is
	// not silently undone by usage-based rotation.
	var lastManualTarget string

	currentArgv := argv
	if shouldPreflightHardLimit(ss, argv) {
		_, _ = monitor.RefreshAll()
		if p, _ := evaluatePrelaunchHardLimitSwap(&cfg); p != nil {
			target, err := resolveTarget(p.explicitTarget, p.trigger, &cfg)
			if err != nil {
				fmt.Fprintf(w, "cux: %v — staying on current account\n", err)
			} else if res, err := switcher.SwitchTo(target); err != nil {
				fmt.Fprintf(w, "cux: prelaunch switch failed: %v\n", err)
			} else if !res.Applied() && !res.NeedsRestart() {
				// Not in effect and will not become so on its own. Do not
				// record or narrate it as a completed transition.
				fmt.Fprintf(w, "cux: prelaunch switch to %s could not be confirmed: %s\n",
					res.To.Email, res.Detail)
			} else {
				// NeedsRestart is fully satisfied here: nothing is running
				// yet and the child is about to start, so it will read
				// these credentials at launch. Treating it as unconfirmed
				// would leave a transition that definitely happens
				// unrecorded.
				fmt.Fprintf(w, "cux: %s on %s → switched to %s before resume\n",
					p.reason, res.From.Email, res.To.Email)
				lastManualTarget = ""
				setManualSwitchState("")
				appendPrelaunchHistory(res.From, res.To, p)
			}
		}
	} else {
		// One-shot background refresh so threshold checks have something
		// to work with on the first turn. Errors are ignored — a fresh
		// install with no usage data is fine; threshold logic falls back
		// to "no decision" rather than guessing. Coalesced: when many
		// terminals start together this is the burst that 429s the usage
		// endpoint (#39), and a reading a sibling took seconds ago is
		// exactly as good for a first-turn warm-up.
		//
		// Bounded to Run's lifetime (#120). The first version was a bare
		// goroutine, so a Run that returned early -- the child failing to
		// exec is the ordinary case -- left it loading the cache, polling
		// the network and writing usage-cache.json after its caller was
		// gone. Phase 9 made that worse than untidy: an active slot means
		// a Codex process rewriting auth.json in the same home this
		// refresh reads, and the writer cux most wants to reason about is
		// the one still running after nobody is watching.
		//
		// Cancelled, then WAITED for with a bound. Cancelling without
		// waiting leaves the same goroutine; waiting without a bound
		// makes exit hostage to a slow network poll.
		warmUpDone := make(chan struct{})
		warmUpCtx, cancelWarmUp := context.WithCancel(context.Background())
		go func() {
			defer close(warmUpDone)
			_, _ = monitor.RefreshAllCoalescedContext(warmUpCtx, refreshCoalesceWindow)
		}()
		defer func() {
			cancelWarmUp()
			select {
			case <-warmUpDone:
			case <-time.After(warmUpDrainLimit):
				// It did not stop in time. Reported nowhere and
				// deliberately: this is a best-effort warm-up whose
				// result nothing waits on, and a message on the way out
				// of a wrapper that has already printed the child's exit
				// is noise. What matters is that Run does not block.
			}
		}()
	}

	var resumeRetryPending bool
	// apiRetries counts consecutive same-account relaunches after API
	// failures; it scales the fibonacci backoff and resets whenever a
	// turn completes or claude exits for any other reason. There is no
	// upper bound by design: an unattended session should outlast even
	// a multi-hour outage, and a human can always Ctrl+C.
	var apiRetries int
	// inPlaceRetries scales a separate fibonacci backoff for the case
	// where a rate limit fires but no other seat has capacity and the
	// live seat still does (a transient usage-endpoint 429, or a
	// session/burst sub-cap that never moves the 5h/7d windows). We resume
	// on the live seat rather than stranding the session in wait-for-reset;
	// the backoff keeps a genuinely recurring cap from tight-looping (#21).
	// It is deliberately distinct from apiRetries, which the retry-only
	// path zeroes every iteration — a shared counter would collapse to a
	// constant ~10s relaunch.
	var inPlaceRetries int

	for {
		if seat, err := switcher.CurrentLiveEmail(); err == nil {
			registry.UpdateSelf(func(e *registry.Entry) {
				e.State = registry.StateRunning
				e.Seat = seat
				e.Detail = ""
			})
		}
		exitCode, sessionID, hadTurns, p, err := launch(ss, rt, es, currentArgv, pid, &cfg, lastManualTarget, host, w)
		if err != nil {
			return exitCode, err
		}
		if sessionID != "" {
			registry.UpdateSelf(func(e *registry.Entry) { e.SessionID = sessionID })
		}

		if p != nil && p.retryOnly {
			if hadTurns {
				apiRetries = 0
			}
			// A hard usage limit can reach us dressed as a generic API
			// failure: the classifier only sees error text, and Claude
			// Code's wording for the cap shifts between builds. Backoff is
			// the wrong tool for exhaustion — the account has no capacity
			// to retry into, and when the whole pool is out the reset
			// clocks are all known. Check fresh usage and, if the live
			// account is actually out, promote to the rate-limit path
			// (swap if anything is usable, else wait-for-reset sleeps
			// until the earliest known reset) instead of fixed-interval
			// relaunches that spin against a closed window until a human
			// returns.
			_, _ = monitor.RefreshAll()
			if isActiveHardLimited() {
				lk, _ := switcher.CurrentLiveCacheKey()
				fmt.Fprintf(w, "cux: that API failure is a usage limit on the live account — switching instead of retrying\n")
				p = &pending{trigger: history.TriggerRateLimit, reason: p.reason, fromUsage: snapshotActiveUsage(), fromKey: lk}
			}
		}
		if p != nil && p.retryOnly {
			delay := fibonacciDelay(apiRetries)
			apiRetries++
			fmt.Fprintf(w, "cux: API failure after claude's own retries (%s) — auto-continuing in %s (attempt %d)…\n",
				snippet(p.reason), shortDuration(delay), apiRetries)
			registry.UpdateSelf(func(e *registry.Entry) {
				e.State = registry.StateRetrying
				e.Detail = fmt.Sprintf("attempt %d, next try in %s", apiRetries, shortDuration(delay))
			})
			time.Sleep(delay)
			// A StopFailure implies a session existed and a turn was
			// attempted, so treat a hook-reported session as resumable
			// even without a completed turn.
			resumeRef, canResume := resumableSession(ss, sessionID, currentArgv, cfg.AutoResume, sessionID != "")
			// Preserve the user's original flags (e.g.
			// --dangerously-skip-permissions, --model) on the retry
			// relaunch, same as the swap path below (#11).
			var next []string
			if canResume {
				cwd, _ := os.Getwd()
				ss.AwaitTranscript(cwd, resumeRef, transcriptWaitTimeout)
				var err error
				if next, err = ss.ResumeArgv(argv, resumeRef, cfg.AutoMessage); err != nil {
					// Only reachable if the seam produced a session it
					// then refused to continue, which would be a bug in
					// the adapter rather than a user's problem. Start
					// fresh rather than relaunch into something wrong.
					fmt.Fprintf(w, "cux: cannot resume: %v\n", err)
					next, canResume = nil, false
				}
			}
			if canResume {
				currentArgv = next
				resumeRetryPending = true
			} else {
				currentArgv = argv
			}
			continue
		}
		apiRetries = 0

		if p == nil && resumeRetryPending && ss.NamesSession(currentArgv) && exitCode != 0 {
			resumeRetryPending = false
			cwd, _ := os.Getwd()
			// Deliberately the raw named session, not the usable one:
			// this argv is cux's own, so the value is always a real id,
			// and validating here would differ from what the settle wait
			// has always been given (RESUME-004).
			ref, _ := ss.NamedSession(currentArgv)
			if ref.ID == "" {
				ref = ss.Ref(sessionID)
			}
			time.Sleep(resumeRetryExtraWait)
			ss.AwaitTranscript(cwd, ref, transcriptWaitTimeout)
			continue
		}
		resumeRetryPending = false

		if p == nil {
			// No swap pending ⇒ user quit normally.
			if shouldPreflightHardLimit(ss, currentArgv) && isActiveHardLimited() {
				if msg := renderAllAccountsExhaustedMessage(&cfg); msg != "" {
					fmt.Fprintln(w, msg)
					fmt.Fprintln(w)
				}
			}
			// Print a cux-branded resume hint so the user knows to use
			// `cux --resume` (not `claude --resume`) to reconnect.
			if sessionID != "" {
				fmt.Fprintf(w, "cux --resume %s\n", sessionID)
			}
			return exitCode, nil
		}

		// Concurrent sessions all see the same rate limit at once: the
		// first wrapper through the lock swaps, and without this check
		// every other one would land on the freshly-switched, healthy
		// account and still swap again — one pointless hop per session,
		// burning through the whole pool. Refresh first so the verdict
		// uses current data, then skip the swap when the live account
		// already has room. Manual switches are never skipped.
		swapped := true
		var from, to store.Account
		if p.explicitTarget == "" &&
			(p.trigger == history.TriggerRateLimit || p.trigger == history.TriggerThreshold) {
			_, _ = monitor.RefreshAll()
			if acct, ok := liveAccountWithCapacity(&cfg); ok && skipSwapOnCapacity(p.trigger, acct.CacheKey(), p.fromKey) {
				fmt.Fprintf(w, "cux: %s already has capacity (another session may have swapped) — resuming without switching\n", acct.Email)
				from, to = acct, acct
				swapped = false
				// Another session moved us onto a healthy seat — the common
				// recovery under many concurrent sessions. Clear any in-place
				// backoff so a later limit on this fresh seat starts from zero.
				inPlaceRetries = 0
			}
		}

		cwd, _ := os.Getwd()
		if swapped {
			target, err := resolveTarget(p.explicitTarget, p.trigger, &cfg)
			if err != nil && cfg.WaitForReset && p.explicitTarget == "" &&
				(p.trigger == history.TriggerRateLimit || p.trigger == history.TriggerThreshold) {
				// No other seat has capacity. Before sleeping until a
				// reset, check whether the live seat itself still has real
				// 5h/7d room: a rate-limit signal can fire on a healthy
				// account — a transient 429 on the usage endpoint, or a
				// session/burst sub-cap that never moves the tracked
				// windows. Waiting there strands a usable session for the
				// whole outage (often days on a 7d cap) while the live seat
				// sits mostly free — the exact failure in issue #37. Resume
				// in place on a backoff instead; fall through to
				// wait-for-reset only when the live seat is out too.
				if acct, ok := liveAccountWithCapacity(&cfg); ok {
					if hadTurns {
						inPlaceRetries = 0
					}
					delay := fibonacciDelay(inPlaceRetries)
					inPlaceRetries++
					fmt.Fprintf(w, "cux: %s hit a limit but no other account has capacity and it still has room — retrying in place in %s…\n",
						acct.Email, shortDuration(delay))
					registry.UpdateSelf(func(e *registry.Entry) {
						e.State = registry.StateRetrying
						e.Detail = fmt.Sprintf("retrying in place, next try in %s", shortDuration(delay))
					})
					time.Sleep(delay)
					from, to, swapped, err = acct, acct, false, nil
				} else {
					target, err = waitForReset(p.trigger, &cfg, w)
				}
			}
			if swapped {
				// A real swap onto another seat is progress — clear any
				// in-place backoff carried over from earlier iterations.
				inPlaceRetries = 0
				if err != nil {
					fmt.Fprintf(w, "cux: %v — staying on current account\n", err)
					return exitCode, nil
				}

				registry.UpdateSelf(func(e *registry.Entry) { e.State = registry.StateSwapping })
				res, swapErr := switcher.SwitchTo(target)
				if swapErr != nil {
					fmt.Fprintf(w, "cux: switch failed: %v\n", swapErr)
					return 1, swapErr
				}
				from, to = res.From, res.To

				// SwitchTo returns an error for every non-applied outcome
				// except SwapNeedsRestart, so reaching here means the
				// change either is in effect or will be once the child is
				// relaunched below — which this path does unconditionally.
				// That relaunch IS the mechanism NeedsRestart asks for, so
				// the swap stands and is recorded either way.
				//
				// swapped deliberately stays true: it means "cux changed
				// the account", and the narration it drives names `to`.
				// Setting it false here would print "continuing on <to>",
				// naming an account the session is not on.
				if res.NeedsRestart() {
					fmt.Fprintf(w, "cux: %s adopts credentials at startup — the relaunch below applies the switch\n",
						to.Email)
				}

				// Append swap to the history log. Best-effort — a failure
				// here doesn't unwind the swap.
				//
				// Except for a rebalance, which is not merely a record:
				// recentlyRebalanced reads these entries to enforce the
				// drain-recovery cooldown, so a lost one silently disables
				// the anti-flap guard. Say so rather than hiding it.
				toUsageCache, _ := usage.LoadCache()
				if err := history.Append(swapHistoryEntry(from, to, p, sessionID, cwd, toUsageCache)); err != nil &&
					p.trigger == history.TriggerRebalance {
					fmt.Fprintf(w, "cux: could not record this recovery in swap history (%v) — "+
						"the anti-flap cooldown may not apply to the next one\n", err)
				}

				// Refresh both accounts' caches. The "from" entry now
				// represents the freshest reading we have; the "to" entry
				// will be updated again at the first Stop on the new
				// session, but doing it here gives `cux list` correct data
				// immediately.
				go func(from, to string) {
					_ = monitor.RefreshActive(from)
					_ = monitor.RefreshActive(to)
				}(from.Email, to.Email)
			}
		}

		// Update the manual-switch guard. A deliberate /switch sets the
		// guard; a rate-limit or threshold swap clears it (necessity wins).
		if p.trigger == history.TriggerManual {
			lastManualTarget = to.Email
			setManualSwitchState(to.Email)
		} else {
			lastManualTarget = ""
			setManualSwitchState("")
		}

		resumeRef, canResume := resumableSession(ss, sessionID, currentArgv, cfg.AutoResume, hadTurns)
		if canResume {
			// Only resume if at least one turn completed — an empty/just-started
			// session has no transcript content and claude rejects --resume for it.
			// This applies to all trigger types including manual /switch.
			switch {
			case !swapped:
				fmt.Fprintf(w, "cux: resuming on %s…\n", to.Email)
			case p.trigger == history.TriggerRateLimit:
				fmt.Fprintf(w, "cux: rate limit on %s → swapped to %s, resuming…\n", from.Email, to.Email)
			case p.trigger == history.TriggerManual:
				fmt.Fprintf(w, "cux: %s → %s, resuming…\n", from.Email, to.Email)
			default:
				fmt.Fprintf(w, "cux: %s → %s (%s), resuming…\n", from.Email, to.Email, p.reason)
			}
			ss.AwaitTranscript(cwd, resumeRef, transcriptWaitTimeout)
			// p.resumeMessage outranks cfg.AutoMessage, and is the only
			// branch that writes the replay flag.
			message := cfg.AutoMessage
			if p.resumeMessage != "" {
				message = p.resumeMessage
				// Write a one-shot flag so the UserPromptSubmit hook skips the
				// threshold check for this replayed prompt. Without this, if the
				// new account is also at/above the threshold the hook would block
				// the replayed prompt and trigger another switch — an infinite loop.
				_ = os.WriteFile(paths.ReplayFlagFile(pid), []byte("1"), 0o600)
			}
			next, err := ss.ResumeArgv(argv, resumeRef, message)
			if err != nil {
				fmt.Fprintf(w, "cux: cannot resume: %v\n", err)
				currentArgv = argv
			} else {
				currentArgv = next
				resumeRetryPending = true
			}
		} else {
			// No session to resume — Claude will start fresh (welcome screen).
			// Print the switch result so the user knows which account is now active.
			if swapped {
				fmt.Fprintf(w, "cux: switched to %s — now active\n", to.Email)
			} else {
				fmt.Fprintf(w, "cux: continuing on %s\n", to.Email)
			}
			currentArgv = argv
		}
	}
}

// swapHistoryEntry builds the history record for a completed swap.
//
// Extracted so the destination-usage lookup is testable: it used to be
// written inline as cache[to.Email], the only raw map index in the tree,
// and it silently missed every organization seat — whose CacheKey() is
// "uuid|org" — recording zero usage for the account just swapped to.
func swapHistoryEntry(from, to store.Account, p *pending, sessionID, cwd string, cache usage.Cache) history.Entry {
	toUsage, _ := cache.Lookup(to.CacheKey(), to.Email)
	return history.Entry{
		From:        from.Email,
		To:          to.Email,
		Trigger:     p.trigger,
		Reason:      p.reason,
		SessionID:   sessionID,
		CWD:         cwd,
		FromUsage5h: utilizationOrZero(p.fromUsage.FiveHour),
		FromUsage7d: utilizationOrZero(p.fromUsage.SevenDay),
		ToUsage5h:   utilizationOrZero(toUsage.FiveHour),
		ToUsage7d:   utilizationOrZero(toUsage.SevenDay),
	}
}

func utilizationOrZero(w *usage.Window) float64 {
	if w == nil {
		return 0
	}
	return w.Utilization
}

func writeWrapperPID(pid int) error {
	if err := os.MkdirAll(paths.RuntimeDir(), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(paths.ClaudePIDFile(), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

func cleanupWrapperPID(pid int) {
	b, err := os.ReadFile(paths.ClaudePIDFile())
	if err != nil {
		return
	}
	if strings.TrimSpace(string(b)) == strconv.Itoa(pid) {
		_ = os.Remove(paths.ClaudePIDFile())
	}
}

// setManualSwitchState persists the manual-switch target into state.json
// so that other running wrapper instances can also respect the user's choice.
// email="" clears the guard (called after rate-limit or threshold switches).
func setManualSwitchState(email string) {
	// Locked, like every other mutation of state.json. This used to be an
	// unlocked load-modify-save, so a concurrent SwitchTo — which does its
	// own load-modify-save under the lock — could have its write silently
	// discarded, rolling back ActiveSlot or losing a freshly added account
	// or alias.
	//
	// Best-effort by design: the manual-switch guard is a courtesy to other
	// sessions, and failing to record it must never break the swap that
	// just succeeded. A lock timeout therefore degrades to "guard not
	// recorded" rather than an error.
	_ = store.Mutate(func(st *store.State) error {
		st.ManualSwitchEmail = email
		if email != "" {
			st.ManualSwitchAt = time.Now().UTC()
		} else {
			st.ManualSwitchAt = time.Time{}
		}
		return nil
	})
}

// launch runs one attempt of the agent, polling for signals until it
// finishes. Returns the exit code, the session_id we observed (if any),
// whether at least one turn completed (Stop signal fired), and a non-nil
// pending struct if the wrapper has decided to swap.
//
// Everything provider-specific about starting and stopping the attempt
// is behind rt: which binary, how to read an exit status out of it, and
// what "ask it to stop" means. What stays here is cux's own — the
// CUX_WRAPPED / CUX_WRAPPER_PID contract that cux's hooks and /switch
// read, and every decision the poll loop makes.
//
// ss answers everything about the conversation: what argv means, how to
// continue a session, and what the provider left on disk. es answers
// what happened while it ran.
func launch(ss Sessions, rt Runtime, es EventSource, argv []string, wrapperPID int, cfg *config.Config, manualTarget string, host *ptyhost.Host, w io.Writer) (int, string, bool, *pending, error) {
	env := append(os.Environ(),
		envWrapped+"=1",
		envWrapperPID+"="+strconv.Itoa(wrapperPID),
	)
	sess, err := rt.Start(argv, env, host)
	if err != nil {
		return 1, "", false, nil, fmt.Errorf("wrapper: %w", err)
	}
	// Released after the attempt has finished, in the same place the
	// host's resize target used to be cleared — the loop below can still
	// be running when Wait returns, and clearing earlier would change
	// which process a concurrent resize nudges.
	defer sess.Close()

	var (
		mu        sync.Mutex
		sessionID string
		swap      *pending
	)
	var stopRequested atomic.Bool
	var hadTurns atomic.Bool // true once the first Stop signal fires
	act := newActivity(time.Now())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		t := time.NewTicker(pollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				step(wrapperPID, cfg, manualTarget, &mu, &sessionID, &swap, &stopRequested, &hadTurns, act, sess, es, w)
			}
		}
	}()

	exitCode, waitErr := sess.Wait()
	cancel()
	<-pollDone

	if waitErr != nil {
		return exitCode, sessionID, hadTurns.Load(), nil, waitErr
	}

	// Read state under the mutex, then drop it before doing any
	// filesystem work. The poll goroutine has exited at this point so
	// there is no current contender, but keeping I/O outside the lock
	// is the right discipline if anyone adds another reader later.
	mu.Lock()
	finalSessionID := sessionID
	finalSwap := swap
	mu.Unlock()

	if finalSessionID == "" {
		// Fall back to asking the provider what it most recently left
		// behind here, for older Claude Code versions where the
		// SessionStart hook may not have fired before exit.
		//
		// This used to be a direct scan of ~/.claude/projects/<cwd>,
		// which returned a Claude session id whoever had just run — a
		// provider with no hooks never populates sessionID at all, so
		// the branch would fire every attempt and adopt whatever Claude
		// session the user last had in this directory. #61 gated it on
		// the provider as a stopgap; the seam is the real answer, and
		// the gate is gone with it.
		if cwd, err := os.Getwd(); err == nil {
			if ref, ok := ss.Discover(cwd); ok {
				finalSessionID = ref.ID
			}
		}
	}
	return exitCode, finalSessionID, hadTurns.Load(), finalSwap, nil
}

// step is one tick of the poll loop. It consumes any signals present
// for this wrapper PID and updates state accordingly.
func step(
	wrapperPID int,
	cfg *config.Config,
	manualTarget string,
	mu *sync.Mutex,
	sessionID *string,
	swap **pending,
	stopRequested *atomic.Bool,
	hadTurns *atomic.Bool,
	act *activity,
	sess Session,
	src EventSource,
	w io.Writer,
) {
	// Everything pending, consumed, in the provider's priority order.
	//
	// Drained up front rather than read branch by branch, so ordering is
	// the source's answer and not a property of how this function is
	// laid out. The branches below still run in that same order, and
	// still return early once a stop is requested.
	//
	// What must not be lost to that early return is what the supervisor
	// LEARNED, as opposed to what it decided. Two things qualify, and
	// both are recorded here before any branch runs:
	//
	//   - that a turn happened, which is what makes the session
	//     resumable;
	//   - which session it was, which is what --resume needs.
	//
	// Neither can trigger anything; they are facts, not decisions. And
	// both arrive on the stop, whose branch an earlier stop request
	// skips — so leaving them there would discard the user's
	// conversation on exactly the swap meant to preserve it.
	//
	// Order is drain order, so a stop still overwrites a session-started
	// in the same tick, exactly as the two branches did in sequence.
	events := index(src.Drain(wrapperPID))
	for _, kind := range []provider.EventKind{provider.SessionStarted, provider.TurnCompleted} {
		e, decoded, ok := events.saw(kind)
		if !ok {
			continue
		}
		if kind == provider.TurnCompleted {
			hadTurns.Store(true)
		}
		if decoded && e.Session.ID != "" {
			mu.Lock()
			*sessionID = e.Session.ID
			mu.Unlock()
		}
	}

	// 2. Rate limit ⇒ mark a swap pending and ask Claude to exit now.
	//    At a hard usage cap there may be no later Stop event, so
	//    waiting for one can strand the user on the exhausted account.
	//    We consume the signal even when AutoSwitchOnRateLimit is
	//    false, so a stale signal doesn't trigger a swap once the user
	//    re-enables it.
	if e, decoded, ok := events.saw(provider.CapacityExhausted); ok {
		if cfg.AutoSwitchOnRateLimit {
			hasSwap := false
			mu.Lock()
			if *swap == nil {
				msg := "rate-limit error from API"
				if decoded && e.Detail != "" {
					msg = e.Detail
				}
				lk, _ := switcher.CurrentLiveCacheKey()
				*swap = &pending{trigger: history.TriggerRateLimit, reason: msg, fromUsage: snapshotActiveUsage(), fromKey: lk}
			}
			hasSwap = *swap != nil
			mu.Unlock()
			if hasSwap && stopRequested.CompareAndSwap(false, true) {
				go sess.Stop(w)
				return
			}
		} else {
			fmt.Fprintln(w, "cux: rate-limit hook fired but auto_switch_on_rate_limit is off; staying on current account")
		}
	}

	// 2b. Non-rate-limit API failure ⇒ relaunch the same account after
	//     a backoff. The turn is already dead (StopFailure fires only
	//     after Claude Code exhausted its own retries), so like the
	//     rate-limit case there may be no later Stop event to wait for.
	if e, decoded, ok := events.saw(provider.TurnFailed); ok {
		if cfg.RetryOnAPIError {
			hasSwap := false
			mu.Lock()
			if *swap == nil {
				msg := "API error after retries"
				if decoded && e.Detail != "" {
					msg = e.Detail
				}
				*swap = &pending{retryOnly: true, reason: msg}
			}
			hasSwap = *swap != nil
			mu.Unlock()
			if hasSwap && stopRequested.CompareAndSwap(false, true) {
				go sess.Stop(w)
				return
			}
		}
	}

	// 3. Manual /switch request from the slash command. Once the local
	//    slash command has run, there is no need to wait for another
	//    model turn before swapping.
	if e, _, ok := events.saw(provider.SwitchRequested); ok {
		// A payload that will not parse still switches, with no target
		// and no replayed prompt — the zero event is what the old
		// `p, _ := Decode...` produced, and the request itself is the
		// user's, not the payload's.
		hasSwap := false
		mu.Lock()
		if *swap == nil {
			reason := "user requested via /switch"
			if e.ResumePrompt != "" {
				reason = "prompt intercepted before threshold swap"
			}
			*swap = &pending{
				trigger:        history.TriggerManual,
				reason:         reason,
				explicitTarget: e.Target,
				resumeMessage:  e.ResumePrompt,
				fromUsage:      snapshotActiveUsage(),
			}
		}
		hasSwap = *swap != nil
		mu.Unlock()
		if hasSwap && stopRequested.CompareAndSwap(false, true) {
			go sess.Stop(w)
			return
		}
	}

	// 3b. Prompt submitted: the user is at the keyboard. Resets the idle
	//     clock, and marks a turn in flight when the prompt actually
	//     reached the model.
	if e, _, ok := events.saw(provider.PromptSubmitted); ok {
		mu.Lock()
		// Wall clock at consumption, not the payload's timestamp: this
		// is "when cux last saw a human", and a clock skew on the
		// producer must not make a session look idle.
		act.lastAt = time.Now()
		act.turnInFlight = e.Dispatched
		mu.Unlock()
		// Registry heartbeat. Before this, updatedAt only moved on a swap,
		// so `cux sessions` reported "running" identically for a session
		// working and one untouched for six days (#39).
		registry.UpdateSelf(func(e *registry.Entry) {})
	}

	// 4. Stop signal: a turn just ended cleanly.
	//
	// Order matters here. We refresh the active account's usage
	// synchronously *before* checking thresholds, so the threshold
	// decision uses the freshest data. The cost is one HTTP round-trip
	// (~150 ms) at turn-end, which is invisible against claude's own
	// turn latency. If we deferred the refresh to a goroutine the
	// threshold check would read stale data left from a prior Stop.
	if _, _, ok := events.saw(provider.TurnCompleted); ok {
		// hadTurns and the session id were recorded at the top of the
		// tick — they are what this event taught the supervisor, and an
		// earlier branch's early return must not cost them.
		mu.Lock()
		act.lastAt = time.Now()
		act.turnInFlight = false
		mu.Unlock()
		registry.UpdateSelf(func(e *registry.Entry) {})
		if email, err := switcher.CurrentLiveEmail(); err == nil {
			_ = monitor.RefreshActive(email)
		}
		mu.Lock()
		if *swap == nil && cfg.AutoSwitchOnThreshold {
			if p := evaluateThresholdSwap(cfg, manualTarget); p != nil {
				*swap = p
			}
		}
		// Drain-mode 5-hour recovery, evaluated only when nothing more
		// urgent is pending: a threshold swap says this seat is running
		// out, which outranks a preference for a different one.
		if *swap == nil {
			if p := evaluateRebalanceSwap(cfg, manualTarget); p != nil {
				*swap = p
			}
		}
		hasSwap := *swap != nil
		mu.Unlock()
		if hasSwap && stopRequested.CompareAndSwap(false, true) {
			go sess.Stop(w)
			return
		}
	}

	// 5. Idle migration: nobody is here, and this session is sitting on an
	//    account that is over threshold.
	//
	//    Both trigger paths above need an event from this session — a
	//    prompt, or a turn ending. A terminal left at an empty prompt
	//    produces neither, so its seat stayed frozen wherever it was at
	//    launch, however far past the threshold that seat drifted
	//    afterwards (#39). Moving it while nobody is waiting is also
	//    strictly cheaper than moving it on the prompt that starts real
	//    work, which is when it used to happen.
	if idleSwapDue(cfg, act, mu, swap) {
		// Coalesced across processes: with many idle terminals this must
		// not become one usage poll per terminal per check. Errors are
		// dropped on purpose — including a lock timeout under contention.
		// A missed idle migration costs nothing: the next tick retries, and
		// the turn-end path still catches this seat the moment anyone uses
		// the session.
		_, _ = monitor.RefreshAllCoalesced(idleRefreshCoalesce)
		mu.Lock()
		if *swap == nil {
			if p := evaluateThresholdSwap(cfg, manualTarget); p != nil {
				p.reason += " while idle"
				*swap = p
			}
		}
		hasSwap := *swap != nil
		mu.Unlock()
		if hasSwap && stopRequested.CompareAndSwap(false, true) {
			fmt.Fprintf(w, "\ncux: idle on an account over threshold — migrating now rather than when you come back\n")
			go sess.Stop(w)
			return
		}
	}
}

// idleSwapDue reports whether this tick should evaluate an idle migration,
// advancing the throttle when it does.
//
// Requires auto_resume. A rate-limit swap has to restart the session
// whatever the cost, but this one is cux's own initiative against a
// session the user has not touched — and relaunching without --resume
// would silently discard their conversation. Off means no idle migration.
func idleSwapDue(cfg *config.Config, act *activity, mu *sync.Mutex, swap **pending) bool {
	if cfg.AutoSwapIdleAfterSeconds <= 0 || !cfg.AutoSwitchOnThreshold || !cfg.AutoResume {
		return false
	}
	now := time.Now()
	mu.Lock()
	defer mu.Unlock()
	if *swap != nil {
		return false
	}
	// Cheap checks first, and the throttle last: everything above this is
	// an in-memory compare that costs nothing at the 100 ms poll rate, so
	// only the tick that is actually going to refresh usage and evaluate a
	// swap should consume the once-a-minute slot. Advancing earlier would
	// let a check that did no work — a session mid-turn, or one not yet
	// past its window — push the real evaluation a minute further out.
	idle, ok := act.idleFor(now)
	if !ok {
		return false
	}
	if idle < time.Duration(cfg.AutoSwapIdleAfterSeconds)*time.Second {
		return false
	}
	if now.Before(act.nextCheck) {
		return false
	}
	act.nextCheck = now.Add(idleCheckInterval)
	return true
}

// snapshotActiveUsage returns whatever the cache currently has for the
// live account so a swap entry can record where we were when we
// decided to leave. Best-effort; if the cache is empty the entry just
// shows zero usage which the history printer renders as "—".
func snapshotActiveUsage() usage.AccountUsage {
	email, _ := switcher.CurrentLiveEmail()
	cacheKey, err := switcher.CurrentLiveCacheKey()
	if err != nil {
		return usage.AccountUsage{}
	}
	cache, err := usage.LoadCache()
	if err != nil {
		return usage.AccountUsage{}
	}
	u, _ := cachedUsage(cache, cacheKey, email)
	return u
}

// evaluateThresholdSwap returns a pending if the active account's
// cached usage has crossed the configured thresholds. Returns nil
// when no swap is warranted, when the cache has no entry yet, or
// when no other account has spare capacity per strategy.
//
// manualTarget suppresses auto-switch when the live account was
// deliberately placed there by a /switch command (in this wrapper or
// any other — checked via state.ManualSwitchEmail). Necessity (rate
// limit) overrides this guard and clears it.
// evaluateRebalanceSwap implements drain-mode 5-hour recovery: return to
// a higher-priority account once its window has actually reset.
//
// Called only at a Stop signal, which is the one point where the
// transcript is flushed and no turn is in flight. cux must never break a
// turn for a hop nobody asked for.
//
// Every guard here exists because this swap is cux's own initiative —
// nothing is wrong with where the session is:
//
//   - off unless the user opted in (auto_rebalance)
//   - drain strategy only; ShouldRebalance refuses any other mode
//   - never while a manual switch is in force
//   - fresh usage, refreshed before deciding, because the entire claim is
//     that some other account recovered
//   - stale readings disqualify a candidate (ShouldRebalance enforces)
//   - scoped to the project's seat pool
//   - rate-limited by rebalanceCooldown so it cannot flap
//
// Returns nil when no recovery is warranted, which is the common case.
func evaluateRebalanceSwap(cfg *config.Config, manualTarget string) *pending {
	if !cfg.AutoRebalance || cfg.ResolvedStrategy() != strategy.KindDrain {
		return nil
	}
	// A manual switch is the user overriding cux. Honour it exactly as
	// the threshold path does: never hop away from a seat they chose.
	if manualTarget != "" {
		return nil
	}
	if st, err := store.Load(); err == nil && st.ManualSwitchEmail != "" {
		return nil
	}
	if recentlyRebalanced(time.Now()) {
		return nil
	}

	email, err := switcher.CurrentLiveEmail()
	if err != nil {
		return nil
	}
	cacheKey, err := switcher.CurrentLiveCacheKey()
	if err != nil {
		return nil
	}

	// The claim is about another account's recovery, so decide on data
	// fetched now rather than whatever the cache happens to hold.
	cache, _ := monitor.RefreshAll()
	if cache == nil {
		return nil
	}

	st, err := store.Load()
	if err != nil {
		return nil
	}
	pool := st.PoolForCwd()
	candidates := make([]strategy.Candidate, 0, len(pool))
	for _, a := range pool {
		candidates = append(candidates, strategy.Candidate{Email: a.Email, Slot: a.Slot, CacheKey: a.CacheKey()})
	}
	current := strategy.Candidate{Email: email, CacheKey: cacheKey}

	pick, ok := strategy.ShouldRebalance(
		cfg.ResolvedStrategy(), cfg.Strategy.Order, candidates, current,
		cache, cfg.Thresholds, time.Now(),
	)
	if !ok {
		return nil
	}

	return &pending{
		trigger:        history.TriggerRebalance,
		reason:         fmt.Sprintf("%s has recovered; returning to it", pick.Email),
		explicitTarget: pick.Identifier(),
		fromUsage:      snapshotActiveUsage(),
		fromKey:        cacheKey,
	}
}

// recentlyRebalanced reports whether a drain recovery happened inside the
// cooldown, reading the swap history so the answer survives the relaunch
// a recovery causes and is shared across concurrent sessions.
func recentlyRebalanced(now time.Time) bool {
	entries, err := history.Tail(historyScanForRebalance)
	if err != nil {
		// No history is not evidence of a recent rebalance.
		return false
	}
	for _, e := range entries {
		if e.Trigger != history.TriggerRebalance {
			continue
		}
		if now.Sub(e.Timestamp) < rebalanceCooldown {
			return true
		}
	}
	return false
}

// historyScanForRebalance bounds how far back the cooldown check reads.
// A busy pool can log many swaps inside one cooldown window.
const historyScanForRebalance = 50

func evaluateThresholdSwap(cfg *config.Config, manualTarget string) *pending {
	email, err := switcher.CurrentLiveEmail()
	if err != nil {
		return nil
	}

	// Read usage first — at hard limit (100%) necessity overrides any
	// manual-switch guard, so the guard must be evaluated after we know
	// whether this is a soft-threshold or hard-limit case.
	cache, err := usage.LoadCache()
	if err != nil || cache == nil {
		return nil
	}
	cacheKey, err := switcher.CurrentLiveCacheKey()
	if err != nil {
		return nil
	}
	u, ok := cachedUsage(cache, cacheKey, email)
	if !ok {
		return nil
	}
	now := time.Now()
	// A threshold swap is cux's own initiative against a session that is
	// working fine, and it costs a process restart. A reading too old to
	// describe the present cannot justify that — issue #39 is what paying
	// that cost on bad evidence looks like — and staying put is safe, so an
	// unverifiable reading means "do nothing". Part of why this is
	// tolerable: the reactive rate-limit path does not come through here,
	// so a session that genuinely hits a cap still recovers.
	if u.StaleReading(now) {
		return nil
	}
	over, reason := usage.IsOverThresholdAt(u, cfg.Thresholds, now)
	if !over {
		return nil
	}

	// Hard-limit check: 5h or 7d at exactly 100% → bypass both guards.
	// At soft-threshold triggers we still respect manual choices.
	atHardLimit := isHardLimitUsage(u.Settled(now))
	if !atHardLimit {
		// Layer 1: in-wrapper guard.
		if manualTarget != "" && email == manualTarget {
			return nil
		}
		// Layer 2: cross-wrapper guard — another session manually placed
		// this account here; respect their choice.
		if st, err := store.Load(); err == nil {
			if st.ManualSwitchEmail == email && !st.ManualSwitchAt.IsZero() {
				return nil
			}
		}
	}

	state, err := store.Load()
	if err != nil {
		return nil
	}
	pool := state.PoolForCwd()
	candidates := make([]strategy.Candidate, 0, len(pool))
	for _, a := range pool {
		candidates = append(candidates, strategy.Candidate{Email: a.Email, Slot: a.Slot, CacheKey: a.CacheKey()})
	}
	current := strategy.Candidate{Email: email, CacheKey: cacheKey}
	if _, ok := cache[cacheKey]; !ok {
		if _, emailOK := cache[email]; emailOK {
			current.CacheKey = email
		}
	}
	pick, ok := strategy.PickNext(cfg.ResolvedStrategy(), cfg.Strategy.Order, candidates,
		current, cache, cfg.Thresholds, time.Now())
	if !ok {
		// Nothing to swap to — let claude continue on the maxed-out
		// account; the rate-limit hook will catch the actual cap.
		return nil
	}
	return &pending{
		trigger:        history.TriggerThreshold,
		reason:         reason,
		explicitTarget: pick.Identifier(),
		fromUsage:      u,
	}
}

// shouldPreflightHardLimit reports whether this launch should check for
// a hard usage limit before starting.
//
// Only when the user is continuing a conversation. A fresh launch that
// lands on an exhausted account shows Claude's own limit message and the
// user picks up from there; a resume that lands on one has a transcript
// waiting behind a wall, which is what the preflight swap exists to
// avoid.
//
// It asks the seam rather than reading argv, so "the user is continuing
// something" stays one question with one answer per provider.
func shouldPreflightHardLimit(ss Sessions, argv []string) bool {
	return ss.NamesSession(argv)
}

func evaluatePrelaunchHardLimitSwap(cfg *config.Config) (*pending, string) {
	p := evaluateThresholdSwap(cfg, "")
	if p != nil && isHardLimitUsage(p.fromUsage) {
		p.trigger = history.TriggerRateLimit
		p.reason = p.reason + " before launch"
		return p, ""
	}

	if isActiveHardLimited() {
		if msg := renderAllAccountsExhaustedMessage(cfg); msg != "" {
			return nil, msg
		}
	}
	return nil, ""
}

func isHardLimitUsage(u usage.AccountUsage) bool {
	return (u.FiveHour != nil && u.FiveHour.Utilization >= 100) ||
		(u.SevenDay != nil && u.SevenDay.Utilization >= 100)
}

func appendPrelaunchHistory(from, to store.Account, p *pending) {
	cwd, _ := os.Getwd()
	toUsageCache, _ := usage.LoadCache()
	toUsage, _ := cachedUsage(toUsageCache, to.CacheKey(), to.Email)
	_ = history.Append(history.Entry{
		From:        from.Email,
		To:          to.Email,
		Trigger:     p.trigger,
		Reason:      p.reason,
		CWD:         cwd,
		FromUsage5h: utilizationOrZero(p.fromUsage.FiveHour),
		FromUsage7d: utilizationOrZero(p.fromUsage.SevenDay),
		ToUsage5h:   utilizationOrZero(toUsage.FiveHour),
		ToUsage7d:   utilizationOrZero(toUsage.SevenDay),
	})
}

func isActiveHardLimited() bool {
	email, err := switcher.CurrentLiveEmail()
	if err != nil {
		return false
	}
	cacheKey, err := switcher.CurrentLiveCacheKey()
	if err != nil {
		cacheKey = email
	}
	cache, err := usage.LoadCache()
	if err != nil {
		return false
	}
	u, ok := cachedUsage(cache, cacheKey, email)
	if !ok || u.StaleReading(time.Now()) {
		// Refusing to launch, or announcing an exhausted pool, on a reading
		// nobody can vouch for is the #37 failure mode. Unknown is not
		// exhausted.
		return false
	}
	return isHardLimitUsage(u.Settled(time.Now()))
}

// waitForReset blocks until a managed account is usable again, then
// returns it. Reached only when every account is exhausted — and an
// unattended session must ride that out, not die. The reset clocks are
// known, so the first sleep already spans the whole outage (plus slack
// for clock skew and server-side rounding); rounds where the cache is
// stale or no reset clock is published yet re-check on the poll cadence
// instead of giving up. It used to abort after a fixed number of
// attempts, which in practice meant a handful of short waits followed
// by "accounts still exhausted" and a dead session — exactly the
// stranding this function exists to prevent. The only unrecoverable
// exit left is when every pooled account needs a fresh login: no amount
// of waiting fixes revoked credentials.
const (
	// waitPollInterval is how often a sleeping waitForReset re-reads
	// the shared cache for capacity another session may have created,
	// and the re-check cadence while no reset clock is known.
	waitPollInterval = time.Minute
	// resetSlack pads each sleep so we wake after the API-side window
	// has actually rolled over, not in the same second it should.
	resetSlack = 90 * time.Second
	// resetBuffer is extra margin on top of resetSlack so a resume lands
	// a bit after the reset rather than exactly on it.
	resetBuffer = time.Minute
	// refreshCoalesceWindow is how recent a sibling's usage poll must be
	// for a startup warm-up to reuse it instead of hitting the API. Kept
	// well under waitPollInterval so no freshness-sensitive caller could
	// ever be starved of a current reading by coalescing.
	refreshCoalesceWindow = 20 * time.Second

	// warmUpDrainLimit bounds how long Run waits for the startup usage
	// warm-up after cancelling it (#120).
	//
	// Short, because nothing waits on the result: the value is a cache
	// entry the next turn would have refreshed anyway. Non-zero,
	// because the goroutine holds the usage lock and writes the cache,
	// and a wrapper that exits while that is in flight is the shape
	// that produced the cross-test cache corruption the issue records.
	warmUpDrainLimit = 2 * time.Second

	// idleCheckInterval is how often an otherwise-quiet wrapper evaluates
	// itself for idle migration. The signal poll runs every 100 ms; this
	// throttle is what keeps a feature that only matters on the scale of
	// minutes from doing anything at that cadence.
	idleCheckInterval = time.Minute
	// idleRefreshCoalesce must be >= idleCheckInterval. This is the only
	// path that adds a network call to a wrapper with nothing happening,
	// so the window is what stops N idle terminals from becoming N usage
	// polls a minute — the endpoint 429s that #39 was partly filed for.
	// Larger than the check interval means a terminal cannot trigger more
	// than one sweep per window no matter how the ticks line up.
	idleRefreshCoalesce = 2 * time.Minute

	// rebalanceCooldown is the minimum gap between two drain-mode
	// recoveries. Without it a seat that recovers and is immediately
	// pushed back over its threshold produces a swap on every turn.
	//
	// Read from the swap history rather than kept in memory, deliberately:
	// a recovery ends in a process relaunch, so an in-process timer would
	// reset exactly when it is needed, and concurrent sessions would each
	// keep their own.
	rebalanceCooldown = 15 * time.Minute
)

// activity is the wrapper's model of whether a human is present, kept for
// the lifetime of one claude launch.
//
// The wrapper sees only hook signals, and until #39 none of them said "the
// user typed something" — so a session parked at an empty prompt and one
// twenty minutes into a turn looked identical. Both would have been
// migrated by an idle check reading time-since-last-Stop, and restarting
// the second kills live work.
//
// Owned by the single poll goroutine. The mutex taken around reads and
// writes below is the one that already guards `swap` in the same critical
// sections — it is not making `activity` safe for a second reader, and
// anyone adding one should not assume it does.
type activity struct {
	lastAt time.Time
	// turnInFlight vetoes migration outright. It is set by a prompt that
	// goes to the model and cleared by the Stop that ends it. If a turn
	// dies without a Stop it stays set and this session simply never
	// migrates: the safe direction, and the next completed turn clears it.
	turnInFlight bool
	nextCheck    time.Time
}

func newActivity(now time.Time) *activity {
	// Launch counts as activity, so a fresh terminal gets the full idle
	// window before it can be moved. A wrapper started and never touched
	// becomes eligible one window later, which is the case in #39: those
	// terminals were pinned to a capped seat from launch.
	return &activity{lastAt: now, nextCheck: now.Add(idleCheckInterval)}
}

// idleFor reports how long the session has been without a prompt or a
// completed turn. A turn in flight is never idle, whatever the clock says.
func (a *activity) idleFor(now time.Time) (time.Duration, bool) {
	if a.turnInFlight {
		return 0, false
	}
	return now.Sub(a.lastAt), true
}

func waitForReset(trigger history.Trigger, cfg *config.Config, w io.Writer) (string, error) {
	for {
		// Check first, then time. Refresh from the API so the verdict and
		// the reset clock use current data — never a stale cache whose
		// resets_at may already be in the past (which used to yield a
		// bogus ~2-minute countdown and the wrong account).
		_, _ = monitor.RefreshAll()
		if target, err := resolveTarget("", trigger, cfg); err == nil {
			return target, nil // something is usable now — resume, no timer
		}

		state, err := store.Load()
		if err != nil {
			return "", err
		}
		cache, _ := usage.LoadCache()
		readyAt, email, ok := nextAvailability(state.PoolForCwd(), cache, cfg.Thresholds, time.Now())
		if !ok {
			if allTokensExpired(state.PoolForCwd(), cache) {
				return "", errors.New("every account needs a fresh login (`cux add`) — waiting cannot help")
			}
			// No usable reset clock yet — the cache is catching up after
			// a roll-over, or the API hasn't published one. Time heals
			// this; re-check shortly instead of abandoning the session.
			fmt.Fprintf(w, "\r\033[Kcux: all accounts exhausted; no reset clock known yet — re-checking in %s…", shortDuration(waitPollInterval))
			registry.UpdateSelf(func(e *registry.Entry) {
				e.State = registry.StateWaitingReset
				e.Detail = "waiting for a reset clock"
			})
			time.Sleep(waitPollInterval)
			continue
		}
		// resetSlack pads past the reset; add another minute of margin so
		// we resume a bit after the window rolls over rather than the
		// instant it should, avoiding an immediate re-hit on clock skew or
		// server-side rounding. Round(0) strips the monotonic clock reading
		// so the countdown is measured against the wall clock — it keeps
		// counting across a laptop sleep instead of freezing (Go timers use
		// the monotonic clock, which pauses while the system is asleep).
		d := time.Until(readyAt) + resetSlack + resetBuffer
		if d < resetSlack+resetBuffer {
			d = resetSlack + resetBuffer
		}
		deadline := time.Now().Add(d).Round(0)
		resumeClock := deadline.Format("3:04 PM")
		fmt.Fprintf(w, "cux: all accounts exhausted. %s reaches its reset first — resuming at %s (in %s).\n",
			email, resumeClock, countdownRemaining(time.Until(deadline)))
		registry.UpdateSelf(func(e *registry.Entry) {
			e.State = registry.StateWaitingReset
			e.Detail = fmt.Sprintf("resuming at %s (%s left)", resumeClock, countdownRemaining(time.Until(deadline)))
		})
		// Count down against the wall-clock deadline (re-read every tick,
		// so a system sleep can't freeze it). Tick every second in the last
		// ten minutes so the seconds visibly count down, otherwise once a
		// minute. Refresh + probe at most once per poll interval (wall-clock
		// gated, so it also fires promptly after a sleep) so we resume the
		// moment an account resets without hammering the API each tick.
		lastRefresh := time.Now().Round(0)
		for {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			fmt.Fprintf(w, "\r\033[Kcux: resuming at %s · %s remaining…", resumeClock, countdownRemaining(remaining))
			tick := waitPollInterval
			if remaining < 10*time.Minute {
				tick = time.Second
			}
			time.Sleep(min(tick, remaining))
			if time.Now().Sub(lastRefresh) >= waitPollInterval {
				lastRefresh = time.Now().Round(0)
				_, _ = monitor.RefreshAll()
				if target, err := resolveTarget("", trigger, cfg); err == nil {
					fmt.Fprintf(w, "\ncux: %s has capacity — resuming\n", target)
					return target, nil
				}
			}
		}
		fmt.Fprintln(w) // close the in-place countdown line before relaunch output
		// Deadline reached — loop back to the check-first refresh above.
		// If the account still reads exhausted (server-side rounding,
		// cache lag), the next round computes a fresh deadline from
		// fresh data rather than giving up.
	}
}

// allTokensExpired reports whether waiting is provably futile: every
// pooled account's credentials are known-expired, so no reset clock
// will ever tick capacity back. Accounts with no usage data yet count
// as healable — the next refresh may fill them in. An empty pool has
// nothing to wait for.
func allTokensExpired(accounts map[int]store.Account, cache usage.Cache) bool {
	if len(accounts) == 0 {
		return true
	}
	now := time.Now()
	for _, a := range accounts {
		u, found := cachedUsage(cache, a.CacheKey(), a.Email)
		if !found || !u.TokenExpired {
			return false
		}
		// "Waiting cannot help" ends the session, so it has to be provable.
		// A TokenExpired flag from a poll days ago proves nothing about now:
		// the user may have logged back in since, and the refresh that would
		// show it is the very thing failing. Treat it as healable and keep
		// waiting — waitForReset re-polls every round.
		if u.StaleReading(now) {
			return false
		}
	}
	return true
}

// liveAccountWithCapacity returns the managed account currently
// holding the live credentials, when it still has switch capacity
// under the configured thresholds. ok is false when the live account
// is unmanaged, has no usage data yet, or is out of room — callers
// then proceed with a normal swap.
// skipSwapOnCapacity decides whether a pending swap may be skipped
// because the live account already reports capacity. A rate-limit signal
// is ground truth about the seat that triggered it: the API just refused
// it, so its utilisation numbers (a session cap, a burst cap, or a
// per-model Opus/Sonnet cap need not move the 5h/7d figures) cannot be
// trusted to say "usable". Skipping is therefore only safe on a
// rate-limit when the live seat is a DIFFERENT one than the one that hit
// the limit — i.e. another concurrent session already swapped us onto a
// healthy seat (#21). If the live seat is still the rate-limited one (or
// we couldn't identify it), we must swap away or wait — never resume in
// place, which loops forever on the exhausted account. Threshold swaps
// are proactive (no hard limit was hit), so capacity there is real.
func skipSwapOnCapacity(trigger history.Trigger, liveKey, rateLimitedKey string) bool {
	if trigger == history.TriggerRateLimit {
		return rateLimitedKey != "" && liveKey != "" && liveKey != rateLimitedKey
	}
	return true
}

func liveAccountWithCapacity(cfg *config.Config) (store.Account, bool) {
	email, err := switcher.CurrentLiveEmail()
	if err != nil || email == "" {
		return store.Account{}, false
	}
	state, err := store.Load()
	if err != nil {
		return store.Account{}, false
	}
	// Find the seat holding the live credentials by cache key first —
	// emails are not unique (the same address can hold a personal
	// subscription and one seat per org); email is the legacy fallback.
	liveKey, _ := switcher.CurrentLiveCacheKey()
	var acct store.Account
	found := false
	if liveKey != "" && liveKey != email {
		for _, a := range state.Accounts {
			if a.CacheKey() == liveKey {
				acct, found = a, true
				break
			}
		}
	}
	if !found {
		slot := state.FindByEmail(email)
		if slot == 0 {
			return store.Account{}, false
		}
		acct = state.Accounts[slot]
	}
	cache, _ := usage.LoadCache()
	u, ok := cachedUsage(cache, acct.CacheKey(), acct.Email)
	if !ok || u.TokenExpired {
		return store.Account{}, false
	}
	// accountHasSwitchCapacity looks the entry up by one key only;
	// hand it whichever key actually holds the data.
	key := acct.CacheKey()
	if _, exists := cache[key]; !exists {
		key = acct.Email
	}
	if !accountHasSwitchCapacity(cache, key, cfg) {
		return store.Account{}, false
	}
	return acct, true
}

// nextAvailability returns the earliest instant any account becomes
// usable again and which account that is. An account's ready time is
// the latest reset among its over-threshold windows — a 5h reset does
// not help while the 7d window is still capped. Accounts whose binding
// window carries no reset stamp are skipped: there is nothing to wait
// for. ok is false when no account has a known ready time.
func nextAvailability(
	accounts map[int]store.Account,
	cache usage.Cache,
	thresholds usage.Thresholds,
	now time.Time,
) (time.Time, string, bool) {
	var best time.Time
	var bestEmail string
	for _, acct := range accounts {
		u, found := cachedUsage(cache, acct.CacheKey(), acct.Email)
		if !found || u.TokenExpired {
			continue
		}
		readyAt := now
		blocked := false
		unknown := false
		for _, wc := range []struct {
			win *usage.Window
			cap int
		}{
			{u.FiveHour, thresholds.FiveHour},
			{u.SevenDay, thresholds.SevenDay},
		} {
			if wc.win == nil || wc.win.Utilization < float64(wc.cap) {
				continue
			}
			blocked = true
			if wc.win.ResetsAt == nil {
				unknown = true
				break
			}
			if wc.win.ResetsAt.After(readyAt) {
				readyAt = *wc.win.ResetsAt
			}
		}
		// An account under every threshold has capacity right now — there
		// is nothing to wait for. Naming it as the one that "reaches its
		// reset first" hands back a now-ish deadline that resetSlack pads
		// into a bogus ~2½-minute countdown, and since it never actually
		// gains capacity by waiting the session relaunches into the same
		// verdict forever (issue #37: a 7%-utilised seat named as earliest
		// reset). Skip it. Skip too when a capped window carries no reset
		// stamp, or its reset already lies in the past (cache lag after a
		// roll-over) — a re-poll on the wait cadence heals both, whereas a
		// stale past timestamp would produce the same sub-slack deadline.
		if !blocked || unknown || !readyAt.After(now) {
			continue
		}
		if bestEmail == "" || readyAt.Before(best) {
			best = readyAt
			bestEmail = acct.Email
		}
	}
	return best, bestEmail, bestEmail != ""
}

func cachedUsage(cache usage.Cache, cacheKey, email string) (usage.AccountUsage, bool) {
	return cache.Lookup(cacheKey, email)
}

func renderAllAccountsExhaustedMessage(cfg *config.Config) string {
	state, err := store.Load()
	if err != nil || len(state.Accounts) == 0 {
		return ""
	}
	cache, err := usage.LoadCache()
	if err != nil {
		return ""
	}

	var b strings.Builder
	b.WriteString("cux: all managed accounts are exhausted\n")
	b.WriteString("cux: no Claude usage is available right now.\n\n")
	b.WriteString("Accounts:\n")

	var nextEmail string
	var nextReset *time.Time
	for _, slot := range state.SortedSlots() {
		acct := state.Accounts[slot]
		u, _ := cachedUsage(cache, acct.CacheKey(), acct.Email)
		reset := availabilityReset(u)
		b.WriteString(fmt.Sprintf("  [%02d] %s  5h:%s  7d:%s", slot, acct.Email, pct(u.FiveHour), pct(u.SevenDay)))
		if reset != nil {
			b.WriteString("  available in " + shortDuration(time.Until(*reset)))
			if nextReset == nil || reset.Before(*nextReset) {
				t := *reset
				nextReset = &t
				nextEmail = acct.Email
			}
		} else if accountHasSwitchCapacity(cache, acct.CacheKey(), cfg) {
			b.WriteString("  available now")
		} else {
			b.WriteString("  reset unknown")
		}
		b.WriteString("\n")
	}

	if nextReset != nil {
		b.WriteString(fmt.Sprintf("\nNext available account: %s in %s\n", nextEmail, shortDuration(time.Until(*nextReset))))
	} else {
		b.WriteString("\nNext available account: unknown; run `cux usage refresh` later.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func availabilityReset(u usage.AccountUsage) *time.Time {
	if u.SevenDay != nil && u.SevenDay.Utilization >= 100 {
		return u.SevenDay.ResetsAt
	}
	if u.FiveHour != nil && u.FiveHour.Utilization >= 100 {
		return u.FiveHour.ResetsAt
	}
	return nil
}

func pct(w *usage.Window) string {
	if w == nil {
		return "--"
	}
	return fmt.Sprintf("%.0f%%", w.Utilization)
}

// countdownRemaining formats the wait-for-reset countdown: minute
// granularity normally, but seconds once under ten minutes so the final
// stretch visibly ticks down (e.g. "9m 53s", "45s").
func countdownRemaining(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= 10*time.Minute {
		return shortDuration(d)
	}
	d = d.Round(time.Second)
	m := int(d / time.Minute)
	s := int(d % time.Minute / time.Second)
	if m > 0 {
		return fmt.Sprintf("%dm %02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func shortDuration(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// resolveTarget converts the wrapper's pending decision into the
// account identifier the switcher package accepts.
//
// Order of preference:
//  1. The explicit target (/switch typed an email or slot).
//  2. strategy.PickNext under the configured kind/order — for
//     manual/rate-limit/threshold triggers without an explicit target.
//  3. Capacity-aware rotation as a last-resort fallback when strategy
//     returns no candidate, e.g. Manual mode or sparse fresh-install
//     usage data.
func resolveTarget(explicit string, trigger history.Trigger, cfg *config.Config) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	state, err := store.Load()
	if err != nil {
		return "", err
	}
	// Rotation draws from the project pool for this directory (the full
	// account list when no project claims it). Explicit targets bypass
	// this function entirely — a human naming a seat outranks the
	// project boundary.
	pool := state.PoolForCwd()
	if len(pool) < 2 {
		return "", errors.New("only one account is available here; nothing to rotate to")
	}
	current, _ := switcher.CurrentLiveEmail()
	currentCacheKey, _ := switcher.CurrentLiveCacheKey()
	if currentCacheKey == "" {
		currentCacheKey = current
	}

	// Try strategy first.
	cache, _ := usage.LoadCache()
	if cache == nil {
		cache = usage.Cache{}
	}
	candidates := make([]strategy.Candidate, 0, len(pool))
	for _, a := range pool {
		candidates = append(candidates, strategy.Candidate{Email: a.Email, Slot: a.Slot, CacheKey: a.CacheKey()})
	}
	// In manual mode strategy.PickNext returns ok=false, but a manual
	// trigger with no explicit target still means "rotate" — fall
	// through to bare rotation in that case.
	kind := cfg.ResolvedStrategy()
	if trigger == history.TriggerManual && kind == strategy.KindManual {
		return rotateFallback(state, cache, cfg)
	}
	if pick, ok := strategy.PickNext(kind, cfg.Strategy.Order, candidates,
		strategy.Candidate{Email: current, CacheKey: currentCacheKey}, cache, cfg.Thresholds, time.Now()); ok {
		return pick.Identifier(), nil
	}
	return rotateFallback(state, cache, cfg)
}

// rotateFallback walks store's rotation order, but still refuses accounts
// that are known to have no capacity. Missing usage is treated as usable so
// fresh installs can rotate before the first refresh completes.
func rotateFallback(state *store.State, cache usage.Cache, cfg *config.Config) (string, error) {
	pool := state.PoolForCwd()
	for _, slot := range rotationSlots(state) {
		acct, ok := pool[slot]
		if !ok || slot == state.ActiveSlot {
			continue
		}
		if accountHasSwitchCapacity(cache, acct.CacheKey(), cfg) {
			return strconv.Itoa(slot), nil
		}
	}
	return "", errors.New("no usable accounts available; all managed accounts are exhausted or need login")
}

func rotationSlots(state *store.State) []int {
	slots := state.SortedSlots()
	if next := state.NextInRotation(state.ActiveSlot); next != 0 {
		for i, slot := range slots {
			if slot == next {
				return append(slots[i:], slots[:i]...)
			}
		}
	}
	return slots
}

func accountHasSwitchCapacity(cache usage.Cache, cacheKey string, cfg *config.Config) bool {
	u, ok := cache[cacheKey]
	if !ok {
		return true
	}
	if u.TokenExpired {
		return false
	}
	if u.SevenDay != nil && u.SevenDay.Utilization >= 100 {
		return false
	}
	cap5 := cfg.Thresholds.FiveHour
	if cap5 == 0 || cap5 == 100 {
		cap5 = 90
	}
	return u.FiveHour == nil || u.FiveHour.Utilization < float64(cap5)
}

const (
	retryBaseDelay = 10 * time.Second
	retryMaxDelay  = 2 * time.Minute
)

// fibonacciDelay returns the wait before auto-continue attempt n
// (0-based): 10s, 10s, 20s, 30s, 50s, 80s, then capped at 2 minutes.
// The clock starts only after StopFailure fires — Claude Code has
// already burned through its own internal retries by then — so there
// is no reason to start slower.
func fibonacciDelay(n int) time.Duration {
	a, b := 1, 1
	for i := 0; i < n; i++ {
		a, b = b, a+b
		if time.Duration(a)*retryBaseDelay >= retryMaxDelay {
			return retryMaxDelay
		}
	}
	return time.Duration(a) * retryBaseDelay
}

// snippet trims an error message down to a single displayable line.
func snippet(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

// resumableSession decides whether the wrapper can relaunch into an
// existing session after a swap, and which session id to use.
// sessionID is what the SessionStart hook reported for the run that
// just exited; argv is that run's launch argv.
//
// A completed turn (hadTurns) is the usual proof a transcript exists —
// an empty, just-started session has nothing to resume and claude
// rejects --resume for it. But a run that was itself resuming an
// earlier session has a transcript by definition, even when it died
// before completing a new turn (e.g. a swap landing on an account that
// rate-limits during the very first replayed prompt). Falling back to
// the original argv in that case is what stranded unattended runs: a
// bare `--resume` in it opens the interactive session picker, which
// nobody is around to answer at 3am.
func resumableSession(ss Sessions, sessionID string, argv []string, autoResume, hadTurns bool) (provider.SessionRef, bool) {
	if !autoResume {
		return provider.SessionRef{}, false
	}
	ref := ss.Ref(sessionID)
	if ref.ID == "" {
		// A separated value that looks like a flag is the bare-`--resume`
		// case and must not be mistaken for an id. The seam reports that
		// as unusable; an inline value is unambiguous and is accepted as
		// written.
		if named, usable := ss.NamedSession(argv); usable {
			ref = named
		}
	}
	if ref.ID == "" {
		return provider.SessionRef{}, false
	}
	if hadTurns || ss.NamesSession(argv) {
		return ref, true
	}
	return provider.SessionRef{}, false
}
