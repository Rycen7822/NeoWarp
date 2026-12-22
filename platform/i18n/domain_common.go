package i18n

const (
	KeyCommonAcceptEdits        Key = "common.accept_edits"
	KeyCommonAdd                Key = "common.add"
	KeyCommonAgent              Key = "common.agent"
	KeyCommonAllCaughtUp        Key = "common.all_caught_up"
	KeyCommonApprove            Key = "common.approve"
	KeyCommonAsk                Key = "common.ask"
	KeyCommonAuto               Key = "common.auto"
	KeyCommonBranch             Key = "common.branch"
	KeyCommonContinueInTerminal Key = "common.continue_in_terminal"
	KeyCommonDRunning           Key = "common.d_running"
	KeyCommonDefault            Key = "common.default"
	KeyCommonDeny               Key = "common.deny"
	KeyCommonDirectoryPath      Key = "common.directory_path"
	KeyCommonDismiss2           Key = "common.dismiss_2"
	KeyCommonDone               Key = "common.done"
	KeyCommonDone2              Key = "common.done_2"
	KeyCommonEdit               Key = "common.edit"
	KeyCommonFailed             Key = "common.failed"
	KeyCommonFullAccess         Key = "common.full_access"
	KeyCommonHigh               Key = "common.high"
	KeyCommonIdle               Key = "common.idle"
	KeyCommonLow                Key = "common.low"
	KeyCommonMax                Key = "common.max"
	KeyCommonMedium             Key = "common.medium"
	KeyCommonNeedsYou           Key = "common.needs_you"
	KeyCommonNewWorkspace       Key = "common.new_workspace"
	KeyCommonOpenFile           Key = "common.open_file"
	KeyCommonQuestion           Key = "common.question"
	KeyCommonRemove             Key = "common.remove"
	KeyCommonShowDMore          Key = "common.show_d_more"
	KeyCommonShowLess           Key = "common.show_less"
	KeyCommonXhigh              Key = "common.xhigh"
)

func init() {
	registerDomain(map[Key]msg{
		KeyCommonAcceptEdits:        {en: "Accept edits", zh: "自动接受编辑"},
		KeyCommonAdd:                {en: "Add", zh: "添加"},
		KeyCommonAgent:              {en: "Agent", zh: "智能体"},
		KeyCommonAllCaughtUp:        {en: "All caught up", zh: "全部处理完毕"},
		KeyCommonApprove:            {en: "Approve", zh: "批准"},
		KeyCommonAsk:                {en: "Ask", zh: "询问"},
		KeyCommonAuto:               {en: "Auto", zh: "自动"},
		KeyCommonBranch:             {en: "Branch", zh: "分支"},
		KeyCommonContinueInTerminal: {en: "Continue in terminal", zh: "在终端中继续"},
		KeyCommonDRunning:           {en: "%d running", zh: "%d 运行中"},
		KeyCommonDefault:            {en: "Default", zh: "默认"},
		KeyCommonDeny:               {en: "Deny", zh: "拒绝"},
		KeyCommonDirectoryPath:      {en: "Directory path", zh: "目录路径"},
		KeyCommonDismiss2:           {en: "Dismiss", zh: "关闭"},
		KeyCommonDone:               {en: "Done", zh: "完成"},
		KeyCommonDone2:              {en: "Done", zh: "已完成"},
		KeyCommonEdit:               {en: "Edit", zh: "编辑"},
		KeyCommonFailed:             {en: "Failed", zh: "失败"},
		KeyCommonFullAccess:         {en: "Full access", zh: "完全权限"},
		KeyCommonHigh:               {en: "High", zh: "高"},
		KeyCommonIdle:               {en: "Idle", zh: "空闲"},
		KeyCommonLow:                {en: "Low", zh: "低"},
		KeyCommonMax:                {en: "Max", zh: "最高"},
		KeyCommonMedium:             {en: "Medium", zh: "中"},
		KeyCommonNeedsYou:           {en: "Needs you", zh: "待处理"},
		KeyCommonNewWorkspace:       {en: "New Workspace", zh: "新建工作区"},
		KeyCommonOpenFile:           {en: "Open file", zh: "打开文件"},
		KeyCommonQuestion:           {en: "Question", zh: "提问"},
		KeyCommonRemove:             {en: "Remove", zh: "移除"},
		KeyCommonShowDMore:          {en: "Show %d more", zh: "展开其余 %d 项"},
		KeyCommonShowLess:           {en: "Show less", zh: "收起"},
		KeyCommonXhigh:              {en: "XHigh", zh: "超高"},
	})
}
