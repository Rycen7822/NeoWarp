package icons

import "fmt"

const (
	NeoWarp             = "neowarp"
	Terminal            = "terminal"
	File                = "file"
	FileCode            = "file-code"
	Folder              = "folder"
	FolderOpen          = "folder-open"
	Git                 = "git"
	GitDiff             = "git-diff"
	GitCommit           = "git-commit"
	Split               = "split"
	SplitVertical       = "split-vertical"
	Sidebar             = "sidebar"
	Close               = "close"
	Plus                = "plus"
	Search              = "search"
	Settings            = "settings"
	Project             = "project"
	Agent               = "agent"
	SubagentSpawn       = "subagent-spawn"
	SubagentKill        = "subagent-kill"
	SwarmView           = "swarm-view"
	ChevronRight        = "chevron-right"
	ChevronDown         = "chevron-down"
	ChevronLeft         = "chevron-left"
	ChevronUp           = "chevron-up"
	Play                = "play"
	Stop                = "stop"
	Copy                = "copy"
	ExternalLink        = "external-link"
	Check               = "check"
	Warning             = "warning"
	Error               = "error"
	Refresh             = "refresh"
	FileCopy            = "file-copy"
	WordWrap            = "word-wrap"
	MoreVertical        = "more-vertical"
	CollapseAll         = "collapse-all"
	ExpandAll           = "expand-all"
	CodeFile            = "code-file"
	History             = "history"
	Swap                = "swap"
	Minus               = "minus"
	SidebarClose        = "sidebar-close"
	SidebarRight        = "sidebar-right"
	SidebarRightClose   = "sidebar-right-close"
	ProviderCodex       = "provider-codex"
	ProviderClaude      = "provider-claude"
	ProviderPi          = "provider-pi"
	ProviderHermes      = "provider-hermes"
	ProviderAntigravity = "provider-antigravity"
	Pin                 = "pin"
	ArrowUp             = "arrow-up"
	ArrowDown           = "arrow-down"
	ArrowRight          = "arrow-right"
	ArrowUpRight        = "arrow-up-right"
	Reply               = "reply"
	GitFork             = "git-fork"
	Brain               = "brain"
	Lightbulb           = "lightbulb"
	Download            = "download"
	ShieldQuestion      = "shield-question"
	ShieldCheck         = "shield-check"
	ShieldAlert         = "shield-alert"
	ListChecks          = "list-checks"
	TodoList            = "todo-list"
	StepMCP             = "step-mcp"
	StepEdit            = "step-edit"
	StepRead            = "step-read"
	Eye                 = "eye"
	Skill               = "skill"
	Zap                 = "zap"
	Globe               = "globe"
	FileEdit            = "file-edit"
	Info                = "info"
	AlertTriangle       = "alert-triangle"
	Paperclip           = "paperclip"
	MoreHorizontal      = "more-horizontal"
	Trash               = "trash"
	Pencil              = "pencil"
	Wrench              = "wrench"
	Image               = "image"
	Circle              = "circle"
	CheckCircle         = "check-circle"
	Inbox               = "inbox"
	StrokeWidthPX       = 1.5
	GridSizePX          = 16
	ViewBox             = "0 0 16 16"
	IconLicenseKind     = "MIT"
)

const svgOpenTag = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" ` +
	`viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" ` +
	`stroke-linecap="round" stroke-linejoin="round">`

func linearSVG(body string) string {
	return fmt.Sprintf("%s%s</svg>", svgOpenTag, body)
}

