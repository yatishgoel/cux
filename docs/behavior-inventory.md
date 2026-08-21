# cux behavior inventory

**A factual map of behavior at commit `105ca68` (v0.3.11). Not architecture, not aspiration.**

Rows added *after* the baseline commit describe behavior introduced by a
later phase. Their "Future phase" column names the phase that **introduced**
them rather than one that still owes work, and their Notes say which PR.

This document records what the code **does today**, established by the Phase 1
characterization suite. It exists so that Phase 5 ("move Claude behind
provider-neutral seams") can prove it changed nothing.

## How to read this

**Classification** is about the behavior itself:

| Value | Meaning |
|---|---|
| `INTENDED` | Deliberate, load-bearing. Preserve it. |
| `LEGACY-CONTRACT` | Users or scripts may depend on it; changing it is a breaking change even if the design is not ideal. |
| `BUG` | Wrong. Pinned so a fix is a visible, deliberate change. |
| `DEAD-CODE` | Present, documented, never executed. |
| `UNRESOLVED` | Observed, but whether it is intended is genuinely unclear. |

**A test proving a behavior exists is NOT a promise that users depend on it.**
Only rows marked `INTENDED` or `LEGACY-CONTRACT` are compatibility promises.
`BUG` rows are pinned precisely so they can be changed.

Every `BUG` test is written to **fail loudly with a pointer to this file** if the
defect is fixed, so Phase 2 cannot fix something silently.

---

## Inventory

| ID | Area | Observed behavior | Classification | Source symbol | Test | Future phase | Notes |
|---|---|---|---|---|---|---|---|
| SIG-001 | signals | On-disk name is `{wrapperPID}-{name}` under `runtime/signals` | INTENDED | `signals.Path` | `TestSignalPathIsPIDPrefixedName` | 9 | Wrapper reads by exact path, not by scanning |
| SIG-002 | signals | Presence of the file is the event; Consume removes it | INTENDED | `signals.Write/Read/Consume` | `TestWriteReadConsumeRoundTrip` | 9 | Core of the Claude event transport |
| SIG-003 | signals | Consume on an absent signal is not an error | INTENDED | `signals.Consume` | `TestConsumeIsIdempotent` | 9 | Poll loop depends on this |
| SIG-004 | signals | A nil payload writes a zero-byte marker that still reads present | INTENDED | `signals.Write` | `TestNilPayloadWritesAPresentMarker` | 9 | "No file" ≠ "empty file" |
| SIG-005 | signals | Signal files are 0600, directory 0700 | INTENDED | `signals.Write` | `TestSignalFileModeIs0600` | 15 | Payloads carry session ids and error text |
| SIG-006 | signals | A second write of the same signal **overwrites**; it does not queue | UNRESOLVED | `signals.Write` | `TestSecondWriteOverwritesRatherThanQueues` | 9 | Package doc claims repeats are "never coalesced" — true only across the 100 ms poll tick. Two events inside one tick collapse to one. |
| SIG-007 | signals | Two wrapper PIDs never observe each other's signals | INTENDED | `signals.Path` | `TestSignalsArePIDNamespaced` | 9 | What lets N terminals run without coordination |
| SIG-008 | signals | `CleanupForPID` is prefix-boundary safe — cleaning pid 4 spares pid 42 | INTENDED | `signals.CleanupForPID` | `TestCleanupForPIDIsPrefixBoundarySafe` | 9 | |
| SIG-009 | signals | Cleanup on a missing directory is a silent no-op | INTENDED | `signals.CleanupForPID` | `TestCleanupForPIDToleratesMissingDir` | 9 | |
| SIG-010 | signals | All six payload shapes round-trip through Write/Read/Decode | INTENDED | `signals.Decode*` | `TestAllPayloadShapesRoundTrip` | 9 | The wire shapes a neutral event model must carry |
| SIG-011 | signals | Six signal names, with exactly these on-disk literals | LEGACY-CONTRACT | `signals.Name` consts | `TestSignalNameSetIsStable` | 9 | Filenames are observable on disk |
| HOOK-001 | hookinstall | Install registers all six events into `~/.claude/settings.json` | INTENDED | `hookinstall.Install` | `TestInstallIntoEmptyConfigRegistersAllSixEvents` | 5 | README corrected to "six hooks" in #17 |
| HOOK-002 | hookinstall | Reinstalling an unchanged configuration reports **no changes** and leaves the file byte-identical | INTENDED | `hookinstall.upsertHook` / `sameJSON` | `TestReinstallReportsNoChangesWhenConfigAlreadyMatches` | 2 | Fixed in #7. Was a BUG found during Phase 1 characterization, not in the Phase 0 list: `MarshalIndent` re-indents nested `RawMessage`, so byte comparison never matched and every reinstall claimed all six events changed. Now compared semantically. |
| HOOK-012 | hookinstall | A genuine difference in a cux entry (timeout, subcommand) is still reported as changed and the stale entry is replaced | INTENDED | `hookinstall.upsertHook` | `TestReinstallReportsRealChanges` | 2 | Added in #7. Guards against achieving idempotence by never reporting anything. |
| HOOK-013 | hookinstall | Duplicate cux entries under one event are collapsed to one, and the collapse is reported as a change | INTENDED | `hookinstall.upsertHook` | `TestReinstallCollapsesDuplicateCuxEntries` | 2 | Added in #7. |
| HOOK-003 | hookinstall | A foreign hook under a cux-owned event is preserved; cux appends after it | INTENDED | `hookinstall.upsertHook` | `TestInstallPreservesForeignHooksUnderTheSameEvent` | 5 | |
| HOOK-004 | hookinstall | Unrelated top-level keys survive **semantically**, but the file is reformatted | UNRESOLVED | `hookinstall.writeSettings` | `TestInstallPreservesUnrelatedKeysSemanticallyButReformatsThem` | 2 | Keys re-sorted, values re-indented. Noisy in VCS; cux holds no lock while Claude Code may write the same file. |
| HOOK-005 | hookinstall | Uninstall removes only cux entries; deletes the event key only when empty | INTENDED | `hookinstall.removeHook` | `TestUninstallRemovesOnlyCuxEntries` | 5 | |
| HOOK-006 | hookinstall | Ownership is decided **structurally** — by decoding the entry and inspecting its command field — never by incidental text elsewhere in the entry | INTENDED | `hookinstall.isCuxEntry` | `TestForeignHookIsNeverClaimedByIncidentalCuxText` | 2 | Fixed in #6. Was a BUG (Phase 0 defect **D**): a raw-JSON substring test for `"cux ` / `/cux ` over the whole serialized entry, so a third-party hook whose *any* string value began with `cux ` was destroyed. Test evolved from `TestIsCuxEntryMisclassifiesForeignHookMentioningCux_BUG`. |
| HOOK-010 | hookinstall | cux's own entries are still recognised and replaced in place across bare, absolute, and Windows command forms | INTENDED | `hookinstall.isCuxCommand` | `TestCuxOwnEntriesAreStillRecognised` | 2 | Added in #6. The other half of the contract: a fix that stopped claiming foreign hooks by also failing to claim its own would be useless. |
| HOOK-011 | hookinstall | An entry that does not decode to the expected shape is not claimed | INTENDED | `hookinstall.isCuxEntry` | `TestUnparseableEntryIsNotClaimed` | 2 | Added in #6. A malformed entry is left alone rather than treated as a stale cux entry to replace. |
| HOOK-007 | hookinstall | A foreign hook with no `"cux ` token is correctly preserved | INTENDED | `hookinstall.isCuxEntry` | `TestForeignHookWithoutCuxTokenIsPreserved` | 2 | Control case proving HOOK-006 is a substring bug, not a blanket clobber |
| HOOK-008 | hookinstall | `Installed()` accepts an older cux entry shape | INTENDED | `hookinstall.Installed` | `TestInstalledToleratesAnOlderCuxEntryShape` | 5 | Deliberate tolerance across cux versions |
| HOOK-009 | hookinstall | `Installed()` on a missing settings file is `false`, not an error | INTENDED | `hookinstall.Installed` | `TestInstalledOnMissingSettingsIsFalseNotError` | 5 | |
| ID-001 | store | A numeric identifier resolves as a slot only; it never falls through | INTENDED | `store.State.Resolve` | `TestResolveNumericIsSlotOnlyAndDoesNotFallThrough` | 10 | |
| ID-002 | store | Alias is resolved before email, so an alias never hits the email validator | INTENDED | `store.State.Resolve` | `TestResolveAliasBeatsEmailValidation` | 10 | |
| ID-003 | store | Alias lookup is case-insensitive | INTENDED | `store.FindByAlias` | `TestResolveAliasIsCaseInsensitive` | 10 | |
| ID-004 | store | An unknown non-email identifier errors with guidance | INTENDED | `store.State.Resolve` | `TestResolveRejectsUnknownNonEmailIdentifier` | 10 | |
| ID-005 | store | A valid but unmanaged email is `ErrAccountMissing` | INTENDED | `store.State.Resolve` | `TestResolveUnknownEmailIsAccountMissing` | 10 | |
| ID-006 | store | Resolving an email shared by two seats is **non-deterministic** (Go map order) | UNRESOLVED | `store.FindByEmail` | `TestResolveSharedEmailIsAmbiguousAcrossSeats` | 10 | Either seat is "correct" under today's contract. Slot or alias is the unambiguous path. A Provider dimension must not worsen this. |
| ID-007 | store | `SortedSlots` returns `Sequence` when its **length** matches the account count | INTENDED | `store.State.SortedSlots` | `TestSortedSlotsUsesSequenceWhenLengthsAgree` | 10 | User-visible rotation order |
| ID-008 | store | On length drift, falls back to numeric order and still returns every account | INTENDED | `store.State.SortedSlots` | `TestSortedSlotsFallsBackToNumericOnLengthDrift` | 10 | |
| ID-009 | store | `Sequence` is honoured only when it names each managed slot **exactly once**; any other sequence falls back to numeric order | INTENDED | `store.State.sequenceIsPermutation` | `TestSortedSlotsRequiresSequenceToBeAPermutation` | 2 | Fixed in #8. Was a BUG found during Phase 1: the drift check was by count alone, so `[1 2 99]` over accounts `{1,2,3}` returned a phantom slot and silently dropped a real account. Feeds the account table, `/switch` rotation, and usage-staleness key slices. |
| ID-012 | store | Whatever `Sequence` says, every managed account appears **exactly once** and no phantom slot ever appears | INTENDED | `store.State.SortedSlots` | `TestSortedSlotsAlwaysCoversEveryAccountExactlyOnce` | 2 | Added in #8. The invariant that actually matters — a phantom slot offered as a swap target is the dangerous failure. |
| ID-010 | store | `SortedSlots` on an empty pool returns an empty slice | INTENDED | `store.State.SortedSlots` | `TestSortedSlotsEmptyPool` | 10 | |
| ID-011 | store | `CacheKey` joins UUID and OrgUUID, falling back to OrgUUID then email; two seats sharing an email get distinct keys | INTENDED | `store.Account.CacheKey` | `TestCacheKeyPrecedenceAndSeatSeparation` | 10 | Foundational for the Provider dimension. UUID **without** OrgUUID also falls back to email — the pair is required. |
| CLASS-001 | hooks | Classifier tier boundaries: strong prose is event-agnostic; error-type and generic tiers are StopFailure-gated; generic needs a context word | INTENDED | `hooks.classifyRateLimit` | `TestClassifyFailureTierBoundaries` | 9 | Issue #39 shaped these guards |
| CLASS-002 | hooks | Rate-limit messages prefer assistant prose; turn-failure messages prefer the structured error | INTENDED | `hooks.classifyFailure` | `TestClassifyFailureMessagePreferenceDiffersByTier` | 9 | Opposite preference order in the two tiers |
| CLASS-003 | hooks | Both wire shapes accepted: bare string and `{type,message}` object | INTENDED | `hooks.extractErrorText` | `TestClassifyFailureAcceptsObjectShapedErrors` | 9 | |
| CLASS-004 | hooks | A cap is classified from **whichever field carries the wording** — `error`, `error_details`, or `last_assistant_message` | INTENDED | `hooks.RateLimit` | `TestRateLimitClassifiesFromAnyPopulatedField` | 2 | Fixed in #10. Was a BUG (Phase 0 defect **H**): `RateLimit` returned early when `error` was absent, so a real cap reported only in `error_details` produced no signal and the wrapper never swapped. |
| CLASS-014 | hooks | Removing the pre-filter does **not** weaken the issue #39 protections — a noisy tool failure still never rotates the seat | INTENDED | `hooks.classifyRateLimit` | `TestRemovingThePreFilterDoesNotWeakenIssue39Protections` | 2 | Added in #10. Exercises the exact #39 shapes (concurrency refusal, fetched page documenting rate limits, tool stderr with a 429) via the field that used to be short-circuited. |
| CLASS-005 | hooks | An `error` present but empty is classified from the other fields, identically to an absent one | INTENDED | `hooks.RateLimit` | `TestRateLimitEmptyStringErrorStillClassifies` | 2 | Before #10 these two inputs behaved differently, which is what made CLASS-004 easy to miss. |
| CLASS-006 | hooks | An unclassified failure writes no signal at all | INTENDED | `hooks.RateLimit` | `TestRateLimitWritesNoSignalForUnclassifiedFailure` | 9 | |
| CLASS-007 | hooks | A transient API error writes `turn-failed`, not `rate-limited` | INTENDED | `hooks.RateLimit` | `TestRateLimitWritesTurnFailedForTransientAPIError` | 9 | The backoff-vs-swap decision |
| CLASS-008 | hooks | Every hook is inert when `CUX_WRAPPED` is unset | INTENDED | `hooks.isWrapped` | `TestRateLimitIsInertWhenUnwrapped` | 5 | Why installed hooks are harmless under bare `claude` |
| CLASS-009 | hooks | A **permanent condition is never routed into retry or swap**, whatever wording it carries | INTENDED | `hooks.isPermanentCondition` | `TestPermanentConditionsAreNeverRetriedOrSwapped` | 2 | Fixed in #11. Was a BUG found during Phase 1: the denylist lived inside `classifyRateLimit`, so a context-window error containing `api error` produced `turn-failed` and drove fibonacci backoff against something that cannot succeed. The guard is now hoisted to `classifyFailure` and gates both paths. |
| CLASS-015 | hooks | The hoisted guards are **narrow, not a blanket veto** — a genuine 5xx still retries and a genuine cap still swaps | INTENDED | `hooks.classifyFailure` | `TestGenuineFailuresStillClassifyAfterTheGuardHoist` | 2 | Added in #11. Guards against fixing over-classification by under-classifying everything. |
| CLASS-010 | hooks | The pre-turn threshold swap is **recorded in swap history**, like every other account transition | INTENDED | `hooks.thresholdSwapEntry` | `TestThresholdSwapIsRecordedInHistory` | 2 | Fixed in #13. Was a BUG (Phase 0 defect **G**): the package could not even import `internal/history`, so the most common automatic swap was invisible to `cux history` and to postmortems. |
| CLASS-016 | hooks | The threshold entry reads **both** accounts through the canonical seat key, so organization seats record real figures | INTENDED | `hooks.thresholdSwapEntry` | `TestThresholdSwapEntryUsesCanonicalSeatKeys` | 2 | Added in #13. The same defect HIST-001 fixed on the wrapper side; both now go through `usage.Cache.Lookup`. |
| STATE-001 | store | Every mutation of `state.json` goes through a **locked** read-modify-write | INTENDED | `store.Mutate` | `TestMutatePersistsTheChange` | 2 | Added in #14. Resolves Phase 1 defect **A**, which was `DOCUMENTED_ONLY`. |
| STATE-002 | store | A mutation whose callback errors does not write; state on disk is untouched | INTENDED | `store.Mutate` | `TestMutateDoesNotSaveWhenFnFails` | 2 | Added in #14. |
| STATE-003 | store | Concurrent mutations **do not lose updates** | INTENDED | `store.Mutate` | `TestConcurrentMutationsDoNotLoseUpdates` | 2 | Added in #14. Verified to have teeth: the same assertion against the original unlocked pattern loses 10-11 of 12 writes every run. No sleeps — writers are released from one barrier and the assertion is on final state. |
| STATE-004 | store | A guard write racing a full switch cycle clobbers neither | INTENDED | `store.Mutate` | `TestMutateSerializesAgainstOtherMutators` | 2 | Added in #14. The concrete shape of defect A: `setManualSwitchState` racing `switcher.SwitchTo`. |
| HISTLOCK-001 | history | Concurrent appends **all survive** — N writers produce N durable entries | INTENDED | `history.Append` | `TestConcurrentAppendsAllSurvive` | 3 | Added in #33. Was an unlocked load-append-save: two terminals swapping at once each loaded the same file and the second save discarded the first's entry. Same class as Phase 1 defect **A**, different file. Verified to have teeth: the unlocked variant keeps 1 of 16 entries. |
| HISTLOCK-002 | history | The `MaxEntries` cap holds under concurrency and drops the **oldest**, never a concurrent writer's entry | INTENDED | `history.Append` | `TestConcurrentAppendsRespectTheCap` | 3 | Added in #33; content assertion added after review. |
| HISTLOCK-003 | history | A `Clear` racing appends **never resurrects removed entries** — survivors are a contiguous suffix | INTENDED | `history.Clear` | `TestClearRacingAppendsNeverResurrectsEntries` | 3 | Added in #33; strengthened after review. The earlier assertion (entries are well-formed) was satisfied by resurrected entries and vacuously by an absent file, so it could not fail if the lock were removed from `Clear`. |
| HISTLOCK-004 | history | `Tail` is **deliberately lock-free** and never queues behind a writer | INTENDED | `history.Tail` | `TestTailDoesNotBlockBehindAWriter` | 3 | Added in #33. `save` writes through `atomicfile`, so a reader sees whole-old or whole-new, never torn. `wrapper.recentlyRebalanced` calls `Tail` at every turn boundary. |
| HISTLOCK-005 | history | A rejected append releases the lock; validation still runs | INTENDED | `history.Append` | `TestAppendStillValidatesAndReleasesTheLock` | 3 | Added in #33. |
| HISTLOCK-006 | history | History uses its **own** lock: an `Append` completes promptly while the **global** lock is held | INTENDED | `paths.HistoryLockFile` | `TestAppendDoesNotBlockBehindTheGlobalLock` | 3 | Added in #33; re-pointed after review. Was mapped to the lock-free-`Tail` test, which passes either way and could not falsify the claim. `monitor.refreshAll` holds the global lock across HTTP round-trips, and `lockfile.Acquire` is not reentrant. |
| HISTLOCK-007 | atomicfile | A replace-rename retries briefly on a Windows sharing violation | INTENDED | `atomicfile.renameWithRetry` | `TestConcurrentAppendsAllSurvive` | 3 | Added in #33 after review. `os.ReadFile` opens without `FILE_SHARE_DELETE`, so a concurrent reader can make `MoveFileEx` fail. Left unhandled, a `Tail` at a turn boundary colliding with a swap append would drop the rebalance record **and** bypass the cooldown that record enforces. No-op off Windows. |
| SWITCH-001 | switcher | Success means **written AND verified applied**: both surfaces are re-read, they name the target seat, and only then does `ActiveSlot` move | INTENDED | `switcher.SwitchTo` | `TestSwitchToVerifiesApplicationBeforeReportingSuccess` | 3 | Resolved in #35. Was UNRESOLVED: success meant only that the writes returned no error, with no read-back and no evidence the agent adopted anything. See `docs/adr/verified-swap-contract.md`. |
| SWAP-001 | switcher | A runtime that accepts the writes but keeps serving the old account is **never** reported as applied; live state is rolled back and `ActiveSlot` does not move | INTENDED | `switcher.SwitchTo` | `TestSwapDoesNotReportAppliedWhenRuntimeStillUsesOldAccount` | 3 | Added in #35. The regression test for the silent-no-op class. Verified to have teeth: bypassing the verifier fails this and two sibling tests. |
| SWAP-002 | switcher | A restart-required outcome is representable, is **not** rolled back, and is not confused with success | INTENDED | `switcher.SwapNeedsRestart` | `TestSwapReportsNeedsRestartWithoutClaimingApplied` | 3 | Added in #35. Claude never produces it; the contract must express it before such a runtime arrives. |
| SWAP-003 | switcher | The verification **mechanism** failing (locked keychain) is distinct from observing the wrong account — neither reports applied | INTENDED | `switcher.SwitchTo` | `TestSwapDistinguishesVerifierFailureFromWrongAccount` | 3 | Added in #35. Conflating them would turn a locked screen into a reported swap failure. |
| SWAP-004 | switcher | The Claude verifier reaches `VerifyPersisted` on a healthy swap | INTENDED | `switcher.ClaudeVerifier` | `TestSwapAppliedThroughTheClaudeVerifier` | 3 | Added in #35. `VerifyAdopted` is unreachable for Claude — no runtime account probe exists. See #38. |
| SWAP-005 | switcher | The verifier catches a live credential store that does not hold what was written | INTENDED | `switcher.ClaudeVerifier` | `TestClaudeVerifierCatchesDivergentCredentialStore` | 3 | Added in #35. The partial-write / failed-rollback hole. |
| SWAP-006 | switcher | Verification uses **seat identity** (email + org + account uuid), not email | INTENDED | `switcher.ClaudeVerifier` | `TestClaudeVerifierUsesSeatIdentityNotEmail` | 3 | Added in #35. Two seats sharing an email in different organizations must not verify against each other. |
| SWAP-007 | switcher | An unresolvable target fails before anything is written; `LiveStateChanged()` is false | INTENDED | `switcher.SwitchTo` | `TestSwapUnknownTargetFailsBeforeWriting` | 3 | Added in #35. |
| SWAP-008 | switcher | A tokenless target never reaches the verifier | INTENDED | `switcher.SwitchTo` | `TestSwapTokenlessTargetNeverReachesTheVerifier` | 3 | Added in #35. Staging guards still run first, so rollback ordering is preserved. |
| SWAP-009 | switcher | Concurrent switches stay serialised; verification runs inside the same locked transaction | INTENDED | `switcher.SwitchTo` | `TestConcurrentSwitchesRemainSerialised` | 3 | Added in #35. `ActiveSlot` and the live identity always agree afterwards. |
| SWAP-010 | switcher | The result names both accounts even on failure | INTENDED | `switcher.SwapResult` | `TestSwapResultCarriesAccountsOnFailure` | 3 | Added in #35. |
| SWAP-011 | switcher | The zero `SwapResult` is the safe one — never applied, never restart, never live-changed | INTENDED | `switcher.SwapResult` | `TestZeroSwapResultIsNotApplied` | 3 | Added in #35. A forgotten assignment cannot read as success. |
| SWAP-012 | switcher | A fully-specified seat verifies with **no degradation reported**; a legacy slot without stored UUIDs reports that it fell back to email-only | INTENDED | `switcher.ClaudeVerifier` | `TestClaudeVerifierReportsNoDegradationForAFullSeat` | 3 | Added in #35 after review. `VerifyPersisted` must mean one thing; a silent degradation to email-only is the twin-seat hole the check exists to close. |
| SWAP-013 | switcher | A verifier that forgets a case and returns the zero result is rolled back and refused | INTENDED | `switcher.SwitchTo` | `TestForgetfulVerifierIsRefusedNotCommitted` | 3 | Added in #35 after review. Go does not warn about a missing return case; the transaction must. |
| SWAP-014 | switcher | A verifier claiming `Applied` with **no evidence level** is a contract violation and is refused | INTENDED | `switcher.SwitchTo` | `TestVerifierClaimingAppliedWithNoEvidenceIsRefused` | 3 | Added in #35 after review. A verifier chooses which evidence justifies applying, never that none does. |
| SWAP-015 | switcher | A verifier that vouches while reporting its own mechanism failed is refused | INTENDED | `switcher.SwitchTo` | `TestVerifierVouchingDespiteMechanismFailureIsRefused` | 3 | Added in #35 after review. Logically incoherent, so not a provider decision. |
| SWITCH-002 | switcher | A target whose stored login carries no account token is refused **before** any live write | INTENDED | `switcher.SwitchTo` | `TestSwitchToRefusesTokenlessTargetBeforeTouchingLiveState` | 3 | Issue #42 guard; ordering is what makes rollback possible |
| SWITCH-003 | switcher | A target with no backup is refused, naming the missing credentials | INTENDED | `switcher.SwitchTo` | `TestSwitchToRefusesTargetWithMissingBackup` | 3 | |
| SWITCH-004 | switcher | An unresolvable target is `ErrAccountMissing` and changes nothing | INTENDED | `switcher.SwitchTo` | `TestSwitchToUnknownTargetIsAccountMissing` | 3 | |
| SWITCH-005 | switcher | Switching to the **already-active** slot is a full no-op write, not a refusal | INTENDED | `switcher.SwitchTo` | `TestSwitchToSameSlotIsANoOpWriteNotARefusal` | 3 | The "nothing to do" guard lives in `wrapper.SlashSwitch`, one layer up |
| SWITCH-006 | switcher | An empty pool is `ErrEmptyState`, distinct from a missing account | INTENDED | `switcher.SwitchTo` | `TestSwitchToEmptyPoolIsEmptyState` | 3 | |
| SWITCH-007 | switcher | A successful switch re-captures the **outgoing** account's live blob into its backup | INTENDED | `switcher.SwitchTo` | `TestSwitchToRefreshesTheOutgoingAccountBackup` | 3 | Stops a rotated token being lost |
| SWITCH-008 | switcher | A switch round trip is stable; both slots keep usable backups | INTENDED | `switcher.SwitchTo` | `TestSwitchToRoundTripIsStable` | 3 | |
| RESUME-001 | wrapper | Every resume flag form — `--resume X`, `--resume=X`, `-r X`, `-r=X` — behaves identically in every helper | INTENDED | `wrapper.resumeFlag` | `TestEveryResumeFlagFormIsTreatedIdentically` | 2 | Fixed in #9. Was a BUG: `relaunchFlags` understood the inline form but `isResumeArgv`, `shouldPreflightHardLimit`, and `resumeSessionID` matched exact tokens only, so `cux --resume=abc` silently skipped the hard-limit preflight and lost the resumable-session fallback. |
| RESUME-002 | wrapper | An argv that is not a resume flag is never mistaken for one — including near-misses like `--resumed` and `-rf` | INTENDED | `wrapper.resumeFlag` | `TestNonResumeArgvIsNotTreatedAsResume` | 2 | Fixed in #9. Replaces the old row, which recorded the equals-form blind spot as a consequence of RESUME-001. |
| RESUME-003 | wrapper | `auto_resume=false` short-circuits every resume path | INTENDED | `wrapper.resumableSession` | `TestResumableSessionRespectsAutoResumeDisabled` | 5 | |
| RESUME-004 | wrapper | A bare `--resume` is never re-emitted; `resumeSessionID` stays **deliberately unguarded** and the `-` check lives in its caller | INTENDED | `wrapper.resumeSessionID` | `TestBareResumeIsNeverReEmittedButTheGuardIsInTheCaller` | 5 | Was UNRESOLVED; resolved in #9 as deliberate. A guard in the helper would make the two forms differ, since an inline `--resume=-x` is unambiguously a value. Composed behavior is safe. |
| RESUME-005 | wrapper | The leading-dash guard applies only to a **separated** value; an inline `--resume=-x` is accepted as an id | INTENDED | `wrapper.resumableSession` | `TestInlineValueIsNotSubjectToTheLeadingDashGuard` | 2 | Added in #9. A separated value is ambiguous between "an id" and "the next flag"; an inline one is not. |
| HIST-001 | wrapper | Swap history records destination usage via the **canonical seat key**, so an organization seat records its real figures | INTENDED | `wrapper.swapHistoryEntry` | `TestSwapHistoryEntryUsesTheCanonicalSeatKey` | 2 | Fixed in #12. Was a BUG (Phase 0 defect **B**): built inline as `cache[to.Email]`, the only raw map index in the tree, silently missing every `uuid|org` seat. Extracting the helper also made the call site testable, which it was not at Phase 1. |
| HIST-003 | wrapper | A missing cache entry yields zero usage rather than failing — the history log is best-effort and never blocks a swap | INTENDED | `wrapper.swapHistoryEntry` | `TestSwapHistoryEntryToleratesAMissingCacheEntry` | 2 | Added in #12. |
| HIST-004 | usage | `Cache.Lookup` is the single seat-key lookup: canonical key first, email only as a legacy fallback | INTENDED | `usage.Cache.Lookup` | `TestCacheLookupFallsBackToEmailOnlyForLegacyEntries` | 2 | Added in #12. The logic was duplicated verbatim in `wrapper` and `hooks`; a raw `cache[email]` index is what caused HIST-001. |
| HIST-002 | wrapper | For a legacy seat whose `CacheKey()` falls back to email, the canonical lookup and a raw email index agree | INTENDED | `store.Account.CacheKey` | `TestSwapHistoryEmailLookupIsCorrectForLegacySeats` | 2 | Why HIST-001 went unnoticed in single-org pools. |
| USAGE-001 | usage | Threshold comparison is `>=`; a reading exactly on the threshold fires | INTENDED | `usage.IsOverThreshold` | `TestThresholdComparisonIsInclusive` | 4 | |
| USAGE-002 | usage | 7-day is evaluated before 5-hour, so 7d names the reason when both are over | INTENDED | `usage.IsOverThreshold` | `TestSevenDayReasonWinsWhenBothWindowsAreOver` | 4 | Surfaced in swap narration and history |
| USAGE-003 | usage | A window at 100% fires even under reactive-only (100) thresholds | INTENDED | `usage.IsOverThreshold` | `TestHardLimitOutranksReactiveOnlyThresholds` | 4 | Hard limit outranks configuration |
| USAGE-004 | usage | Model windows (opus/sonnet) do **not** drive threshold decisions | INTENDED | `usage.IsOverThreshold` | `TestModelWindowsDoNotDriveThresholdDecisions` | **4** | Deliberate. `strategy.modelCapped` deprioritises instead. A naive "iterate all named windows" generalisation would silently change swap behavior. |
| USAGE-005 | usage | A future reset stamp leaves a window intact; Settled never invents a nil window | INTENDED | `usage.AccountUsage.Settled` | `TestSettledLeavesFutureWindowsAndNilWindowsAlone` | 4 | |
| USAGE-006 | usage | `Settled` is a value transform and does not mutate the receiver | INTENDED | `usage.AccountUsage.Settled` | `TestSettledDoesNotMutateTheReceiver` | 4 | Callers render the raw reading and decide on the settled one |
| USAGE-007 | usage | Never-polled is **unknown** age, not stale; `StaleReading` is `>=` at the boundary | INTENDED | `usage.AccountUsage.StaleReading` | `TestNeverPolledIsUnknownNotStale` | 4 | Stops a pre-`polled_at` cache file disabling the pool |
| REBAL-001 | wrapper | Drain-mode **5-hour recovery** returns to a higher-priority account once its window has actually reset, at a turn boundary | INTENDED | `wrapper.evaluateRebalanceSwap` | `TestRebalanceReturnsToARecoveredPriorityAccount` | 2 | Implemented in #15. Was DEAD-CODE: `strategy.ShouldRebalance` had no runtime caller, so the README and architecture doc advertised a feature that never ran. |
| REBAL-002 | wrapper | `ShouldRebalance` and `TriggerRebalance` are reachable from production | INTENDED | `strategy.ShouldRebalance` | `TestRebalanceIsWiredIntoProduction` | 2 | Implemented in #15. Replaces the Phase 1 AST guards that asserted the opposite; keeps a future refactor from silently disconnecting it again. |
| REBAL-003 | wrapper | Recovery is **off unless opted in** via `auto_rebalance`, which defaults to false | INTENDED | `config.Config.AutoRebalance` | `TestRebalanceIsOffByDefault` | 2 | Added in #15. The only setting that makes cux move a session nobody asked it to move. |
| REBAL-004 | wrapper | Recovery applies to **drain strategy only** | INTENDED | `wrapper.evaluateRebalanceSwap` | `TestRebalanceOnlyAppliesToDrainStrategy` | 2 | Added in #15. |
| REBAL-005 | wrapper | A manual switch suppresses recovery — both the in-session target and the cross-wrapper guard in `state.json` | INTENDED | `wrapper.evaluateRebalanceSwap` | `TestRebalanceRespectsAManualSwitch` | 2 | Added in #15. A manual switch is the user overriding cux. |
| REBAL-006 | wrapper | Recovery cannot flap: a second one inside `rebalanceCooldown` is refused | INTENDED | `wrapper.recentlyRebalanced` | `TestRebalanceDoesNotFlapWithinTheCooldown` | 2 | Added in #15. Read from swap history, not memory, so it survives the relaunch a recovery causes and is shared across sessions. |
| REBAL-007 | wrapper | Threshold, rate-limit and manual swaps do **not** start the recovery cooldown | INTENDED | `wrapper.recentlyRebalanced` | `TestRebalanceCooldownOnlyCountsRebalances` | 2 | Added in #15. |
| REBAL-008 | wrapper | No recovery onto an account that has not actually recovered | INTENDED | `wrapper.evaluateRebalanceSwap` | `TestRebalanceDoesNothingWhenPriorityIsStillExhausted` | 2 | Added in #15. |
| REBAL-009 | wrapper | A **stale reading never justifies** a recovery | INTENDED | `strategy.ShouldRebalance` | `TestRebalanceRefusesAStaleReading` | 2 | Added in #15. The whole claim is that another account recovered; a reading too old to support it must not cost a process restart (issue #39). |
| REBAL-010 | wrapper | Recovery is scoped to the project's seat pool | INTENDED | `store.State.PoolForCwd` | `TestRebalanceRespectsTheProjectPool` | 2 | Added in #15. |
| UPD-001 | updater | An update is **never installed unless checksum verification positively succeeds** — missing, unreachable, unreadable, empty, malformed, and mismatched sidecars all abort | INTENDED | `updater.verifyChecksum` | `TestVerifyChecksumRejectsMismatch`, `TestVerifyChecksumRejectsMissingSidecar`, `TestVerifyChecksumRejectsUnreachableSidecar`, `TestVerifyChecksumRejectsUnreadableDownload` | 2 | Fixed in #4. Previously fail-open: the sidecar being absent or unreadable returned nil, and the caller downgraded even a genuine mismatch to a warning and installed anyway. Phase 1 defect **E**. The caller-side gate in `SelfUpdate` (hard return, unverified temp file discarded) is verified **by inspection only** — `SelfUpdate` hardcodes the GitHub base URL, so no test can redirect it at a local server. The npm postinstall path was fixed in the same PR; see #21 for its missing test harness. |
| UPD-002 | updater | The sidecar must parse as a well-formed 64-char hex SHA-256; empty or malformed bodies error rather than panic | INTENDED | `updater.parseChecksumSidecar` | `TestVerifyChecksumRejectsEmptySidecarWithoutPanicking`, `TestVerifyChecksumRejectsMalformedSidecar`, `TestParseChecksumSidecar` | 2 | Fixed in #4. Previously `strings.Fields(body)[0]` indexed out of range on an empty 200 response. Phase 1 defect **F**. |
| CFGKEY-001 | config | Every default `cux config keys` advertises is the value `Defaults()` actually uses | INTENDED | `config.Keys` | `TestAdvertisedDefaultsMatchDefaults` | 4 | Fixed in #41. The catalogue restated each default as a hand-written string beside the accessor reading the live value; two had drifted. `Keys` now renders Default and Current through the same accessor, so divergence is structurally impossible. |
| CFGKEY-002 | config | `theme` advertises `claude` and `update_check.enabled` advertises `true` | INTENDED | `config.Keys` | `TestPreviouslyDriftedDefaultsAreCorrect` | 4 | Fixed in #41. These are the two rows that had drifted; pinned by name so a regression identifies itself rather than appearing as one of nineteen anonymous rows. |
| CFGKEY-003 | config | Every key's accessor reads that key's own field and no other's | INTENDED | `config.Keys` | `TestEachKeyReadsItsOwnField` | 4 | Added in #41 after review. Because one accessor now renders both Default and Current, a copy-paste error corrupts them identically and CFGKEY-001 cannot see it — that guard is vacuous against the current implementation and only catches a re-introduced literal. Setting one key must move exactly one row. |
| CFGKEY-004 | config | The catalogue is well formed, every key is settable, and every key is covered by the accessor check | INTENDED | `config.Keys` | `TestCatalogueIsWellFormedAndFullyCovered` | 4 | Added in #41 after review. `Keys` returns raw values on both columns; the `(empty)` placeholder moved to the printer, because `config.Set(c, key, info.Default)` storing the literal `(empty)` as a drain priority is the use the field name invites. |
| SETUP-001 | setup | The set of slash commands `cux setup` verifies is exactly the set it installs | INTENDED | `main.slashCommands` | `TestVerifiedSlashCommandsMatchInstalledOnes` | 4 | Fixed in #41. The installer wrote nine files while the verifier checked eight. Both now derive from one map, and the test walks the real installed tree rather than that map, so re-introducing a hand-written list in either function still fails. |
| SETUP-002 | setup | `cux/support.md` is installed **and** verified | INTENDED | `main.setupSlashCommandPaths` | `TestSupportSlashCommandIsBothInstalledAndVerified` | 4 | Fixed in #41. This is the defect itself: `cux setup` could report success with `support.md` missing, leaving `/cux:support` broken with no indication. |
| SETUP-003 | setup | `setupInstalled` reports false when any one installed command is missing | INTENDED | `main.setupInstalled` | `TestSetupInstalledFailsWhenACommandIsRemoved` | 4 | Added in #41; rewritten after review. The first version never called `setupInstalled` — it asserted a path it had just ranged over was still in the list, and would have passed with zero subtests if the list were empty, the exact mutation it claimed to guard. It now installs hooks and commands, asserts true, then removes each command in turn and asserts false. |
| SETUP-004 | setup | Every embedded slash-command body is non-empty and resolves to a distinct path | INTENDED | `main.slashCommands` | `TestSlashCommandsAreWellFormed` | 4 | Added in #41. Keys are compile-time constants, never user input; the parent-reference check documents that rather than implying sanitisation exists. |
| UPDCHK-001 | updater | `update_check.enabled` defaults to **true**, and README, package docs, and `cux config keys` all say so | INTENDED | `config.Defaults` | `TestPreviouslyDriftedDefaultsAreCorrect` | 4 | Fixed in #41 after review. `1b3da0c` flipped the default false→true without updating the README row, the `UpdateCheckConfig` doc ("Off by default so installing cux never causes a network call the user didn't ask for"), or the `updater` package doc ("cux makes no network call out of the box"). Correcting only `cux config keys` would have left the **user-facing privacy claim** as the surviving instance of the very defect #41 is about. |
| PROVIDER-001 | provider | Parsing an unknown provider fails closed and never yields Claude | INTENDED | `provider.Parse` | `TestParseFailsClosedOnUnknownProvider` | 4 | Added in #45. cux asks a provider's own verifier whether a credential write took effect, and Claude's answers "applied" on evidence a runtime caching auth would produce identically. A parse that fell back to Claude would hand that answer to a runtime nobody examined. |
| PROVIDER-002 | provider | An absent provider is rejected, and reported as missing rather than unknown | INTENDED | `provider.Parse` | `TestParseRejectsEmptyAsMissingNotUnknown` | 4 | Added in #45. Absence and garbage are different inputs: absence is what stored data carries and is resolvable at the storage boundary; garbage never is. |
| PROVIDER-003 | provider | Known provider ids round-trip through parsing | INTENDED | `provider.Parse` | `TestParseRoundTripsKnownProviders` | 4 | Added in #45. |
| PROVIDER-004 | provider | The zero value is not a provider and prints as a visible marker, not an empty string | INTENDED | `provider.ID` | `TestUnknownIsNotAProvider` | 4 | Added in #45. A log line that lost its provider must look wrong rather than blank. |
| PROVIDER-005 | provider | Provider id string values are stable | LEGACY-CONTRACT | `provider.ID` consts | `TestProviderStringValuesAreStable` | 4 | Added in #45. They will name lock paths and storage namespaces, so changing one is a breaking change rather than a rename. |
| ACCOUNTREF-001 | provider | The same account id on two providers is two accounts | INTENDED | `provider.AccountRef.Key` | `TestSameAccountIDOnTwoProvidersIsDistinct` | 4 | Added in #45. Identifiers are independently minted, so they really can coincide. |
| ACCOUNTREF-002 | provider | One email in two workspaces is two accounts | INTENDED | `provider.AccountRef.Key` | `TestSameEmailInTwoWorkspacesIsDistinct` | 4 | Added in #45. Their rate limits are independent; collapsing them produced one usage entry every refresh overwrote. |
| ACCOUNTREF-003 | provider | Two accounts inside one workspace are distinct | INTENDED | `provider.AccountRef.Key` | `TestTwoAccountsInOneWorkspaceAreDistinct` | 4 | Added in #45. Keying on the organization alone was a real historical bug. |
| ACCOUNTREF-004 | provider | A personal login with no workspace keys on its account id, not its email | INTENDED | `provider.AccountRef.Key` | `TestPersonalAccountKeysOnAccountIDNotEmail` | 4 | Added in #45. `store.Account.CacheKey()` returns the bare email here because it predates account ids being stored; the neutral key does better and must not inherit the weaker behavior. |
| ACCOUNTREF-005 | provider | An email-only account is usable, distinct, and explicitly marked degraded | INTENDED | `provider.AccountRef.Degraded` | `TestEmailOnlyAccountIsDegradedButUsable` | 4 | Added in #45. Refusing to represent pre-uuid accounts would mean refusing to manage them; representing them as fully identified would claim a precision the data does not support. Degraded means weaker evidence of identity, not a merged one — the workspace is still used when present. |
| ACCOUNTREF-006 | provider | An unknown or absent provider makes a ref unusable even when its account fields are good | INTENDED | `provider.AccountRef.Valid` | `TestAccountRefRejectsUnknownProvider` | 4 | Added in #45. Which verifier, which lock, and which storage root are all provider decisions. |
| ACCOUNTREF-007 | provider | A ref with neither an account id nor an email is rejected | INTENDED | `provider.AccountRef.Valid` | `TestAccountRefRejectsNoIdentity` | 4 | Added in #45. |
| ACCOUNTREF-008 | provider | Keys are stable across calls, and email does not affect an identified key | INTENDED | `provider.AccountRef.Key` | `TestKeysAreStable` | 4 | Added in #45. |
| ACCOUNTREF-009 | provider | No identifier can forge another account's key | INTENDED | `provider.escapeField` | `TestIdentifiersCannotForgeAnotherKey` | 4 | Added in #45. The load-bearing case is two same-kind refs where the split between two fields can be moved: unescaped, an account id of `a` with workspace `b~c` and an account id of `a~b` with workspace `c` render identically (read `~` as the separator). A first version of this test only covered shapes the fixed field count already separated, and passed with escaping removed. |
| ACCOUNTREF-010 | provider | Escaping leaves ordinary identifiers untouched so keys stay readable | INTENDED | `provider.escapeField` | `TestOrdinaryIdentifiersAreNotMangled` | 4 | Added in #45. |
| ACCOUNTREF-011 | store | An account stored before providers existed resolves to Claude | INTENDED | `store.Account.Ref` | `TestLegacyAccountResolvesToClaude` | 4 | Added in #45. A fact about the data, not a default: every existing account was added by a cux that could only manage Claude Code. |
| ACCOUNTREF-012 | store | The storage boundary is the only place an absent provider becomes Claude | INTENDED | `store.Account.Ref` | `TestAbsentProviderIsOnlyResolvedAtTheStoreBoundary` | 4 | Added in #45. `provider.Parse` rejects an empty string so it cannot happen anywhere else. |
| ACCOUNTREF-013 | store | Stored uuid becomes AccountID and org uuid becomes WorkspaceID | INTENDED | `store.Account.Ref` | `TestRefMapsStoredFieldsToTheRightPlaces` | 4 | Added in #45. Swapping them would produce plausible-looking refs that collide in exactly the twin-seat case seat identity exists to prevent. |
| ACCOUNTREF-014 | store | Twin seats produce distinct neutral keys | INTENDED | `store.Account.Ref` | `TestTwinSeatsProduceDistinctNeutralKeys` | 4 | Added in #45. |
| ACCOUNTREF-015 | store | The neutral key separates two accounts the legacy cache key collides | INTENDED | `store.Account.Ref` | `TestNeutralKeySeparatesAccountsTheLegacyKeyCollides` | 4 | Added in #45. A personal account and a pre-OrgUUID account sharing an email both key to that email today and share one usage entry. Recorded as an improvement the new key makes available; nothing consumes it yet. |
| ACCOUNTREF-016 | store | `CacheKey()` is byte-identical after the neutral identity is introduced | INTENDED | `store.Account.CacheKey` | `TestCacheKeyIsUnchangedByNeutralIdentity` | 4 | Added in #45. The compatibility assertion the slice rests on: `CacheKey()` is the key of `usage-cache.json` on every existing installation, and a changed encoding does not fail loudly — it orphans every entry, and `Lookup` returns a zero reading indistinguishable from an unpolled account. |
| ACCOUNTREF-017 | store | The neutral key and the legacy cache key are different strings and different types | INTENDED | `provider.AccountKey` | `TestNeutralKeyIsNotTheLegacyCacheKey` | 4 | Added in #45. A lookup with the wrong one misses silently rather than failing, which is why `AccountKey` is a distinct type. |
| SESSIONREF-001 | provider | The same session id on two providers is two sessions | INTENDED | `provider.SessionRef.Key` | `TestSameSessionIDOnTwoProvidersIsDistinct` | 4 | Added in #45. Required for #37: "what are my other sessions doing?" cannot be answered from bare ids. |
| SESSIONREF-002 | provider | A session ref with no provider or no id is rejected | INTENDED | `provider.SessionRef.Valid` | `TestSessionRefRejectsIncompleteRefs` | 4 | Added in #45. |
| SESSIONREF-003 | provider | A session key can never collide with an account key | INTENDED | `provider.SessionRef.Key` | `TestSessionKeysNeverCollideWithAccountKeys` | 4 | Added in #45. A session id is an opaque provider string that could look like anything. |
| SESSIONREF-004 | provider | A session id is carried verbatim; cux does not reinterpret another vendor's identifier | INTENDED | `provider.SessionRef` | `TestSessionIDIsCarriedVerbatim` | 4 | Added in #45. |
| PROVIDER-006 | provider | `All()` and `Known()` agree on the provider set | INTENDED | `provider.All` | `TestAllMatchesKnown` | 4 | Added in #45 after review. Separate declarations, so a provider added to one and not the other would be invisible to diagnostics or accepted without being listed. |
| ACCOUNTREF-018 | store | Nothing `CacheKey()` separates does the neutral key merge | INTENDED | `provider.AccountRef.Key` | `TestNeutralKeyNeverMergesWhatTheLegacyKeySeparates` | 4 | Added in #45 after review. The test whose absence let a real regression through: the slice tested only the direction where the neutral key improves, and shipped a degraded key that discarded the workspace. Written as a sweep over every combination of the three identity fields, because hand-picking pairs is exactly what missed it. |
| ACCOUNTREF-019 | store | Two organization seats of a pre-uuid account stay distinct under both keys | INTENDED | `provider.AccountRef.Key` | `TestOrgOnlyAccountsStayDistinctUnderBothKeys` | 4 | Added in #45 after review. The defect itself, named so a failure says what broke rather than surfacing as one anonymous pair among ~250. |
| ACCOUNTREF-020 | store | Two records of one account under different emails are one account | INTENDED | `provider.AccountRef.Key` | `TestOneAccountUnderTwoEmailsIsOneAccount` | 4 | Added in #45 after review. The one carve-out in the sweep, pinned as an assertion rather than left as a hole. `State.Add` dedupes on (email, org) not uuid, so cux can hold two records for one account; `CacheKey` gives them different keys only because its email fallback never consults the uuid. |
| ACCOUNTREF-021 | provider | A ref naming no usable provider is neither Identified nor Degraded | INTENDED | `provider.AccountRef.Identified` | `TestPredicatesRefuseRefsWithNoUsableProvider` | 4 | Added in #45 after review. `AccountRef` has four exported fields and no constructor, so a literal omitting Provider compiles and vets clean; these are the predicates a caller branches on. |
| ACCOUNTREF-022 | provider | A degraded ref keeps its workspace in both its key and its rendering | INTENDED | `provider.AccountRef.Key` | `TestDegradedRefKeepsItsWorkspace` | 4 | Fixed in #45 after review. Dropping it merged two organization seats that `CacheKey` keeps apart, making the neutral key strictly worse for that one shape. Found independently by both reviewers. |
| ACCOUNTREF-023 | provider | Distinct accounts never share a key, under fuzzing | INTENDED | `provider.AccountRef.Key` | `FuzzKeyInjectivity` | 4 | Added in #45 after review. The injectivity claim lived in a comment and five hand-picked pairs, and a real defect passed both. The fuzzer fails on its seed corpus with the defect reinstated. ~7M executions clean. |
| USAGENEUTRAL-001 | usage | A neutral round trip preserves every threshold decision and its reason string | INTENDED | `usage.AccountUsage.Snapshot` | `TestRoundTripPreservesEveryThresholdDecision` | 4 | Added in #46. The parity requirement: Phase 5 moves these decisions onto the neutral shape, and a conversion that lost anything would change swap behavior silently because the decision still returns a plausible answer. ~9,500 (reading, threshold) pairs. The reason is asserted too — it is written into swap history. |
| USAGENEUTRAL-002 | usage | A neutral round trip preserves staleness, age, and settling | INTENDED | `usage.FromSnapshot` | `TestRoundTripPreservesStalenessAndSettling` | 4 | Added in #46. Both gate decisions independently of the threshold comparison: a stale reading refuses a swap outright, and `Settled` clears elapsed windows including the model ones. |
| USAGENEUTRAL-003 | usage | An absent window stays absent across the conversion | INTENDED | `usage.AccountUsage.Snapshot` | `TestAbsentWindowsStayAbsent` | 4 | Added in #46. A nil window means the plan does not report it, which every decision treats as no information. Emitting a zero-valued window would turn unknown into empty, and zero utilisation is the most permissive value there is. |
| USAGENEUTRAL-004 | usage | Model windows are deprioritising, never decisive, and never unclassified | INTENDED | `usage.windowSpecs` | `TestModelWindowsAreDeprioritisingNotDecisive` | 4 | Added in #46, strengthened after review. Carries USAGE-004 into the neutral shape. Promoting a model window to decisive makes an account at 10% real usage report a hard limit, which skips both manual-switch guards, can render a healthy pool exhausted, and removes the drain pass that keeps an all-model-capped pool usable. The assertion is positive: the first version only checked that nothing foreign was in the deprioritising set, which passes when the set is EMPTY — and empty is what a forgotten role produces, since ignored is the zero value. |
| USAGENEUTRAL-005 | usage | A naive max over all windows would change behavior, and is asserted to differ | INTENDED | `provider.UsageSnapshot.WithRole` | `TestNaiveMaxOverAllWindowsWouldChangeBehavior` | 4 | Added in #46. The counterfactual asserted rather than described: if the naive rule ever agrees with the real one, the roles have stopped mattering and a reader should find out from a test. |
| USAGENEUTRAL-006 | usage | A window cux has no rule for is carried but never acted on | INTENDED | `provider.WindowRole` | `TestUnknownWindowIsCarriedButIgnored` | 4 | Added in #46. The endpoint has added windows over time. The zero value of `WindowRole` is ignored, so a window nobody classified cannot be promoted into a decision by omission. |
| USAGENEUTRAL-007 | usage | A snapshot carries a provider-qualified account reference | INTENDED | `usage.AccountUsage.Snapshot` | `TestSnapshotCarriesItsAccount` | 4 | Added in #46. |
| USAGENEUTRAL-008 | usage | With both account-wide windows at the hard limit the reason names the 5-hour window | INTENDED | `usage.IsOverThreshold` | `TestHardLimitTieReportsTheFiveHourWindow` | 4 | Added in #46. Not a new rule — existing behavior that nothing pinned. The hard-limit branch checks 5h before 7d while the soft branch checks 7d before 5h, and USAGE-002 describes the ordering as 7d-first without qualification. Visible only through the reason string, so a Phase 5 reorder would change swap history and pass the whole suite. |
| USAGENEUTRAL-009 | usage | Window labels and durations are carried correctly | INTENDED | `usage.windowSpecs` | `TestWindowLabelsAndDurationsAreCorrect` | 4 | Added in #46 after review. Both were written by the conversion and read by nothing, so swapping the opus and sonnet labels — a user-visible mislabelling — passed the whole suite. |
| USAGENEUTRAL-010 | usage | A window whose role disagrees with its id is not converted into a decisive field | INTENDED | `usage.FromSnapshot` | `TestRoleLaunderingIsRefused` | 4 | Fixed in #46 after review. `FromSnapshot` switched on the id alone, so a window marked ignored but named `five_hour` was written into the field `IsOverThreshold` reads. The conversion between a role-annotated shape and a role-free one is exactly where the annotation can be lost, so it is checked rather than trusted. |

---

## Counts

| Classification | Count |
|---|---|
| INTENDED | 157 |
| LEGACY-CONTRACT | 2 |
| UNRESOLVED | 3 |
| **Total** | **162** |

These counts are mirrored into `testdata/behavior-inventory.json`.
`internal/inventory` enforces the agreement: it parses this table and
fails if the counts, any row's fields, or any named test disagree with
the JSON or with the suite. Before that test existed this sentence was an
aspiration rather than something anything checked.

---

## Behaviors NOT safely testable without a production seam

Recorded honestly rather than contaminating the baseline at Phase 1. **No
production code was changed during Phase 1 to make any of these testable.**

> **Phase 2 update:** defects **E** and **F** (updater checksum) were resolved in
> #4 and are now covered by `UPD-001`/`UPD-002` above. `verifyChecksum` needed no
> seam — it was already testable via an `httptest` sidecar server.
>
> Defect **A** was resolved in #14. The seam Phase 1 predicted — a shared
> `Mutate(func(*State) error)` helper — is exactly what was built, and it is now
> covered by `STATE-001`…`STATE-004`. Defect **B**'s call site was resolved in #12
> by extracting `swapHistoryEntry`, also as predicted.

### Defect B call site — swap-history usage lookup

- **Source:** `internal/wrapper/wrapper.go` (history append inside `Run`'s loop)
- **Reason:** The statement lives inside the wrapper's launch loop and is only
  reachable by starting a child process and driving it to a swap.
- **Status:** the **mechanism** is pinned (HIST-001) at the helper level, proving
  the two lookups disagree for exactly the account shape the call site uses.
- **Seam Phase 2 needs:** extract the history-entry construction into a pure
  function `swapHistoryEntry(from, to store.Account, p *pending, cache usage.Cache, …) history.Entry`.
  That is independently reviewable and makes the fix a one-line change inside a tested function.

### Defect C — Windows + attach exit-code type mismatch

- **Source:** `internal/ptyhost/ptyhost_windows.go:winChild.Wait` vs `internal/wrapper/wrapper.go:launch`
- **Reason:** Requires a Windows host with a real ConPTY child. The test
  environment is macOS/Unix. A synthetic test asserting `errors.As` fails against
  `*ptyhost.exitError` would restate the type system, not the behavior.
- **Seam Phase 2 needs:** have `winChild.Wait` return an error that satisfies
  `errors.As(&*exec.ExitError)`, or have `launch` extract the code through a small
  `exitCodeOf(error) (int, bool)` helper both child types satisfy — testable on any OS.

### The `cachedUsage` call site inside `evaluateThresholdSwap`

- **Source:** `internal/wrapper/wrapper.go:evaluateThresholdSwap`
- **Reason:** Reads live state through `switcher.CurrentLiveEmail()` and
  `switcher.CurrentLiveCacheKey()`, both of which read the real credential store.
  Existing tests (`TestEvaluateThresholdSwapIgnoresAStaleReading`,
  `TestEvaluateThresholdSwapFiresOnAFreshReading`) already cover the staleness
  invariant through that path; the remaining branches (auto-switch disabled,
  manual strategy, candidate unavailable) would need a live-identity seam.
- **Seam Phase 4 needs:** the `AccountRef` / identity abstraction already planned —
  once live identity is injectable, these branches become ordinary table tests.

---

## Package removals

Recorded here because a removed package has no behavior row, but its
absence is still a fact about the codebase.

| Package | Removed in | Justification | Follow-up |
|---|---|---|---|
| `internal/session` | #5 | Zero import statements anywhere in the module, test files included. Duplicated `wrapper.bestEffortSessionID` and re-implemented `paths.ProjectTranscriptDir` privately. No behavior change: nothing executed it. | #20 — the deleted code preferred `$CLAUDE_SESSION_ID` over an mtime scan, which the live path does not. Tracked as a capability gap rather than smuggled into the deletion. |

---

## What this inventory does NOT claim

- It does not claim every `INTENDED` behavior is good design.
- It does not claim users depend on every behavior listed. Only `INTENDED` and
  `LEGACY-CONTRACT` rows are compatibility promises; `BUG` rows are pinned so they
  can be changed deliberately.
- It does not claim completeness. Coverage was targeted at the boundaries Phase 4
  and Phase 5 will disturb, not at maximising line coverage.
