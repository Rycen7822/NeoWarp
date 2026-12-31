package rpcv1

import "github.com/Rycen7822/NeoWarp/protocol/factoryv1"

// Frozen Desktop <-> neowarpd local IPC method and event names for the Factory plugin.
const (
	MethodFactoryStatus            = "factory.status"
	MethodFactoryConfigure         = factoryv1.MethodFactoryConfigure
	MethodFactoryRegister          = factoryv1.MethodFactoryRegister
	MethodFactoryList              = factoryv1.MethodFactoryList
	MethodFactoryGet               = factoryv1.MethodFactoryGet
	MethodFactoryCompile           = factoryv1.MethodFactoryCompile
	MethodFactoryReload            = factoryv1.MethodFactoryReload
	MethodFactoryDelete            = factoryv1.MethodFactoryDelete
	MethodFactoryRunStart          = factoryv1.MethodFactoryRunStart
	MethodFactoryRunList           = factoryv1.MethodFactoryRunList
	MethodFactoryRunGet            = factoryv1.MethodFactoryRunGet
	MethodFactoryRunPause          = factoryv1.MethodFactoryRunPause
	MethodFactoryRunResume         = factoryv1.MethodFactoryRunResume
	MethodFactoryRunCancel         = factoryv1.MethodFactoryRunCancel
	MethodFactoryRunFork           = factoryv1.MethodFactoryRunFork
	MethodFactoryRunRewind         = factoryv1.MethodFactoryRunRewind
	MethodFactoryStageLogs         = factoryv1.MethodFactoryStageLogs
	MethodFactoryIssueCreate       = factoryv1.MethodFactoryIssueCreate
	MethodFactoryIssueList         = factoryv1.MethodFactoryIssueList
	MethodFactoryIssueSearch       = factoryv1.MethodFactoryIssueSearch
	MethodFactoryIssueCheckout     = factoryv1.MethodFactoryIssueCheckout
	MethodFactoryIssueWakeup       = factoryv1.MethodFactoryIssueWakeup
	MethodFactoryQuotaPolicyUpsert = factoryv1.MethodFactoryQuotaPolicyUpsert
	MethodFactoryQuotaReserve      = factoryv1.MethodFactoryQuotaReserve
	MethodFactoryQuotaSettle       = factoryv1.MethodFactoryQuotaSettle
	MethodFactoryQuotaSummary      = factoryv1.MethodFactoryQuotaSummary
	MethodFactoryBrakeStatus       = factoryv1.MethodFactoryBrakeStatus
	MethodFactoryBrakeReset        = factoryv1.MethodFactoryBrakeReset
	MethodFactoryEmergencyStop     = factoryv1.MethodFactoryEmergencyStop
	MethodFactoryEmergencyResume   = factoryv1.MethodFactoryEmergencyResume
	MethodFactoryApprovalList      = factoryv1.MethodFactoryApprovalList
	MethodFactoryApprovalDecide    = factoryv1.MethodFactoryApprovalDecide
	MethodFactoryPRWatchList       = factoryv1.MethodFactoryPRWatchList
	MethodFactoryPRWatchSync       = factoryv1.MethodFactoryPRWatchSync
	MethodFactoryScorerList        = factoryv1.MethodFactoryScorerList
	MethodFactoryBenchmarkRun      = factoryv1.MethodFactoryBenchmarkRun
	MethodFactoryBenchmarkCompare  = factoryv1.MethodFactoryBenchmarkCompare
	MethodFactoryBackupSnapshot    = factoryv1.MethodFactoryBackupSnapshot
	MethodFactoryEvent             = factoryv1.NotificationFactoryEvent
)

