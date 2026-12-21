package rpcv1

const (
	MethodHello         = "rpc.hello"
	MethodPing          = "rpc.ping"
	MethodCancelRequest = "$/cancelRequest"
)

const (
	MethodDaemonStatus             = "daemon.status"
	MethodDaemonDrain              = "daemon.drain"
	MethodDaemonShutdown           = "daemon.shutdown"
	MethodDaemonSelfControlSet     = "daemon.self_control.set"
	MethodDaemonSelfControlStatus  = "daemon.self_control.status"
	MethodGoalCreate               = "goal.create"
	MethodGoalGet                  = "goal.get"
	MethodGoalList                 = "goal.list"
	MethodGoalCancel               = "goal.cancel"
	MethodTaskCreate               = "task.create"
	MethodTaskGet                  = "task.get"
	MethodTaskList                 = "task.list"
	MethodTaskCancel               = "task.cancel"
	MethodTaskTransition           = "task.transition"
	MethodApprovalList             = "approval.list"
	MethodApprovalResolve          = "approval.resolve"
	MethodEventSubscribe           = "event.subscribe"
	MethodEventUnsubscribe         = "event.unsubscribe"
	MethodEventNotify              = "event.notify"
	MethodResearchSpecCreate       = "research.spec.create"
	MethodResearchRunStart         = "research.run.start"
	MethodResearchRunGet           = "research.run.get"
	MethodResearchMetricRecord     = "research.metric.record"
	MethodResearchConclusionRecord = "research.conclusion.record"
)

// Plugin lifecycle and dispatch RPC methods (Go host -> TS plugin).
const (
	MethodPluginInitialize    = "plugin.initialize"
	MethodPluginActivate      = "plugin.activate"
	MethodPluginDeactivate    = "plugin.deactivate"
	MethodPluginHealth        = "plugin.health"
	MethodPluginInvokeCommand = "plugin.command.invoke"
	MethodPluginRunTask       = "plugin.task.run"
)

const (
	MethodViewOpen        = "view.open"
	MethodViewPatch       = "view.patch"
	MethodViewClose       = "view.close"
	MethodViewSnapshot    = "view.snapshot"
	MethodViewAction      = "view.action"
	MethodViewStreamChunk = "view.stream.chunk"
)

const (
	MethodAgentCapabilities  = "agent.capabilities"
	MethodAgentSessionNew    = "agent.session.new"
	MethodAgentSessionResume = "agent.session.resume"
	MethodAgentSessionCancel = "agent.session.cancel"
	MethodAgentEvent         = "agent.event"
)

// Host capability proxy RPC methods (TS plugin -> Go host).
const (
	MethodHostWorkspaceRead      = "host.workspace.read"
	MethodHostWorkspaceWrite     = "host.workspace.write"
	MethodHostRunnerExecute      = "host.runner.execute"
	MethodHostArtifactWrite      = "host.artifact.write"
	MethodHostGitRead            = "host.git.read"
	MethodHostGitWrite           = "host.git.write"
	MethodHostNetworkRequest     = "host.network.request"
	MethodHostBrowserVerify      = "host.browser.verify"
	MethodHostBotsList           = "host.bots.list"
	MethodHostBotsDeliverMessage = "host.bots.deliverMessage"
	MethodHostBotsItemUpdate     = "host.bots.itemUpdate"
	MethodHostBotsSubscribe      = "host.bots.subscribe"
	MethodHostBotsEvent          = "host.bots.event"
)

