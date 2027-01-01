package i18n

const (
	KeyFactoryTitle                            Key = "factory.title"
	KeyFactoryInfoButtonLabel                  Key = "factory.info_button_label"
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
	KeyFactoryMenuSafetySettings               Key = "factory.menu_safety_settings"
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
	KeyFactoryFieldAgent                       Key = "factory.field_agent"
	KeyFactorySkippedRemoteProjectsHintFmt     Key = "factory.skipped_remote_projects_hint_fmt"
	KeyFactorySubmitCreateStarter              Key = "factory.submit_create_starter"
	KeyFactoryMoreActions                      Key = "factory.more_actions"
	KeyFactoryClosePane                        Key = "factory.close_pane"
	KeyFactoryQuotaIdleSummary                 Key = "factory.quota_idle_summary"
	KeyFactoryQuotaIdleSummaryWithCapsFmt      Key = "factory.quota_idle_summary_with_caps_fmt"
	KeyFactoryQuotaShowDetails                 Key = "factory.quota_show_details"
	KeyFactoryQuotaHideDetails                 Key = "factory.quota_hide_details"
	KeyFactoryStagePromptLabel                 Key = "factory.stage_prompt_label"
	KeyFactoryStageAgentLabel                  Key = "factory.stage_agent_label"
	KeyFactoryStageMaxVisitsLabel              Key = "factory.stage_max_visits_label"
	KeyFactoryStageChecksLabel                 Key = "factory.stage_checks_label"
	KeyFactoryStageGatesLabel                  Key = "factory.stage_gates_label"
	KeyFactoryStagePromptEmpty                 Key = "factory.stage_prompt_empty"
	KeyFactoryRunPreviewPipelineFmt            Key = "factory.run_preview_pipeline_fmt"
	KeyFactoryRunPreviewAgentFmt               Key = "factory.run_preview_agent_fmt"
	KeyFactoryStartRunSubmitHint               Key = "factory.start_run_submit_hint"
	KeyFactorySetupSafeGuarantee               Key = "factory.setup_safe_guarantee"
	KeyFactorySetupSkipStarterHint             Key = "factory.setup_skip_starter_hint"
	KeyFactoryFieldNameHint                    Key = "factory.field_name_hint"
	KeyFactoryFieldAgentHint                   Key = "factory.field_agent_hint"
	KeyFactoryStageNamePlan                    Key = "factory.stage_name_plan"
	KeyFactoryStageNameImplement               Key = "factory.stage_name_implement"
	KeyFactoryStageNameReview                  Key = "factory.stage_name_review"
	KeyFactoryStageNameVerify                  Key = "factory.stage_name_verify"
	KeyFactoryWorkerRoleForeman                Key = "factory.worker_role_foreman"
	KeyFactoryWorkerRoleEngineer               Key = "factory.worker_role_engineer"
	KeyFactoryEdgeOnPass                       Key = "factory.edge_on_pass"
	KeyFactoryEdgeOnFail                       Key = "factory.edge_on_fail"
	KeyFactoryDAGVisitOnlyFmt                  Key = "factory.dag_visit_only_fmt"
	KeyFactoryDAGPreviewSubtitle               Key = "factory.dag_preview_subtitle"
	KeyFactoryStageMaxAttemptsFmt              Key = "factory.stage_max_attempts_fmt"
	KeyFactoryRunLocalSafetyGuarantee          Key = "factory.run_local_safety_guarantee"
	KeyFactoryRunQuotaLimitFmt                 Key = "factory.run_quota_limit_fmt"
	KeyFactoryRunQuotaUnlimitedHint            Key = "factory.run_quota_unlimited_hint"
	KeyFactoryFieldBaseRefHint                 Key = "factory.field_base_ref_hint"
	KeyFactoryPendingApprovalBannerFmt         Key = "factory.pending_approval_banner_fmt"
	KeyFactoryQuotaEstCost                     Key = "factory.quota_est_cost"
	KeyFactoryChatLiveSummaryFmt               Key = "factory.chat_live_summary_fmt"
	KeyFactoryChatLiveSummaryRunning           Key = "factory.chat_live_summary_running"
	KeyFactoryClosePaneBackgroundTip           Key = "factory.close_pane_background_tip"
	KeyFactoryDAGStagesOnlyFmt                 Key = "factory.dag_stages_only_fmt"
	KeyFactoryStageSingleRun                   Key = "factory.stage_single_run"
	KeyFactoryRunLocalOnlyCheck                Key = "factory.run_local_only_check"
	KeyFactoryRunRemoteBalanced                Key = "factory.run_remote_balanced"
	KeyFactoryCheckpointPending                Key = "factory.checkpoint_pending"
	KeyFactorySafetyGuardStrict                Key = "factory.safety_guard_strict"
	KeyFactorySafetyGuardBalanced              Key = "factory.safety_guard_balanced"
	KeyFactorySafetyGuardPermissive            Key = "factory.safety_guard_permissive"
	KeyFactorySafetyPolicyClickableTipFmt      Key = "factory.safety_policy_clickable_tip_fmt"
	KeyFactoryAgentNotInstalledFmt             Key = "factory.agent_not_installed_fmt"
	KeyFactoryAgentMissingWarnFmt              Key = "factory.agent_missing_warn_fmt"
	KeyFactoryRunProgressSummaryFmt            Key = "factory.run_progress_summary_fmt"
	KeyFactoryRunApprovalSummaryBannerFmt      Key = "factory.run_approval_summary_banner_fmt"
	KeyFactoryStageApprovalCardTitle           Key = "factory.stage_approval_card_title"
	KeyFactoryStageApprovalCardFallback        Key = "factory.stage_approval_card_fallback"
	KeyFactoryStageOpenApprovalDetail          Key = "factory.stage_open_approval_detail"
	KeyFactoryStageLatestDiffFmt               Key = "factory.stage_latest_diff_fmt"
	KeyFactoryStageViewDiffBtn                 Key = "factory.stage_view_diff_btn"
	KeyFactoryStagePausedWaitBannerNote        Key = "factory.stage_paused_wait_banner_note"
	KeyFactoryRunModeStrictBadge               Key = "factory.run_mode_strict_badge"
	KeyFactoryRunModeBalancedBadge             Key = "factory.run_mode_balanced_badge"
	KeyFactoryRunModePermissiveBadge           Key = "factory.run_mode_permissive_badge"
	KeyFactoryRunLocalOnlyDesc                 Key = "factory.run_local_only_desc"
	KeyFactoryRunStrictLockedRemote            Key = "factory.run_strict_locked_remote"
	KeyFactoryAdjustQuotaSettings              Key = "factory.adjust_quota_settings"
	KeyFactoryBrakeTooltip                     Key = "factory.brake_tooltip"
	KeyFactoryJustNow                          Key = "factory.just_now"
	KeyFactoryMinutesAgoFmt                    Key = "factory.minutes_ago_fmt"
	KeyFactoryHoursAgoFmt                      Key = "factory.hours_ago_fmt"
	KeyFactoryDaysAgoFmt                       Key = "factory.days_ago_fmt"
	KeyFactorySetupModeLabel                   Key = "factory.setup_mode_label"
	KeyFactorySetupModeCurrentDir              Key = "factory.setup_mode_current_dir"
	KeyFactorySetupModeNewWorktree             Key = "factory.setup_mode_new_worktree"
	KeyFactoryFieldWorktreeDir                 Key = "factory.field_worktree_dir"
	KeyFactoryFieldWorktreeDirPlaceholder      Key = "factory.field_worktree_dir_placeholder"
	KeyFactoryFieldWorktreeBranch              Key = "factory.field_worktree_branch"
	KeyFactoryFieldWorktreeBranchPlaceholder   Key = "factory.field_worktree_branch_placeholder"
	KeyFactoryFieldWorktreeBase                Key = "factory.field_worktree_base"
	KeyFactoryFieldWorktreeBasePlaceholder     Key = "factory.field_worktree_base_placeholder"
	KeyFactoryWorktreeErrInvalidDir            Key = "factory.worktree_err_invalid_dir"
	KeyFactoryWorktreeErrSameAsRepo            Key = "factory.worktree_err_same_as_repo"
	KeyFactoryWorktreeErrBranchRequired        Key = "factory.worktree_err_branch_required"
	KeyFactoryWorktreeErrNotGit                Key = "factory.worktree_err_not_git"
	KeyFactorySubmitCreateWorktree             Key = "factory.submit_create_worktree"
	KeyFactorySubmitCreateWorktreeStarter      Key = "factory.submit_create_worktree_starter"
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
		KeyFactoryInfoButtonLabel: {en: "About Software Factory", zh: "查看说明"},
		KeyFactorySidebarLabel:    {en: "Factories", zh: "软件工厂"},
		KeyFactoryCollapseSidebar: {en: "Collapse Factories", zh: "折叠软件工厂栏"},
		KeyFactoryEmptyTitle:      {en: "No factories registered", zh: "尚未注册软件工厂"},
		KeyFactoryEmptyDesc: {
			en: "Run multi-step AI workflows (Plan -> Implement -> Review) in an isolated copy without editing your branch.",
			zh: "让 AI 按「规划 → 实现 → 审查」多阶段自动研发，全程在独立副本中执行，不改当前分支。",
		},
		KeyFactoryRegister:                    {en: "Register", zh: "注册"},
		KeyFactoryCompile:                     {en: "Reload Config", zh: "重新检查配置"},
		KeyFactoryReload:                      {en: "Reload", zh: "重载"},
		KeyFactoryStartRun:                    {en: "Start Run", zh: "启动运行"},
		KeyFactoryPauseRun:                    {en: "Pause", zh: "暂停"},
		KeyFactoryResumeRun:                   {en: "Resume", zh: "恢复"},
		KeyFactoryCancelRun:                   {en: "Stop", zh: "停止运行"},
		KeyFactoryRefresh:                     {en: "Refresh", zh: "刷新"},
		KeyFactoryRegisterTitle:               {en: "Enable Software Factory", zh: "为项目启用软件工厂"},
		KeyFactoryFieldName:                   {en: "Display Name", zh: "显示名称"},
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
		KeyFactoryMenuSafetySettings:     {en: "Policy & Quota Settings...", zh: "安全策略与配额设置..."},
		KeyFactoryStatusActive:           {en: "Active", zh: "运行就绪"},
		KeyFactoryStatusPaused:           {en: "Paused", zh: "已暂停"},
		KeyFactoryStatusArchived:         {en: "Archived", zh: "已归档"},
		KeyFactoryStatusEmergencyStopped: {en: "Emergency Stopped", zh: "已紧急急停"},
		KeyFactoryRunStatusQueued:        {en: "Queued", zh: "排队中"},
		KeyFactoryRunStatusRunning:       {en: "Running", zh: "运行中"},
		KeyFactoryRunStatusPaused:        {en: "Paused", zh: "已暂停"},
		KeyFactoryRunStatusWaitingHuman:  {en: "Awaiting Approval", zh: "等待审批"},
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
		KeyFactoryStageStatusWaitingHuman: {en: "Awaiting Approval", zh: "等待审批"},
		KeyFactoryStageStatusSucceeded:    {en: "Succeeded", zh: "已通过"},
		KeyFactoryStageStatusFailed:       {en: "Failed", zh: "已失败"},
		KeyFactoryStageStatusTimedOut:     {en: "Timed Out", zh: "已超时"},
		KeyFactoryStageStatusCancelled:    {en: "Cancelled", zh: "已取消"},
		KeyFactoryStageStatusInterrupted:  {en: "Interrupted", zh: "已中断"},
		KeyFactoryDAGTitle:                {en: "Pipeline Flow", zh: "流水线流程"},
		KeyFactoryDAGEmpty: {
			en: "Connect a project or reload factory.yaml to preview stages and launch a run.",
			zh: "接入项目或检查配置后，可在此预览各阶段流程并启动自动执行。",
		},
		KeyFactoryDAGVisitsFmt:            {en: "Run %d · Retry %d", zh: "第%d次 · 重试%d"},
		KeyFactoryDAGStageStatsFmt:        {en: "%s tok · %s", zh: "%s tok · %s"},
		KeyFactoryRunSelector:             {en: "Switch Run", zh: "切换运行记录"},
		KeyFactoryNoRuns:                  {en: "No runs yet", zh: "暂无运行记录"},
		KeyFactoryFrozenSnapshot:          {en: "Config version", zh: "配置版本"},
		KeyFactoryIsolationIsolated:       {en: "Isolated copy", zh: "独立副本"},
		KeyFactoryIsolationShared:         {en: "Shared workspace", zh: "共享目录"},
		KeyFactoryIsolationReadOnlyShared: {en: "Read-only", zh: "只读查看"},
		KeyFactoryIsolationContainer:      {en: "Container", zh: "容器隔离"},
		KeyFactoryIsolationSandbox:        {en: "Sandbox", zh: "沙盒隔离"},
		KeyFactoryInspectorTitle:          {en: "Stage Details", zh: "阶段详情"},
		KeyFactoryInspectorEmpty: {
			en: "Click any stage in the pipeline to inspect its instructions, chat, diff, logs, and review.",
			zh: "点击流程中的任意阶段，查看其执行指令、对话记录、代码差异、校验日志与评审结果。",
		},
		KeyFactoryTabChat:        {en: "Live Progress", zh: "实时进展"},
		KeyFactoryTabDiff:        {en: "Diff", zh: "变更 Diff"},
		KeyFactoryTabL1Logs:      {en: "Test Logs", zh: "测试日志"},
		KeyFactoryTabL2Findings:  {en: "Review", zh: "审查意见"},
		KeyFactoryTabOutput:      {en: "Output", zh: "阶段输出"},
		KeyFactoryOpenStageChat:  {en: "Open Full Chat Tab", zh: "在对话标签页查看完整过程"},
		KeyFactoryOpenStageDiff:  {en: "Open in Diff Panel", zh: "在变更面板打开 Diff"},
		KeyFactoryNoStageChat:    {en: "This stage has not started an AI chat session yet.", zh: "该阶段尚未启动 AI 执行对话。"},
		KeyFactoryChatSessionFmt: {en: "%d messages recorded in this stage's live session.", zh: "该阶段实时对话已记录 %d 条消息，可在对话标签页实时查看或介入。"},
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
		KeyFactoryFork:             {en: "Fork Here", zh: "从此分叉"},
		KeyFactoryRewind:           {en: "Rewind Here", zh: "回退至此"},
		KeyFactoryForkTooltip:      {en: "Fork a new run from this stage snapshot", zh: "从此阶段代码快照分叉一次新运行"},
		KeyFactoryRewindTooltip:    {en: "Rewind run to this stage snapshot", zh: "回退运行至此阶段代码快照"},
		KeyFactoryCheckpointSHA:    {en: "Stage Snapshot", zh: "阶段快照"},
		KeyFactoryWorkerLabel:      {en: "Role", zh: "执行角色"},
		KeyFactoryElapsedLabel:     {en: "Elapsed", zh: "耗时"},
		KeyFactoryTokensLabel:      {en: "Tokens", zh: "Token 用量"},
		KeyFactoryErrorLabel:       {en: "Error", zh: "错误"},
		KeyFactoryQuotaHeading:     {en: "Usage & Safety", zh: "用量与安全"},
		KeyFactoryQuotaTokens:      {en: "Token Usage", zh: "Token 用量"},
		KeyFactoryQuotaTurns:       {en: "AI Steps", zh: "AI 调用步数"},
		KeyFactoryQuotaCommittedFmt: {
			en: "%s / %s",
			zh: "%s / %s",
		},
		KeyFactoryQuotaUnlimited:     {en: "No limit", zh: "不限"},
		KeyFactoryQuotaWarn80:        {en: "80% Warn", zh: "80% 预警"},
		KeyFactoryQuotaHard100:       {en: "100% Stop", zh: "100% 硬停"},
		KeyFactoryQuotaUSDDisplayFmt: {en: "~$%.2f", zh: "约 $%.2f"},
		KeyFactoryQuotaUSDDisclaimer: {en: "Estimated only", zh: "估算参考"},
		KeyFactoryQuotaPausedBadge:   {en: "Quota Reached", zh: "已达配额上限"},
		KeyFactoryQuotaChartTitle:    {en: "Quota Utilization (%)", zh: "配额使用率 (%)"},
		KeyFactoryBrakeClosed:        {en: "Quota Guard: Normal", zh: "配额保护：正常"},
		KeyFactoryBrakeOpen:          {en: "Quota Guard: Paused", zh: "配额保护：已暂停"},
		KeyFactoryBrakeHalfOpen:      {en: "Quota Guard: Probing", zh: "配额保护：恢复探测"},
		KeyFactoryBrakeProbeFmt:      {en: "Retry in %ds", zh: "%ds 后自动探测"},
		KeyFactoryBrakeProbeReady:    {en: "Ready to probe", zh: "可恢复探测"},
		KeyFactoryBrakeReset:         {en: "Reset Guard", zh: "复位保护"},
		KeyFactoryPinToBoard:         {en: "Pin Summary to Board", zh: "固定状态到右侧展板"},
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
		KeyFactoryEmergencyStop:               {en: "Freeze Factory", zh: "急停冻结工厂"},
		KeyFactoryEmergencyResume:             {en: "Unfreeze Factory", zh: "解除冻结"},
		KeyFactoryEmergencyStopConfirmTitle:   {en: "Confirm Freeze Factory", zh: "确认急停冻结工厂"},
		KeyFactoryEmergencyStopConfirmBody: {
			en: "Immediately freezes factory \"%s\", terminates all running stages, and cleans up temporary sandboxes.",
			zh: "将立即冻结工厂「%s」，强制终止所有正在执行的阶段并清理临时沙盒。",
		},
		KeyFactoryEmergencyStopReasonLabel: {en: "Reason (optional)", zh: "冻结原因（可选）"},
		KeyFactoryEmergencyStopReasonPlaceholder: {
			en: "e.g. unexpected diff or runaway loop",
			zh: "例如：修改偏离预期或循环重试",
		},
		KeyFactoryEmergencyStopStep2Check: {
			en: "I confirm all running stages will be force-stopped immediately",
			zh: "我确认立即强制终止所有运行中的阶段",
		},
		KeyFactoryEmergencyStopExecute:   {en: "Freeze Now", zh: "立即冻结"},
		KeyFactoryEmergencyStoppedBanner: {en: "Factory frozen", zh: "软件工厂已急停冻结"},
		KeyFactorySetupSubtitle: {
			en: "Pick a local repository to run automated multi-stage development and verification.",
			zh: "选择一个本地代码仓库，按多阶段流程自动完成研发与验证。",
		},
		KeyFactoryEditTitle:               {en: "Edit Software Factory", zh: "编辑软件工厂"},
		KeyFactoryFieldProject:            {en: "Link from Project", zh: "从已有项目选择"},
		KeyFactoryFieldProjectPlaceholder: {en: "Choose an existing NeoWarp project (optional)", zh: "选择已添加的 NeoWarp 项目（可选）"},
		KeyFactoryCustomPathOption:        {en: "Custom local folder...", zh: "自定义本地目录..."},
		KeyFactoryBrowseFolder:            {en: "Browse...", zh: "浏览..."},
		KeyFactoryDirStatusFound: {
			en: "Detected factory.yaml (%s) — ready to connect.",
			zh: "已检测到 factory.yaml（%s），接入后将自动校验配置。",
		},
		KeyFactoryDirStatusMissing: {
			en: "Folder \"%s\" has no factory.yaml yet.",
			zh: "目标目录「%s」尚未包含 factory.yaml。",
		},
		KeyFactoryDirStatusInvalid: {
			en: "Directory does not exist or cannot be accessed.",
			zh: "目录不存在或无法访问，请检查路径。",
		},
		KeyFactoryInitStarterCheck: {
			en: "Auto-create starter factory.yaml and role prompts (workers/)",
			zh: "自动在目录中创建入门版 factory.yaml 与默认角色说明（workers/）",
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
		KeyFactorySubmitCreate: {en: "Connect & Validate", zh: "接入并检查配置"},
		KeyFactorySubmitSave:   {en: "Save Changes", zh: "保存修改"},
		KeyFactorySubmitting:   {en: "Working...", zh: "处理中..."},
		KeyFactorySetupReadyNoticeFmt: {
			en: "Connected \"%s\" (%d stages ready). Click any stage to inspect or click Start Run.",
			zh: "已接入「%s」（%d 个阶段就绪），可点击任意阶段预览配置，或直接点击「启动运行」。",
		},
		KeyFactoryCompiledNoticeFmt: {
			en: "Config checked: \"%s\" (%d stages ready).",
			zh: "配置检查通过：「%s」（共 %d 个阶段就绪）。",
		},
		KeyFactoryBlueprintPreviewBadge: {en: "Ready to Run", zh: "待运行"},
		KeyFactoryBlueprintPreviewHint: {
			en: "Click any stage below to inspect its instructions & Agent, then click Start Run when ready.",
			zh: "点击下方任意阶段查看指令与 Agent，确认无误后点右上角「启动运行」输入任务即可开始。",
		},
		KeyFactoryStartRunTitle: {en: "Start Run", zh: "启动运行"},
		KeyFactoryStartRunSubtitle: {
			en: "Describe what you want accomplished. Execution runs inside an isolated copy of your repository.",
			zh: "描述本次要完成的研发目标，流程将在仓库的独立副本中按阶段自动执行。",
		},
		KeyFactoryFieldTask: {en: "Task Objective", zh: "任务目标"},
		KeyFactoryFieldTaskPlaceholder: {
			en: "e.g. Fix login timeout race and add regression tests",
			zh: "例如：修复登录超时竞态并补充回归测试",
		},
		KeyFactoryFieldBaseRef: {en: "Base Branch or Commit (optional)", zh: "基准分支或提交（可选）"},
		KeyFactoryFieldBaseRefPlaceholder: {
			en: "e.g. main or commit SHA",
			zh: "例如：main 或提交哈希",
		},
		KeyFactoryStartRunConfirm: {en: "Start Run", zh: "启动运行"},
		KeyFactoryOpenConfig:      {en: "Open factory.yaml", zh: "打开 factory.yaml"},
		KeyFactoryEditFactory:     {en: "Edit", zh: "编辑"},
		KeyFactoryDeleteFactory:   {en: "Remove", zh: "移除"},
		KeyFactoryRerun:           {en: "Re-run", zh: "重新运行"},
		KeyFactoryOpenApprovals:   {en: "Open Approvals (%d)", zh: "打开审批 (%d)"},
		KeyFactoryQuotaShowChart:  {en: "Usage Chart", zh: "用量图表"},
		KeyFactoryQuotaHideChart:  {en: "Hide Chart", zh: "收起图表"},
		KeyFactoryForkDisabledTip: {
			en: "Available once this stage completes and saves a code checkpoint.",
			zh: "本阶段完成后自动保存代码检查点，届时可从此节点分叉新运行。",
		},
		KeyFactoryRewindDisabledTip: {
			en: "Available once this stage completes and saves a code checkpoint.",
			zh: "本阶段完成后自动保存代码检查点，届时可回退至该节点重来。",
		},
		KeyFactoryConfirmDeleteTitle: {en: "Remove Software Factory", zh: "移除软件工厂"},
		KeyFactoryConfirmDeleteBody: {
			en: "Remove \"%s\" from NeoWarp? Your repository files and factory.yaml on disk will NOT be deleted.",
			zh: "确认从 NeoWarp 移除「%s」？本地仓库文件与 factory.yaml 不会被删除。",
		},
		KeyFactoryConfirmCancelTitle: {en: "Stop Current Run", zh: "停止当前运行"},
		KeyFactoryConfirmCancelBody: {
			en: "Stop this run now? Running stages will be terminated cleanly without deleting your repository.",
			zh: "确认停止当前运行？正在执行的阶段将被终止，不会影响你本地代码仓库。",
		},
		KeyFactoryConfirmRewindTitle: {en: "Rewind to Checkpoint", zh: "回退到阶段检查点"},
		KeyFactoryConfirmRewindBody: {
			en: "Rewind this run back to stage \"%s\" (%s)? Later stages will be superseded.",
			zh: "确认将当前运行回退至阶段「%s」（%s）？后续阶段进度将被替换。",
		},
		KeyFactoryDeletedNotice:      {en: "Factory removed.", zh: "已移除软件工厂。"},
		KeyFactorySidebarEmptyAction: {en: "Enable Software Factory", zh: "为项目启用软件工厂"},
		KeyFactoryFieldAgent:         {en: "Execution Agent", zh: "执行 Agent"},
		KeyFactorySkippedRemoteProjectsHintFmt: {
			en: "%d WSL/SSH project(s) hidden — Software Factory currently runs on local folders.",
			zh: "已隐藏 %d 个 WSL/SSH 项目（软件工厂当前仅支持本地目录）。",
		},
		KeyFactorySubmitCreateStarter: {en: "Create Config & Connect", zh: "生成配置并接入"},
		KeyFactoryMoreActions:         {en: "More actions", zh: "更多操作"},
		KeyFactoryClosePane:           {en: "Close Factory pane", zh: "关闭软件工厂面板"},
		KeyFactoryQuotaIdleSummary: {
			en: "Quota Guard: Ready · No usage yet",
			zh: "配额保护：正常 · 尚未产生消耗",
		},
		KeyFactoryQuotaIdleSummaryWithCapsFmt: {
			en: "Quota Guard: Ready · No usage yet (cap: %s tokens · %s steps)",
			zh: "配额保护：正常 · 尚未产生消耗（上限 %s Token · %s 步）",
		},
		KeyFactoryQuotaShowDetails:      {en: "Details", zh: "查看详情"},
		KeyFactoryQuotaHideDetails:      {en: "Hide", zh: "收起"},
		KeyFactoryStagePromptLabel:      {en: "Stage Prompt", zh: "阶段指令"},
		KeyFactoryStageAgentLabel:       {en: "Agent", zh: "执行 Agent"},
		KeyFactoryStageMaxVisitsLabel:   {en: "Retry Policy", zh: "执行策略"},
		KeyFactoryStageChecksLabel:      {en: "Auto Checks", zh: "自动校验"},
		KeyFactoryStageGatesLabel:       {en: "Human Approval", zh: "人工确认"},
		KeyFactoryStagePromptEmpty:      {en: "No custom stage prompt configured.", zh: "未配置自定义阶段指令。"},
		KeyFactoryRunPreviewPipelineFmt: {en: "Stages: %s", zh: "执行阶段：%s"},
		KeyFactoryRunPreviewAgentFmt:    {en: "Agent: %s", zh: "执行 Agent：%s"},
		KeyFactoryStartRunSubmitHint:    {en: "Ctrl+Enter to start", zh: "按 Ctrl+Enter 直接开始"},
		KeyFactorySetupSafeGuarantee: {
			en: "Current Directory adds factory.yaml & workers/ in place; New Worktree isolates them in a dedicated branch/folder without dirtying main.",
			zh: "「使用当前目录」仅新增 factory.yaml 与 workers/；「新建独立 Worktree」会在独立分支目录中创建配置，完全不污染主工作树。",
		},
		KeyFactorySetupSkipStarterHint: {
			en: "You can connect now and add factory.yaml later, then use Reload Config.",
			zh: "也可暂不创建配置先接入，稍后自行放入 factory.yaml 再点击「重新检查配置」。",
		},
		KeyFactoryFieldNameHint: {
			en: "Display label inside NeoWarp only; editable anytime.",
			zh: "仅用于 NeoWarp 内显示，可随时修改。",
		},
		KeyFactoryFieldAgentHint: {
			en: "Written as default Agent in factory.yaml; editable anytime.",
			zh: "将作为默认 Agent 写入 factory.yaml，后续可随时修改。",
		},
		KeyFactoryStageNamePlan: {en: "Plan", zh: "规划"},
		KeyFactoryStageNameImplement: {
			en: "Implement",
			zh: "实现",
		},
		KeyFactoryStageNameReview:    {en: "Review", zh: "审查"},
		KeyFactoryStageNameVerify:    {en: "Verify", zh: "验证"},
		KeyFactoryWorkerRoleForeman:  {en: "Planner & Reviewer", zh: "规划与审查角色"},
		KeyFactoryWorkerRoleEngineer: {en: "Developer", zh: "编码实现角色"},
		KeyFactoryEdgeOnPass:         {en: "On done", zh: "完成后"},
		KeyFactoryEdgeOnFail:         {en: "Retry on fail", zh: "失败重试"},
		KeyFactoryDAGVisitOnlyFmt:    {en: "Run %d", zh: "第%d次"},
		KeyFactoryDAGPreviewSubtitle: {
			en: "Plan & Review are read-only; Implement edits an isolated copy. When done, inspect the Diff and decide whether to merge.",
			zh: "规划与审查只读，实现在独立副本编码；全部完成后保留 Diff 与快照，由你决定是否合并回仓库",
		},
		KeyFactoryStageMaxAttemptsFmt: {
			en: "Up to %d runs (auto-retry on failure)",
			zh: "最多执行 %d 次（失败自动重试，完成后进入下一阶段）",
		},
		KeyFactoryRunLocalSafetyGuarantee: {
			en: "Local isolation: runs in an isolated copy — never edits your current branch or uncommitted files.",
			zh: "本地隔离：在独立副本中执行，绝不修改当前分支与未提交文件。",
		},
		KeyFactoryRunQuotaLimitFmt: {
			en: "Quota cap: %s tokens · %s steps",
			zh: "配额上限：%s Token · %s 步",
		},
		KeyFactoryRunQuotaUnlimitedHint: {
			en: "Quota cap: Unlimited",
			zh: "配额上限：未设上限",
		},
		KeyFactoryFieldBaseRefHint: {
			en: "Leave blank to branch from current HEAD (still reads uncommitted factory.yaml; never edits local files).",
			zh: "留空则基于当前 HEAD 创建独立副本（不影响读取未提交的 factory.yaml，也不改动本地业务文件）。",
		},
		KeyFactoryPendingApprovalBannerFmt: {
			en: "%d action(s) awaiting your approval — affected stage pauses until you decide.",
			zh: "当前有 %d 项操作等待你审批确认（审批前对应步骤将暂停等待）。",
		},
		KeyFactoryQuotaEstCost: {en: "Ref. Cost (Est.)", zh: "参考费用（估算）"},
		KeyFactoryChatLiveSummaryFmt: {
			en: "%d AI messages recorded in this stage. Open the full chat tab to watch live or intervene.",
			zh: "本阶段已记录 %d 条 AI 对话消息，可打开完整对话窗口查看实时输出或随时介入。",
		},
		KeyFactoryChatLiveSummaryRunning: {
			en: "AI is actively working on this stage. Open the full chat tab to watch live or intervene.",
			zh: "AI 正在执行本阶段，可打开完整对话窗口查看实时输出或随时介入。",
		},
		KeyFactoryClosePaneBackgroundTip: {
			en: "Close Factory panel (running tasks keep running in background)",
			zh: "关闭软件工厂面板（后台运行中的任务不会中断）",
		},
		KeyFactoryDAGStagesOnlyFmt: {en: "%d stages", zh: "共 %d 个阶段"},
		KeyFactoryStageSingleRun:   {en: "Single run (no retry)", zh: "仅执行 1 次（不重试）"},
		KeyFactoryRunLocalOnlyCheck: {
			en: "Local-only run (block git push & PR creation)",
			zh: "仅本地运行（禁止本次 git push 与创建 PR）",
		},
		KeyFactoryRunRemoteBalanced: {
			en: "Unchecked: allows factory/* temp branches or Draft PRs (guarded actions ask approval; blocks main).",
			zh: "取消勾选后允许推 factory/* 临时分支或建草稿 PR（高风险先审批，禁改 main）。",
		},
		KeyFactoryCheckpointPending: {en: "Saved on completion", zh: "本阶段完成后生成"},
		KeyFactorySafetyGuardStrict: {en: "Local Only (No Push)", zh: "仅本地（不推送）"},
		KeyFactorySafetyGuardBalanced: {
			en: "Local Only by Default",
			zh: "默认仅本地（不推送）",
		},
		KeyFactorySafetyGuardPermissive: {en: "Remote Push Allowed", zh: "允许远程推送"},
		KeyFactorySafetyPolicyClickableTipFmt: {
			en: "Starts in local-only mode by default (no git push/PR unless unchecked at launch; policy: %s).",
			zh: "每次启动默认仅本地运行（不推送远程）；可在启动弹窗或「设置 → 软件工厂」调整策略（当前：%s）。",
		},
		KeyFactoryAgentNotInstalledFmt: {en: "%s (missing)", zh: "%s (未安装)"},
		KeyFactoryAgentMissingWarnFmt: {
			en: "%s CLI was not found on PATH — install and sign in before running.",
			zh: "本机未检测到 %s CLI，启动运行前需先完成安装与登录。",
		},
		KeyFactoryRunProgressSummaryFmt: {
			en: "%d / %d stages done · Current: %s",
			zh: "已完成 %d / %d 个阶段 · 当前停在「%s」",
		},
		KeyFactoryRunApprovalSummaryBannerFmt: {
			en: "Awaiting approval (%d): %s",
			zh: "等待审批 (%d)：%s",
		},
		KeyFactoryStageApprovalCardTitle: {
			en: "Action awaiting your approval",
			zh: "本阶段正在等待你的审批确认",
		},
		KeyFactoryStageApprovalCardFallback: {
			en: "Execution paused before a guarded action. Review and approve to resume automatically.",
			zh: "该阶段在执行受保护操作前已自动暂停，审批通过后将继续自动执行。",
		},
		KeyFactoryStageOpenApprovalDetail: {en: "Open Approvals", zh: "打开审批"},
		KeyFactoryStageLatestDiffFmt:      {en: "Latest modified file: %s", zh: "最新改动文件：%s"},
		KeyFactoryStageViewDiffBtn:        {en: "View Diff", zh: "查看 Diff"},
		KeyFactoryStagePausedWaitBannerNote: {
			en: "Paused for the approval shown above — resumes automatically once approved.",
			zh: "本阶段已暂停，完成上方审批确认后将自动继续执行。",
		},
		KeyFactoryRunModeStrictBadge:     {en: "This run: Local Only", zh: "本次运行：仅本地（不推送）"},
		KeyFactoryRunModeBalancedBadge:   {en: "This run: Temp Branch", zh: "本次运行：可推临时分支"},
		KeyFactoryRunModePermissiveBadge: {en: "This run: Permissive", zh: "本次运行：宽松"},
		KeyFactoryRunLocalOnlyDesc: {
			en: "Produces local Diff & snapshots only — recommended for a safe first run.",
			zh: "仅在本地副本产出 Diff 与快照，不触碰远程仓库，首次使用推荐保持勾选。",
		},
		KeyFactoryRunStrictLockedRemote: {
			en: "Remote policy: locked to local-only by project settings (no git push or PR creation).",
			zh: "远程策略：项目设置已锁定仅本地模式，禁止所有 git push 与创建 PR。",
		},
		KeyFactoryAdjustQuotaSettings: {en: "Adjust limits", zh: "调整配额"},
		KeyFactoryBrakeTooltip: {
			en: "Auto-pauses pipeline on repeated failures or runaway loops to prevent wasted quota.",
			zh: "遇到连续失败或异常重试循环时自动暂停流水线，防止空耗配额。",
		},
		KeyFactoryJustNow:         {en: "just now", zh: "刚刚"},
		KeyFactoryMinutesAgoFmt:   {en: "%dm ago", zh: "%d分钟前"},
		KeyFactoryHoursAgoFmt:     {en: "%dh ago", zh: "%d小时前"},
		KeyFactoryDaysAgoFmt:      {en: "%dd ago", zh: "%d天前"},
		KeySettingsFactoryHeading: {en: "Software Factory Plugin", zh: "软件工厂插件"},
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
		KeyFactorySetupModeLabel:         {en: "Setup Mode", zh: "目录方式"},
		KeyFactorySetupModeCurrentDir:    {en: "Current Directory", zh: "使用当前目录"},
		KeyFactorySetupModeNewWorktree:   {en: "New Worktree", zh: "新建独立 Worktree"},
		KeyFactoryFieldWorktreeDir:       {en: "Worktree Directory", zh: "Worktree 目标目录"},
		KeyFactoryFieldWorktreeDirPlaceholder: {
			en: "e.g. D:\\dev\\repo-worktrees\\factory-app",
			zh: "例如 D:\\dev\\repo-worktrees\\factory-app",
		},
		KeyFactoryFieldWorktreeBranch: {en: "New Branch Name", zh: "新建分支名"},
		KeyFactoryFieldWorktreeBranchPlaceholder: {
			en: "e.g. factory/my-app",
			zh: "例如 factory/my-app",
		},
		KeyFactoryFieldWorktreeBase: {en: "Base Ref (optional)", zh: "基准分支/提交（可选）"},
		KeyFactoryFieldWorktreeBasePlaceholder: {
			en: "Default: current HEAD",
			zh: "留空基于当前 HEAD",
		},
		KeyFactoryWorktreeErrInvalidDir: {
			en: "Worktree directory must be an absolute path to a new or empty folder.",
			zh: "Worktree 目标目录必须是不存在或为空的绝对路径。",
		},
		KeyFactoryWorktreeErrSameAsRepo: {
			en: "Worktree directory must differ from the source repository directory.",
			zh: "Worktree 目标目录不能与源仓库目录相同。",
		},
		KeyFactoryWorktreeErrBranchRequired: {
			en: "Please enter a branch name for the new worktree.",
			zh: "请填写新 Worktree 的分支名称。",
		},
		KeyFactoryWorktreeErrNotGit: {
			en: "Selected directory is not a Git repository; cannot create a worktree.",
			zh: "所选目录不是 Git 仓库，无法新建 Worktree。",
		},
		KeyFactorySubmitCreateWorktree:        {en: "Create Worktree & Connect", zh: "创建 Worktree 并接入"},
		KeyFactorySubmitCreateWorktreeStarter: {en: "Create Worktree & Config", zh: "创建 Worktree 并生成配置"},
	})
}
