package preview

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/files"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/egoist/mygo/ui"
)

var (
	// ErrInvalidLink reports an empty or syntactically invalid file link.
	ErrInvalidLink = errors.New("preview: invalid file link")
	// ErrUnsafeLink reports a link containing control chars, shell metacharacters,
	// dangerous URI schemes, or disallowed remote SMB UNC paths.
	ErrUnsafeLink = errors.New("preview: unsafe file link rejected")
)

// TargetKind classifies a resolved file target for click routing and preview mode.
type TargetKind uint8

const (
	TargetOther TargetKind = iota
	TargetText
	TargetMarkdown
	TargetImage
)

// String returns a human-readable target kind name.
func (k TargetKind) String() string {
	switch k {
	case TargetText:
		return "text"
	case TargetMarkdown:
		return "markdown"
	case TargetImage:
		return "image"
	default:
		return "other"
	}
}

// ResolvedLink is a validated, host-normalized file link extracted from terminal
// output or user navigation.
type ResolvedLink struct {
	Raw           string
	Host          workspace.Host
	HostPath      string
	NativePath    string
	ClipboardPath string
	Line          int
	Column        int
	Kind          TargetKind
}

// ClickAction describes what HandleClick decided to do for a link click.
type ClickAction uint8

const (
	ActionNone ClickAction = iota
	ActionOpenPreview
	ActionOpenImagePreview
	ActionOpenExternal
)

// ClickConfig holds optional handlers and platform overrides for HandleClick.
type ClickConfig struct {
	PreviewOpener  func(ResolvedLink) error
	ImageOpener    func(ResolvedLink) error
	ExternalOpener func(ResolvedLink) error
	GOOS           string
}

// ClickOption configures HandleClick.
type ClickOption func(*ClickConfig)

// WithPreviewOpener sets the callback invoked for plain left-click on text/Markdown links.
func WithPreviewOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.PreviewOpener = fn }
}

// WithImageOpener sets the callback invoked for plain left-click on image links.
func WithImageOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.ImageOpener = fn }
}

// WithExternalOpener overrides the OS default-app launcher for Ctrl/Cmd+Click.
func WithExternalOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.ExternalOpener = fn }
}

// WithPlatform overrides runtime.GOOS for cross-platform click modifier tests.
func WithPlatform(goos string) ClickOption {
	return func(c *ClickConfig) { c.GOOS = goos }
}

// ResolveLink parses raw (supporting file:line:col, relative paths, file:// URIs,
// and WSL/UNC normalization), validates against shell-injection and unsafe paths,
// and returns a normalized ResolvedLink for host using mapper (or a local fallback).
func ResolveLink(
	raw, cwd string,
	host workspace.Host,
	mapper workspace.PathMapper,
) (ResolvedLink, error) {
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	if err := host.Validate(); err != nil {
		return ResolvedLink{}, err
	}
	if mapper == nil {
		mapper = files.DefaultPathMapper(host)
	}

	cleanedRaw, err := stripLinkWrappers(raw)
	if err != nil {
		return ResolvedLink{}, err
	}
	if err := rejectUnsafeRawToken(cleanedRaw); err != nil {
		return ResolvedLink{}, err
	}

	pathPart, line, col, err := splitPathAndLocation(cleanedRaw)
	if err != nil {
		return ResolvedLink{}, err
	}
	if strings.HasPrefix(strings.ToLower(pathPart), "file:") {
		decoded, uriErr := decodeFileURI(pathPart)
		if uriErr != nil {
			return ResolvedLink{}, uriErr
		}
		pathPart = decoded
	} else if hasDangerousScheme(pathPart) {
		return ResolvedLink{}, fmt.Errorf("%w: disallowed URI scheme in %q", ErrUnsafeLink, raw)
	}

	if err := rejectUnsafeRawToken(pathPart); err != nil {
		return ResolvedLink{}, err
	}

	hostPath, nativePath, err := resolveHostAndNativePaths(pathPart, cwd, host, mapper)
	if err != nil {
		return ResolvedLink{}, err
	}
	if err := ValidatePathSafety(hostPath); err != nil {
		return ResolvedLink{}, err
	}
	if nativePath != "" {
		if err := ValidatePathSafety(nativePath); err != nil {
			return ResolvedLink{}, err
		}
	}

	return ResolvedLink{
		Raw:           raw,
		Host:          host,
		HostPath:      hostPath,
		NativePath:    nativePath,
		ClipboardPath: mapper.ClipboardForm(hostPath),
		Line:          line,
		Column:        col,
		Kind:          ClassifyTargetKind(hostPath),
	}, nil
}