var canonicalSVGs = map[string]string{
	NeoWarp: linearSVG(
		`<rect x="1.75" y="1.75" width="12.5" height="12.5" rx="3"/>` +
			`<path d="M4.75 11V5L9 11V5"/>` +
			`<path d="M11 6.5L12.75 8L11 9.5"/>`,
	),

	Terminal: linearSVG(
		`<rect x="2" y="2.75" width="12" height="10.5" rx="2"/>` +
			`<path d="M4.75 6.25L7 8.25L4.75 10.25"/>` +
			`<line x1="8.5" y1="10.25" x2="11.25" y2="10.25"/>`,
	),

	File: linearSVG(
		`<path d="M3.5 2H9.25L12.5 5.25V14H3.5V2Z"/>` +
			`<path d="M9.25 2V5.25H12.5"/>`,
	),

	FileCode: linearSVG(
		`<path d="M3.5 2H9.25L12.5 5.25V14H3.5V2Z"/>` +
			`<path d="M9.25 2V5.25H12.5"/>` +
			`<path d="M6.75 8.5L5.25 10L6.75 11.5"/>` +
			`<path d="M9.25 8.5L10.75 10L9.25 11.5"/>`,
	),

	Folder: linearSVG(
		`<path d="M2 4.25C2 3.42 2.67 2.75 3.5 2.75H6.25L7.75 4.5H12.5` +
			`C13.33 4.5 14 5.17 14 6V12C14 12.83 13.33 13.5 12.5 13.5` +
			`H3.5C2.67 13.5 2 12.83 2 12V4.25Z"/>`,
	),

	FolderOpen: linearSVG(
		`<path d="M2 12.5V4.25C2 3.42 2.67 2.75 3.5 2.75H6.25L7.5 4.5` +
			`H12C12.83 4.5 13.5 5.17 13.5 6V7"/>` +
			`<path d="M2 12.5L3.6 7.5H14.25L12.65 12.5C12.45 13.1 11.9 13.5` +
			` 11.25 13.5H3C2.45 13.5 2 13.05 2 12.5Z"/>`,
	),

	Git: linearSVG(
		`<circle cx="4.5" cy="3.75" r="1.75"/>` +
			`<circle cx="4.5" cy="12.25" r="1.75"/>` +
			`<circle cx="11.5" cy="5.75" r="1.75"/>` +
			`<path d="M4.5 5.5V10.5"/>` +
			`<path d="M11.5 7.5C11.5 9.5 9.5 10.5 6.25 10.5H4.5"/>`,
	),

	GitDiff: linearSVG(
		`<path d="M8 2.75V9.75"/>` +
			`<path d="M4 6.25H12"/>` +
			`<path d="M4 13H12"/>`,
	),

	GitCommit: linearSVG(
		`<circle cx="8" cy="8" r="2.5"/>` +
			`<line x1="2" y1="8" x2="5.5" y2="8"/>` +
			`<line x1="10.5" y1="8" x2="14" y2="8"/>`,
	),

	Split: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<line x1="8" y1="2.5" x2="8" y2="13.5"/>`,
	),

	SplitVertical: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<line x1="2" y1="8" x2="14" y2="8"/>`,
	),

	Sidebar: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<line x1="6" y1="2.5" x2="6" y2="13.5"/>`,
	),

	SidebarClose: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<path d="M3.75 2.5H6V13.5H3.75A1.75 1.75 0 0 1 2 11.75V4.25A1.75 1.75 0 0 1 3.75 2.5Z" fill="currentColor" stroke="none"/>` +
			`<line x1="6" y1="2.5" x2="6" y2="13.5"/>`,
	),

	SidebarRight: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<line x1="10" y1="2.5" x2="10" y2="13.5"/>`,
	),

	SidebarRightClose: linearSVG(
		`<rect x="2" y="2.5" width="12" height="11" rx="1.75"/>` +
			`<path d="M10 2.5H12.25A1.75 1.75 0 0 1 14 4.25V11.75A1.75 1.75 0 0 1 12.25 13.5H10V2.5Z" fill="currentColor" stroke="none"/>` +
			`<line x1="10" y1="2.5" x2="10" y2="13.5"/>`,
	),

	Close: linearSVG(
		`<path d="M3.5 3.5L12.5 12.5"/>` +
			`<path d="M12.5 3.5L3.5 12.5"/>`,
	),

	Plus: linearSVG(
		`<path d="M8 3V13"/>` +
			`<path d="M3 8H13"/>`,
	),

	Search: linearSVG(
		`<circle cx="7" cy="7" r="4.25"/>` +
			`<path d="M10.25 10.25L13.75 13.75"/>`,
	),

	Settings: linearSVG(
		`<circle cx="8" cy="8" r="3.25"/>` +
			`<path d="M8 2V4.5M8 11.5V14M2 8H4.5M11.5 8H14"/>` +
			`<path d="M3.75 3.75L5.5 5.5M10.5 10.5L12.25 12.25"/>` +
			`<path d="M12.25 3.75L10.5 5.5M5.5 10.5L3.75 12.25"/>`,
	),

	Project: linearSVG(
		`<rect x="2.25" y="2.25" width="4.5" height="4.5" rx="1"/>` +
			`<rect x="9.25" y="2.25" width="4.5" height="4.5" rx="1"/>` +
			`<rect x="2.25" y="9.25" width="4.5" height="4.5" rx="1"/>` +
			`<rect x="9.25" y="9.25" width="4.5" height="4.5" rx="1"/>`,
	),

	Agent: linearSVG(
		`<rect x="2.5" y="5.5" width="11" height="8.25" rx="2.25"/>` +
			`<path d="M8 3.25V5.5"/>` +
			`<circle cx="8" cy="2.5" r="0.75"/>` +
			`<line x1="6" y1="9.1" x2="6" y2="10.1"/>` +
			`<line x1="10" y1="9.1" x2="10" y2="10.1"/>`,
	),

	SubagentSpawn: linearSVG(
		`<path d="M3 2.5H6L7 3.5V6.5L6 7.5H3L2 6.5V3.5Z" stroke-width="0.725" stroke-opacity="0.68"/>` +
			`<path d="M11.5 8.75L13.75 11L11.5 13.25L9.25 11Z" stroke-width="0.725"/>` +
			`<path d="M4.5 7.5V11H8.75M7.75 10L8.75 11L7.75 12" stroke-width="0.5125" stroke-opacity="0.82"/>` +
			`<circle cx="4.5" cy="5" r="0.7" fill="currentColor" fill-opacity="0.72" stroke="none"/>` +
			`<path d="M11.5 10.3L12.2 11L11.5 11.7L10.8 11Z" fill="currentColor" stroke="none"/>` +
			`<path d="M8.75 9.25V8.25H9.75M13.25 8.25H14.25V9.25M14.25 12.75V13.75H13.25M9.75 13.75H8.75V12.75" ` +
			`stroke-width="0.3" stroke-opacity="0.42"/>` +
			`<line x1="4.5" y1="9" x2="5.25" y2="9" stroke-width="0.3" stroke-opacity="0.42"/>` +
			`<line x1="6.25" y1="10.25" x2="6.25" y2="11" stroke-width="0.3" stroke-opacity="0.42"/>`,
	),

	SubagentKill: linearSVG(
		`<path d="M3 2.5H6L6.75 3.25V6.25L6 7H3L2.25 6.25V3.25Z" stroke-width="0.675"/>` +
			`<line x1="5.625" y1="11.875" x2="7.375" y2="9.625" stroke-width="0.675"/>` +
			`<path d="M10.625 10.125L12.375 11.875M12.375 10.125L10.625 11.875" stroke-width="0.675"/>` +
			`<path d="M4.5 7V10.75H5.5M7.5 10.75H9" stroke-width="0.4875" stroke-opacity="0.48"/>` +
			`<path d="M10 8.75L11.05 8.75M11.85 8.75L12.9 8.75M13.495 9.245L13.75 9.5L13.75 10.189` +
			`M13.75 10.989L13.75 12.039M13.51 12.74L13 13.25L12.671 13.25M11.871 13.25L10.821 13.25` +
			`M10.021 13.25L10 13.25L9.273 12.523M9.25 11.732L9.25 10.682M9.25 9.882L9.25 9.5L9.722 9.028" ` +
			`stroke-width="0.4875" stroke-opacity="0.48"/>` +
			`<circle cx="4.5" cy="4.75" r="0.65" fill="currentColor" stroke="none"/>` +
			`<path d="M1.75 3H2.375M3 1.75V2.375M6.25 1.75V2.375M7.125 3H7.75" stroke-width="0.3125" stroke-opacity="0.45"/>`,
	),

	SwarmView: linearSVG(
		`<path d="M8 6.25L9.515 7.125V8.875L8 9.75L6.485 8.875V7.125Z` +
			`M8 2.5L8.865 3V4L8 4.5L7.135 4V3Z` +
			`M11.8975 4.75L12.7625 5.25V6.25L11.8975 6.75L11.03 6.25V5.25Z` +
			`M11.8975 9.25L12.7625 9.75V10.75L11.8975 11.25L11.03 10.75V9.75Z` +
			`M8 11.5L8.865 12V13L8 13.5L7.135 13V12Z` +
			`M4.1025 9.25L4.97 9.75V10.75L4.1025 11.25L3.2375 10.75V9.75Z` +
			`M4.1025 4.75L4.97 5.25V6.25L4.1025 6.75L3.2375 6.25V5.25Z" stroke-width="0.6875"/>` +
			`<path d="M8 6.25V4.5M9.515 7.125L11.03 6.25M9.515 8.875L11.03 9.75` +
			`M8 9.75V11.5M6.485 8.875L4.97 9.75M6.485 7.125L4.97 6.25` +
			`M8.865 4L11.03 5.25M11.8975 6.75V9.25M11.03 10.75L8.865 12` +
			`M7.135 12L4.97 10.75M4.1025 9.25V6.75M4.97 5.25L7.135 4" ` +
			`stroke-width="0.4625" stroke-opacity="0.58"/>` +
			`<circle cx="8" cy="8" r="0.6" fill="currentColor" stroke="none"/>` +
			`<circle cx="8" cy="8" r="6.625" stroke-width="0.3" stroke-opacity="0.32"/>`,
	),

	ChevronRight: linearSVG(`<path d="M5 3L11 8L5 13"/>`),
	ChevronDown:  linearSVG(`<path d="M3 5L8 11L13 5"/>`),
	ChevronLeft:  linearSVG(`<path d="M11 3L5 8L11 13"/>`),
	ChevronUp:    linearSVG(`<path d="M3 11L8 5L13 11"/>`),

	Play: linearSVG(`<path d="M4.5 3.25L12.75 8L4.5 12.75V3.25Z"/>`),

	Stop: linearSVG(`<rect x="3.5" y="3.5" width="9" height="9" rx="1.5"/>`),

	Copy: linearSVG(
		`<rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/>` +
			`<path d="M10.5 5.5V3.75C10.5 2.92 9.83 2.25 9 2.25H3.75` +
			`C2.92 2.25 2.25 2.92 2.25 3.75V9C2.25 9.83 2.92 10.5` +
			` 3.75 10.5H5.5"/>`,
	),

	ExternalLink: linearSVG(
		`<path d="M9.5 2.5H13.5V6.5"/>` +
			`<path d="M7.5 8.5L13.5 2.5"/>` +
			`<path d="M12 9.5V12.25C12 12.94 11.44 13.5 10.75 13.5H3.75` +
			`C3.06 13.5 2.5 12.94 2.5 12.25V5.25C2.5 4.56 3.06 4 3.75 4H6.5"/>`,
	),

	Check: linearSVG(`<path d="M3 8.5L6.5 12L13 4.5"/>`),

	Warning: linearSVG(
		`<path d="M8 2.6L14 13.35H2L8 2.6Z"/>` +
			`<line x1="8" y1="6.85" x2="8" y2="9.6"/>` +
			`<line x1="8" y1="11.6" x2="8" y2="11.7"/>`,
	),

	Error: linearSVG(
		`<circle cx="8" cy="8" r="5.75"/>` +
			`<path d="M6 6L10 10"/>` +
			`<path d="M10 6L6 10"/>`,
	),

	Refresh: linearSVG(
		`<path d="M13 8A5 5 0 1 1 11.4 4.35"/>` +
			`<path d="M13 2.5V5.5H10"/>`,
	),

	FileCopy: linearSVG(
		`<rect x="5.5" y="4.5" width="7.5" height="9.25" rx="1.5"/>` +
			`<path d="M10.5 4.5V3.5C10.5 2.81 9.94 2.25 9.25 2.25H4.25` +
			`C3.56 2.25 3 2.81 3 3.5V10.25C3 10.94 3.56 11.5 4.25 11.5H5.5"/>`,
	),

	WordWrap: linearSVG(
		`<path d="M2.5 3H13.5"/>` +
			`<path d="M2.5 6.75H11C12.38 6.75 13.5 7.87 13.5 9.25C13.5 10.63 12.38 11.75 11 11.75H8.5"/>` +
			`<path d="M10 10L8.25 11.75L10 13.25"/>` +
			`<path d="M2.5 11H5.5"/>`,
	),

	MoreVertical: linearSVG(
		`<circle cx="8" cy="3.25" r="1.15" fill="currentColor" stroke="none"/>` +
			`<circle cx="8" cy="8" r="1.15" fill="currentColor" stroke="none"/>` +
			`<circle cx="8" cy="12.75" r="1.15" fill="currentColor" stroke="none"/>`,
	),

	CollapseAll: linearSVG(
		`<path d="M5 2.5L8 5.5L11 2.5"/>` +
			`<path d="M3 8H13"/>` +
			`<path d="M5 13.5L8 10.5L11 13.5"/>`,
	),

	ExpandAll: linearSVG(
		`<path d="M4.25 6L8 2.5L11.75 6"/>` +
			`<path d="M4.25 10L8 13.5L11.75 10"/>`,
	),

	CodeFile: linearSVG(
		`<path d="M5.25 5L2.25 8L5.25 11"/>` +
			`<path d="M10.75 5L13.75 8L10.75 11"/>` +
			`<path d="M9 3.75L7 12.25"/>`,
	),

	History: linearSVG(
		`<path d="M3 8A5 5 0 1 0 4.5 4.45"/>` +
			`<path d="M2.75 2.75V5.5H5.5"/>` +
			`<path d="M8 5.25V8.25L10.25 9.5"/>`,
	),

	Swap: linearSVG(
		`<path d="M3 5.5H13"/>` +
			`<path d="M10.5 3.25L13 5.5L10.5 7.75"/>` +
			`<path d="M13 10.5H3"/>` +
			`<path d="M5.5 8.25L3 10.5L5.5 12.75"/>`,
	),

	Minus: linearSVG(`<path d="M3 8H13"/>`),

	ProviderCodex: linearSVG(
		`<path fill="currentColor" stroke="none" transform="translate(1 1) scale(0.583333)" d="` +
			`M22.282 9.821a5.985 5.985 0 0 0-.516-4.91a6.046 6.046 0 0 0-6.51-2.9` +
			`A6.065 6.065 0 0 0 4.981 4.18a5.985 5.985 0 0 0-3.998 2.9` +
			`a6.046 6.046 0 0 0 .743 7.097a5.98 5.98 0 0 0 .51 4.911` +
			`a6.051 6.051 0 0 0 6.515 2.9A5.985 5.985 0 0 0 13.26 24` +
			`a6.056 6.056 0 0 0 5.772-4.206a5.99 5.99 0 0 0 3.997-2.9` +
			`a6.056 6.056 0 0 0-.747-7.073` +
			`M13.26 22.43a4.476 4.476 0 0 1-2.876-1.04l.141-.081l4.779-2.758` +
			`a.795.795 0 0 0 .392-.681v-6.737l2.02 1.168a.071.071 0 0 1 .038.052` +
			`v5.583a4.504 4.504 0 0 1-4.494 4.494` +
			`M3.6 18.304a4.47 4.47 0 0 1-.535-3.014l.142.085l4.783 2.759` +
			`a.771.771 0 0 0 .78 0l5.843-3.369v2.332a.08.08 0 0 1-.033.062` +
			`L9.74 19.95a4.5 4.5 0 0 1-6.14-1.646` +
			`M2.34 7.896a4.485 4.485 0 0 1 2.366-1.973V11.6a.766.766 0 0 0 .388.677` +
			`l5.815 3.355l-2.02 1.168a.076.076 0 0 1-.071 0l-4.83-2.786` +
			`A4.504 4.504 0 0 1 2.34 7.872z` +
			`m16.597 3.855l-5.833-3.387L15.119 7.2a.076.076 0 0 1 .071 0l4.83 2.791` +
			`a4.494 4.494 0 0 1-.676 8.105v-5.678a.79.79 0 0 0-.407-.667` +
			`m2.01-3.023l-.141-.085l-4.774-2.782a.776.776 0 0 0-.785 0L9.409 9.23` +
			`V6.897a.066.066 0 0 1 .028-.061l4.83-2.787a4.5 4.5 0 0 1 6.68 4.66z` +
			`m-12.64 4.135l-2.02-1.164a.08.08 0 0 1-.038-.057V6.075` +
			`a4.5 4.5 0 0 1 7.375-3.453l-.142.08L8.704 5.46a.795.795 0 0 0-.393.681z` +
			`m1.097-2.365l2.602-1.5l2.607 1.5v2.999l-2.597 1.5l-2.607-1.5z"/>`,
	),

	ProviderClaude: linearSVG(
		`<path d="M8 2V14"/><path d="M2 8H14"/>` +
			`<path d="M3.75 3.75L12.25 12.25"/><path d="M12.25 3.75L3.75 12.25"/>`,
	),

	ProviderPi: linearSVG(
		`<path fill="currentColor" stroke="none" d="` +
			`M2 2H11.2308V8H8.1538V11H5.0769V14H2V2Z` +
			`M5.0769 5V8H8.1538V5H5.0769Z"/>` +
			`<path fill="currentColor" stroke="none" d="M11.2308 7.5385H14V14H11.2308V7.5385Z"/>`,
	),

	ProviderHermes: linearSVG(
		`<path d="M3 2.5V13.5"/><path d="M13 2.5V13.5"/>` +
			`<path d="M3 8H13"/><path d="M5.5 5.25L8 3L10.5 5.25"/>`,
	),

	ProviderAntigravity: linearSVG(
		`<path fill="currentColor" stroke="none" transform="translate(0 0.35)" d="` +
			`M8 1.71C6.7 1.71 5.72 2.88 5.35 3.9C4.65 5.86 4.09 7.7 3.65 9.44` +
			`C2.99 12.02 1.2 13.63 1.2 13.8C1.2 14.1 1.49 14.28 1.63 14.28` +
			`C2.58 14.28 3.97 12.76 4.51 11.8C5.56 9.89 6.4 8.44 8 8.44` +
			`C9.6 8.44 10.44 9.89 11.49 11.8C12.03 12.76 13.42 14.28 14.37 14.28` +
			`C14.51 14.28 14.8 14.1 14.8 13.8C14.8 13.63 13.01 12.02 12.35 9.44` +
			`C11.91 7.7 11.35 5.86 10.65 3.9C10.28 2.88 9.3 1.71 8 1.71Z"/>`,
	),

	Pin: linearSVG(
		`<path d="M6 2.5H10L9.25 6.5L11.75 8.5V10H4.25V8.5L6.75 6.5L6 2.5Z"/>` +
			`<path d="M8 10V14"/>`,
	),

	ArrowUp: linearSVG(
		`<line x1="8" y1="12.75" x2="8" y2="3.25"/>` +
			`<path d="M4.25 7L8 3.25L11.75 7"/>`,
	),

	ArrowDown: linearSVG(
		`<line x1="8" y1="3.25" x2="8" y2="12.75"/>` +
			`<path d="M4.25 9L8 12.75L11.75 9"/>`,
	),

	ArrowRight: linearSVG(
		`<line x1="3.25" y1="8" x2="12.75" y2="8"/>` +
			`<path d="M9 4.25L12.75 8L9 11.75"/>`,
	),

	ArrowUpRight: linearSVG(
		`<path d="M3.75 12.25L12.25 3.75"/>` +
			`<path d="M5.5 3.75H12.25V10.5"/>`,
	),

	Reply: linearSVG(
		`<path d="M6.5 3.85L2.75 7.6L6.5 11.35"/>` +
			`<path d="M2.75 7.6H9.5C11.71 7.6 13.25 9.14 13.25 11.35V12.1"/>`,
	),

	GitFork: linearSVG(
		`<circle cx="4.5" cy="3.75" r="1.75"/>` +
			`<circle cx="11.5" cy="3.75" r="1.75"/>` +
			`<circle cx="8" cy="12.25" r="1.75"/>` +
			`<path d="M4.5 5.5V7C4.5 8.25 5.75 9 8 9C10.25 9 11.5 8.25 11.5 7V5.5"/>` +
			`<path d="M8 9V10.5"/>`,
	),

	Brain: linearSVG(
		`<path d="M8 3.75V12.75"/>` +
			`<path d="M8 4.5C7.25 3 4.75 3 4.25 4.75C2.75 5.25 2.5 7.5 3.75 8.5` +
			`C2.75 9.75 3.5 12.25 5.5 12.5C6.5 12.75 7.5 12.25 8 11.5"/>` +
			`<path d="M8 4.5C8.75 3 11.25 3 11.75 4.75C13.25 5.25 13.5 7.5 12.25 8.5` +
			`C13.25 9.75 12.5 12.25 10.5 12.5C9.5 12.75 8.5 12.25 8 11.5"/>`,
	),

	Lightbulb: linearSVG(
		`<path d="M10 10.25C10.15 9.45 10.55 8.95 11.1 8.4C11.7 7.8 12 6.95 12 6` +
			`A4 4 0 1 0 4 6C4 6.95 4.3 7.8 4.9 8.4C5.45 8.95 5.85 9.45 6 10.25Z"/>` +
			`<path d="M6.25 12.25H9.75"/>` +
			`<path d="M7 14H9"/>`,
	),

	Download: linearSVG(
		`<path d="M8 2.5V10"/>` +
			`<path d="M5 7.25L8 10.25L11 7.25"/>` +
			`<path d="M2.75 10.75V12.25C2.75 12.94 3.31 13.5 4 13.5H12` +
			`C12.69 13.5 13.25 12.94 13.25 12.25V10.75"/>`,
	),

	ShieldQuestion: linearSVG(
		`<path d="M8 2L13 4V8C13 11 10.8 13.2 8 14C5.2 13.2 3 11 3 8V4L8 2Z"/>` +
			`<path d="M6.5 6.5C6.5 5.65 7.15 5 8 5C8.85 5 9.5 5.65 9.5 6.5` +
			`C9.5 7.25 8.8 7.6 8 8.15V8.75"/>` +
			`<line x1="8" y1="10.85" x2="8" y2="11"/>`,
	),

	ShieldCheck: linearSVG(
		`<path d="M8 2L13 4V8C13 11 10.8 13.2 8 14C5.2 13.2 3 11 3 8V4L8 2Z"/>` +
			`<path d="M5.75 8.25L7.25 9.75L10.5 6.5"/>`,
	),

	ShieldAlert: linearSVG(
		`<path d="M8 2L13 4V8C13 11 10.8 13.2 8 14C5.2 13.2 3 11 3 8V4L8 2Z"/>` +
			`<line x1="8" y1="5.75" x2="8" y2="8.75"/>` +
			`<line x1="8" y1="10.75" x2="8" y2="10.85"/>`,
	),

	ListChecks: linearSVG(
		`<path d="M2.5 5L3.75 6.25L6.25 3.75"/>` +
			`<path d="M2.5 11L3.75 12.25L6.25 9.75"/>` +
			`<line x1="8.5" y1="5" x2="13.5" y2="5"/>` +
			`<line x1="8.5" y1="11" x2="13.5" y2="11"/>`,
	),

	TodoList: linearSVG(
		`<g transform="scale(0.25)">` +
			`<g stroke-width="2.65">` +
			`<path d="M23 14 H14 L11 17 V53 L14 56 H50 L53 53 V17 L50 14 H41"/>` +
			`<rect x="23" y="9" width="18" height="7" rx="1.2"/>` +
			`<line x1="20" y1="35" x2="40" y2="35"/>` +
			`</g>` +
			`<g stroke-width="1.9" opacity="0.62">` +
			`<path d="M18.5 25 L20.8 27.3 L25 22.5"/>` +
			`<line x1="28" y1="25" x2="44" y2="25"/>` +
			`<rect x="18.5" y="42.5" width="5" height="5" rx="0.8"/>` +
			`<line x1="27" y1="45" x2="40" y2="45"/>` +
			`</g>` +
			`<polygon points="44.8,32.2 47.6,35 44.8,37.8 42,35" fill="currentColor" stroke="none"/>` +
			`<g stroke-width="1.2" opacity="0.42">` +
			`<line x1="27" y1="12" x2="37" y2="12"/>` +
			`<path d="M15 21 V18 H18 M49 21 V18 H46"/>` +
			`<path d="M43 50 L46 47 L49 50"/>` +
			`</g>` +
			`</g>`,
	),

	StepMCP: linearSVG(
		`<g transform="scale(0.25)">` +
			`<g stroke-width="3.2">` +
			`<path d="M21 12.9 A22 22 0 0 1 51.1 21"/>` +
			`<path d="M51.1 43 A22 22 0 0 1 21 51.1"/>` +
			`<path d="M12.9 43 A22 22 0 0 1 12.9 21"/>` +
			`<circle cx="32" cy="32" r="11.5"/>` +
			`</g>` +
			`<g stroke-width="2.2" opacity="0.72">` +
			`<line x1="32" y1="20.5" x2="32" y2="12.5"/>` +
			`<line x1="42" y1="37.8" x2="48.8" y2="41.8"/>` +
			`<line x1="22" y1="37.8" x2="15.2" y2="41.8"/>` +
			`</g>` +
			`<polygon points="32,27.2 36.8,32 32,36.8 27.2,32" fill="currentColor" stroke="none"/>` +
			`<polygon points="5.5,28.2 12.5,32 5.5,35.8" fill="currentColor" stroke="none"/>` +
			`<g stroke-width="1.3" opacity="0.35">` +
			`<line x1="32" y1="5.5" x2="32" y2="8"/>` +
			`<line x1="32" y1="56" x2="32" y2="58.5"/>` +
			`<line x1="56" y1="32" x2="58.5" y2="32"/>` +
			`<line x1="13" y1="13" x2="15" y2="15"/>` +
			`<line x1="51" y1="13" x2="49" y2="15"/>` +
			`<line x1="51" y1="51" x2="49" y2="49"/>` +
			`<line x1="13" y1="51" x2="15" y2="49"/>` +
			`</g>` +
			`</g>`,
	),

	StepEdit: linearSVG(
		`<g transform="scale(0.25)">` +
			`<g stroke-width="3.3">` +
			`<path d="M46 39 V54 H10 V10 H36"/>` +
			`<line x1="16" y1="36" x2="31" y2="36"/>` +
			`<path d="M35 35 L38.5 24.5 L51.5 11.5 L57.5 17.5 L44.5 30.5 Z"/>` +
			`</g>` +
			`<g stroke-width="2.05" opacity="0.62">` +
			`<line x1="16" y1="27" x2="29" y2="27"/>` +
			`</g>` +
			`<polygon points="34,33 37,36 34,39 31,36" fill="currentColor" stroke="none"/>` +
			`<g stroke-width="1.4" opacity="0.38">` +
			`<line x1="16" y1="19" x2="34" y2="19"/>` +
			`<line x1="16" y1="47" x2="42" y2="47"/>` +
			`<line x1="45.5" y1="16.5" x2="51.5" y2="22.5"/>` +
			`</g>` +
			`</g>`,
	),

	StepRead: linearSVG(
		`<g transform="scale(0.25)">` +
			`<g stroke-width="3.8">` +
			`<line x1="27" y1="32" x2="54" y2="32"/>` +
			`</g>` +
			`<g stroke-width="3" opacity="0.72">` +
			`<line x1="27" y1="20" x2="46" y2="20"/>` +
			`<line x1="32" y1="44" x2="50" y2="44"/>` +
			`</g>` +
			`<polygon points="10,26.5 18.5,32 10,37.5" fill="currentColor" stroke="none"/>` +
			`<circle cx="13" cy="20" r="2.4" fill="currentColor" stroke="none" opacity="0.72"/>` +
			`<circle cx="13" cy="44" r="2.4" fill="currentColor" stroke="none" opacity="0.72"/>` +
			`<g stroke-width="1.8" opacity="0.42">` +
			`<line x1="8" y1="10" x2="56" y2="10"/>` +
			`<line x1="8" y1="54" x2="56" y2="54"/>` +
			`<line x1="20" y1="14" x2="20" y2="50"/>` +
			`</g>` +
			`</g>`,
	),

	Eye: linearSVG(
		`<path d="M1.75 8C3.35 4.8 5.5 3.25 8 3.25C10.5 3.25 12.65 4.8 14.25 8` +
			`C12.65 11.2 10.5 12.75 8 12.75C5.5 12.75 3.35 11.2 1.75 8Z"/>` +
			`<circle cx="8" cy="8" r="2"/>`,
	),

	Zap: linearSVG(`<path d="M9 2L3.5 9H8L7 14L12.5 7H8L9 2Z"/>`),

	Globe: linearSVG(
		`<circle cx="8" cy="8" r="5.75"/>` +
			`<line x1="2.25" y1="8" x2="13.75" y2="8"/>` +
			`<path d="M8 2.25C9.6 3.85 10.4 5.85 10.4 8C10.4 10.15 9.6 12.15 8 13.75` +
			`C6.4 12.15 5.6 10.15 5.6 8C5.6 5.85 6.4 3.85 8 2.25Z"/>`,
	),

	FileEdit: linearSVG(
		`<path d="M9.5 2.25H4C3.31 2.25 2.75 2.81 2.75 3.5V12.5` +
			`C2.75 13.19 3.31 13.75 4 13.75H10.5C11.19 13.75 11.75 13.19 11.75 12.5V9.5"/>` +
			`<path d="M11.5 2.75L13.25 4.5L8.25 9.5L6 10L6.5 7.75L11.5 2.75Z"/>`,
	),

	Info: linearSVG(
		`<circle cx="8" cy="8" r="5.75"/>` +
			`<line x1="8" y1="7.5" x2="8" y2="11"/>` +
			`<line x1="8" y1="5.25" x2="8" y2="5.35"/>`,
	),

	AlertTriangle: linearSVG(
		`<path d="M8 2.6L14 13.35H2L8 2.6Z"/>` +
			`<line x1="8" y1="6.85" x2="8" y2="9.6"/>` +
			`<line x1="8" y1="11.6" x2="8" y2="11.7"/>`,
	),

	Paperclip: linearSVG(
		`<path d="M13.1 7.75L8.2 12.65C7 13.85 5.05 13.85 3.85 12.65` +
			`C2.65 11.45 2.65 9.5 3.85 8.3L9.1 3.05C9.9 2.25 11.2 2.25 12 3.05` +
			`C12.8 3.85 12.8 5.15 12 5.95L7.1 10.85C6.7 11.25 6.05 11.25 5.65 10.85` +
			`C5.25 10.45 5.25 9.8 5.65 9.4L10.1 4.95"/>`,
	),

	MoreHorizontal: linearSVG(
		`<circle cx="3.25" cy="8" r="1.15" fill="currentColor" stroke="none"/>` +
			`<circle cx="8" cy="8" r="1.15" fill="currentColor" stroke="none"/>` +
			`<circle cx="12.75" cy="8" r="1.15" fill="currentColor" stroke="none"/>`,
	),

	Trash: linearSVG(
		`<path d="M2.75 4.25H13.25"/>` +
			`<path d="M6 4.25V2.75H10V4.25"/>` +
			`<path d="M4.25 4.25L4.85 12.75C4.9 13.3 5.35 13.75 5.9 13.75` +
			`H10.1C10.65 13.75 11.1 13.3 11.15 12.75L11.75 4.25"/>`,
	),

	Pencil: linearSVG(
		`<path d="M11 2.5L13.5 5L5.75 12.75L2.5 13.5L3.25 10.25L11 2.5Z"/>`,
	),

	Wrench: linearSVG(
		`<path d="M10.7 2.8A3.4 3.4 0 0 0 6.6 7.2L3 10.8A1.45 1.45 0 0 0 5.05 12.85` +
			`L8.65 9.25A3.4 3.4 0 0 0 13.05 5.15L11.2 7L9.75 5.55L11.6 3.7` +
			`A3.35 3.35 0 0 0 10.7 2.8Z"/>`,
	),

	Image: linearSVG(
		`<rect x="2.25" y="2.75" width="11.5" height="10.5" rx="1.75"/>` +
			`<circle cx="5.75" cy="6" r="1.15"/>` +
			`<path d="M2.5 11.25L6.25 8L9 10.5L11 8.75L13.5 11"/>`,
	),

	Circle: linearSVG(`<circle cx="8" cy="8" r="5.75"/>`),

	CheckCircle: linearSVG(
		`<circle cx="8" cy="8" r="5.75"/>` +
			`<path d="M5.5 8.25L7.25 10L10.75 6.25"/>`,
	),

	Inbox: linearSVG(
		`<path d="M2.5 9.5L4 3.5H12L13.5 9.5V12.5H2.5V9.5Z"/>` +
			`<path d="M2.5 9.5H5.75L6.75 11H9.25L10.25 9.5H13.5"/>`,
	),

	Skill: linearSVG(
		`<path d="M2.33 6V2.67H5.67M13.67 10V13.33H10.33" stroke-width="1.15" stroke-linecap="square"/>` +
			`<path d="M10.33 2.67H13.67V6M2.33 10V13.33H5.67" stroke-width="0.85" stroke-linecap="square" stroke-opacity="0.35"/>` +
			`<path d="M1.67 8H14.33" stroke-width="0.75" stroke-linecap="square" stroke-opacity="0.45"/>` +
			`<rect x="1.33" y="7.47" width="1.07" height="1.07" fill="currentColor" stroke="none"/>` +
			`<rect x="13.6" y="7.47" width="1.07" height="1.07" fill="currentColor" stroke="none"/>` +
			`<path d="M5 5.67H11" stroke-width="1.2" stroke-linecap="square"/>` +
			`<path d="M5 8H7.33M9 8H11" stroke-width="1" stroke-linecap="square"/>` +
			`<path d="M5 10.33H8.67" stroke-width="0.95" stroke-linecap="square"/>` +
			`<rect x="9.8" y="9.73" width="1.2" height="1.2" fill="currentColor" stroke="none"/>`,
	),
}

var iconAliases = map[string]string{
	"logo":             NeoWarp,
	"neowarp-logo":     NeoWarp,
	"git-branch":       Git,
	"split-horizontal": Split,
	"chevron":          ChevronRight,
}
