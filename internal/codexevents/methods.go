package codexevents

// The notification methods 0.146.0 defines.
//
// # Why a list of methods cux does nothing with
//
// So "unknown" means what it says. Without it, every notification cux
// has no neutral kind for -- item deltas, plan updates, fs changes --
// would be reported as a method this build has never seen, and the one
// signal that should mean "Codex added something" would fire forty
// times a turn and be ignored.
//
// Taken from server_notification_definitions! in
// app-server-protocol/src/protocol/common.rs at rust-v0.146.0. It is
// evidence about a VERSION, not a permission: nothing is refused for
// being absent and nothing is trusted for being present.
var knownMethods = map[string]bool{
	"error": true, "warning": true, "guardianWarning": true,
	"deprecationNotice": true, "configWarning": true,

	"thread/started": true, "thread/status/changed": true,
	"thread/archived": true, "thread/deleted": true, "thread/unarchived": true,
	"thread/closed": true, "thread/name/updated": true,
	"thread/goal/updated": true, "thread/goal/cleared": true,
	"thread/environment/connected": true, "thread/environment/disconnected": true,
	"thread/settings/updated": true, "thread/tokenUsage/updated": true,
	"thread/compacted": true,

	"turn/started": true, "turn/completed": true, "turn/diff/updated": true,
	"turn/plan/updated": true, "turn/moderationMetadata": true,
	"hook/started": true, "hook/completed": true,

	"item/started": true, "item/completed": true,
	"item/autoApprovalReview/started": true, "item/autoApprovalReview/completed": true,
	"item/agentMessage/delta": true, "item/plan/delta": true,
	"item/commandExecution/outputDelta":         true,
	"item/commandExecution/terminalInteraction": true,
	"item/fileChange/outputDelta":               true, "item/fileChange/patchUpdated": true,
	"item/mcpToolCall/progress":       true,
	"item/reasoning/summaryTextDelta": true, "item/reasoning/summaryPartAdded": true,
	"item/reasoning/textDelta": true,

	"rawResponseItem/completed": true, "rawResponse/completed": true,
	"command/exec/outputDelta": true, "process/outputDelta": true,
	"process/exited": true, "serverRequest/resolved": true,

	"account/updated": true, "account/rateLimits/updated": true,
	"app/list/updated": true, "skills/changed": true,
	"mcpServer/oauthLogin/completed": true, "mcpServer/startupStatus/updated": true,
	"remoteControl/status/changed": true, "fs/changed": true,
	"externalAgentConfig/import/progress":  true,
	"externalAgentConfig/import/completed": true,
	"model/rerouted":                       true, "model/verification": true,
	"model/safetyBuffering/updated":  true,
	"fuzzyFileSearch/sessionUpdated": true, "fuzzyFileSearch/sessionCompleted": true,
	"windows/worldWritableWarning": true, "windowsSandbox/setupCompleted": true,
	"account/login/completed": true,

	"thread/realtime/started": true, "thread/realtime/itemAdded": true,
	"thread/realtime/transcript/delta": true, "thread/realtime/transcript/done": true,
	"thread/realtime/outputAudio/delta": true, "thread/realtime/sdp": true,
	"thread/realtime/error": true, "thread/realtime/closed": true,
}

func isKnownMethod(m string) bool { return knownMethods[m] }

// KnownMethods returns the methods this build has seen, for tests and
// diagnostics.
func KnownMethods() []string {
	out := make([]string, 0, len(knownMethods))
	for m := range knownMethods {
		out = append(out, m)
	}
	return out
}
