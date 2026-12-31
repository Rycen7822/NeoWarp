package i18n

const (
	KeyApprovalsActiveApprovalGrants                      Key = "approvals.active_approval_grants"
	KeyApprovalsApprovals                                 Key = "approvals.approvals"
	KeyApprovalsApproveFailed                             Key = "approvals.approve_failed"
	KeyApprovalsApproveOverride                           Key = "approvals.approve_override"
	KeyApprovalsApprovedSS                                Key = "approvals.approved_s_s"
	KeyApprovalsChoiceApproveKey                          Key = "approvals.choice_approve_key"
	KeyApprovalsChoiceRejectKey                           Key = "approvals.choice_reject_key"
	KeyApprovalsCommandPreview                            Key = "approvals.command_preview"
	KeyApprovalsDGrants                                   Key = "approvals.d_grants"
	KeyApprovalsDPending                                  Key = "approvals.d_pending"
	KeyApprovalsDeltaTokens                               Key = "approvals.delta_tokens"
	KeyApprovalsDeltaTurns                                Key = "approvals.delta_turns"
	KeyApprovalsDeniedS                                   Key = "approvals.denied_s"
	KeyApprovalsDenyFailed                                Key = "approvals.deny_failed"
	KeyApprovalsDiffPreview                               Key = "approvals.diff_preview"
	KeyApprovalsDisplayUSDOnly                            Key = "approvals.display_usd_only"
	KeyApprovalsDisplayUSDUsedOnly                        Key = "approvals.display_usd_used_only"
	KeyApprovalsFactory                                   Key = "approvals.factory"
	KeyApprovalsFactoryBudgetOverride                     Key = "approvals.factory_budget_override"
	KeyApprovalsFactoryGate                               Key = "approvals.factory_gate"
	KeyApprovalsFactoryHumanGate                          Key = "approvals.factory_human_gate"
	KeyApprovalsFactorySafePublish                        Key = "approvals.factory_safe_publish"
	KeyApprovalsFactoryToolConfirm                        Key = "approvals.factory_tool_confirm"
	KeyApprovalsGateChoices                               Key = "approvals.gate_choices"
	KeyApprovalsL3ActionsRequireExplicitSingle            Key = "approvals.l3_actions_require_explicit_single"
	KeyApprovalsMetricTokens                              Key = "approvals.metric_tokens"
	KeyApprovalsMetricTurns                               Key = "approvals.metric_turns"
	KeyApprovalsNoPendingApprovalRequests                 Key = "approvals.no_pending_approval_requests"
	KeyApprovalsPatchDigest                               Key = "approvals.patch_digest"
	KeyApprovalsPriorApprovalGrantInvalidated             Key = "approvals.prior_approval_grant_invalidated"
	KeyApprovalsPullRequest                               Key = "approvals.pull_request"
	KeyApprovalsQuotaMetric                               Key = "approvals.quota_metric"
	KeyApprovalsQuotaOverrideDelta                        Key = "approvals.quota_override_delta"
	KeyApprovalsQuotaScope                                Key = "approvals.quota_scope"
	KeyApprovalsQuotaUsage                                Key = "approvals.quota_usage"
	KeyApprovalsQuorumProgress                            Key = "approvals.quorum_progress"
	KeyApprovalsReApproval                                Key = "approvals.re_approval"
	KeyApprovalsReject                                    Key = "approvals.reject"
	KeyApprovalsRevoke                                    Key = "approvals.revoke"
	KeyApprovalsRevokeFailed                              Key = "approvals.revoke_failed"
	KeyApprovalsRevokedS                                  Key = "approvals.revoked_s"
	KeyApprovalsRun                                       Key = "approvals.run"
	KeyApprovalsSingleUse                                 Key = "approvals.single_use"
	KeyApprovalsStep                                      Key = "approvals.step"
	KeyApprovalsTargetSummary                             Key = "approvals.target_summary"
	KeyApprovalsUsesD                                     Key = "approvals.uses_d"
	KeyApprovalsWorktree                                  Key = "approvals.worktree"
	KeyDeclarativeApplyRemote                             Key = "declarative.apply_remote"
	KeyDeclarativeArtifact                                Key = "declarative.artifact"
	KeyDeclarativeAxes                                    Key = "declarative.axes"
	KeyDeclarativeChart                                   Key = "declarative.chart"
	KeyDeclarativeChartError                              Key = "declarative.chart_error"
	KeyDeclarativeClamped                                 Key = "declarative.clamped"
	KeyDeclarativeCrashed                                 Key = "declarative.crashed"
	KeyDeclarativeDDiag                                   Key = "declarative.d_diag"
	KeyDeclarativeDPts                                    Key = "declarative.d_pts"
	KeyDeclarativeDeclarativeView                         Key = "declarative.declarative_view"
	KeyDeclarativeDegraded                                Key = "declarative.degraded"
	KeyDeclarativeDiagnostics                             Key = "declarative.diagnostics"
	KeyDeclarativeDiscard                                 Key = "declarative.discard"
	KeyDeclarativeDiscardDraft                            Key = "declarative.discard_draft"
	KeyDeclarativeDraft                                   Key = "declarative.draft"
	KeyDeclarativeDraftProtected                          Key = "declarative.draft_protected"
	KeyDeclarativeEmptyMarkdownDocument                   Key = "declarative.empty_markdown_document"
	KeyDeclarativeExpandView                              Key = "declarative.expand_view"
	KeyDeclarativeForceStop                               Key = "declarative.force_stop"
	KeyDeclarativeInvalidArtifactViewPayload              Key = "declarative.invalid_artifact_view_payload"
	KeyDeclarativeInvalidChartSpecificationV              Key = "declarative.invalid_chart_specification_v"
	KeyDeclarativeInvalidChartViewPayload                 Key = "declarative.invalid_chart_view_payload"
	KeyDeclarativeInvalidDiffViewPayload                  Key = "declarative.invalid_diff_view_payload"
	KeyDeclarativeInvalidEditorViewPayload                Key = "declarative.invalid_editor_view_payload"
	KeyDeclarativeInvalidFormViewPayload                  Key = "declarative.invalid_form_view_payload"
	KeyDeclarativeInvalidMarkdownViewPayload              Key = "declarative.invalid_markdown_view_payload"
	KeyDeclarativeInvalidTableViewPayload                 Key = "declarative.invalid_table_view_payload"
	KeyDeclarativeInvalidTreeViewPayload                  Key = "declarative.invalid_tree_view_payload"
	KeyDeclarativeKeepLocal                               Key = "declarative.keep_local"
	KeyDeclarativeLocalDraft                              Key = "declarative.local_draft"
	KeyDeclarativeMin4gMax4gLast                          Key = "declarative.min_4g_max_4g_last"
	KeyDeclarativeModified                                Key = "declarative.modified"
	KeyDeclarativeNanInfGapsD                             Key = "declarative.nan_inf_gaps_d"
	KeyDeclarativeNativeSummary                           Key = "declarative.native_summary"
	KeyDeclarativeNext                                    Key = "declarative.next"
	KeyDeclarativeNoActiveView                            Key = "declarative.no_active_view"
	KeyDeclarativeNoChartSpecificationLoaded              Key = "declarative.no_chart_specification_loaded"
	KeyDeclarativeNoColumnsDefined                        Key = "declarative.no_columns_defined"
	KeyDeclarativeNoDataSeries                            Key = "declarative.no_data_series"
	KeyDeclarativeNoDeclarativeRendererRegistryConfigured Key = "declarative.no_declarative_renderer_registry_configured"
	KeyDeclarativeNoNativeRendererRegisteredFor           Key = "declarative.no_native_renderer_registered_for"
	KeyDeclarativeNoRowsOnThisPage                        Key = "declarative.no_rows_on_this_page"
	KeyDeclarativeNoTextualDiffAvailable                  Key = "declarative.no_textual_diff_available"
	KeyDeclarativeNoTreeNodes                             Key = "declarative.no_tree_nodes"
	KeyDeclarativeOpenArtifact                            Key = "declarative.open_artifact"
	KeyDeclarativeOversizeBlockDowngradedFor60hz          Key = "declarative.oversize_block_downgraded_for_60hz"
	KeyDeclarativePageDD                                  Key = "declarative.page_d_d"
	KeyDeclarativePath                                    Key = "declarative.path"
	KeyDeclarativePlainTextFallback                       Key = "declarative.plain_text_fallback"
	KeyDeclarativePrev                                    Key = "declarative.prev"
	KeyDeclarativeReady                                   Key = "declarative.ready"
	KeyDeclarativeReason                                  Key = "declarative.reason"
	KeyDeclarativeRemoteUpdateRDDeferred                  Key = "declarative.remote_update_r_d_deferred"
	KeyDeclarativeShowingFrozenLastKnownValid             Key = "declarative.showing_frozen_last_known_valid"
	KeyDeclarativeSize                                    Key = "declarative.size"
	KeyDeclarativeStaticArtifactFallback                  Key = "declarative.static_artifact_fallback"
	KeyDeclarativeStaticFallback                          Key = "declarative.static_fallback"
	KeyDeclarativeStaticImageArtifact                     Key = "declarative.static_image_artifact"
	KeyDeclarativeSubmit                                  Key = "declarative.submit"
	KeyDeclarativeTimedOut                                Key = "declarative.timed_out"
	KeyDeclarativeTruncated                               Key = "declarative.truncated"
	KeyDeclarativeUncommittedChangesAreOwnedLocally       Key = "declarative.uncommitted_changes_are_owned_locally"
	KeyDeclarativeVectorSvgArtifact                       Key = "declarative.vector_svg_artifact"
	KeyDeclarativeWaitingForAPluginOr                     Key = "declarative.waiting_for_a_plugin_or"
	KeyFilesClearFilter                                   Key = "files.clear_filter"
	KeyFilesConfirmDelete                                 Key = "files.confirm_delete"
	KeyFilesCopyPath2                                     Key = "files.copy_path_2"
	KeyFilesCopyAbsolutePath                              Key = "files.copy_absolute_path"
	KeyFilesCopyRelativePath                              Key = "files.copy_relative_path"
	KeyFilesCreate                                        Key = "files.create"
	KeyFilesDeleteEllipsis                                Key = "files.delete_ellipsis"
	KeyFilesDeleteFileConfirmBody                         Key = "files.delete_file_confirm_body"
	KeyFilesDeleteFolderConfirmBody                       Key = "files.delete_folder_confirm_body"
	KeyFilesDeleteItemConfirmTitle                        Key = "files.delete_item_confirm_title"
	KeyFilesFilterEllipsis                                Key = "files.filter_ellipsis"
	KeyFilesFilterNoMatches                               Key = "files.filter_no_matches"
	KeyFilesNamePlaceholder                               Key = "files.name_placeholder"
	KeyFilesNewFileEllipsis                               Key = "files.new_file_ellipsis"
	KeyFilesNewFileTitle                                  Key = "files.new_file_title"
	KeyFilesNewFolderEllipsis                             Key = "files.new_folder_ellipsis"
	KeyFilesNewFolderTitle                                Key = "files.new_folder_title"
	KeyFilesOpenInPreview                                 Key = "files.open_in_preview"
	KeyFilesOpenWithDefaultApp                            Key = "files.open_with_default_app"
	KeyFilesRefresh                                       Key = "files.refresh"
	KeyFilesRefreshFiles                                  Key = "files.refresh_files"
	KeyFilesRename                                        Key = "files.rename"
	KeyFilesRenameEllipsis                                Key = "files.rename_ellipsis"
	KeyFilesRenameTitle                                   Key = "files.rename_title"
	KeyFilesRevealInFileExplorer                          Key = "files.reveal_in_file_explorer"
	KeyPreviewLoadingPreview                              Key = "preview.loading_preview"
	KeyPreviewMoreActions                                 Key = "preview.more_actions"
	KeyPreviewNoFileOpen                                  Key = "preview.no_file_open"
	KeyPreviewOpenExternally                              Key = "preview.open_externally"
	KeyPreviewReadOnlyTruncated                           Key = "preview.read_only_truncated"
	KeyPreviewResetZoomTo100                              Key = "preview.reset_zoom_to_100"
	KeyPreviewSelectAFileToPreview                        Key = "preview.select_a_file_to_preview"
	KeyPreviewToggleWordWrap                              Key = "preview.toggle_word_wrap"
	KeyPreviewUnableToPreviewFile                         Key = "preview.unable_to_preview_file"
	KeyPreviewZoomIn                                      Key = "preview.zoom_in"
	KeyPreviewZoomOut                                     Key = "preview.zoom_out"
	KeyReviewBranchDefaultBadge                           Key = "review.branch_default_badge"
	KeyReviewBranchDiff                                   Key = "review.branch_diff"
	KeyReviewBranchDiffRef                                Key = "review.branch_diff_ref"
	KeyReviewBranchUpstreamBadge                          Key = "review.branch_upstream_badge"
	KeyReviewCapturedToolChangesPartialCoverage           Key = "review.captured_tool_changes_partial_coverage"
	KeyReviewChanges                                      Key = "review.changes"
	KeyReviewCompareHead                                  Key = "review.compare_head"
	KeyReviewCompareMergeBase                             Key = "review.compare_merge_base"
	KeyReviewCopyRelativePath                             Key = "review.copy_relative_path"
	KeyReviewExpandDUnmodifiedLines                       Key = "review.expand_d_unmodified_lines"
	KeyReviewNextDiffChange                               Key = "review.next_diff_change"
	KeyReviewNoChangesAgainstS                            Key = "review.no_changes_against_s"
	KeyReviewNoOtherBranches                              Key = "review.no_other_branches"
	KeyReviewNoTextualDiffToDisplay                       Key = "review.no_textual_diff_to_display"
	KeyReviewNoToolDiffCapturedScript                     Key = "review.no_tool_diff_captured_script"
	KeyReviewNoToolEditsCaptured                          Key = "review.no_tool_edits_captured"
	KeyReviewNoUncommittedChanges                         Key = "review.no_uncommitted_changes"
	KeyReviewOmittedDUnmodifiedLines                      Key = "review.omitted_d_unmodified_lines"
	KeyReviewRefreshChanges                               Key = "review.refresh_changes"
	KeyReviewRenamedFromSWithNo                           Key = "review.renamed_from_s_with_no"
	KeyReviewSomeToolChangesOrDiff                        Key = "review.some_tool_changes_or_diff"
	KeyReviewSomeToolChangesOrDiff2                       Key = "review.some_tool_changes_or_diff_2"
	KeyReviewSwitchDiffScope                              Key = "review.switch_diff_scope"
	KeyReviewToggleCollapseAll                            Key = "review.toggle_collapse_all"
	KeyReviewToggleDiff                                   Key = "review.toggle_diff"
	KeyReviewToolEdits                                    Key = "review.tool_edits"
	KeyReviewToolEditsD                                   Key = "review.tool_edits_d"
	KeyReviewUnableToLoadChanges                          Key = "review.unable_to_load_changes"
	KeyReviewUnableToReadRepositoryChanges                Key = "review.unable_to_read_repository_changes"
	KeyReviewUnableToReadToolChanges                      Key = "review.unable_to_read_tool_changes"
	KeyReviewUncommittedChanges                           Key = "review.uncommitted_changes"
	KeyReviewVs                                           Key = "review.vs"
	KeyReviewWorkingTreeClean                             Key = "review.working_tree_clean"
	KeyToolbeltComposeMultilinePromptCtrlEnter            Key = "toolbelt.compose_multiline_prompt_ctrl_enter"
	KeyToolbeltDDirty                                     Key = "toolbelt.d_dirty"
	KeyToolbeltHideRichInput                              Key = "toolbelt.hide_rich_input"
	KeyToolbeltOpenGitReview                              Key = "toolbelt.open_git_review"
	KeyToolbeltToggleMultilineRichInputCtrl               Key = "toolbelt.toggle_multiline_rich_input_ctrl"

	KeyApprovalsCostSummary          Key = "approvals.cost_summary"
	KeyApprovalsInvalidActionScope   Key = "approvals.invalid_action_scope"
	KeyApprovalsInvalidBudget        Key = "approvals.invalid_budget"
	KeyApprovalsInvalidExpired       Key = "approvals.invalid_expired"
	KeyApprovalsInvalidOther         Key = "approvals.invalid_other"
	KeyApprovalsInvalidPathEscape    Key = "approvals.invalid_path_escape"
	KeyApprovalsInvalidPlanEscalated Key = "approvals.invalid_plan_escalated"
	KeyApprovalsInvalidRevoked       Key = "approvals.invalid_revoked"
	KeyApprovalsInvalidRunMismatch   Key = "approvals.invalid_run_mismatch"
	KeyApprovalsInvalidSingleUse     Key = "approvals.invalid_single_use"
	KeyApprovalsRiskL0               Key = "approvals.risk_l0"
	KeyApprovalsRiskL1               Key = "approvals.risk_l1"
	KeyApprovalsRiskL2               Key = "approvals.risk_l2"
	KeyApprovalsRiskL3               Key = "approvals.risk_l3"
	KeyApprovalsRiskUnknown          Key = "approvals.risk_unknown"
	KeyDeclarativeCrashedReason      Key = "declarative.crashed_reason"
	KeyDeclarativeDegradedReason     Key = "declarative.degraded_reason"
	KeyDeclarativeTimedOutReason     Key = "declarative.timed_out_reason"
	KeyPreviewErrBinaryFile          Key = "preview.err_binary_file"
	KeyPreviewErrCorruptImage        Key = "preview.err_corrupt_image"
	KeyPreviewErrImageDimensions     Key = "preview.err_image_dimensions"
	KeyPreviewErrImageMemory         Key = "preview.err_image_memory"
	KeyPreviewErrImageTooLarge       Key = "preview.err_image_too_large"
	KeyPreviewErrReadFailed          Key = "preview.err_read_failed"
	KeyPreviewMetaShowing            Key = "preview.meta_showing"
	KeyToolbeltClean                 Key = "toolbelt.clean"
	KeyToolbeltDetached              Key = "toolbelt.detached"

	KeyDeclarativePreview               Key = "declarative.preview"
	KeyDeclarativeSource                Key = "declarative.source"
	KeyDeclarativeZoomLightbox          Key = "declarative.zoom_lightbox"
	KeyDeclarativeCopySource            Key = "declarative.copy_source"
	KeyDeclarativeSvgTitle              Key = "declarative.svg_title"
	KeyDeclarativeSvgStreaming          Key = "declarative.svg_streaming"
	KeyDeclarativeSvgParseError         Key = "declarative.svg_parse_error"
	KeyDeclarativeSvgUnsupported        Key = "declarative.svg_unsupported"
	KeyDeclarativeDirectionTB           Key = "declarative.direction_tb"
	KeyDeclarativeDirectionLR           Key = "declarative.direction_lr"
	KeyDeclarativeDiagramNodesEdges     Key = "declarative.diagram_nodes_edges"
	KeyDeclarativeToggleSeries          Key = "declarative.toggle_series"
	KeyBotsHomeWidgetsTitle             Key = "bots.home_widgets_title"
	KeyBotsHomeWidgetEmpty              Key = "bots.home_widget_empty"
	KeyBoardTitle                       Key = "board.title"
	KeyBoardToggle                      Key = "board.toggle"
	KeyBoardEmptyTitle                  Key = "board.empty_title"
	KeyBoardEmptyDesc                   Key = "board.empty_desc"
	KeyBoardEditInCanvas                Key = "board.edit_in_canvas"
	KeyBoardUnpin                       Key = "board.unpin"
	KeyBoardBackToGallery               Key = "board.back_to_gallery"
	KeyBoardInteractiveView             Key = "board.interactive_view"
	KeyBoardFeedRunning                 Key = "board.feed_running"
	KeyBoardFeedIdle                    Key = "board.feed_idle"
	KeyBoardFeedWSLStopped              Key = "board.feed_wsl_stopped"
	KeyBoardFeedError                   Key = "board.feed_error"
	KeyBoardFeedStart                   Key = "board.feed_start"
	KeyBoardFeedStop                    Key = "board.feed_stop"
	KeyBoardRemoteSync                  Key = "board.remote_sync"
	KeyBoardRemoteSyncStop              Key = "board.remote_sync_stop"
	KeyBoardRemoteSynced                Key = "board.remote_synced"
	KeyBoardRemoteSyncDialogTitle       Key = "board.remote_sync_dialog_title"
	KeyBoardRemoteSyncChannel           Key = "board.remote_sync_channel"
	KeyBoardRemoteSyncThread            Key = "board.remote_sync_thread"
	KeyBoardRemoteSyncThreadPlaceholder Key = "board.remote_sync_thread_placeholder"
	KeyBoardRemoteSyncStart             Key = "board.remote_sync_start"
	KeyBoardRemoteSyncActiveList        Key = "board.remote_sync_active_list"
	KeyWarehouseTitle                   Key = "warehouse.title"
	KeyWarehouseSearch                  Key = "warehouse.search"
	KeyWarehouseOpenCanvas              Key = "warehouse.open_canvas"
	KeyWarehousePinBoard                Key = "warehouse.pin_board"
	KeyWarehouseSaveTitle               Key = "warehouse.save_title"
	KeyWarehouseFieldID                 Key = "warehouse.field_id"
	KeyWarehouseFieldName               Key = "warehouse.field_name"
	KeyWarehouseFieldDesc               Key = "warehouse.field_desc"
	KeyWarehouseFieldTags               Key = "warehouse.field_tags"
	KeyWarehouseBuiltin                 Key = "warehouse.builtin"
	KeyWarehouseCustom                  Key = "warehouse.custom"
	KeyWarehouseDelete                  Key = "warehouse.delete"
	KeyWarehouseEmpty                   Key = "warehouse.empty"
)

