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
		`<rect x="1.75" y="2.75" width="12.5" height="10.5" rx="2"/>` +
			`<path d="M4.5 6.25L6.75 8.25L4.5 10.25"/>` +
			`<line x1="8.25" y1="10.25" x2="11.5" y2="10.25"/>`,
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
		`<path d="M8 2.5V9.5"/>` +
			`<path d="M4.5 6H11.5"/>` +
			`<path d="M4.5 12.75H11.5"/>`,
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
		`<rect x="2.5" y="5" width="11" height="8.5" rx="2.25"/>` +
			`<path d="M8 2.5V5"/>` +
			`<circle cx="8" cy="2" r="0.75"/>` +
			`<line x1="6" y1="8.75" x2="6" y2="9.75"/>` +
			`<line x1="10" y1="8.75" x2="10" y2="9.75"/>`,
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
		`<path d="M8 2.25L14 13H2L8 2.25Z"/>` +
			`<line x1="8" y1="6.5" x2="8" y2="9.25"/>` +
			`<line x1="8" y1="11.25" x2="8" y2="11.35"/>`,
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
		`<path d="M2.5 4.25H13.5"/>` +
			`<path d="M2.5 8H11C12.38 8 13.5 9.12 13.5 10.5C13.5 11.88 12.38 13 11 13H8.5"/>` +
			`<path d="M10 11.25L8.25 13L10 14.5"/>` +
			`<path d="M2.5 12.25H5.5"/>`,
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
		`<path d="M4.5 6.5L8 3.5L11.5 6.5"/>` +
			`<path d="M4.5 9.5L8 12.5L11.5 9.5"/>`,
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
		`<polygon points="8,1.75 13.4,4.88 13.4,11.12 8,14.25 2.6,11.12 2.6,4.88"/>` +
			`<circle cx="8" cy="8" r="2.25"/>`,
	),

	ProviderClaude: linearSVG(
		`<path d="M8 2V14"/><path d="M2 8H14"/>` +
			`<path d="M3.75 3.75L12.25 12.25"/><path d="M12.25 3.75L3.75 12.25"/>`,
	),

	ProviderPi: linearSVG(
		`<path d="M3 4.25H13"/><path d="M5.75 4.25V12.5"/>` +
			`<path d="M10.25 4.25V11C10.25 12 11 12.5 12 12.5"/>`,
	),

	ProviderHermes: linearSVG(
		`<path d="M3.5 3V13"/><path d="M12.5 3V13"/>` +
			`<path d="M3.5 8H12.5"/><path d="M5.75 5.25L8 3.25L10.25 5.25"/>`,
	),

	ProviderAntigravity: linearSVG(
		`<path d="M8 2.25L12.75 13.25"/><path d="M8 2.25L3.25 13.25"/>` +
			`<path d="M4.9 9.75C6.8 8.3 9.2 8.3 11.1 9.75"/>`,
	),

	Pin: linearSVG(
		`<path d="M6 2.5H10L9.25 6.5L11.75 8.5V10H4.25V8.5L6.75 6.5L6 2.5Z"/>` +
			`<path d="M8 10V14"/>`,
	),

	ArrowUp: linearSVG(
		`<line x1="8" y1="13" x2="8" y2="3.5"/>` +
			`<path d="M4.25 7.25L8 3.5L11.75 7.25"/>`,
	),

	ArrowDown: linearSVG(
		`<line x1="8" y1="3" x2="8" y2="12.5"/>` +
			`<path d="M4.25 8.75L8 12.5L11.75 8.75"/>`,
	),

	ArrowRight: linearSVG(
		`<line x1="3" y1="8" x2="12.5" y2="8"/>` +
			`<path d="M8.75 4.25L12.5 8L8.75 11.75"/>`,
	),

	ArrowUpRight: linearSVG(
		`<path d="M4.5 11.5L11.5 4.5"/>` +
			`<path d="M5.75 4.5H11.5V10.25"/>`,
	),

	Reply: linearSVG(
		`<path d="M6.5 4.25L2.75 8L6.5 11.75"/>` +
			`<path d="M2.75 8H9.5C11.71 8 13.25 9.54 13.25 11.75V12.5"/>`,
	),

	GitFork: linearSVG(
		`<circle cx="4.5" cy="3.75" r="1.75"/>` +
			`<circle cx="11.5" cy="3.75" r="1.75"/>` +
			`<circle cx="8" cy="12.25" r="1.75"/>` +
			`<path d="M4.5 5.5V7C4.5 8.25 5.75 9 8 9C10.25 9 11.5 8.25 11.5 7V5.5"/>` +
			`<path d="M8 9V10.5"/>`,
	),

	Brain: linearSVG(
		`<path d="M8 3.5V12.5"/>` +
			`<path d="M8 4.25C7.25 2.75 4.75 2.75 4.25 4.5C2.75 5 2.5 7.25 3.75 8.25` +
			`C2.75 9.5 3.5 12 5.5 12.25C6.5 12.5 7.5 12 8 11.25"/>` +
			`<path d="M8 4.25C8.75 2.75 11.25 2.75 11.75 4.5C13.25 5 13.5 7.25 12.25 8.25` +
			`C13.25 9.5 12.5 12 10.5 12.25C9.5 12.5 8.5 12 8 11.25"/>`,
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

	Eye: linearSVG(
		`<path d="M2 8C3.6 5.25 5.6 4 8 4C10.4 4 12.4 5.25 14 8` +
			`C12.4 10.75 10.4 12 8 12C5.6 12 3.6 10.75 2 8Z"/>` +
			`<circle cx="8" cy="8" r="1.75"/>`,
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
		`<path d="M8 2.25L14 13H2L8 2.25Z"/>` +
			`<line x1="8" y1="6.5" x2="8" y2="9.25"/>` +
			`<line x1="8" y1="11.25" x2="8" y2="11.35"/>`,
	),

	Paperclip: linearSVG(
		`<path d="M12.25 7.5L7.35 12.4C6.15 13.6 4.2 13.6 3 12.4` +
			`C1.8 11.2 1.8 9.25 3 8.05L8.25 2.8C9.05 2 10.35 2 11.15 2.8` +
			`C11.95 3.6 11.95 4.9 11.15 5.7L6.25 10.6C5.85 11 5.2 11 4.8 10.6` +
			`C4.4 10.2 4.4 9.55 4.8 9.15L9.25 4.7"/>`,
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
		`<path d="M10.2 2.6A3.25 3.25 0 0 0 6.3 6.8L2.9 10.2A1.4 1.4 0 0 0 4.9 12.2` +
			`L8.3 8.8A3.25 3.25 0 0 0 12.5 4.9L10.7 6.7L9.3 5.3L11.1 3.5` +
			`A3.2 3.2 0 0 0 10.2 2.6Z"/>`,
	),

	Image: linearSVG(
		`<rect x="2.25" y="2.75" width="11.5" height="10.5" rx="1.75"/>` +
			`<circle cx="5.75" cy="6" r="1.15"/>` +
			`<path d="M2.5 11.25L6.25 8L9 10.5L11 8.75L13.5 11"/>`,
	),

	Circle: linearSVG(`<circle cx="8" cy="8" r="5.25"/>`),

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