// FactoryProxyMethods returns the frozen control-plane methods forwarded from neowarpd to the Factory plugin.
func FactoryProxyMethods() []string {
	return []string{
		MethodFactoryRegister,
		MethodFactoryList,
		MethodFactoryGet,
		MethodFactoryCompile,
		MethodFactoryReload,
		MethodFactoryDelete,
		MethodFactoryRunStart,
		MethodFactoryRunList,
		MethodFactoryRunGet,
		MethodFactoryRunPause,
		MethodFactoryRunResume,
		MethodFactoryRunCancel,
		MethodFactoryRunFork,
		MethodFactoryRunRewind,
		MethodFactoryStageLogs,
		MethodFactoryIssueCreate,
		MethodFactoryIssueList,
		MethodFactoryIssueSearch,
		MethodFactoryIssueCheckout,
		MethodFactoryIssueWakeup,
		MethodFactoryQuotaPolicyUpsert,
		MethodFactoryQuotaReserve,
		MethodFactoryQuotaSettle,
		MethodFactoryQuotaSummary,
		MethodFactoryBrakeStatus,
		MethodFactoryBrakeReset,
		MethodFactoryEmergencyStop,
		MethodFactoryEmergencyResume,
		MethodFactoryApprovalList,
		MethodFactoryApprovalDecide,
		MethodFactoryPRWatchList,
		MethodFactoryPRWatchSync,
		MethodFactoryScorerList,
		MethodFactoryBenchmarkRun,
		MethodFactoryBenchmarkCompare,
		MethodFactoryBackupSnapshot,
	}
}

// FactoryStatusResult reports installation, enablement, and live runtime state of the Factory plugin.
type FactoryStatusResult struct {
	Installed             bool                    `json:"installed"`
	Enabled               bool                    `json:"enabled"`
	Running               bool                    `json:"running"`
	PluginID              string                  `json:"plugin_id,omitempty"`
	DisplayName           string                  `json:"display_name,omitempty"`
	State                 string                  `json:"state"`
	PID                   int                     `json:"pid,omitempty"`
	PluginVersion         string                  `json:"plugin_version,omitempty"`
	BootEpoch             int64                   `json:"boot_epoch,omitempty"`
	SafetyPreset          factoryv1.SafetyPreset  `json:"safety_preset,omitempty"`
	EffectiveSafetyPreset factoryv1.SafetyPreset  `json:"effective_safety_preset,omitempty"`
	AllowWorkerApprovals  bool                    `json:"allow_worker_approvals,omitempty"`
	AllowFeishuL3Approval bool                    `json:"allow_feishu_l3_approval,omitempty"`
	StrictDurability      bool                    `json:"strict_durability,omitempty"`
	LitestreamMode        bool                    `json:"litestream_mode,omitempty"`
	Capabilities          factoryv1.Capabilities  `json:"capabilities"`
	ConfigSchema          []factoryv1.ConfigField `json:"config_schema,omitempty"`
	LastError             string                  `json:"last_error,omitempty"`
	Details               string                  `json:"details,omitempty"`
	RestartCount          int                     `json:"restart_count,omitempty"`
}

// FactoryConfigureParams updates Factory plugin enablement and policy settings via neowarpd.
type FactoryConfigureParams struct {
	Enabled                      *bool                   `json:"enabled,omitempty"`
	SafetyPreset                 *factoryv1.SafetyPreset `json:"safety_preset,omitempty"`
	AllowWorkerApprovals         *bool                   `json:"allow_worker_approvals,omitempty"`
	AllowFeishuL3Approval        *bool                   `json:"allow_feishu_l3_approval,omitempty"`
	StrictDurability             *bool                   `json:"strict_durability,omitempty"`
	LitestreamMode               *bool                   `json:"litestream_mode,omitempty"`
	DefaultMaxConcurrent         *int                    `json:"default_max_concurrent,omitempty"`
	DefaultMonthlyWeightedTokens *int64                  `json:"default_monthly_weighted_tokens,omitempty"`
	DefaultMonthlyTurns          *int64                  `json:"default_monthly_turns,omitempty"`
	PricingTablePath             *string                 `json:"pricing_table_path,omitempty"`
	Settings                     map[string]any          `json:"settings,omitempty"`
}

// FactoryConfigureResult reports the immediate outcome of factory.configure over daemon IPC.
type FactoryConfigureResult struct {
	OK      bool                `json:"ok"`
	Status  FactoryStatusResult `json:"status"`
	Message string              `json:"message,omitempty"`
}