// ClassifyClick decides the ClickAction for link and keyboard modifiers:
//   - Ctrl+Click (Windows/Linux) or Cmd+Click (macOS) -> ActionOpenExternal.
//   - Plain left-click on text/Markdown -> ActionOpenPreview (read-only right pane).
//   - Plain left-click on image -> ActionOpenImagePreview (bounded image pane).
//   - Plain left-click on other binaries/files -> ActionNone.
func ClassifyClick(link ResolvedLink, modifiers ui.Modifiers, goos string) ClickAction {
	if goos == "" {
		goos = runtime.GOOS
	}
	if isExternalClickModifier(modifiers, goos) {
		return ActionOpenExternal
	}
	switch link.Kind {
	case TargetText, TargetMarkdown:
		return ActionOpenPreview
	case TargetImage:
		return ActionOpenImagePreview
	default:
		return ActionNone
	}
}

func isExternalClickModifier(modifiers ui.Modifiers, goos string) bool {
	if goos == "darwin" {
		return modifiers&(ui.Super|ui.Cmd) != 0
	}
	return modifiers&(ui.Ctrl|ui.Cmd) != 0
}

// HandleClick routes a resolved terminal link click according to modifiers.
// Left-click text/Markdown opens read-only right preview; Ctrl+Click (macOS
// Cmd+Click) opens via the OS default app without ever invoking a shell string.
func HandleClick(link ResolvedLink, modifiers ui.Modifiers, opts ...ClickOption) (ClickAction, error) {
	cfg := ClickConfig{GOOS: runtime.GOOS}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if err := ValidateLinkTarget(link); err != nil {
		return ActionNone, err
	}

	action := ClassifyClick(link, modifiers, cfg.GOOS)
	switch action {
	case ActionOpenPreview:
		if cfg.PreviewOpener != nil {
			return action, cfg.PreviewOpener(link)
		}
		return action, nil

	case ActionOpenImagePreview:
		if cfg.ImageOpener != nil {
			return action, cfg.ImageOpener(link)
		}
		if cfg.PreviewOpener != nil {
			return action, cfg.PreviewOpener(link)
		}
		return action, nil

	case ActionOpenExternal:
		target := link.NativePath
		if target == "" {
			target = link.HostPath
		}
		if err := ValidateExternalOpenPath(target); err != nil {
			return ActionNone, err
		}
		if cfg.ExternalOpener != nil {
			return action, cfg.ExternalOpener(link)
		}
		return action, OpenWithOSDefault(target)

	default:
		return ActionNone, nil
	}
}

// ValidateLinkTarget validates a ResolvedLink before opening it internally or externally.
func ValidateLinkTarget(link ResolvedLink) error {
	if strings.TrimSpace(link.HostPath) == "" {
		return fmt.Errorf("%w: empty host path", ErrInvalidLink)
	}
	if err := ValidatePathSafety(link.HostPath); err != nil {
		return err
	}
	if link.NativePath != "" {
		if err := ValidatePathSafety(link.NativePath); err != nil {
			return err
		}
	}
	return nil
}

