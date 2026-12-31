package i18n

const (
	KeyWorkspaceBin              Key = "workspace.bin"
	KeyWorkspaceBranch           Key = "workspace.branch"
	KeyWorkspaceClearTerminal    Key = "workspace.clear_terminal"
	KeyWorkspaceClosePane        Key = "workspace.close_pane"
	KeyWorkspaceCompletionHint   Key = "workspace.completion_hint"
	KeyWorkspaceCondaDeactivate  Key = "workspace.conda_deactivate"
	KeyWorkspaceCondaEmpty       Key = "workspace.conda_empty"
	KeyWorkspaceCondaEnv         Key = "workspace.conda_env"
	KeyWorkspaceCondaTitle       Key = "workspace.conda_title"
	KeyWorkspaceCopyWorkingDir   Key = "workspace.copy_working_dir"
	KeyWorkspaceDir              Key = "workspace.dir"
	KeyWorkspaceGitBranchTip     Key = "workspace.git_branch_tip"
	KeyWorkspaceGitDiffTip       Key = "workspace.git_diff_tip"
	KeyWorkspaceNodeEmpty        Key = "workspace.node_empty"
	KeyWorkspaceNodeHeader       Key = "workspace.node_header"
	KeyWorkspaceRecent           Key = "workspace.recent"
	KeyWorkspaceRemote           Key = "workspace.remote"
	KeyWorkspaceScanningEnvs     Key = "workspace.scanning_envs"
	KeyWorkspaceSplitDown        Key = "workspace.split_down"
	KeyWorkspaceSplitRight       Key = "workspace.split_right"
	KeyWorkspaceSshHost          Key = "workspace.ssh_host"
	KeyWorkspaceSwitchCondaTip   Key = "workspace.switch_conda_tip"
	KeyWorkspaceSwitchNodeNpmTip Key = "workspace.switch_node_npm_tip"
)

func init() {
	registerDomain(map[Key]msg{
		KeyWorkspaceBin:              {en: "bin", zh: "命令"},
		KeyWorkspaceBranch:           {en: "branch", zh: "分支"},
		KeyWorkspaceClearTerminal:    {en: "Clear Terminal", zh: "清空终端"},
		KeyWorkspaceClosePane:        {en: "Close Pane", zh: "关闭窗格"},
		KeyWorkspaceCompletionHint:   {en: "↑↓ Navigate · Tab/Enter Accept · Esc Dismiss", zh: "↑↓ 选择 · Tab/Enter 补全 · Esc 关闭"},
		KeyWorkspaceCondaDeactivate:  {en: "Deactivate environment", zh: "退出当前环境 (conda deactivate)"},
		KeyWorkspaceCondaEmpty:       {en: "No Conda environments found", zh: "未检测到可用的 Conda 环境"},
		KeyWorkspaceCondaEnv:         {en: "conda env", zh: "Conda 环境"},
		KeyWorkspaceCondaTitle:       {en: "Conda Environment", zh: "Conda 环境"},
		KeyWorkspaceCopyWorkingDir:   {en: "Copy Working Directory", zh: "复制工作目录"},
		KeyWorkspaceDir:              {en: "dir", zh: "目录"},
		KeyWorkspaceGitBranchTip:     {en: "Git branch: %s", zh: "Git 分支：%s"},
		KeyWorkspaceGitDiffTip:       {en: "%d files changed (+%d -%d)", zh: "变更 %d 个文件 (+%d -%d)"},
		KeyWorkspaceNodeEmpty:        {en: "No Node versions found (nvm / fnm / volta)", zh: "未检测到已安装的 Node 版本 (nvm / fnm / volta)"},
		KeyWorkspaceNodeHeader:       {en: "Node / npm (%s)", zh: "Node / npm 环境 (%s)"},
		KeyWorkspaceRecent:           {en: "recent", zh: "最近"},
		KeyWorkspaceRemote:           {en: "remote", zh: "远程分支"},
		KeyWorkspaceScanningEnvs:     {en: "Scanning environments...", zh: "正在扫描环境..."},
		KeyWorkspaceSplitDown:        {en: "Split Top / Bottom", zh: "上下分屏"},
		KeyWorkspaceSplitRight:       {en: "Split Left / Right", zh: "左右分屏"},
		KeyWorkspaceSshHost:          {en: "ssh host", zh: "SSH 主机"},
		KeyWorkspaceSwitchCondaTip:   {en: "Switch Conda environment", zh: "点击切换 Conda 环境"},
		KeyWorkspaceSwitchNodeNpmTip: {en: "Switch Node / npm environment", zh: "点击切换 Node / npm 环境"},
	})
}