const (
	MethodChatSessionCreate        = "chat.session.create"
	MethodChatSessionList          = "chat.session.list"
	MethodChatSessionGet           = "chat.session.get"
	MethodChatSessionClose         = "chat.session.close"
	MethodChatSessionSend          = "chat.session.send"
	MethodChatSessionSteer         = "chat.session.steer"
	MethodChatSessionStop          = "chat.session.stop"
	MethodChatSessionRewind        = "chat.session.rewind"
	MethodChatSessionFork          = "chat.session.fork"
	MethodChatSessionHandoff       = "chat.session.handoff"
	MethodChatHistoryPage          = "chat.history.page"
	MethodChatQueueList            = "chat.queue.list"
	MethodChatQueueEdit            = "chat.queue.edit"
	MethodChatQueueReorder         = "chat.queue.reorder"
	MethodChatQueueRemove          = "chat.queue.remove"
	MethodChatQueueSendAll         = "chat.queue.sendAll"
	MethodChatQueueResume          = "chat.queue.resume"
	MethodChatModelsList           = "chat.models.list"
	MethodChatAttachmentUpload     = "chat.attachment.upload"
	MethodChatSubscribe            = "chat.subscribe"
	MethodChatUnsubscribe          = "chat.unsubscribe"
	MethodChatEvent                = "chat.event"
	MethodChatPromptList           = "chat.prompt.list"
	MethodChatPromptResolve        = "chat.prompt.resolve"
	MethodChatPromptCancel         = "chat.prompt.cancel"
	MethodChatPermissionRulesList  = "chat.permission.rules.list"
	MethodChatPermissionRuleRevoke = "chat.permission.rule.revoke"
)

const (
	MethodBotCreate               = "bot.create"
	MethodBotList                 = "bot.list"
	MethodBotGet                  = "bot.get"
	MethodBotUpdate               = "bot.update"
	MethodBotDelete               = "bot.delete"
	MethodBotRuntimeSuspend       = "bot.runtime.suspend"
	MethodBotRuntimeKeepAlive     = "bot.runtime.keep_alive"
	MethodBotItemAdd              = "bot.item.add"
	MethodBotItemList             = "bot.item.list"
	MethodBotItemShow             = "bot.item.show"
	MethodBotItemSet              = "bot.item.set"
	MethodBotItemSnooze           = "bot.item.snooze"
	MethodBotItemComment          = "bot.item.comment"
	MethodBotItemDone             = "bot.item.done"
	MethodBotItemCancel           = "bot.item.cancel"
	MethodBotItemLink             = "bot.item.link"
	MethodBotOrchRunCreate        = "bot.orchestration.runCreate"
	MethodBotOrchWorkerStart      = "bot.orchestration.workerStart"
	MethodBotOrchWorkerShow       = "bot.orchestration.workerShow"
	MethodBotOrchWorkerRead       = "bot.orchestration.workerRead"
	MethodBotOrchWorkerList       = "bot.orchestration.workerList"
	MethodBotOrchWorkerStop       = "bot.orchestration.workerStop"
	MethodBotOrchWorkerAbandon    = "bot.orchestration.workerAbandon"
	MethodBotOrchWorkerRelease    = "bot.orchestration.workerRelease"
	MethodBotOrchWorkerKeepOpen   = "bot.orchestration.workerKeepOpen"
	MethodBotOrchWorkerDone       = "bot.orchestration.workerDone"
	MethodBotOrchSend             = "bot.orchestration.send"
	MethodBotOrchCheck            = "bot.orchestration.check"
	MethodBotOrchKeepalive        = "bot.orchestration.check.keepalive"
	MethodBotOrchReply            = "bot.orchestration.reply"
	MethodBotOrchInbox            = "bot.orchestration.inbox"
	MethodBotOrchGateCreate       = "bot.orchestration.gateCreate"
	MethodBotOrchGateResolve      = "bot.orchestration.gateResolve"
	MethodBotOrchGateList         = "bot.orchestration.gateList"
	MethodBotOrchApprove          = "bot.orchestration.approve"
	MethodBotOrchDeny             = "bot.orchestration.deny"
	MethodBotUIAction             = "bot.ui.action"
	MethodBotGroupCreate          = "bot.group.create"
	MethodBotGroupList            = "bot.group.list"
	MethodBotGroupSend            = "bot.group.send"
	MethodBotGroupStop            = "bot.group.stop"
	MethodBotSkillProposalList    = "bot.skill.proposal.list"
	MethodBotSkillProposalApprove = "bot.skill.proposal.approve"
	MethodBotSkillProposalReject  = "bot.skill.proposal.reject"
	MethodBotImportDetect         = "bot.import.detect"
	MethodBotImportPlan           = "bot.import.plan"
	MethodBotImportExecute        = "bot.import.execute"
	MethodBotExportPackage        = "bot.export.package"
	MethodBotImportArchive        = "bot.import.archive"
	MethodBotLookNow              = "bot.look_around.run"
	MethodBotTidyNow              = "bot.tidy_up.run"
	MethodBotChiefDigest          = "bot.chief_of_staff.digest"
	MethodBotScheduleList         = "bot.schedule.list"
	MethodBotScheduleSet          = "bot.schedule.set"
)

