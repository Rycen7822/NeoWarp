package i18n

const (
	KeyFactoryTitle                            Key = "factory.title"
	KeyFactorySidebarLabel                     Key = "factory.sidebar_label"
	KeyFactoryCollapseSidebar                  Key = "factory.collapse_sidebar"
	KeyFactoryEmptyTitle                       Key = "factory.empty_title"
	KeyFactoryEmptyDesc                        Key = "factory.empty_desc"
	KeyFactoryRegister                         Key = "factory.register"
	KeyFactoryCompile                          Key = "factory.compile"
	KeyFactoryReload                           Key = "factory.reload"
	KeyFactoryStartRun                         Key = "factory.start_run"
	KeyFactoryPauseRun                         Key = "factory.pause_run"
	KeyFactoryResumeRun                        Key = "factory.resume_run"
	KeyFactoryCancelRun                        Key = "factory.cancel_run"
	KeyFactoryRefresh                          Key = "factory.refresh"
	KeyFactoryRegisterTitle                    Key = "factory.register_title"
	KeyFactoryFieldName                        Key = "factory.field_name"
	KeyFactoryFieldNamePlaceholder             Key = "factory.field_name_placeholder"
	KeyFactoryFieldRootDir                     Key = "factory.field_root_dir"
	KeyFactoryFieldRootDirPlaceholder          Key = "factory.field_root_dir_placeholder"
	KeyFactoryFieldIssuePrefix                 Key = "factory.field_issue_prefix"
	KeyFactoryFieldIssuePrefixPlaceholder      Key = "factory.field_issue_prefix_placeholder"
	KeyFactoryRegisterValidationErr            Key = "factory.register_validation_err"
	KeyFactoryActiveRunsFmt                    Key = "factory.active_runs_fmt"
	KeyFactoryPendingApprovalsFmt              Key = "factory.pending_approvals_fmt"
	KeyFactoryPluginDisabledTitle              Key = "factory.plugin_disabled_title"
	KeyFactoryPluginDisabledDesc               Key = "factory.plugin_disabled_desc"
	KeyFactoryOpenSettings                     Key = "factory.open_settings"
	KeyFactoryStatusActive                     Key = "factory.status_active"
	KeyFactoryStatusPaused                     Key = "factory.status_paused"
	KeyFactoryStatusArchived                   Key = "factory.status_archived"
	KeyFactoryStatusEmergencyStopped           Key = "factory.status_emergency_stopped"
	KeyFactoryRunStatusQueued                  Key = "factory.run_status_queued"
	KeyFactoryRunStatusRunning                 Key = "factory.run_status_running"
	KeyFactoryRunStatusPaused                  Key = "factory.run_status_paused"
	KeyFactoryRunStatusWaitingHuman            Key = "factory.run_status_waiting_human"
	KeyFactoryRunStatusWaitingGate             Key = "factory.run_status_waiting_gate"
	KeyFactoryRunStatusSucceeded               Key = "factory.run_status_succeeded"
	KeyFactoryRunStatusFailed                  Key = "factory.run_status_failed"
	KeyFactoryRunStatusCancelled               Key = "factory.run_status_cancelled"
	KeyFactoryStageStatusPending               Key = "factory.stage_status_pending"
	KeyFactoryStageStatusQueued                Key = "factory.stage_status_queued"
	KeyFactoryStageStatusScheduledRetry        Key = "factory.stage_status_scheduled_retry"
	KeyFactoryStageStatusRunning               Key = "factory.stage_status_running"
	KeyFactoryStageStatusPausing               Key = "factory.stage_status_pausing"
	KeyFactoryStageStatusWaitingGate           Key = "factory.stage_status_waiting_gate"
	KeyFactoryStageStatusWaitingHuman          Key = "factory.stage_status_waiting_human"
	KeyFactoryStageStatusSucceeded             Key = "factory.stage_status_succeeded"
	KeyFactoryStageStatusFailed                Key = "factory.stage_status_failed"
	KeyFactoryStageStatusTimedOut              Key = "factory.stage_status_timed_out"
	KeyFactoryStageStatusCancelled             Key = "factory.stage_status_cancelled"
	KeyFactoryStageStatusInterrupted           Key = "factory.stage_status_interrupted"
	KeyFactoryDAGTitle                         Key = "factory.dag_title"
	KeyFactoryDAGEmpty                         Key = "factory.dag_empty"
	KeyFactoryDAGVisitsFmt                     Key = "factory.dag_visits_fmt"
	KeyFactoryDAGStageStatsFmt                 Key = "factory.dag_stage_stats_fmt"
	KeyFactoryRunSelector                      Key = "factory.run_selector"
	KeyFactoryNoRuns                           Key = "factory.no_runs"
	KeyFactoryFrozenSnapshot                   Key = "factory.frozen_snapshot"
	KeyFactoryIsolationIsolated                Key = "factory.isolation_isolated"
	KeyFactoryIsolationShared                  Key = "factory.isolation_shared"
	KeyFactoryIsolationReadOnlyShared          Key = "factory.isolation_readonly_shared"
	KeyFactoryIsolationContainer               Key = "factory.isolation_container"
	KeyFactoryIsolationSandbox                 Key = "factory.isolation_sandbox"
	KeyFactoryInspectorTitle                   Key = "factory.inspector_title"
	KeyFactoryInspectorEmpty                   Key = "factory.inspector_empty"
	KeyFactoryTabChat                          Key = "factory.tab_chat"
	KeyFactoryTabDiff                          Key = "factory.tab_diff"
	KeyFactoryTabL1Logs                        Key = "factory.tab_l1_logs"
	KeyFactoryTabL2Findings                    Key = "factory.tab_l2_findings"
	KeyFactoryTabOutput                        Key = "factory.tab_output"
	KeyFactoryOpenStageChat                    Key = "factory.open_stage_chat"
	KeyFactoryOpenStageDiff                    Key = "factory.open_stage_diff"
	KeyFactoryNoStageChat                      Key = "factory.no_stage_chat"
	KeyFactoryChatSessionFmt                   Key = "factory.chat_session_fmt"
	KeyFactoryNoStageDiff                      Key = "factory.no_stage_diff"
	KeyFactoryNoL1Logs                         Key = "factory.no_l1_logs"
	KeyFactoryL1TailBadge                      Key = "factory.l1_tail_badge"
	KeyFactoryRefreshLogs                      Key = "factory.refresh_logs"
	KeyFactoryNoL2Findings                     Key = "factory.no_l2_findings"
	KeyFactoryL2QuorumFmt                      Key = "factory.l2_quorum_fmt"
	KeyFactoryL2SeverityCritical               Key = "factory.l2_severity_critical"
	KeyFactoryL2SeverityHigh                   Key = "factory.l2_severity_high"
	KeyFactoryL2SeverityMedium                 Key = "factory.l2_severity_medium"
	KeyFactoryL2SeverityLow                    Key = "factory.l2_severity_low"
	KeyFactoryNoFinalOutput                    Key = "factory.no_final_output"
	KeyFactoryFork                             Key = "factory.fork"
	KeyFactoryRewind                           Key = "factory.rewind"
	KeyFactoryForkTooltip                      Key = "factory.fork_tooltip"
	KeyFactoryRewindTooltip                    Key = "factory.rewind_tooltip"
	KeyFactoryCheckpointSHA                    Key = "factory.checkpoint_sha"
	KeyFactoryWorkerLabel                      Key = "factory.worker_label"
	KeyFactoryElapsedLabel                     Key = "factory.elapsed_label"
	KeyFactoryTokensLabel                      Key = "factory.tokens_label"
	KeyFactoryErrorLabel                       Key = "factory.error_label"
	KeyFactoryQuotaHeading                     Key = "factory.quota_heading"
	KeyFactoryQuotaTokens                      Key = "factory.quota_tokens"
	KeyFactoryQuotaTurns                       Key = "factory.quota_turns"
	KeyFactoryQuotaCommittedFmt                Key = "factory.quota_committed_fmt"
	KeyFactoryQuotaUnlimited                   Key = "factory.quota_unlimited"
	KeyFactoryQuotaWarn80                      Key = "factory.quota_warn_80"
	KeyFactoryQuotaHard100                     Key = "factory.quota_hard_100"
	KeyFactoryQuotaUSDDisplayFmt               Key = "factory.quota_usd_display_fmt"
	KeyFactoryQuotaUSDDisclaimer               Key = "factory.quota_usd_disclaimer"
	KeyFactoryQuotaPausedBadge                 Key = "factory.quota_paused_badge"
	KeyFactoryQuotaChartTitle                  Key = "factory.quota_chart_title"
	KeyFactoryBrakeClosed                      Key = "factory.brake_closed"
	KeyFactoryBrakeOpen                        Key = "factory.brake_open"
	KeyFactoryBrakeHalfOpen                    Key = "factory.brake_half_open"
	KeyFactoryBrakeProbeFmt                    Key = "factory.brake_probe_fmt"
	KeyFactoryBrakeProbeReady                  Key = "factory.brake_probe_ready"
	KeyFactoryBrakeReset                       Key = "factory.brake_reset"
	KeyFactoryPinToBoard                       Key = "factory.pin_to_board"
	KeyFactoryPinnedNotice                     Key = "factory.pinned_notice"
	KeyFactoryBoardSummaryTitle                Key = "factory.board_summary_title"
	KeyFactoryBoardSummarySubtitle             Key = "factory.board_summary_subtitle"
	KeyFactoryBoardMetricActiveRuns            Key = "factory.board_metric_active_runs"
	KeyFactoryBoardMetricPendingApprovals      Key = "factory.board_metric_pending_approvals"
	KeyFactoryBoardMetricTokens                Key = "factory.board_metric_tokens"
	KeyFactoryBoardMetricTurns                 Key = "factory.board_metric_turns"
	KeyFactoryBoardMetricPRWatch               Key = "factory.board_metric_prwatch"
	KeyFactoryBoardPRWatchFmt                  Key = "factory.board_prwatch_fmt"
	KeyFactoryEmergencyStop                    Key = "factory.emergency_stop"
	KeyFactoryEmergencyResume                  Key = "factory.emergency_resume"
	KeyFactoryEmergencyStopConfirmTitle        Key = "factory.emergency_stop_confirm_title"
	KeyFactoryEmergencyStopConfirmBody         Key = "factory.emergency_stop_confirm_body"
	KeyFactoryEmergencyStopReasonLabel         Key = "factory.emergency_stop_reason_label"
	KeyFactoryEmergencyStopReasonPlaceholder   Key = "factory.emergency_stop_reason_placeholder"
	KeyFactoryEmergencyStopStep2Check          Key = "factory.emergency_stop_step2_check"
	KeyFactoryEmergencyStopExecute             Key = "factory.emergency_stop_execute"
	KeyFactoryEmergencyStoppedBanner           Key = "factory.emergency_stopped_banner"
	KeyFactorySetupSubtitle                    Key = "factory.setup_subtitle"
	KeyFactoryEditTitle                        Key = "factory.edit_title"
	KeyFactoryFieldProject                     Key = "factory.field_project"
	KeyFactoryFieldProjectPlaceholder          Key = "factory.field_project_placeholder"
	KeyFactoryCustomPathOption                 Key = "factory.custom_path_option"
	KeyFactoryBrowseFolder                     Key = "factory.browse_folder"
	KeyFactoryDirStatusFound                   Key = "factory.dir_status_found"
	KeyFactoryDirStatusMissing                 Key = "factory.dir_status_missing"
	KeyFactoryDirStatusInvalid                 Key = "factory.dir_status_invalid"
	KeyFactoryInitStarterCheck                 Key = "factory.init_starter_check"
	KeyFactoryTemplateLabel                    Key = "factory.template_label"
	KeyFactoryTemplateStandard                 Key = "factory.template_standard"
	KeyFactoryTemplateQuickFix                 Key = "factory.template_quickfix"
	KeyFactoryAdvancedOptions                  Key = "factory.advanced_options"
	KeyFactoryIssuePrefixHint                  Key = "factory.issue_prefix_hint"
	KeyFactorySubmitCreate                     Key = "factory.submit_create"
	KeyFactorySubmitSave                       Key = "factory.submit_save"
	KeyFactorySubmitting                       Key = "factory.submitting"
	KeyFactorySetupReadyNoticeFmt              Key = "factory.setup_ready_notice_fmt"
	KeyFactoryCompiledNoticeFmt                Key = "factory.compiled_notice_fmt"
	KeyFactoryBlueprintPreviewBadge            Key = "factory.blueprint_preview_badge"
	KeyFactoryBlueprintPreviewHint             Key = "factory.blueprint_preview_hint"
	KeyFactoryStartRunTitle                    Key = "factory.start_run_title"
	KeyFactoryStartRunSubtitle                 Key = "factory.start_run_subtitle"
	KeyFactoryFieldTask                        Key = "factory.field_task"
	KeyFactoryFieldTaskPlaceholder             Key = "factory.field_task_placeholder"
	KeyFactoryFieldBaseRef                     Key = "factory.field_base_ref"
	KeyFactoryFieldBaseRefPlaceholder          Key = "factory.field_base_ref_placeholder"
	KeyFactoryStartRunConfirm                  Key = "factory.start_run_confirm"
	KeyFactoryOpenConfig                       Key = "factory.open_config"
	KeyFactoryEditFactory                      Key = "factory.edit_factory"
	KeyFactoryDeleteFactory                    Key = "factory.delete_factory"
	KeyFactoryRerun                            Key = "factory.rerun"
	KeyFactoryOpenApprovals                    Key = "factory.open_approvals"
	KeyFactoryQuotaShowChart                   Key = "factory.quota_show_chart"
	KeyFactoryQuotaHideChart                   Key = "factory.quota_hide_chart"
	KeyFactoryForkDisabledTip                  Key = "factory.fork_disabled_tip"
	KeyFactoryRewindDisabledTip                Key = "factory.rewind_disabled_tip"
	KeyFactoryConfirmDeleteTitle               Key = "factory.confirm_delete_title"
	KeyFactoryConfirmDeleteBody                Key = "factory.confirm_delete_body"
	KeyFactoryConfirmCancelTitle               Key = "factory.confirm_cancel_title"
	KeyFactoryConfirmCancelBody                Key = "factory.confirm_cancel_body"
	KeyFactoryConfirmRewindTitle               Key = "factory.confirm_rewind_title"
	KeyFactoryConfirmRewindBody                Key = "factory.confirm_rewind_body"
	KeyFactoryDeletedNotice                    Key = "factory.deleted_notice"
	KeyFactorySidebarEmptyAction               Key = "factory.sidebar_empty_action"
	KeyFactoryJustNow                          Key = "factory.just_now"
	KeyFactoryMinutesAgoFmt                    Key = "factory.minutes_ago_fmt"
	KeyFactoryHoursAgoFmt                      Key = "factory.hours_ago_fmt"
	KeyFactoryDaysAgoFmt                       Key = "factory.days_ago_fmt"
	KeySettingsFactoryHeading                  Key = "settings.factory.heading"
	KeySettingsFactoryDesc                     Key = "settings.factory.desc"
	KeySettingsFactoryNotInstalled             Key = "settings.factory.not_installed"
	KeySettingsFactoryNotInstalledDesc         Key = "settings.factory.not_installed_desc"
	KeySettingsFactoryEnable                   Key = "settings.factory.enable"
	KeySettingsFactoryEnableDesc               Key = "settings.factory.enable_desc"
	KeySettingsFactoryStatusConnected          Key = "settings.factory.status_connected"
	KeySettingsFactoryStatusConnecting         Key = "settings.factory.status_connecting"
	KeySettingsFactoryStatusDisconnected       Key = "settings.factory.status_disconnected"
	KeySettingsFactoryStatusDraining           Key = "settings.factory.status_draining"
	KeySettingsFactoryStatusError              Key = "settings.factory.status_error"
	KeySettingsFactorySafetyPreset             Key = "settings.factory.safety_preset"
	KeySettingsFactorySafetyPresetDesc         Key = "settings.factory.safety_preset_desc"
	KeySettingsFactorySafetyStrict             Key = "settings.factory.safety_strict"
	KeySettingsFactorySafetyBalanced           Key = "settings.factory.safety_balanced"
	KeySettingsFactorySafetyPermissive         Key = "settings.factory.safety_permissive"
	KeySettingsFactorySafetyStrictHint         Key = "settings.factory.safety_strict_hint"
	KeySettingsFactorySafetyBalancedHint       Key = "settings.factory.safety_balanced_hint"
	KeySettingsFactorySafetyPermissiveHint     Key = "settings.factory.safety_permissive_hint"
	KeySettingsFactoryAllowWorkerApprovals     Key = "settings.factory.allow_worker_approvals"
	KeySettingsFactoryAllowWorkerApprovalsDesc Key = "settings.factory.allow_worker_approvals_desc"
	KeySettingsFactoryAllowFeishuL3            Key = "settings.factory.allow_feishu_l3"
	KeySettingsFactoryAllowFeishuL3Desc        Key = "settings.factory.allow_feishu_l3_desc"
	KeySettingsFactoryStrictDurability         Key = "settings.factory.strict_durability"
	KeySettingsFactoryStrictDurabilityDesc     Key = "settings.factory.strict_durability_desc"
	KeySettingsFactoryLitestreamMode           Key = "settings.factory.litestream_mode"
	KeySettingsFactoryLitestreamModeDesc       Key = "settings.factory.litestream_mode_desc"
	KeySettingsFactoryDefaultConcurrency       Key = "settings.factory.default_concurrency"
	KeySettingsFactoryDefaultConcurrencyDesc   Key = "settings.factory.default_concurrency_desc"
	KeySettingsFactoryDefaultMonthlyTokens     Key = "settings.factory.default_monthly_tokens"
	KeySettingsFactoryDefaultMonthlyTokensDesc Key = "settings.factory.default_monthly_tokens_desc"
	KeySettingsFactoryDefaultMonthlyTurns      Key = "settings.factory.default_monthly_turns"
	KeySettingsFactoryDefaultMonthlyTurnsDesc  Key = "settings.factory.default_monthly_turns_desc"
	KeySettingsFactoryPricingTablePath         Key = "settings.factory.pricing_table_path"
	KeySettingsFactoryPricingTablePathDesc     Key = "settings.factory.pricing_table_path_desc"
	KeySettingsFactorySave                     Key = "settings.factory.save"
	KeySettingsFactoryRefresh                  Key = "settings.factory.refresh"
	KeySettingsFactorySaved                    Key = "settings.factory.saved"
	KeySettingsFactorySaveFailed               Key = "settings.factory.save_failed"
	KeySettingsFactoryAdvancedToggle           Key = "settings.factory.advanced_toggle"
	KeySettingsFactoryApplyPath                Key = "settings.factory.apply_path"
	KeySettingsFactoryAutoSavedHint            Key = "settings.factory.auto_saved_hint"
)