func init() {
	registerDomain(map[Key]msg{
		KeyApprovalsActiveApprovalGrants:                      {en: "Active Approval Grants", zh: "有效审批授权"},
		KeyApprovalsApprovals:                                 {en: "Approvals", zh: "审批"},
		KeyApprovalsApproveFailed:                             {en: "Approve failed: ", zh: "批准失败："},
		KeyApprovalsApproveOverride:                           {en: "Approve Override", zh: "批准解锁"},
		KeyApprovalsApprovedSS:                                {en: "Approved %s (%s)", zh: "已批准 %s（%s）"},
		KeyApprovalsChoiceApproveKey:                          {en: "[A] Approve", zh: "[A] 批准"},
		KeyApprovalsChoiceRejectKey:                           {en: "[R] Reject", zh: "[R] 驳回"},
		KeyApprovalsCommandPreview:                            {en: "Command Preview", zh: "命令预览"},
		KeyApprovalsDGrants:                                   {en: "%d grants", zh: "%d 已授权"},
		KeyApprovalsDPending:                                  {en: "%d pending", zh: "%d 待审批"},
		KeyApprovalsDeltaTokens:                               {en: "+%s tok", zh: "+%s Token"},
		KeyApprovalsDeltaTurns:                                {en: "+%s turns", zh: "+%s 轮"},
		KeyApprovalsDeniedS:                                   {en: "Denied %s", zh: "已拒绝 %s"},
		KeyApprovalsDenyFailed:                                {en: "Deny failed: ", zh: "拒绝失败："},
		KeyApprovalsDiffPreview:                               {en: "Diff Preview", zh: "Diff 预览"},
		KeyApprovalsDisplayUSDOnly:                            {en: "Est. $%.2f / $%.2f (display only)", zh: "估算 $%.2f / $%.2f（仅供参考）"},
		KeyApprovalsDisplayUSDUsedOnly:                        {en: "Est. $%.2f (display only)", zh: "估算 $%.2f（仅供参考）"},
		KeyApprovalsFactory:                                   {en: "Factory", zh: "工厂"},
		KeyApprovalsFactoryBudgetOverride:                     {en: "Quota Override", zh: "配额解锁"},
		KeyApprovalsFactoryGate:                               {en: "Factory Gate", zh: "工厂门禁"},
		KeyApprovalsFactoryHumanGate:                          {en: "Human Gate", zh: "人工门禁"},
		KeyApprovalsFactorySafePublish:                        {en: "Safe Publish", zh: "安全发布"},
		KeyApprovalsFactoryToolConfirm:                        {en: "Tool Confirmation", zh: "工具确认"},
		KeyApprovalsGateChoices:                               {en: "Choices", zh: "可选决定"},
		KeyApprovalsL3ActionsRequireExplicitSingle:            {en: "L3 actions require explicit single-use human approval.", zh: "L3 高风险操作需要单次明确的人工批准。"},
		KeyApprovalsMetricTokens:                              {en: "Weighted Tokens", zh: "加权 Token"},
		KeyApprovalsMetricTurns:                               {en: "Turns", zh: "轮次"},
		KeyApprovalsNoPendingApprovalRequests:                 {en: "No pending approval requests.", zh: "当前没有待处理的审批请求。"},
		KeyApprovalsPatchDigest:                               {en: "Patch Digest", zh: "补丁摘要"},
		KeyApprovalsPriorApprovalGrantInvalidated:             {en: "Prior Approval Grant Invalidated", zh: "原有审批授权已失效"},
		KeyApprovalsPullRequest:                               {en: "Pull Request", zh: "拉取请求"},
		KeyApprovalsQuotaMetric:                               {en: "Metric", zh: "配额指标"},
		KeyApprovalsQuotaOverrideDelta:                        {en: "Override Delta", zh: "提额增量"},
		KeyApprovalsQuotaScope:                                {en: "Scope", zh: "作用域"},
		KeyApprovalsQuotaUsage:                                {en: "Observed / Limit", zh: "已用 / 上限"},
		KeyApprovalsQuorumProgress:                            {en: "Quorum %d / %d", zh: "法定人数 %d / %d"},
		KeyApprovalsReApproval:                                {en: "Re-approval", zh: "需重新审批"},
		KeyApprovalsReject:                                    {en: "Reject", zh: "驳回"},
		KeyApprovalsRevoke:                                    {en: "Revoke", zh: "撤销授权"},
		KeyApprovalsRevokeFailed:                              {en: "Revoke failed: ", zh: "撤销授权失败："},
		KeyApprovalsRevokedS:                                  {en: "Revoked %s", zh: "已撤销授权 %s"},
		KeyApprovalsRun:                                       {en: "Run", zh: "运行"},
		KeyApprovalsSingleUse:                                 {en: "Single-use", zh: "单次有效"},
		KeyApprovalsStep:                                      {en: "Step", zh: "步骤"},
		KeyApprovalsTargetSummary:                             {en: "Target", zh: "作用目标"},
		KeyApprovalsUsesD:                                     {en: "uses:%d", zh: "已用:%d"},
		KeyApprovalsWorktree:                                  {en: "Worktree", zh: "工作树"},
		KeyDeclarativeApplyRemote:                             {en: "Apply Remote", zh: "应用远程"},
		KeyDeclarativeArtifact:                                {en: "Artifact", zh: "产物"},
		KeyDeclarativeAxes:                                    {en: "Axes", zh: "坐标轴"},
		KeyDeclarativeChart:                                   {en: "Chart", zh: "图表"},
		KeyDeclarativeChartError:                              {en: "Chart Error: ", zh: "图表错误："},
		KeyDeclarativeClamped:                                 {en: "Clamped", zh: "已截断"},
		KeyDeclarativeCrashed:                                 {en: "Crashed", zh: "已崩溃"},
		KeyDeclarativeDDiag:                                   {en: "%d diag", zh: "%d 条诊断"},
		KeyDeclarativeDPts:                                    {en: "%d pts", zh: "%d 个点"},
		KeyDeclarativeDeclarativeView:                         {en: "Declarative View", zh: "声明式视图"},
		KeyDeclarativeDegraded:                                {en: "Degraded", zh: "已降级"},
		KeyDeclarativeDiagnostics:                             {en: "Diagnostics", zh: "诊断信息"},
		KeyDeclarativeDiscard:                                 {en: "Discard", zh: "放弃"},
		KeyDeclarativeDiscardDraft:                            {en: "Discard Draft", zh: "放弃草稿"},
		KeyDeclarativeDraft:                                   {en: "Draft", zh: "草稿"},
		KeyDeclarativeDraftProtected:                          {en: "Draft Protected", zh: "草稿已保护"},
		KeyDeclarativeEmptyMarkdownDocument:                   {en: "Empty markdown document", zh: "空 Markdown 文档"},
		KeyDeclarativeExpandView:                              {en: "Expand to side panel", zh: "在侧栏展开"},
		KeyDeclarativeForceStop:                               {en: "Force Stop", zh: "强制停止"},
		KeyDeclarativeInvalidArtifactViewPayload:              {en: "Invalid Artifact view payload", zh: "无效的产物视图载荷"},
		KeyDeclarativeInvalidChartSpecificationV:              {en: "Invalid chart specification: %v", zh: "图表规范无效：%v"},
		KeyDeclarativeInvalidChartViewPayload:                 {en: "Invalid Chart view payload", zh: "无效的图表视图载荷"},
		KeyDeclarativeInvalidDiffViewPayload:                  {en: "Invalid Diff view payload", zh: "无效的 Diff 视图载荷"},
		KeyDeclarativeInvalidEditorViewPayload:                {en: "Invalid Editor view payload", zh: "无效的编辑器视图载荷"},
		KeyDeclarativeInvalidFormViewPayload:                  {en: "Invalid Form view payload", zh: "无效的表单视图载荷"},
		KeyDeclarativeInvalidMarkdownViewPayload:              {en: "Invalid Markdown view payload", zh: "无效的 Markdown 视图载荷"},
		KeyDeclarativeInvalidTableViewPayload:                 {en: "Invalid Table view payload", zh: "无效的表格视图载荷"},
		KeyDeclarativeInvalidTreeViewPayload:                  {en: "Invalid Tree view payload", zh: "无效的树形视图载荷"},
		KeyDeclarativeKeepLocal:                               {en: "Keep Local", zh: "保留本地"},
		KeyDeclarativeLocalDraft:                              {en: "Local Draft", zh: "本地草稿"},
		KeyDeclarativeMin4gMax4gLast:                          {en: "min %.4g  max %.4g  last %.4g", zh: "最小 %.4g  最大 %.4g  最新 %.4g"},
		KeyDeclarativeModified:                                {en: "Modified", zh: "已修改"},
		KeyDeclarativeNanInfGapsD:                             {en: "NaN/Inf gaps: %d", zh: "NaN/Inf 缺口：%d"},
		KeyDeclarativeNativeSummary:                           {en: "Native Summary", zh: "原生摘要"},
		KeyDeclarativeNext:                                    {en: "Next", zh: "下一页"},
		KeyDeclarativeNoActiveView:                            {en: "No active view", zh: "当前无活动视图"},
		KeyDeclarativeNoChartSpecificationLoaded:              {en: "No chart specification loaded", zh: "未加载图表规范"},
		KeyDeclarativeNoColumnsDefined:                        {en: "No columns defined", zh: "未定义列"},
		KeyDeclarativeNoDataSeries:                            {en: "No data series", zh: "暂无数据序列"},
		KeyDeclarativeNoDeclarativeRendererRegistryConfigured: {en: "No declarative renderer registry configured", zh: "未配置声明式视图渲染器注册表"},
		KeyDeclarativeNoNativeRendererRegisteredFor:           {en: "No native renderer registered for view kind %q", zh: "未为视图类型 %q 注册原生渲染器"},
		KeyDeclarativeNoRowsOnThisPage:                        {en: "No rows on this page", zh: "当前页无数据行"},
		KeyDeclarativeNoTextualDiffAvailable:                  {en: "No textual diff available", zh: "暂无文本差异"},
		KeyDeclarativeNoTreeNodes:                             {en: "No tree nodes", zh: "暂无节点"},
		KeyDeclarativeOpenArtifact:                            {en: "Open Artifact", zh: "打开产物"},
		KeyDeclarativeOversizeBlockDowngradedFor60hz:          {en: "Oversize block downgraded for 60Hz responsiveness", zh: "超大内容块已降级以保持 60Hz 流畅响应"},
		KeyDeclarativePageDD:                                  {en: "Page %d/%d", zh: "第 %d/%d 页"},
		KeyDeclarativePath:                                    {en: "Path", zh: "路径"},
		KeyDeclarativePlainTextFallback:                       {en: "Plain Text Fallback", zh: "纯文本回退"},
		KeyDeclarativePrev:                                    {en: "Prev", zh: "上一页"},
		KeyDeclarativeReady:                                   {en: "Ready", zh: "就绪"},
		KeyDeclarativeReason:                                  {en: "Reason", zh: "原因"},
		KeyDeclarativeRemoteUpdateRDDeferred:                  {en: "Remote update r%d deferred to protect local draft", zh: "已暂缓远程更新 r%d 以保护本地草稿"},
		KeyDeclarativeShowingFrozenLastKnownValid:             {en: "Showing frozen last known valid snapshot", zh: "正在显示最后一次已知的有效冻结快照"},
		KeyDeclarativeSize:                                    {en: "Size", zh: "大小"},
		KeyDeclarativeStaticArtifactFallback:                  {en: "Static Artifact Fallback", zh: "静态产物回退"},
		KeyDeclarativeStaticFallback:                          {en: "Static Fallback", zh: "静态回退"},
		KeyDeclarativeStaticImageArtifact:                     {en: "Static image artifact", zh: "静态图像产物"},
		KeyDeclarativeSubmit:                                  {en: "Submit", zh: "提交"},
		KeyDeclarativeTimedOut:                                {en: "Timed Out", zh: "已超时"},
		KeyDeclarativeTruncated:                               {en: "Truncated", zh: "已截断"},
		KeyDeclarativeUncommittedChangesAreOwnedLocally:       {en: "Uncommitted changes are owned locally by Go", zh: "未提交更改由本地 Go 端保留"},
		KeyDeclarativeVectorSvgArtifact:                       {en: "Vector SVG artifact", zh: "SVG 矢量图产物"},
		KeyDeclarativeWaitingForAPluginOr:                     {en: "Waiting for a plugin or agent to open a declarative view.", zh: "等待插件或智能体打开声明式视图。"},
		KeyFilesClearFilter:                                   {en: "Clear filter", zh: "清除筛选"},
		KeyFilesConfirmDelete:                                 {en: "Delete", zh: "确认删除"},
		KeyFilesCopyPath2:                                     {en: "Copy path", zh: "复制路径"},
		KeyFilesCopyAbsolutePath:                              {en: "Copy absolute path", zh: "复制绝对路径"},
		KeyFilesCopyRelativePath:                              {en: "Copy relative path", zh: "复制相对路径"},
		KeyFilesCreate:                                        {en: "Create", zh: "创建"},
		KeyFilesDeleteEllipsis:                                {en: "Delete...", zh: "删除..."},
		KeyFilesDeleteFileConfirmBody: {
			en: "This permanently deletes the file from disk.",
			zh: "此操作将从磁盘永久删除该文件。",
		},
		KeyFilesDeleteFolderConfirmBody: {
			en: "This permanently deletes the folder and all of its contents from disk.",
			zh: "此操作将从磁盘永久删除该文件夹及其全部内容。",
		},
		KeyFilesDeleteItemConfirmTitle:              {en: "Delete \"%s\"?", zh: "删除「%s」？"},
		KeyFilesFilterEllipsis:                      {en: "Find / filter files...", zh: "查找 / 筛选文件..."},
		KeyFilesFilterNoMatches:                     {en: "No matching files", zh: "没有匹配的文件"},
		KeyFilesNamePlaceholder:                     {en: "Enter name...", zh: "输入名称..."},
		KeyFilesNewFileEllipsis:                     {en: "New file...", zh: "新建文件..."},
		KeyFilesNewFileTitle:                        {en: "New File", zh: "新建文件"},
		KeyFilesNewFolderEllipsis:                   {en: "New folder...", zh: "新建文件夹..."},
		KeyFilesNewFolderTitle:                      {en: "New Folder", zh: "新建文件夹"},
		KeyFilesOpenInPreview:                       {en: "Open in preview", zh: "在右侧预览"},
		KeyFilesOpenWithDefaultApp:                  {en: "Open with default app", zh: "使用默认应用打开"},
		KeyFilesRefresh:                             {en: "Refresh", zh: "刷新"},
		KeyFilesRefreshFiles:                        {en: "Refresh files", zh: "刷新文件"},
		KeyFilesRename:                              {en: "Rename", zh: "重命名"},
		KeyFilesRenameEllipsis:                      {en: "Rename...", zh: "重命名..."},
		KeyFilesRenameTitle:                         {en: "Rename", zh: "重命名"},
		KeyFilesRevealInFileExplorer:                {en: "Reveal in File Explorer", zh: "在文件资源管理器中打开"},
		KeyPreviewLoadingPreview:                    {en: "Loading preview...", zh: "正在加载预览..."},
		KeyPreviewMoreActions:                       {en: "File actions", zh: "文件操作"},
		KeyPreviewNoFileOpen:                        {en: "No file open", zh: "未打开文件"},
		KeyPreviewOpenExternally:                    {en: "Open externally", zh: "在外部应用中打开"},
		KeyPreviewReadOnlyTruncated:                 {en: "Read-only · Truncated", zh: "只读 · 已截断"},
		KeyPreviewResetZoomTo100:                    {en: "Reset zoom to 100%", zh: "重置缩放为 100%"},
		KeyPreviewSelectAFileToPreview:              {en: "Select a file to preview", zh: "选择一个文件以预览"},
		KeyPreviewToggleWordWrap:                    {en: "Toggle word wrap", zh: "切换自动换行"},
		KeyPreviewUnableToPreviewFile:               {en: "Unable to preview file", zh: "无法预览文件"},
		KeyPreviewZoomIn:                            {en: "Zoom in", zh: "放大"},
		KeyPreviewZoomOut:                           {en: "Zoom out", zh: "缩小"},
		KeyReviewBranchDefaultBadge:                 {en: "default", zh: "默认"},
		KeyReviewBranchDiff:                         {en: "Branch diff", zh: "分支 Diff"},
		KeyReviewBranchDiffRef:                      {en: "Branch · %s", zh: "分支 · %s"},
		KeyReviewBranchUpstreamBadge:                {en: "upstream", zh: "上游"},
		KeyReviewCapturedToolChangesPartialCoverage: {en: "Captured tool changes · partial coverage", zh: "已捕获工具修改 · 部分覆盖"},
		KeyReviewChanges:                            {en: "Changes", zh: "变更"},
		KeyReviewCompareHead:                        {en: "Compare HEAD", zh: "对比 HEAD"},
		KeyReviewCompareMergeBase:                   {en: "Compare Merge Base", zh: "对比合并基线"},
		KeyReviewCopyRelativePath:                   {en: "Copy relative path", zh: "复制相对路径"},
		KeyReviewExpandDUnmodifiedLines:             {en: "Expand %d unmodified lines", zh: "展开 %d 行未修改代码"},
		KeyReviewNextDiffChange:                     {en: "Next change", zh: "下一处变更"},
		KeyReviewNoChangesAgainstS:                  {en: "No changes against %s", zh: "与 %s 相比无变更"},
		KeyReviewNoOtherBranches:                    {en: "No other branches available", zh: "暂无其他可对比分支"},
		KeyReviewNoTextualDiffToDisplay:             {en: "No textual diff to display", zh: "无可显示的文本差异"},
		KeyReviewNoToolDiffCapturedScript: {
			en: "No tool diff captured; script and external edits may be absent",
			zh: "未捕获到工具 Diff；脚本或外部修改可能未记录",
		},
		KeyReviewNoToolEditsCaptured:               {en: "No tool edits captured", zh: "未捕获到工具修改"},
		KeyReviewNoUncommittedChanges:              {en: "No uncommitted changes", zh: "没有未提交的变更"},
		KeyReviewOmittedDUnmodifiedLines:           {en: "%d unmodified lines omitted", zh: "省略 %d 行未变更代码"},
		KeyReviewRefreshChanges:                    {en: "Refresh changes", zh: "刷新变更"},
		KeyReviewRenamedFromSWithNo:                {en: "Renamed from %s with no content changes", zh: "重命名自 %s，内容无变更"},
		KeyReviewSomeToolChangesOrDiff:             {en: " · Some tool changes or diff lines were omitted", zh: " · 部分工具修改或差异行已省略"},
		KeyReviewSomeToolChangesOrDiff2:            {en: "Some tool changes or diff lines were omitted", zh: "部分工具修改或差异行已省略"},
		KeyReviewSwitchDiffScope:                   {en: "Switch diff scope", zh: "切换变更范围"},
		KeyReviewToggleCollapseAll:                 {en: "Toggle collapse all", zh: "全部折叠或展开"},
		KeyReviewToggleDiff:                        {en: "Toggle diff", zh: "折叠或展开 Diff"},
		KeyReviewToolEdits:                         {en: "Tool Edits", zh: "工具修改"},
		KeyReviewToolEditsD:                        {en: "Tool Edits · %d", zh: "工具修改 · %d"},
		KeyReviewUnableToLoadChanges:               {en: "Unable to load changes", zh: "无法加载变更"},
		KeyReviewUnableToReadRepositoryChanges:     {en: "Unable to read repository changes: ", zh: "无法读取仓库变更："},
		KeyReviewUnableToReadToolChanges:           {en: "Unable to read tool changes: ", zh: "无法读取工具修改："},
		KeyReviewUncommittedChanges:                {en: "Uncommitted changes", zh: "未提交的更改"},
		KeyReviewVs:                                {en: "vs ", zh: "对比 "},
		KeyReviewWorkingTreeClean:                  {en: "Working tree clean", zh: "工作区无变更"},
		KeyToolbeltComposeMultilinePromptCtrlEnter: {en: "Compose multiline prompt... (Ctrl+Enter to send)", zh: "编写多行提示词... (Ctrl+Enter 发送)"},
		KeyToolbeltDDirty:                          {en: "%d dirty", zh: "%d 处变更"},
		KeyToolbeltHideRichInput:                   {en: "Hide Rich Input", zh: "收起富文本输入"},
		KeyToolbeltOpenGitReview:                   {en: "Open Git Review", zh: "打开 Git 审查"},
		KeyToolbeltToggleMultilineRichInputCtrl:    {en: "Toggle multiline Rich Input (Ctrl+G)", zh: "切换多行富文本输入 (Ctrl+G)"},
		KeyApprovalsCostSummary:                    {en: "Spent $%.2f  +  Est. $%.2f", zh: "已花费 $%.2f  +  预估 $%.2f"},
		KeyApprovalsInvalidActionScope: {
			en: "Grant invalidated: action outside approved grant scope",
			zh: "授权已失效：操作超出了已批准的授权范围",
		},
		KeyApprovalsInvalidBudget: {
			en: "Grant invalidated: cost budget threshold exceeded",
			zh: "授权已失效：超出了费用预算阈值",
		},
		KeyApprovalsInvalidExpired: {
			en: "Grant invalidated: approval grant expired",
			zh: "授权已失效：审批授权已过期",
		},
		KeyApprovalsInvalidOther: {en: "Grant invalidated: %s", zh: "授权已失效：%s"},
		KeyApprovalsInvalidPathEscape: {
			en: "Grant invalidated: target path escaped approved worktree root",
			zh: "授权已失效：目标路径超出了已批准的工作树根目录",
		},
		KeyApprovalsInvalidPlanEscalated: {
			en: "Grant invalidated: plan change added a higher-risk step",
			zh: "授权已失效：计划变更引入了更高风险步骤",
		},
		KeyApprovalsInvalidRevoked: {
			en: "Grant invalidated: previously revoked by operator",
			zh: "授权已失效：此前已被操作员撤销",
		},
		KeyApprovalsInvalidRunMismatch: {
			en: "Grant invalidated: run identifier mismatch",
			zh: "授权已失效：运行标识不匹配",
		},
		KeyApprovalsInvalidSingleUse: {
			en: "Grant invalidated: single-use approval already consumed",
			zh: "授权已失效：单次审批授权已被消耗",
		},
		KeyApprovalsRiskL0:      {en: "L0 Read-Only", zh: "L0 只读"},
		KeyApprovalsRiskL1:      {en: "L1 Worktree", zh: "L1 工作树"},
		KeyApprovalsRiskL2:      {en: "L2 External", zh: "L2 外部影响"},
		KeyApprovalsRiskL3:      {en: "L3 High Risk", zh: "L3 高风险"},
		KeyApprovalsRiskUnknown: {en: "L3 Unknown", zh: "L3 未知风险"},
		KeyDeclarativeCrashedReason: {
			en: "Plugin process crashed; showing last known valid snapshot",
			zh: "插件进程已崩溃；正在显示最后一次已知的有效快照",
		},
		KeyDeclarativeDegradedReason: {
			en: "Plugin view degraded; showing last known valid snapshot",
			zh: "插件视图已降级；正在显示最后一次已知的有效快照",
		},
		KeyDeclarativeTimedOutReason: {
			en: "Plugin view timed out; showing last known valid snapshot",
			zh: "插件视图已超时；正在显示最后一次已知的有效快照",
		},
		KeyPreviewErrBinaryFile:         {en: "Binary file cannot be previewed as text", zh: "二进制文件无法以文本预览"},
		KeyPreviewErrCorruptImage:       {en: "Corrupt or unsupported image", zh: "图片已损坏或格式不受支持"},
		KeyPreviewErrImageDimensions:    {en: "Image dimensions exceed preview limit", zh: "图片尺寸超出预览上限"},
		KeyPreviewErrImageMemory:        {en: "Image decoded memory exceeds budget", zh: "图片解码内存超出预算"},
		KeyPreviewErrImageTooLarge:      {en: "Image file exceeds size limit", zh: "图片文件超出大小上限"},
		KeyPreviewErrReadFailed:         {en: "Failed to open preview", zh: "打开预览失败"},
		KeyPreviewMetaShowing:           {en: "Showing %s of %s", zh: "显示 %s / 共 %s"},
		KeyToolbeltClean:                {en: "Clean", zh: "干净"},
		KeyToolbeltDetached:             {en: "detached", zh: "游离 HEAD"},
		KeyDeclarativePreview:           {en: "Preview", zh: "预览"},
		KeyDeclarativeSource:            {en: "Source", zh: "源码"},
		KeyDeclarativeZoomLightbox:      {en: "Zoom view", zh: "放大查看"},
		KeyDeclarativeCopySource:        {en: "Copy source", zh: "复制源码"},
		KeyDeclarativeSvgTitle:          {en: "SVG", zh: "SVG"},
		KeyDeclarativeSvgStreaming:      {en: "Streaming SVG", zh: "正在流式生成 SVG"},
		KeyDeclarativeSvgParseError:     {en: "Invalid SVG", zh: "无效的 SVG"},
		KeyDeclarativeSvgUnsupported:    {en: "Some SVG features were stripped or unsupported", zh: "部分 SVG 特性已过滤或暂不支持"},
		KeyDeclarativeDirectionTB:       {en: "Top-Down", zh: "从上到下"},
		KeyDeclarativeDirectionLR:       {en: "Left-Right", zh: "从左到右"},
		KeyDeclarativeDiagramNodesEdges: {en: "%d nodes · %d edges", zh: "%d 节点 · %d 连线"},
		KeyDeclarativeToggleSeries:      {en: "Toggle series", zh: "显隐序列"},
		KeyBotsHomeWidgetsTitle:         {en: "Widgets", zh: "小组件"},
		KeyBotsHomeWidgetEmpty:          {en: "No pinned widgets yet.", zh: "暂无置顶小组件。"},
		KeyBoardTitle:                   {en: "Board", zh: "展板"},
		KeyBoardToggle:                  {en: "Toggle Board", zh: "切换展板栏"},
		KeyBoardEmptyTitle:              {en: "No pinned boards", zh: "暂无固定展板"},
		KeyBoardEmptyDesc: {
			en: "Pin a live Canvas or pick a Warehouse template to monitor across all tabs.",
			zh: "将画布固定到这里，或从仓库创建模板，跨标签页长期实时查看。",
		},
		KeyBoardEditInCanvas:          {en: "Edit in Canvas", zh: "在画布中编辑"},
		KeyBoardUnpin:                 {en: "Unpin", zh: "取消固定"},
		KeyBoardBackToGallery:         {en: "Back to gallery", zh: "返回展板"},
		KeyBoardInteractiveView:       {en: "Interactive view", zh: "交互式视图"},
		KeyBoardFeedRunning:           {en: "Running", zh: "运行中"},
		KeyBoardFeedIdle:              {en: "Idle", zh: "已休眠"},
		KeyBoardFeedWSLStopped:        {en: "WSL stopped", zh: "WSL 未启动"},
		KeyBoardFeedError:             {en: "Error", zh: "异常"},
		KeyBoardFeedStart:             {en: "Start feed", zh: "启动数据源"},
		KeyBoardFeedStop:              {en: "Stop feed", zh: "停止数据源"},
		KeyBoardRemoteSync:            {en: "Sync to Remote Channel", zh: "同步到远程通道"},
		KeyBoardRemoteSyncStop:        {en: "Stop Remote Sync", zh: "停止远程同步"},
		KeyBoardRemoteSynced:          {en: "Synced", zh: "已同步"},
		KeyBoardRemoteSyncDialogTitle: {en: "Sync Board to Remote Channel", zh: "将展板同步到远程通道"},
		KeyBoardRemoteSyncChannel:     {en: "Channel", zh: "远程通道"},
		KeyBoardRemoteSyncThread:      {en: "Target thread ID", zh: "目标会话 ID"},
		KeyBoardRemoteSyncThreadPlaceholder: {
			en: "Leave blank for default bound thread, or enter thread ID",
			zh: "留空使用默认绑定会话，或输入目标会话 ID",
		},
		KeyBoardRemoteSyncStart:      {en: "Start sync", zh: "开始同步"},
		KeyBoardRemoteSyncActiveList: {en: "Active remote syncs", zh: "当前远程同步"},
		KeyWarehouseTitle:            {en: "Warehouse", zh: "模板仓库"},
		KeyWarehouseSearch:           {en: "Search templates...", zh: "搜索模板..."},
		KeyWarehouseOpenCanvas:       {en: "Open in Canvas", zh: "打开到画布"},
		KeyWarehousePinBoard:         {en: "Pin to Board", zh: "固定到展板"},
		KeyWarehouseSaveTitle:        {en: "Save to Warehouse", zh: "保存到模板仓库"},
		KeyWarehouseFieldID:          {en: "Template ID", zh: "模板 ID"},
		KeyWarehouseFieldName:        {en: "Name", zh: "名称"},
		KeyWarehouseFieldDesc:        {en: "Description", zh: "简短描述"},
		KeyWarehouseFieldTags:        {en: "Tags (comma-separated)", zh: "标签（逗号分隔）"},
		KeyWarehouseBuiltin:          {en: "Built-in", zh: "内置"},
		KeyWarehouseCustom:           {en: "Custom", zh: "自定义"},
		KeyWarehouseDelete:           {en: "Delete", zh: "删除"},
		KeyWarehouseEmpty:            {en: "No matching templates", zh: "未找到匹配模板"},
	})
}