// ValidatePathSafety rejects control bytes, NUL bytes, and shell-injection
// metacharacters/sequences from untrusted paths.
func ValidatePathSafety(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidLink)
	}
	for i := 0; i < len(p); i++ {
		b := p[i]
		if b < 0x20 || b == 0x7f {
			return fmt.Errorf("%w: control byte 0x%02x in path", ErrUnsafeLink, b)
		}
		switch b {
		case ';', '|', '&', '`', '<', '>':
			return fmt.Errorf("%w: forbidden shell metacharacter %q", ErrUnsafeLink, b)
		}
	}
	if strings.Contains(p, "$(") || strings.Contains(p, "${") {
		return fmt.Errorf("%w: forbidden command/variable expansion", ErrUnsafeLink)
	}
	lower := strings.ToLower(p)
	if strings.Contains(lower, "%0a") || strings.Contains(lower, "%0d") || strings.Contains(lower, "%00") {
		return fmt.Errorf("%w: encoded control byte", ErrUnsafeLink)
	}
	return nil
}

// ClassifyTargetKind classifies a file path into TargetMarkdown, TargetImage,
// TargetText, or TargetOther.
func ClassifyTargetKind(p string) TargetKind {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")))
	ext := strings.ToLower(path.Ext(base))
	switch ext {
	case ".md", ".markdown", ".mdx":
		return TargetMarkdown
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return TargetImage
	case ".go", ".rs", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs",
		".py", ".pyi", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp",
		".java", ".kt", ".kts", ".cs", ".rb", ".php", ".swift", ".scala",
		".lua", ".zig", ".dart", ".html", ".htm", ".css", ".scss", ".less",
		".vue", ".svelte", ".sql", ".proto", ".graphql", ".gql",
		".json", ".jsonc", ".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf",
		".xml", ".txt", ".rst", ".tex", ".csv", ".tsv", ".log", ".jsonl", ".ndjson",
		".sh", ".bash", ".zsh", ".fish", ".ps1", ".psm1", ".bat", ".cmd",
		".diff", ".patch", ".env", ".iss", ".svg":
		return TargetText
	}
	switch base {
	case "makefile", "dockerfile", "justfile", "cmakelists.txt",
		"go.mod", "go.sum", "go.work", "license", "readme", "notice",
		".gitignore", ".gitattributes", ".editorconfig", ".env":
		return TargetText
	}
	return TargetOther
}

func stripLinkWrappers(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: empty link", ErrInvalidLink)
	}
	for len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if (first == '"' && last == '"') ||
			(first == '\'' && last == '\'') ||
			(first == '<' && last == '>') ||
			(first == '(' && last == ')') ||
			(first == '[' && last == ']') {
			s = strings.TrimSpace(s[1 : len(s)-1])
			continue
		}
		break
	}
	// Trim trailing comma commonly attached in terminal prose (e.g. "see foo.go:10,").
	// Never trim ';' so shell command separators are always rejected.
	s = strings.TrimRight(s, ",")
	// Trim a single trailing compiler diagnostic colon (e.g. "src/main.go:42:"),
	// without trimming Windows drive roots like "C:".
	if len(s) > 2 && strings.HasSuffix(s, ":") {
		s = s[:len(s)-1]
	}
	if s == "" {
		return "", fmt.Errorf("%w: empty link after trimming", ErrInvalidLink)
	}
	return s, nil
}

func rejectUnsafeRawToken(s string) error {
	return ValidatePathSafety(s)
}

func hasDangerousScheme(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon <= 1 {
		// Index 1 is a Windows drive letter (e.g. C:\foo).
		return false
	}
	scheme := s[:colon]
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isRest := isAlpha || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		if (i == 0 && !isAlpha) || (i > 0 && !isRest) {
			return false
		}
	}
	// If followed by digits only (e.g. "foo:12"), that's a path:line, not a URI scheme.
	rest := s[colon+1:]
	if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		return false
	}
	return !strings.EqualFold(scheme, "file")
}