const (
	MethodEnvList            = "env.list"
	MethodEnvSSHUpsert       = "env.ssh.upsert"
	MethodEnvSSHDelete       = "env.ssh.delete"
	MethodEnvSSHImportConfig = "env.ssh.importConfig"
	MethodEnvBrowseDir       = "env.browseDir"

	MethodProjectCatalog = "project.catalog"
	MethodProjectInspect = "project.inspect"
	MethodProjectAdd     = "project.add"
	MethodProjectUpdate  = "project.update"
	MethodProjectRemove  = "project.remove"

	MethodWorkspaceBranches = "workspace.branches"
	MethodWorkspaceCreate   = "workspace.create"
	MethodWorkspaceUpdate   = "workspace.update"
	MethodWorkspaceRemove   = "workspace.remove"
)

// Control-plane execution and desktop reverse bridge RPC methods.
const (
	MethodControlExecute      = "control.execute"
	MethodControlCatalog      = "control.catalog"
	MethodDesktopRegister     = "desktop.register"
	MethodDesktopUnregister   = "desktop.unregister"
	MethodDesktopUIExecute    = "desktop.ui.execute"
	MethodDesktopTerminalOp   = "desktop.terminal.op"
	MethodDesktopViewDispatch = "desktop.view.dispatch"
	MethodDesktopStatusUpdate = "desktop.status.update"
)

// RequiredCapability returns the manifest capability required to call a host
// proxy RPC method, or ("", false) if the method is not capability-gated.
func RequiredCapability(method string) (Capability, bool) {
	switch method {
	case MethodHostWorkspaceRead:
		return CapWorkspaceRead, true
	case MethodHostWorkspaceWrite:
		return CapWorkspaceWrite, true
	case MethodHostRunnerExecute:
		return CapRunnerExecute, true
	case MethodHostArtifactWrite:
		return CapArtifactsWrite, true
	case MethodHostGitRead:
		return CapGitRead, true
	case MethodHostGitWrite:
		return CapGitWrite, true
	case MethodHostNetworkRequest:
		return CapNetwork, true
	case MethodHostBrowserVerify:
		return CapBrowserVerify, true
	case MethodHostBotsList, MethodHostBotsSubscribe:
		return CapBotsRead, true
	case MethodHostBotsDeliverMessage, MethodHostBotsItemUpdate:
		return CapBotsDeliver, true
	}
	return "", false
}

type HelloParams struct {
	APIVersion string `json:"apiVersion"`
	Client     string `json:"client"`
	Version    string `json:"version,omitempty"`
}

type HelloResult struct {
	APIVersion      string `json:"apiVersion"`
	Server          string `json:"server"`
	PID             int    `json:"pid"`
	MaxMessageBytes int    `json:"maxMessageBytes"`
}

type CancelRequestParams struct {
	ID ID `json:"id"`
}

type DaemonStatusResult struct {
	PID           int    `json:"pid"`
	SchemaVersion int    `json:"schemaVersion"`
	Draining      bool   `json:"draining"`
	ActiveTasks   int    `json:"activeTasks"`
	ActiveLeases  int    `json:"activeLeases"`
	DataDir       string `json:"dataDir,omitempty"`
}

type PluginInitParams struct {
	APIVersion      string `json:"apiVersion"`
	PluginID        string `json:"pluginId"`
	WorkspaceID     string `json:"workspaceId,omitempty"`
	MaxMessageBytes int    `json:"maxMessageBytes"`
}
