package rpcv1

// Handshake and general control-plane RPC methods.
const (
	MethodHello         = "rpc.hello"
	MethodPing          = "rpc.ping"
	MethodCancelRequest = "$/cancelRequest"
)

// neowarpd control-plane RPC methods (Named Pipe / Unix socket / stdio).
const (
	MethodDaemonStatus             = "daemon.status"
	MethodDaemonDrain              = "daemon.drain"
	MethodDaemonShutdown           = "daemon.shutdown"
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

// Declarative native view and append-only stream RPC methods.
const (
	MethodViewOpen        = "view.open"
	MethodViewPatch       = "view.patch"
	MethodViewClose       = "view.close"
	MethodViewSnapshot    = "view.snapshot"
	MethodViewAction      = "view.action"
	MethodViewStreamChunk = "view.stream.chunk"
)

// Agent adapter RPC methods.
const (
	MethodAgentCapabilities  = "agent.capabilities"
	MethodAgentSessionNew    = "agent.session.new"
	MethodAgentSessionResume = "agent.session.resume"
	MethodAgentSessionCancel = "agent.session.cancel"
	MethodAgentEvent         = "agent.event"
)

// Host capability proxy RPC methods (TS plugin -> Go host).
const (
	MethodHostWorkspaceRead  = "host.workspace.read"
	MethodHostWorkspaceWrite = "host.workspace.write"
	MethodHostRunnerExecute  = "host.runner.execute"
	MethodHostArtifactWrite  = "host.artifact.write"
	MethodHostGitRead        = "host.git.read"
	MethodHostGitWrite       = "host.git.write"
	MethodHostNetworkRequest = "host.network.request"
	MethodHostBrowserVerify  = "host.browser.verify"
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
	}
	return "", false
}

// HelloParams opens a control-plane connection.
type HelloParams struct {
	APIVersion string `json:"apiVersion"`
	Client     string `json:"client"`
	Version    string `json:"version,omitempty"`
}

// HelloResult confirms protocol compatibility and message limits.
type HelloResult struct {
	APIVersion      string `json:"apiVersion"`
	Server          string `json:"server"`
	PID             int    `json:"pid"`
	MaxMessageBytes int    `json:"maxMessageBytes"`
}

// CancelRequestParams cancels an in-flight RPC by request ID.
type CancelRequestParams struct {
	ID ID `json:"id"`
}

// DaemonStatusResult reports neowarpd liveness and workload counters.
type DaemonStatusResult struct {
	PID           int    `json:"pid"`
	SchemaVersion int    `json:"schemaVersion"`
	Draining      bool   `json:"draining"`
	ActiveTasks   int    `json:"activeTasks"`
	ActiveLeases  int    `json:"activeLeases"`
	DataDir       string `json:"dataDir,omitempty"`
}

// PluginInitParams passes host configuration when starting a plugin process.
type PluginInitParams struct {
	APIVersion      string `json:"apiVersion"`
	PluginID        string `json:"pluginId"`
	WorkspaceID     string `json:"workspaceId,omitempty"`
	MaxMessageBytes int    `json:"maxMessageBytes"`
}

// PluginHealthResult reports plugin readiness and runtime reference count.
type PluginHealthResult struct {
	State      PluginState `json:"state"`
	ActiveRefs int         `json:"activeRefs"`
}