func init() {
	registerDomain(map[Key]msg{
		KeyFactoryTitle:           {en: "Factories", zh: "软件工厂"},
		KeyFactorySidebarLabel:    {en: "Factories", zh: "软件工厂"},
		KeyFactoryCollapseSidebar: {en: "Collapse Factories", zh: "折叠软件工厂栏"},
		KeyFactoryEmptyTitle:      {en: "No factories registered", zh: "尚未注册软件工厂"},
		KeyFactoryEmptyDesc: {
			en: "Register a repository with factory.yaml to compile and run automated stages.",
			zh: "注册包含 factory.yaml 的仓库以编译并编排自动化阶段。",
		},
		KeyFactoryRegister:                    {en: "Register", zh: "注册"},
		KeyFactoryCompile:                     {en: "Compile", zh: "编译"},
		KeyFactoryReload:                      {en: "Reload", zh: "重载"},
		KeyFactoryStartRun:                    {en: "Start Run", zh: "启动运行"},
		KeyFactoryPauseRun:                    {en: "Pause", zh: "暂停"},
		KeyFactoryResumeRun:                   {en: "Resume", zh: "恢复"},
		KeyFactoryCancelRun:                   {en: "Cancel", zh: "取消"},
		KeyFactoryRefresh:                     {en: "Refresh", zh: "刷新"},
		KeyFactoryRegisterTitle:               {en: "Add Software Factory", zh: "接入软件工厂"},
		KeyFactoryFieldName:                   {en: "Factory Name", zh: "工厂名称"},
		KeyFactoryFieldNamePlaceholder:        {en: "e.g. my-service", zh: "例如 my-service"},
		KeyFactoryFieldRootDir:                {en: "Repository Directory", zh: "仓库目录"},
		KeyFactoryFieldRootDirPlaceholder:     {en: "Select a project or enter a local repository path", zh: "选择已有项目或填写本地仓库目录"},
		KeyFactoryFieldIssuePrefix:            {en: "Task Prefix (optional)", zh: "工单前缀（可选）"},
		KeyFactoryFieldIssuePrefixPlaceholder: {en: "Auto-derived from name, e.g. CORE", zh: "留空自动生成，例如 CORE"},
		KeyFactoryRegisterValidationErr: {
			en: "Factory name and repository path are required.",
			zh: "请填写工厂名称与仓库路径。",
		},
		KeyFactoryActiveRunsFmt:       {en: "%d active", zh: "%d 运行中"},
		KeyFactoryPendingApprovalsFmt: {en: "%d pending", zh: "%d 待审批"},
		KeyFactoryPluginDisabledTitle: {en: "Software Factory plugin is disabled", zh: "软件工厂插件未启用"},
		KeyFactoryPluginDisabledDesc: {
			en: "Enable Software Factory in Settings -> ADE & Plugins to run native blueprint pipelines.",
			zh: "请在「设置 → ADE 与插件」中启用软件工厂插件以运行原生蓝图流水线。",
		},
		KeyFactoryOpenSettings:           {en: "Open Settings", zh: "打开设置"},
		KeyFactoryStatusActive:           {en: "Active", zh: "运行就绪"},
		KeyFactoryStatusPaused:           {en: "Paused", zh: "已暂停"},
		KeyFactoryStatusArchived:         {en: "Archived", zh: "已归档"},
		KeyFactoryStatusEmergencyStopped: {en: "Emergency Stopped", zh: "已紧急急停"},
		KeyFactoryRunStatusQueued:        {en: "Queued", zh: "排队中"},
		KeyFactoryRunStatusRunning:       {en: "Running", zh: "运行中"},
		KeyFactoryRunStatusPaused:        {en: "Paused", zh: "已暂停"},
		KeyFactoryRunStatusWaitingHuman:  {en: "Waiting Human", zh: "等待人工确认"},
		KeyFactoryRunStatusWaitingGate:   {en: "Waiting Gate", zh: "等待门禁"},
		KeyFactoryRunStatusSucceeded:     {en: "Succeeded", zh: "已完成"},
		KeyFactoryRunStatusFailed:        {en: "Failed", zh: "失败"},
		KeyFactoryRunStatusCancelled:     {en: "Cancelled", zh: "已取消"},
		KeyFactoryStageStatusPending:     {en: "Pending", zh: "待执行"},
		KeyFactoryStageStatusQueued:      {en: "Queued", zh: "排队中"},
		KeyFactoryStageStatusScheduledRetry: {
			en: "Scheduled Retry",
			zh: "等待重试",
		},
		KeyFactoryStageStatusRunning:      {en: "Running", zh: "执行中"},
		KeyFactoryStageStatusPausing:      {en: "Pausing", zh: "暂停中"},
		KeyFactoryStageStatusWaitingGate:  {en: "Waiting Gate", zh: "等待门禁"},
		KeyFactoryStageStatusWaitingHuman: {en: "Waiting Human", zh: "等待人工"},
		KeyFactoryStageStatusSucceeded:    {en: "Succeeded", zh: "已通过"},
		KeyFactoryStageStatusFailed:       {en: "Failed", zh: "已失败"},
		KeyFactoryStageStatusTimedOut:     {en: "Timed Out", zh: "已超时"},
		KeyFactoryStageStatusCancelled:    {en: "Cancelled", zh: "已取消"},
		KeyFactoryStageStatusInterrupted:  {en: "Interrupted", zh: "已中断"},
		KeyFactoryDAGTitle:                {en: "Blueprint DAG", zh: "蓝图执行图"},
		KeyFactoryDAGEmpty: {
			en: "Select or start a run to inspect its frozen blueprint DAG.",
			zh: "选择或启动一次运行以查看其冻结蓝图 DAG。",
		},
		KeyFactoryDAGVisitsFmt:            {en: "v%d · r%d", zh: "v%d · r%d"},
		KeyFactoryDAGStageStatsFmt:        {en: "%s tok · %s", zh: "%s tok · %s"},
		KeyFactoryRunSelector:             {en: "Run", zh: "运行记录"},
		KeyFactoryNoRuns:                  {en: "No runs yet", zh: "暂无运行记录"},
		KeyFactoryFrozenSnapshot:          {en: "Frozen snapshot", zh: "冻结快照"},
		KeyFactoryIsolationIsolated:       {en: "isolated", zh: "独立隔离"},
		KeyFactoryIsolationShared:         {en: "shared", zh: "共享工作树"},
		KeyFactoryIsolationReadOnlyShared: {en: "read-only", zh: "只读共享"},
		KeyFactoryIsolationContainer:      {en: "container", zh: "容器隔离"},
		KeyFactoryIsolationSandbox:        {en: "sandbox", zh: "沙盒隔离"},
		KeyFactoryInspectorTitle:          {en: "Stage Inspector", zh: "阶段详情"},
		KeyFactoryInspectorEmpty: {
			en: "Click any DAG stage node to inspect its session, diff, L1 logs, L2 findings, and output.",
			zh: "点击任意 DAG 阶段节点以查看原生对话、变更 Diff、L1 日志、L2 评审与输出。",
		},
		KeyFactoryTabChat:        {en: "Chat", zh: "对话"},
		KeyFactoryTabDiff:        {en: "Diff", zh: "变更 Diff"},
		KeyFactoryTabL1Logs:      {en: "Check Logs", zh: "校验日志"},
		KeyFactoryTabL2Findings:  {en: "Review", zh: "评审意见"},
		KeyFactoryTabOutput:      {en: "Output", zh: "阶段输出"},
		KeyFactoryOpenStageChat:  {en: "Open Live Chat", zh: "打开实时对话"},
		KeyFactoryOpenStageDiff:  {en: "Open in Diff Panel", zh: "在变更面板打开 Diff"},
		KeyFactoryNoStageChat:    {en: "No live native chat session attached to this stage.", zh: "该阶段尚未关联原生实时对话会话。"},
		KeyFactoryChatSessionFmt: {en: "Session %s · seq %d", zh: "会话 %s · 序号 %d"},
		KeyFactoryNoStageDiff:    {en: "No code diff recorded for this stage.", zh: "该阶段暂无代码差异记录。"},
		KeyFactoryNoL1Logs:       {en: "No check logs captured for this stage.", zh: "该阶段暂无校验日志。"},
		KeyFactoryL1TailBadge:    {en: "Last 8 KiB", zh: "末尾 8 KiB"},
		KeyFactoryRefreshLogs:    {en: "Refresh Logs", zh: "刷新日志"},
		KeyFactoryNoL2Findings:   {en: "No code review findings.", zh: "暂无评审意见。"},
		KeyFactoryL2QuorumFmt:    {en: "Quorum %d/%d · %s", zh: "评审共识 %d/%d · %s"},
		KeyFactoryL2SeverityCritical: {
			en: "CRITICAL",
			zh: "严重",
		},
		KeyFactoryL2SeverityHigh:   {en: "HIGH", zh: "高"},
		KeyFactoryL2SeverityMedium: {en: "MEDIUM", zh: "中"},
		KeyFactoryL2SeverityLow:    {en: "LOW", zh: "低"},
		KeyFactoryNoFinalOutput:    {en: "No structured stage output produced yet.", zh: "该阶段尚未生成结构化输出。"},
		KeyFactoryFork:             {en: "Fork", zh: "分叉"},
		KeyFactoryRewind:           {en: "Rewind", zh: "回退"},
		KeyFactoryForkTooltip:      {en: "Fork a new run from this stage checkpoint", zh: "从此阶段检查点分叉新运行"},
		KeyFactoryRewindTooltip:    {en: "Rewind run to this checkpoint commit", zh: "回退运行至此检查点提交"},
		KeyFactoryCheckpointSHA:    {en: "Checkpoint", zh: "检查点"},
		KeyFactoryWorkerLabel:      {en: "Worker", zh: "执行 Worker"},
		KeyFactoryElapsedLabel:     {en: "Elapsed", zh: "耗时"},
		KeyFactoryTokensLabel:      {en: "Weighted Tokens", zh: "加权 Token"},
		KeyFactoryErrorLabel:       {en: "Error", zh: "错误"},
		KeyFactoryQuotaHeading:     {en: "Quota & Safety", zh: "配额与熔断"},
		KeyFactoryQuotaTokens:      {en: "Weighted Tokens", zh: "加权 Token"},
		KeyFactoryQuotaTurns:       {en: "Turns", zh: "执行轮次"},
		KeyFactoryQuotaCommittedFmt: {
			en: "%s / %s (%s held)",
			zh: "%s / %s（预扣 %s）",
		},
		KeyFactoryQuotaUnlimited:     {en: "Unlimited", zh: "无上限"},
		KeyFactoryQuotaWarn80:        {en: "80% Warn", zh: "80% 预警"},
		KeyFactoryQuotaHard100:       {en: "100% Stop", zh: "100% 硬停"},
		KeyFactoryQuotaUSDDisplayFmt: {en: "~$%.2f", zh: "约 $%.2f"},
		KeyFactoryQuotaUSDDisclaimer: {en: "Estimated · display-only", zh: "估算 · 仅供参考"},
		KeyFactoryQuotaPausedBadge:   {en: "Quota Hard-Stopped", zh: "配额硬停"},
		KeyFactoryQuotaChartTitle:    {en: "Committed Utilization (%)", zh: "已占用配额水位 (%)"},
		KeyFactoryBrakeClosed:        {en: "Brake Closed", zh: "熔断正常"},
		KeyFactoryBrakeOpen:          {en: "Brake Open", zh: "熔断开闸"},
		KeyFactoryBrakeHalfOpen:      {en: "Brake Half-Open", zh: "熔断半开"},
		KeyFactoryBrakeProbeFmt:      {en: "Probe in %ds", zh: "%ds 后单探针"},
		KeyFactoryBrakeProbeReady:    {en: "Single probe ready", zh: "单探针就绪"},
		KeyFactoryBrakeReset:         {en: "Reset Brake", zh: "复位熔断"},
		KeyFactoryPinToBoard:         {en: "Pin to Board", zh: "固定到展板"},
		KeyFactoryPinnedNotice:       {en: "Factory summary pinned to Board", zh: "工厂摘要已固定到展板"},
		KeyFactoryBoardSummaryTitle:  {en: "Factory Overview", zh: "软件工厂总览"},
		KeyFactoryBoardSummarySubtitle: {
			en: "Read-only summary · Feishu CardKit sync ready",
			zh: "只读状态摘要 · 支持飞书 CardKit 同步",
		},
		KeyFactoryBoardMetricActiveRuns:       {en: "Active Runs", zh: "活跃运行"},
		KeyFactoryBoardMetricPendingApprovals: {en: "Pending Approvals", zh: "待审批"},
		KeyFactoryBoardMetricTokens:           {en: "Weighted Tokens", zh: "加权 Token"},
		KeyFactoryBoardMetricTurns:            {en: "Turns", zh: "轮次"},
		KeyFactoryBoardMetricPRWatch:          {en: "PR Watch", zh: "PR 巡检"},
		KeyFactoryBoardPRWatchFmt:             {en: "%d open · %d attn", zh: "%d 监控 · %d 需关注"},
		KeyFactoryEmergencyStop:               {en: "Emergency STOP", zh: "紧急急停"},
		KeyFactoryEmergencyResume:             {en: "Resume Factory", zh: "恢复工厂"},
		KeyFactoryEmergencyStopConfirmTitle:   {en: "Confirm Emergency STOP", zh: "确认紧急急停"},
		KeyFactoryEmergencyStopConfirmBody: {
			en: "This immediately freezes factory \"%s\", cancels queued wakeups, stops in-flight runs, and destroys sandboxes.",
			zh: "此操作将立即冻结工厂「%s」，取消排队唤醒，终止在途运行并销毁活跃沙盒。",
		},
		KeyFactoryEmergencyStopReasonLabel: {en: "Reason (optional)", zh: "急停原因（可选）"},
		KeyFactoryEmergencyStopReasonPlaceholder: {
			en: "e.g. unexpected diff or runaway loop",
			zh: "例如：异常修改或失控循环",
		},
		KeyFactoryEmergencyStopStep2Check: {
			en: "I confirm in-flight stage runs will be terminated immediately",
			zh: "我确认将立即终止所有在途阶段运行",
		},
		KeyFactoryEmergencyStopExecute:   {en: "Execute Emergency STOP", zh: "执行紧急急停"},
		KeyFactoryEmergencyStoppedBanner: {en: "Factory frozen by Emergency STOP", zh: "工厂已因紧急急停冻结"},
		KeyFactorySetupSubtitle: {
			en: "Link a local repository to run automated multi-stage pipelines defined by factory.yaml.",
			zh: "关联一个本地仓库，使用 factory.yaml 编排多阶段自动化研发流水线。",
		},
		KeyFactoryEditTitle:               {en: "Edit Software Factory", zh: "编辑软件工厂"},
		KeyFactoryFieldProject:            {en: "Link from Project", zh: "从已有项目选择"},
		KeyFactoryFieldProjectPlaceholder: {en: "Choose an existing NeoWarp project (optional)", zh: "选择已添加的 NeoWarp 项目（可选）"},
		KeyFactoryCustomPathOption:        {en: "Custom local folder...", zh: "自定义本地目录..."},
		KeyFactoryBrowseFolder:            {en: "Browse...", zh: "浏览..."},
		KeyFactoryDirStatusFound: {
			en: "Detected factory.yaml (%s) — ready to compile.",
			zh: "已检测到 factory.yaml（%s），接入后将自动编译。",
		},
		KeyFactoryDirStatusMissing: {
			en: "No factory.yaml found in this directory yet.",
			zh: "该目录尚未包含 factory.yaml。",
		},
		KeyFactoryDirStatusInvalid: {
			en: "Directory does not exist or cannot be accessed.",
			zh: "目录不存在或无法访问，请检查路径。",
		},
		KeyFactoryInitStarterCheck: {
			en: "Create starter factory.yaml and worker files automatically",
			zh: "自动在目录中创建入门版 factory.yaml 与默认 Worker 配置",
		},
		KeyFactoryTemplateLabel: {en: "Starter Pipeline Template", zh: "入门流水线模板"},
		KeyFactoryTemplateStandard: {
			en: "Standard (Plan -> Implement -> Review)",
			zh: "标准研发（规划 → 实现 → 审查）",
		},
		KeyFactoryTemplateQuickFix: {
			en: "Quick Fix (Implement -> Verify)",
			zh: "轻量修复（实现 → 验证）",
		},
		KeyFactoryAdvancedOptions: {en: "Advanced options", zh: "高级选项"},
		KeyFactoryIssuePrefixHint: {
			en: "Used as prefix for automated task IDs (e.g. CORE-1). Leave blank to auto-generate.",
			zh: "用于自动化工单编号（如 CORE-1），留空将根据名称自动生成。",
		},
		KeyFactorySubmitCreate: {en: "Connect & Compile", zh: "接入并编译"},
		KeyFactorySubmitSave:   {en: "Save Changes", zh: "保存修改"},
		KeyFactorySubmitting:   {en: "Working...", zh: "处理中..."},
		KeyFactorySetupReadyNoticeFmt: {
			en: "Connected \"%s\" (%d stages ready). Click Start Run when ready.",
			zh: "已接入「%s」（%d 个阶段就绪），点击「启动运行」即可开始执行。",
		},
		KeyFactoryCompiledNoticeFmt: {
			en: "Compiled \"%s\" (%d stages).",
			zh: "编译成功：「%s」（共 %d 个阶段）。",
		},
		KeyFactoryBlueprintPreviewBadge: {en: "Blueprint Preview", zh: "蓝图预览"},
		KeyFactoryBlueprintPreviewHint: {
			en: "Blueprint compiled and ready — click Start Run to launch a live execution.",
			zh: "蓝图已就绪（静态预览）— 点击「启动运行」输入任务目标即可开始执行。",
		},
		KeyFactoryStartRunTitle: {en: "Start Pipeline Run", zh: "启动流水线运行"},
		KeyFactoryStartRunSubtitle: {
			en: "Describe what this run should accomplish. The goal is passed directly into the first stage.",
			zh: "说明本次运行要完成的目标，该说明会直接作为首阶段的执行任务。",
		},
		KeyFactoryFieldTask: {en: "Task Objective", zh: "任务目标"},
		KeyFactoryFieldTaskPlaceholder: {
			en: "e.g. Fix login timeout race and add regression tests",
			zh: "例如：修复登录超时竞态并补充回归测试",
		},
		KeyFactoryFieldBaseRef: {en: "Base Branch / Ref (optional)", zh: "基准分支 / Ref（可选）"},
		KeyFactoryFieldBaseRefPlaceholder: {
			en: "Leave blank to use repository HEAD",
			zh: "留空默认使用当前仓库 HEAD",
		},
		KeyFactoryStartRunConfirm: {en: "Start Run", zh: "开始运行"},
		KeyFactoryOpenConfig:      {en: "factory.yaml", zh: "打开配置"},
		KeyFactoryEditFactory:     {en: "Edit", zh: "编辑"},
		KeyFactoryDeleteFactory:   {en: "Remove", zh: "移除"},
		KeyFactoryRerun:           {en: "Re-run", zh: "重新运行"},
		KeyFactoryOpenApprovals:   {en: "Approvals (%d)", zh: "去审批 (%d)"},
		KeyFactoryQuotaShowChart:  {en: "Chart", zh: "展开图表"},
		KeyFactoryQuotaHideChart:  {en: "Hide Chart", zh: "收起图表"},
		KeyFactoryForkDisabledTip: {
			en: "Available once this stage records a checkpoint commit.",
			zh: "仅在该阶段产生检查点提交后可分叉。",
		},
		KeyFactoryRewindDisabledTip: {
			en: "Available once this stage records a checkpoint commit.",
			zh: "仅在该阶段产生检查点提交后可回退。",
		},
		KeyFactoryConfirmDeleteTitle: {en: "Remove Software Factory", zh: "移除软件工厂"},
		KeyFactoryConfirmDeleteBody: {
			en: "Remove \"%s\" from NeoWarp? Your repository files and factory.yaml on disk will NOT be deleted.",
			zh: "确认从 NeoWarp 移除「%s」？本地仓库文件与 factory.yaml 不会被删除。",
		},
		KeyFactoryConfirmCancelTitle: {en: "Cancel Active Run", zh: "取消当前运行"},
		KeyFactoryConfirmCancelBody: {
			en: "Stop this pipeline run immediately? In-flight stages will be terminated.",
			zh: "确认立即取消当前流水线运行？正在执行的阶段将被终止。",
		},
		KeyFactoryConfirmRewindTitle: {en: "Rewind to Checkpoint", zh: "回退到阶段检查点"},
		KeyFactoryConfirmRewindBody: {
			en: "Rewind this run back to stage \"%s\" (%s)? Later stages will be superseded.",
			zh: "确认将当前运行回退至阶段「%s」（%s）？后续阶段进度将被替换。",
		},
		KeyFactoryDeletedNotice:      {en: "Factory removed.", zh: "已移除软件工厂。"},
		KeyFactorySidebarEmptyAction: {en: "Add Software Factory", zh: "接入软件工厂"},
		KeyFactoryJustNow:            {en: "just now", zh: "刚刚"},
		KeyFactoryMinutesAgoFmt:      {en: "%dm ago", zh: "%d分钟前"},
		KeyFactoryHoursAgoFmt:        {en: "%dh ago", zh: "%d小时前"},
		KeyFactoryDaysAgoFmt:         {en: "%dd ago", zh: "%d天前"},
		KeySettingsFactoryHeading:    {en: "Software Factory Plugin", zh: "软件工厂插件"},
		KeySettingsFactoryDesc: {
			en: "Out-of-process blueprint orchestrator with isolated SQLite WAL, Token+Turn quotas, and native DAG UI.",
			zh: "独立外置进程蓝图编排插件，内置隔离 SQLite WAL、Token+Turn 配额与原生 DAG 视图。",
		},
		KeySettingsFactoryNotInstalled: {en: "Factory plugin not installed", zh: "未安装软件工厂插件"},
		KeySettingsFactoryNotInstalledDesc: {
			en: "Build neowarp-plugin-factory and install factory.json under plugins/factory.d to enable.",
			zh: "构建 neowarp-plugin-factory 并将 factory.json 放入 plugins/factory.d 后即可启用。",
		},
		KeySettingsFactoryEnable: {en: "Enable Factory plugin", zh: "启用软件工厂插件"},
		KeySettingsFactoryEnableDesc: {
			en: "Keep disabled for zero background processes and minimal cold startup.",
			zh: "关闭时保持零后台进程与极速冷启动。",
		},
		KeySettingsFactoryStatusConnected:    {en: "Connected", zh: "已连接"},
		KeySettingsFactoryStatusConnecting:   {en: "Connecting", zh: "连接中"},
		KeySettingsFactoryStatusDisconnected: {en: "Stopped", zh: "已停止"},
		KeySettingsFactoryStatusDraining:     {en: "Draining", zh: "排空中"},
		KeySettingsFactoryStatusError:        {en: "Error", zh: "异常"},
		KeySettingsFactorySafetyPreset:       {en: "Safety policy tier", zh: "安全策略档位"},
		KeySettingsFactorySafetyPresetDesc: {
			en: "Monotonically tightened against repository factory.yaml (strict > balanced > permissive).",
			zh: "与仓库 factory.yaml 单调取严生效（严格 > 均衡 > 宽松）。",
		},
		KeySettingsFactorySafetyStrict:     {en: "Strict", zh: "严格"},
		KeySettingsFactorySafetyBalanced:   {en: "Balanced", zh: "均衡"},
		KeySettingsFactorySafetyPermissive: {en: "Permissive", zh: "宽松"},
		KeySettingsFactorySafetyStrictHint: {
			en: "Offline patches only; host privileged publisher required for push or PR.",
			zh: "仅生成离线补丁；推送或 PR 需经宿主机特权发布器。",
		},
		KeySettingsFactorySafetyBalancedHint: {
			en: "Allows factory/* push & Draft PR; blocks default branches, --force, and merge.",
			zh: "允许推送 factory/* 与 Draft PR；硬禁默认分支、--force 与合并。",
		},
		KeySettingsFactorySafetyPermissiveHint: {
			en: "Trusts agents; retains explicit human gates and non-overridable L3 redline.",
			zh: "信任智能体；保留显式人类门禁与不可绕过的 L3 人类红线。",
		},
		KeySettingsFactoryAllowWorkerApprovals: {en: "Allow Bots L1/L2 tool approvals", zh: "允许 Bots 审批 L1/L2 工具确认"},
		KeySettingsFactoryAllowWorkerApprovalsDesc: {
			en: "Bots may approve low-risk L1/L2 confirmations; L3 actions always require a human.",
			zh: "开启后 Bot 可审批低风险 L1/L2 工具确认；L3 高风险操作始终必须由人类审批。",
		},
		KeySettingsFactoryAllowFeishuL3: {en: "Allow Feishu remote L3 approvals", zh: "允许飞书远程审批 L3 高风险操作"},
		KeySettingsFactoryAllowFeishuL3Desc: {
			en: "Off by default: L3 human gates, quota unlocks, and merges require desktop confirmation.",
			zh: "默认关闭：L3 人类门禁、配额解锁与合并默认仅限在桌面端确认。",
		},
		KeySettingsFactoryStrictDurability: {en: "SQLite strict durability (FULL)", zh: "SQLite 严格持久化 (FULL)"},
		KeySettingsFactoryStrictDurabilityDesc: {
			en: "Uses PRAGMA synchronous=FULL instead of NORMAL for maximum crash durability.",
			zh: "将 PRAGMA synchronous 由 NORMAL 切换为 FULL 以提升掉电一致性。",
		},
		KeySettingsFactoryLitestreamMode: {en: "Litestream replication mode", zh: "Litestream 复制模式"},
		KeySettingsFactoryLitestreamModeDesc: {
			en: "Disables built-in WAL checkpoint coordinator so external Litestream owns WAL.",
			zh: "关闭内置 WAL 检查点协调器，由外部 Litestream 接管 WAL 复制。",
		},
		KeySettingsFactoryDefaultConcurrency: {en: "Default max concurrent stages", zh: "默认最大并发阶段数"},
		KeySettingsFactoryDefaultConcurrencyDesc: {
			en: "Simultaneous worker stages per factory (waiting_human gates occupy 0 slots).",
			zh: "单个工厂同时运行的阶段上限（waiting_human 门禁占 0 槽位）。",
		},
		KeySettingsFactoryDefaultMonthlyTokens: {en: "Default monthly weighted tokens", zh: "默认月度加权 Token 上限"},
		KeySettingsFactoryDefaultMonthlyTokensDesc: {
			en: "Hard-stop ceiling in weighted tokens (in + out + cached/10); 0 disables limit.",
			zh: "按加权 Token（输入 + 输出 + 缓存/10）执行的硬停上限；0 表示不限制。",
		},
		KeySettingsFactoryDefaultMonthlyTurns: {en: "Default monthly turns", zh: "默认月度轮次 Turns 上限"},
		KeySettingsFactoryDefaultMonthlyTurnsDesc: {
			en: "Hard-stop ceiling in attempted stage turns; 0 disables limit.",
			zh: "按阶段执行轮次计的硬停上限；0 表示不限制。",
		},
		KeySettingsFactoryPricingTablePath: {en: "Local USD pricing table path", zh: "本地 USD 价格表路径"},
		KeySettingsFactoryPricingTablePathDesc: {
			en: "Optional JSON pricing table for display-only USD estimates (never triggers hard stop).",
			zh: "可选 JSON 价格表，仅用于 USD 估算展示（永不触发自动硬停）。",
		},
		KeySettingsFactorySave:           {en: "Save", zh: "保存"},
		KeySettingsFactoryRefresh:        {en: "Refresh status", zh: "刷新状态"},
		KeySettingsFactorySaved:          {en: "Factory settings saved", zh: "软件工厂设置已保存"},
		KeySettingsFactorySaveFailed:     {en: "Failed to save Factory settings: %s", zh: "保存软件工厂设置失败：%s"},
		KeySettingsFactoryAdvancedToggle: {en: "Advanced storage & quota limits", zh: "高级配置（存储与配额上限）"},
		KeySettingsFactoryApplyPath:      {en: "Apply", zh: "应用"},
		KeySettingsFactoryAutoSavedHint:  {en: "Changes apply automatically", zh: "开关与档位修改自动生效"},
	})
}