func splitPathAndLocation(s string) (filePath string, line, col int, err error) {
	// Handle GitHub/VSCode anchor suffix: path#L12 or path#L12C4
	if hash := strings.LastIndexByte(s, '#'); hash > 0 {
		anchor := s[hash+1:]
		if l, c, ok := parseLineColAnchor(anchor); ok {
			return s[:hash], l, c, nil
		}
	}

	// Handle MSVC/MSBuild style: path(12,4) or path(12)
	if strings.HasSuffix(s, ")") {
		if open := strings.LastIndexByte(s, '('); open > 0 {
			inner := s[open+1 : len(s)-1]
			if l, c, ok := parseParenLineCol(inner); ok {
				return s[:open], l, c, nil
			}
		}
	}

	// Handle path:line:col or path:line without stripping Windows drive colons ("C:").
	base := s
	nums := make([]int, 0, 2)
	for len(nums) < 2 {
		colon := strings.LastIndexByte(base, ':')
		if colon <= 1 {
			break
		}
		tail := base[colon+1:]
		n, ok := parsePositiveInt(tail)
		if !ok {
			break
		}
		nums = append(nums, n)
		base = base[:colon]
	}

	switch len(nums) {
	case 2:
		return base, nums[1], nums[0], nil
	case 1:
		return base, nums[0], 0, nil
	default:
		return s, 0, 0, nil
	}
}

func parsePositiveInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func parseLineColAnchor(anchor string) (line, col int, ok bool) {
	if len(anchor) < 2 || (anchor[0] != 'L' && anchor[0] != 'l') {
		return 0, 0, false
	}
	rest := anchor[1:]
	if cIdx := strings.IndexAny(rest, "Cc"); cIdx > 0 {
		l, lok := parsePositiveInt(rest[:cIdx])
		c, cok := parsePositiveInt(rest[cIdx+1:])
		if lok && cok {
			return l, c, true
		}
		return 0, 0, false
	}
	l, lok := parsePositiveInt(rest)
	return l, 0, lok
}

func parseParenLineCol(inner string) (line, col int, ok bool) {
	parts := strings.Split(inner, ",")
	if len(parts) == 1 {
		l, lok := parsePositiveInt(strings.TrimSpace(parts[0]))
		return l, 0, lok
	}
	if len(parts) == 2 {
		l, lok := parsePositiveInt(strings.TrimSpace(parts[0]))
		c, cok := parsePositiveInt(strings.TrimSpace(parts[1]))
		if lok && cok {
			return l, c, true
		}
	}
	return 0, 0, false
}

