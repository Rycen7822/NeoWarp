package i18n

const (
	KeyKitCloseEsc             Key = "kit.close_esc"
	KeyKitClosePanel           Key = "kit.close_panel"
	KeyKitCloseSidebar         Key = "kit.close_sidebar"
	KeyKitClosePreview         Key = "kit.close_preview"
	KeyKitCloseGitReview       Key = "kit.close_git_review"
	KeyKitCloseApprovals       Key = "kit.close_approvals"
	KeyKitCloseVibeResearch    Key = "kit.close_vibe_research"
	KeyKitCloseView            Key = "kit.close_view"
	KeyKitCloseAddProjectDlg   Key = "kit.close_add_project_dialog"
	KeyKitCloseNewWorkspaceDlg Key = "kit.close_new_workspace_dialog"
	KeyKitCloseSSHHostsDlg     Key = "kit.close_ssh_hosts_dialog"
	KeyKitCloseNewBotWizard    Key = "kit.close_new_bot_wizard"
	KeyKitClosePaneS           Key = "kit.close_pane_s"
	KeyKitCommandSingular      Key = "kit.command_singular"
	KeyKitCommandsPlural       Key = "kit.commands_plural"
	KeyKitFilter               Key = "kit.filter"
	KeyKitFindInvalid          Key = "kit.find_invalid"
	KeyKitN0Commands           Key = "kit.0_commands"
	KeyKitNavigate             Key = "kit.navigate"
	KeyKitNoMatchingOptions    Key = "kit.no_matching_options"
	KeyKitSelect               Key = "kit.select"
	KeyKitStatusActive         Key = "kit.status_active"
	KeyKitStatusPillProgress   Key = "kit.status_pill_progress"
	KeyKitStatusProgressLabel  Key = "kit.status_progress_label"
	KeyKitToastDismiss         Key = "kit.toast_dismiss"
	KeyKitToastError           Key = "kit.toast_error"
	KeyKitToastInfo            Key = "kit.toast_info"
	KeyKitToastJumpToTab       Key = "kit.toast_jump_to_tab"
	KeyKitToastSuccess         Key = "kit.toast_success"
	KeyKitToastWarning         Key = "kit.toast_warning"
)

func init() {
	registerDomain(map[Key]msg{
		KeyKitCloseEsc:             {en: "Close (Esc)", zh: "关闭 (Esc)"},
		KeyKitClosePanel:           {en: "Close panel", zh: "关闭面板"},
		KeyKitCloseSidebar:         {en: "Close sidebar", zh: "关闭侧边栏"},
		KeyKitClosePreview:         {en: "Close preview", zh: "关闭预览"},
		KeyKitCloseGitReview:       {en: "Close Git Review", zh: "关闭 Git 审查"},
		KeyKitCloseApprovals:       {en: "Close Approvals", zh: "关闭审批面板"},
		KeyKitCloseVibeResearch:    {en: "Close Vibe Research", zh: "关闭科研实验台"},
		KeyKitCloseView:            {en: "Close view", zh: "关闭视图"},
		KeyKitCloseAddProjectDlg:   {en: "Close add project dialog", zh: "关闭添加项目弹窗"},
		KeyKitCloseNewWorkspaceDlg: {en: "Close new workspace dialog", zh: "关闭新建工作区弹窗"},
		KeyKitCloseSSHHostsDlg:     {en: "Close SSH hosts dialog", zh: "关闭 SSH 主机弹窗"},
		KeyKitCloseNewBotWizard:    {en: "Close new bot wizard", zh: "关闭新建 Bot 向导"},
		KeyKitClosePaneS:           {en: "Close pane %s", zh: "关闭分屏 %s"},
		KeyKitCommandSingular:      {en: "1 command", zh: "1 条命令"},
		KeyKitCommandsPlural:       {en: "%d commands", zh: "%d 条命令"},
		KeyKitFilter:               {en: "Filter...", zh: "筛选..."},
		KeyKitFindInvalid:          {en: "Invalid", zh: "无效"},
		KeyKitN0Commands:           {en: "0 commands", zh: "0 条命令"},
		KeyKitNavigate:             {en: "Navigate", zh: "选择"},
		KeyKitNoMatchingOptions:    {en: "No matching options", zh: "无匹配选项"},
		KeyKitSelect:               {en: "Select...", zh: "请选择..."},
		KeyKitStatusActive:         {en: "Active", zh: "进行中"},
		KeyKitStatusPillProgress:   {en: "%d%%", zh: "%d%%"},
		KeyKitStatusProgressLabel:  {en: "%s · %d%%", zh: "%s · %d%%"},
		KeyKitToastDismiss:         {en: "Dismiss notification", zh: "关闭通知"},
		KeyKitToastError:           {en: "Error", zh: "错误"},
		KeyKitToastInfo:            {en: "Info", zh: "提示"},
		KeyKitToastJumpToTab:       {en: "Open tab", zh: "跳转标签"},
		KeyKitToastSuccess:         {en: "Success", zh: "成功"},
		KeyKitToastWarning:         {en: "Warning", zh: "警告"},
	})
}
