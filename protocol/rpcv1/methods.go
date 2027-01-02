package rpcv1

const (
	MethodHello         = "rpc.hello"
	MethodPing          = "rpc.ping"
	MethodCancelRequest = "$/cancelRequest"
)

const (
	MethodDaemonStatus            = "daemon.status"
	MethodDaemonDrain             = "daemon.drain"
	MethodDaemonShutdown          = "daemon.shutdown"
	MethodDaemonReloadConfig      = "daemon.reload_config"
	MethodDaemonHotUpdateTrigger  = "daemon.hot_update.trigger"
	MethodDaemonSetEdgeGateway    = "daemon.set_edge_gateway"
	MethodDaemonSelfControlSet    = "daemon.self_control.set"
	MethodDaemonSelfControlStatus = "daemon.self_control.status"
	MethodApprovalList            = "approval.list"
	MethodApprovalResolve         = "approval.resolve"
	MethodEventSubscribe          = "event.subscribe"
	MethodEventUnsubscribe        = "event.unsubscribe"
	MethodEventNotify             = "event.notify"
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

const (
	MethodChatSessionCreate         = "chat.session.create"
	MethodChatSessionList           = "chat.session.list"
	MethodChatHarnessSessionsList   = "chat.harness.sessions.list"
	MethodChatSessionGet            = "chat.session.get"
	MethodChatSessionUpdate         = "chat.session.update"
	MethodChatSessionClose          = "chat.session.close"
	MethodChatSessionSend           = "chat.session.send"
	MethodChatSessionSteer          = "chat.session.steer"
	MethodChatSessionStop           = "chat.session.stop"
	MethodChatSessionRewind         = "chat.session.rewind"
	MethodChatSessionFork           = "chat.session.fork"
	MethodChatSessionHandoff        = "chat.session.handoff"
	MethodChatSessionClear          = "chat.session.clear"
	MethodChatSessionCompact        = "chat.session.compact"
	MethodChatHistoryPage           = "chat.history.page"
	MethodChatItemOutput            = "chat.item.output"
	MethodChatQueueList             = "chat.queue.list"
	MethodChatQueueEdit             = "chat.queue.edit"
	MethodChatQueueReorder          = "chat.queue.reorder"
	MethodChatQueueRemove           = "chat.queue.remove"
	MethodChatQueueSteer            = "chat.queue.steer"
	MethodChatQueueSendAll          = "chat.queue.sendAll"
	MethodChatQueueResume           = "chat.queue.resume"
	MethodChatModelsList            = "chat.models.list"
	MethodChatCommandsList          = "chat.commands.list"
	MethodChatAttachmentUpload      = "chat.attachment.upload"
	MethodChatSubscribe             = "chat.subscribe"
	MethodChatUnsubscribe           = "chat.unsubscribe"
	MethodChatEvent                 = "chat.event"
	MethodChatPromptList            = "chat.prompt.list"
	MethodChatPromptResolve         = "chat.prompt.resolve"
	MethodChatPromptCancel          = "chat.prompt.cancel"
	MethodChatPermissionRulesList   = "chat.permission.rules.list"
	MethodChatPermissionRuleRevoke  = "chat.permission.rule.revoke"
	MethodChatSwarmGet              = "chat.swarm.get"
	MethodChatSwarmWatch            = "chat.swarm.watch"
	MethodChatSwarmUnwatch          = "chat.swarm.unwatch"
	MethodChatSwarmWorkerTranscript = "chat.swarm.worker.transcript"
	MethodChatSwarmEvent            = "chat.swarm.event"
)

const (
	MethodBotCreate               = "bot.create"
	MethodBotList                 = "bot.list"
	MethodBotGet                  = "bot.get"
	MethodBotUpdate               = "bot.update"
	MethodBotDelete               = "bot.delete"
	MethodBotSessionCreate        = "bot.session.create"
	MethodBotSessionList          = "bot.session.list"
	MethodBotSessionRename        = "bot.session.rename"
	MethodBotSessionDelete        = "bot.session.delete"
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
	MethodBotScheduleRun          = "bot.schedule.run"
	MethodBotSuggestList          = "bot.suggest.list"
	MethodBotSuggestAdd           = "bot.suggest.add"
	MethodBotSuggestStart         = "bot.suggest.start"
	MethodBotSuggestDismiss       = "bot.suggest.dismiss"
	MethodBotToolsList            = "bot.tools.list"
	MethodBotToolsUpsert          = "bot.tools.upsert"
	MethodBotToolsDelete          = "bot.tools.delete"
	MethodBotToolsOAuthStart      = "bot.tools.oauth.start"
	MethodBotSkillsList           = "bot.skills.list"
	MethodBotMemoryList           = "bot.memory.list"
	MethodBotMemoryUndo           = "bot.memory.undo"
	MethodBotEnvDiscover          = "bot.env.discover"
	MethodBotPluginList           = "bot_plugin.list"
	MethodBotPluginStatus         = "bot_plugin.status"
	MethodBotPluginApply          = "bot_plugin.apply"
)

const (
	MethodWarehouseList   = "warehouse.list"
	MethodWarehouseGet    = "warehouse.get"
	MethodWarehouseSave   = "warehouse.save"
	MethodWarehouseDelete = "warehouse.delete"

	MethodCanvasList   = "canvas.list"
	MethodCanvasGet    = "canvas.get"
	MethodCanvasCreate = "canvas.create"
	MethodCanvasPatch  = "canvas.patch"
	MethodCanvasUndo   = "canvas.undo"
	MethodCanvasDelete = "canvas.delete"

	MethodBoardList       = "board.list"
	MethodBoardGet        = "board.get"
	MethodBoardPin        = "board.pin"
	MethodBoardPatch      = "board.patch"
	MethodBoardEdit       = "board.edit"
	MethodBoardUpdateMeta = "board.update_meta"
	MethodBoardClaim      = "board.claim"
	MethodBoardUnpin      = "board.unpin"

	MethodFeedAttach       = "feed.attach"
	MethodFeedDetach       = "feed.detach"
	MethodFeedConsume      = "feed.consume"
	MethodFeedList         = "feed.list"
	MethodFeedStatus       = "feed.status"
	MethodFeedRead         = "feed.read"
	MethodFeedStart        = "feed.start"
	MethodFeedStop         = "feed.stop"
	MethodFeedRestart      = "feed.restart"
	MethodFeedLeaseAcquire = "feed.lease.acquire"
	MethodFeedLeaseRelease = "feed.lease.release"
	MethodFeedSubscribe    = "feed.subscribe"
	MethodFeedUnsubscribe  = "feed.unsubscribe"
	MethodFeedEvent        = "feed.event"
)

const (
	MethodEnvList            = "env.list"
	MethodEnvSSHUpsert       = "env.ssh.upsert"
	MethodEnvSSHDelete       = "env.ssh.delete"
	MethodEnvSSHImportConfig = "env.ssh.importConfig"
	MethodEnvBrowseDir       = "env.browseDir"
	MethodEnvFileOp          = "env.fileOp"

	MethodProjectCatalog = "project.catalog"
	MethodProjectInspect = "project.inspect"
	MethodProjectAdd     = "project.add"
	MethodProjectUpdate  = "project.update"
	MethodProjectRemove  = "project.remove"

	MethodWorkspaceBranches = "workspace.branches"
	MethodWorkspaceCreate   = "workspace.create"
	MethodWorkspaceUpdate   = "workspace.update"
	MethodWorkspaceRemove   = "workspace.remove"

	MethodSQLiteInspect = "sqlite.inspect"
	MethodSQLiteQueryRO = "sqlite.query_ro"
)

const (
	MethodControlExecute      = "control.execute"
	MethodControlCatalog      = "control.catalog"
	MethodDesktopRegister     = "desktop.register"
	MethodDesktopUnregister   = "desktop.unregister"
	MethodDesktopUIExecute    = "desktop.ui.execute"
	MethodDesktopTerminalOp   = "desktop.terminal.op"
	MethodDesktopViewDispatch = "desktop.view.dispatch"
	MethodDesktopStatusUpdate = "desktop.status.update"
	MethodDesktopCanvasSync   = "desktop.canvas.sync"
	MethodDesktopBoardSync    = "desktop.board.sync"
	MethodDesktopHotSwap      = "desktop.hot_swap"
)

type HelloParams struct {
	APIVersion string `json:"apiVersion"`
	Client     string `json:"client"`
	Version    string `json:"version,omitempty"`
}

type HelloResult struct {
	APIVersion      string   `json:"apiVersion"`
	Server          string   `json:"server"`
	PID             int      `json:"pid"`
	MaxMessageBytes int      `json:"maxMessageBytes"`
	Version         string   `json:"version,omitempty"`
	BinaryHash      string   `json:"binaryHash,omitempty"`
	Features        []string `json:"features,omitempty"`
}

type CancelRequestParams struct {
	ID ID `json:"id"`
}

type DaemonStatusResult struct {
	PID                int    `json:"pid"`
	SchemaVersion      int    `json:"schemaVersion"`
	Draining           bool   `json:"draining"`
	ActiveTasks        int    `json:"activeTasks"`
	ActiveLeases       int    `json:"activeLeases"`
	DataDir            string `json:"dataDir,omitempty"`
	Version            string `json:"version,omitempty"`
	BinaryHash         string `json:"binaryHash,omitempty"`
	Role               string `json:"role,omitempty"`
	ActiveChatTurns    int    `json:"activeChatTurns"`
	ActiveSubagents    int    `json:"activeSubagents"`
	ActiveOrchWorkers  int    `json:"activeOrchWorkers"`
	PendingPrompts     int    `json:"pendingPrompts"`
	ActiveFeedWorkers  int    `json:"activeFeedWorkers"`
	ActiveFeedLeases   int    `json:"activeFeedLeases"`
	AttachedClients    int    `json:"attachedClients"`
	EdgeGatewayEnabled bool   `json:"edgeGatewayEnabled,omitempty"`
	EdgeMCPURL         string `json:"edgeMcpUrl,omitempty"`
}

type DaemonDrainParams struct {
	TimeoutMs int64  `json:"timeout_ms,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Force     bool   `json:"force,omitempty"`
	Wait      bool   `json:"wait,omitempty"`
}

type DaemonDrainResult struct {
	DrainedCleanly          bool     `json:"drained_cleanly"`
	ParkedTasks             int      `json:"parked_tasks,omitempty"`
	WriterLockReleased      bool     `json:"writer_lock_released"`
	Busy                    bool     `json:"busy,omitempty"`
	ActiveChatTurns         int      `json:"active_chat_turns,omitempty"`
	ActiveOrchWorkers       int      `json:"active_orch_workers,omitempty"`
	PendingPrompts          int      `json:"pending_prompts,omitempty"`
	HandoffAccepted         bool     `json:"handoff_accepted,omitempty"`
	DrainingSessionIDs      []string `json:"draining_session_ids,omitempty"`
	PendingApprovalIDs      []string `json:"pending_approval_ids,omitempty"`
	DrainingEndpointKind    string   `json:"draining_endpoint_kind,omitempty"`
	DrainingEndpointAddress string   `json:"draining_endpoint_address,omitempty"`
	Message                 string   `json:"message,omitempty"`
}

type ChatSubscribeParams struct {
	SessionID           string `json:"session_id"`
	IncludeLiveSnapshot bool   `json:"include_live_snapshot,omitempty"`
}

type DaemonReloadConfigParams struct {
	Reason string `json:"reason,omitempty"`
}

type DesktopHotSwapParams struct {
	Force   bool  `json:"force,omitempty"`
	DelayMs int64 `json:"delay_ms,omitempty"`
}

type DesktopHotSwapResult struct {
	OK             bool     `json:"ok"`
	Triggered      bool     `json:"triggered"`
	Scheduled      bool     `json:"scheduled,omitempty"`
	DelayMs        int64    `json:"delay_ms,omitempty"`
	ActiveVersion  string   `json:"active_version,omitempty"`
	TargetVersion  string   `json:"target_version,omitempty"`
	AlreadyCurrent bool     `json:"already_current,omitempty"`
	InFlight       bool     `json:"in_flight,omitempty"`
	BlockedByTerms []string `json:"blocked_by_terminals,omitempty"`
	Message        string   `json:"message,omitempty"`
}

type DaemonReloadHookResult struct {
	Name  string `json:"name"`
	Count int    `json:"count,omitempty"`
	Error string `json:"error,omitempty"`
}

type DaemonReloadConfigResult struct {
	OK                     bool                     `json:"ok"`
	PluginEnabled          bool                     `json:"plugin_enabled"`
	ExternalClientsEnabled bool                     `json:"external_clients_enabled"`
	BotsAutoApproveUI      bool                     `json:"bots_auto_approve_ui"`
	SystemSkillsSynced     int                      `json:"system_skills_synced,omitempty"`
	SchedulesRefreshed     bool                     `json:"schedules_refreshed,omitempty"`
	Hooks                  []DaemonReloadHookResult `json:"hooks,omitempty"`
	Errors                 []string                 `json:"errors,omitempty"`
}

type EdgeGatewayConfig struct {
	Enabled         bool   `json:"enabled"`
	EndpointKind    string `json:"endpoint_kind,omitempty"`
	EndpointAddress string `json:"endpoint_address,omitempty"`
	MCPURL          string `json:"mcp_url,omitempty"`
	MCPToken        string `json:"mcp_token,omitempty"`
	ProxyAuthToken  string `json:"proxy_auth_token,omitempty"`
}

type DaemonSetEdgeGatewayParams struct {
	EdgeGatewayConfig
	Clear bool `json:"clear,omitempty"`
}

type DaemonSetEdgeGatewayResult struct {
	OK              bool   `json:"ok"`
	Enabled         bool   `json:"enabled"`
	EndpointKind    string `json:"endpoint_kind,omitempty"`
	EndpointAddress string `json:"endpoint_address,omitempty"`
	MCPURL          string `json:"mcp_url,omitempty"`
	HasMCPToken     bool   `json:"has_mcp_token,omitempty"`
}

type SQLiteInspectParams struct {
	Path  string `json:"path"`
	Table string `json:"table,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type SQLiteColumn struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	NotNull    bool   `json:"not_null,omitempty"`
	PrimaryKey bool   `json:"primary_key,omitempty"`
}

type SQLiteTableData struct {
	Headers   []string   `json:"headers"`
	Rows      [][]string `json:"rows"`
	TotalRows int        `json:"total_rows"`
	Truncated bool       `json:"truncated,omitempty"`
}

type SQLiteInspectResult struct {
	Path        string           `json:"path"`
	Tables      []string         `json:"tables"`
	ActiveTable string           `json:"active_table,omitempty"`
	Schema      []SQLiteColumn   `json:"schema,omitempty"`
	Data        *SQLiteTableData `json:"data,omitempty"`
}

type SQLiteQueryROParams struct {
	Path      string `json:"path"`
	Query     string `json:"query"`
	MaxRows   int    `json:"max_rows,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

type SQLiteQueryROResult struct {
	Path      string           `json:"path"`
	Columns   []string         `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	RowCount  int              `json:"row_count"`
	Truncated bool             `json:"truncated,omitempty"`
	Latest    map[string]any   `json:"latest,omitempty"`
}