func decodeFileURI(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", fmt.Errorf("%w: malformed file URI %q", ErrInvalidLink, raw)
	}
	p, err := url.PathUnescape(u.Path)
	if err != nil {
		return "", fmt.Errorf("%w: bad percent escape in %q", ErrInvalidLink, raw)
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		// Preserve WSL UNC host forms such as file://wsl.localhost/Ubuntu/home/me/a.go.
		if strings.EqualFold(u.Host, "wsl.localhost") || strings.EqualFold(u.Host, "wsl$") {
			return `\\` + u.Host + strings.ReplaceAll(p, "/", `\`), nil
		}
		return "", fmt.Errorf("%w: remote file URI host %q rejected", ErrUnsafeLink, u.Host)
	}
	// Strip leading slash before Windows drive letter: /C:/src -> C:/src.
	if len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' {
		return p[1:], nil
	}
	return p, nil
}

func resolveHostAndNativePaths(
	rawPath, cwd string,
	host workspace.Host,
	mapper workspace.PathMapper,
) (hostPath, nativePath string, err error) {
	switch host.Kind {
	case workspace.HostWSL:
		kind := workspace.ClassifyPath(rawPath)
		switch kind {
		case workspace.PathLinux, workspace.PathWindowsUNC, workspace.PathWindowsExtendedUNC:
			hostPath, err = mapper.ToLinux(rawPath)
			if err != nil {
				return "", "", err
			}
		case workspace.PathWindowsNative:
			return "", "", workspace.ErrForeignPath
		default:
			linuxCWD, cwdErr := mapper.ToLinux(cwd)
			if cwdErr != nil {
				return "", "", fmt.Errorf("%w: wsl cwd %q: %v", ErrInvalidLink, cwd, cwdErr)
			}
			rel := strings.ReplaceAll(rawPath, `\`, "/")
			hostPath = path.Clean(path.Join(linuxCWD, rel))
		}
		nativePath, err = mapper.ToNative(hostPath)
		if err != nil {
			return "", "", err
		}
		return hostPath, nativePath, nil

	case workspace.HostRemote:
		kind := workspace.ClassifyPath(rawPath)
		switch kind {
		case workspace.PathLinux:
			hostPath = path.Clean(rawPath)
		case workspace.PathOther:
			if workspace.ClassifyPath(cwd) != workspace.PathLinux {
				return "", "", fmt.Errorf("%w: remote cwd %q must be linux absolute", ErrInvalidLink, cwd)
			}
			hostPath = path.Clean(path.Join(cwd, strings.ReplaceAll(rawPath, `\`, "/")))
		default:
			return "", "", workspace.ErrForeignPath
		}
		return hostPath, "", nil

	default: // HostLocal
		kind := workspace.ClassifyPath(rawPath)
		switch kind {
		case workspace.PathWindowsUNC:
			return "", "", fmt.Errorf("%w: remote UNC share %q rejected on local host", ErrUnsafeLink, rawPath)
		case workspace.PathWindowsExtendedUNC:
			// Allow extended local drive paths \\?\C:\... only; reject \\?\UNC\...
			if len(rawPath) >= 7 && isASCIILetter(rawPath[4]) && rawPath[5] == ':' &&
				(rawPath[6] == '\\' || rawPath[6] == '/') {
				hostPath = cleanWindowsDrivePath(rawPath[4:])
			} else {
				return "", "", fmt.Errorf("%w: extended UNC path %q rejected on local host", ErrUnsafeLink, rawPath)
			}
		case workspace.PathWindowsNative:
			hostPath = cleanWindowsDrivePath(rawPath)
		case workspace.PathLinux:
			hostPath = path.Clean(rawPath)
		default:
			hostPath, err = joinLocalRelative(cwd, rawPath)
			if err != nil {
				return "", "", err
			}
		}
		nativePath, err = mapper.ToNative(hostPath)
		if err != nil {
			return "", "", err
		}
		return hostPath, nativePath, nil
	}
}

func joinLocalRelative(cwd, rel string) (string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "", fmt.Errorf("%w: relative path %q requires non-empty cwd", ErrInvalidLink, rel)
	}
	if workspace.ClassifyPath(cwd) == workspace.PathWindowsNative {
		joined := strings.TrimRight(strings.ReplaceAll(cwd, `\`, "/"), "/") + "/" +
			strings.ReplaceAll(rel, `\`, "/")
		return cleanWindowsDrivePath(joined), nil
	}
	if workspace.ClassifyPath(cwd) == workspace.PathLinux {
		return path.Clean(path.Join(cwd, strings.ReplaceAll(rel, `\`, "/"))), nil
	}
	return filepath.Clean(filepath.Join(cwd, rel)), nil
}

func cleanWindowsDrivePath(p string) string {
	slash := strings.ReplaceAll(p, `\`, "/")
	drive := strings.ToUpper(slash[:2])
	rest := path.Clean("/" + strings.TrimLeft(slash[2:], "/"))
	if rest == "/" {
		return drive + `\`
	}
	return drive + strings.ReplaceAll(rest, "/", `\`)
}

func isASCIILetter(b byte) bool {
	return (b|0x20) >= 'a' && (b|0x20) <= 'z'
}
