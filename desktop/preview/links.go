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

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/egoist/mygo/ui"
)

var (
	ErrInvalidLink    = errors.New("preview: invalid file link")
	ErrUnsafeLink     = errors.New("preview: unsafe file link rejected")
	ErrRemoteNotLocal = errors.New("preview: remote file is not locally accessible")
)

type TargetKind uint8

const (
	TargetOther TargetKind = iota
	TargetText
	TargetMarkdown
	TargetImage
	TargetNotebook
	TargetTabular
	TargetSQLite
)

func (k TargetKind) String() string {
	switch k {
	case TargetText:
		return "text"
	case TargetMarkdown:
		return "markdown"
	case TargetImage:
		return "image"
	case TargetNotebook:
		return "notebook"
	case TargetTabular:
		return "tabular"
	case TargetSQLite:
		return "sqlite"
	default:
		return "other"
	}
}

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

type ClickAction uint8

const (
	ActionNone ClickAction = iota
	ActionOpenPreview
	ActionOpenImagePreview
	ActionOpenExternal
)

type ClickConfig struct {
	PreviewOpener  func(ResolvedLink) error
	ImageOpener    func(ResolvedLink) error
	ExternalOpener func(ResolvedLink) error
	GOOS           string
}

type ClickOption func(*ClickConfig)

func WithPreviewOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.PreviewOpener = fn }
}

func WithImageOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.ImageOpener = fn }
}

func WithExternalOpener(fn func(ResolvedLink) error) ClickOption {
	return func(c *ClickConfig) { c.ExternalOpener = fn }
}

func WithPlatform(goos string) ClickOption {
	return func(c *ClickConfig) { c.GOOS = goos }
}

// ResolveLink parses raw (file:line:col, relative paths, file://, WSL/UNC), validates safety, and normalizes for host.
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
		mapper = wspath.DefaultPathMapper(host)
	}

	cleanedRaw, err := stripLinkWrappers(raw)
	if err != nil {
		return ResolvedLink{}, err
	}
	if err := ValidatePathSafety(cleanedRaw); err != nil {
		return ResolvedLink{}, err
	}

	pathPart, line, col, err := splitPathAndLocation(cleanedRaw)
	if err != nil {
		return ResolvedLink{}, err
	}
	if hasFileURIPrefix(pathPart) {
		decoded, uriErr := decodeFileURI(pathPart)
		if uriErr != nil {
			return ResolvedLink{}, uriErr
		}
		pathPart = decoded
	} else if hasDangerousScheme(pathPart) {
		return ResolvedLink{}, fmt.Errorf("%w: disallowed URI scheme in %q", ErrUnsafeLink, raw)
	}
	pathPart = stripLeadingSlashWindowsDrive(pathPart)

	if err := ValidatePathSafety(pathPart); err != nil {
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

// ClassifyClick maps Ctrl/Cmd+Click to ActionOpenExternal and plain clicks to preview/image/none.
func ClassifyClick(link ResolvedLink, modifiers ui.Modifiers, goos string) ClickAction {
	if goos == "" {
		goos = runtime.GOOS
	}
	if IsExternalClickModifier(modifiers, goos) {
		return ActionOpenExternal
	}
	switch link.Kind {
	case TargetText, TargetMarkdown, TargetNotebook, TargetTabular, TargetSQLite:
		return ActionOpenPreview
	case TargetImage:
		return ActionOpenImagePreview
	default:
		return ActionNone
	}
}

// IsExternalClickModifier reports whether modifiers request opening a link with the OS default app.
func IsExternalClickModifier(modifiers ui.Modifiers, goos string) bool {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "darwin" {
		return modifiers&(ui.Super|ui.Cmd) != 0
	}
	return modifiers&(ui.Ctrl|ui.Cmd) != 0
}

// NormalizeFilePath trims raw and strips a leading slash before a Windows drive letter.
func NormalizeFilePath(raw string) string {
	return stripLeadingSlashWindowsDrive(strings.TrimSpace(raw))
}

// ParseMarkdownFileLink extracts a safe local or WSL file path and optional 1-based line from a Markdown link target.
func ParseMarkdownFileLink(dest string) (string, int, bool) {
	trimmed := strings.TrimSpace(dest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", 0, false
	}
	if ValidatePathSafety(trimmed) != nil || hasDangerousScheme(trimmed) {
		return "", 0, false
	}
	if hasFileURIPrefix(trimmed) {
		pathPart, line, _, err := splitPathAndLocation(trimmed)
		if err != nil {
			return "", 0, false
		}
		decoded, err := decodeFileURI(pathPart)
		if err != nil {
			return "", 0, false
		}
		if line == 0 {
			if p, l, _, serr := splitPathAndLocation(decoded); serr == nil {
				decoded, line = p, l
			}
		}
		decoded = NormalizeFilePath(decoded)
		if decoded == "" || ValidatePathSafety(decoded) != nil {
			return "", 0, false
		}
		return decoded, line, true
	}
	if strings.HasPrefix(trimmed, `\`) || strings.HasPrefix(trimmed, "//") {
		if !wspath.IsWSLUNC(strings.ReplaceAll(trimmed, "/", `\`)) {
			return "", 0, false
		}
	}
	pathPart := trimmed
	line := 0
	if hash := strings.LastIndexByte(pathPart, '#'); hash > 0 {
		if l, _, ok := parseLineColAnchor(pathPart[hash+1:]); ok {
			line = l
		}
		pathPart = pathPart[:hash]
	}
	if strings.Contains(pathPart, "%") {
		unescaped, err := url.PathUnescape(pathPart)
		if err != nil {
			return "", 0, false
		}
		pathPart = unescaped
	}
	if line == 0 {
		if p, l, _, serr := splitPathAndLocation(pathPart); serr == nil {
			pathPart, line = p, l
		}
	}
	pathPart = NormalizeFilePath(pathPart)
	if pathPart == "" || ValidatePathSafety(pathPart) != nil {
		return "", 0, false
	}
	return pathPart, line, true
}

// HandleClick dispatches link clicks to preview or the shell-free OS default-app opener.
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
		target, err := ResolveLocalPath(link)
		if err != nil {
			return ActionNone, err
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

// ResolveLocalPath returns a locally openable filesystem path for link, rejecting non-local remote links.
func ResolveLocalPath(link ResolvedLink) (string, error) {
	if link.NativePath != "" {
		return link.NativePath, nil
	}
	if link.Host.Kind == workspace.HostRemote {
		return "", fmt.Errorf("%w: %s", ErrRemoteNotLocal, displayPath(link))
	}
	if link.Host.Kind == workspace.HostWSL {
		return "", fmt.Errorf("%w: missing native path for wsl link %s", ErrInvalidLink, displayPath(link))
	}
	if strings.TrimSpace(link.HostPath) == "" {
		return "", fmt.Errorf("%w: empty target path", ErrInvalidLink)
	}
	return link.HostPath, nil
}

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

func hasFileURIPrefix(s string) bool {
	return len(s) >= 5 && strings.EqualFold(s[:5], "file:")
}

// ValidatePathSafety rejects control/NUL bytes and shell-injection metacharacters from untrusted paths.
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
		case '$':
			if i+1 < len(p) && (p[i+1] == '(' || p[i+1] == '{') {
				return fmt.Errorf("%w: forbidden command/variable expansion", ErrUnsafeLink)
			}
		case '%':
			if i+2 < len(p) && p[i+1] == '0' {
				c := p[i+2] | 0x20
				if c == 'a' || c == 'd' || p[i+2] == '0' {
					return fmt.Errorf("%w: encoded control byte", ErrUnsafeLink)
				}
			}
		}
	}
	return nil
}

func ClassifyTargetKind(p string) TargetKind {
	trimmed := strings.TrimSpace(p)
	for len(trimmed) > 0 && (trimmed[len(trimmed)-1] == '/' || trimmed[len(trimmed)-1] == '\\') {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if trimmed == "" {
		return TargetOther
	}
	base := trimmed
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		base = trimmed[idx+1:]
	}
	if dot := strings.LastIndexByte(base, '.'); dot >= 0 && len(base)-dot <= 16 {
		var extBuf [16]byte
		ext := base[dot:]
		for i := range len(ext) {
			c := ext[i]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			extBuf[i] = c
		}
		switch string(extBuf[:len(ext)]) {
		case ".md", ".markdown", ".mdx":
			return TargetMarkdown
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
			return TargetImage
		case ".ipynb":
			return TargetNotebook
		case ".csv", ".tsv":
			return TargetTabular
		case ".sqlite", ".sqlite3", ".db":
			return TargetSQLite
		case ".go", ".rs", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs",
			".py", ".pyi", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp",
			".java", ".kt", ".kts", ".cs", ".rb", ".php", ".swift", ".scala",
			".lua", ".zig", ".dart", ".html", ".htm", ".css", ".scss", ".less",
			".vue", ".svelte", ".sql", ".proto", ".graphql", ".gql",
			".json", ".jsonc", ".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf",
			".xml", ".txt", ".rst", ".tex", ".log", ".jsonl", ".ndjson",
			".sh", ".bash", ".zsh", ".fish", ".ps1", ".psm1", ".bat", ".cmd",
			".diff", ".patch", ".env", ".iss", ".svg":
			return TargetText
		}
	}
	if len(base) <= 20 {
		var baseBuf [20]byte
		for i := range len(base) {
			c := base[i]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			baseBuf[i] = c
		}
		switch string(baseBuf[:len(base)]) {
		case "makefile", "dockerfile", "justfile", "cmakelists.txt",
			"go.mod", "go.sum", "go.work", "license", "readme", "notice",
			".gitignore", ".gitattributes", ".editorconfig", ".env":
			return TargetText
		}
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
	s = strings.TrimRight(s, ",")
	if len(s) > 2 && strings.HasSuffix(s, ":") {
		s = s[:len(s)-1]
	}
	if s == "" {
		return "", fmt.Errorf("%w: empty link after trimming", ErrInvalidLink)
	}
	return s, nil
}

func hasDangerousScheme(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon <= 1 {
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
	rest := s[colon+1:]
	if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		return false
	}
	return !strings.EqualFold(scheme, "file")
}

func splitPathAndLocation(s string) (filePath string, line, col int, err error) {
	if hash := strings.LastIndexByte(s, '#'); hash > 0 {
		anchor := s[hash+1:]
		if l, c, ok := parseLineColAnchor(anchor); ok {
			return s[:hash], l, c, nil
		}
	}

	if strings.HasSuffix(s, ")") {
		if open := strings.LastIndexByte(s, '('); open > 0 {
			inner := s[open+1 : len(s)-1]
			if l, c, ok := parseParenLineCol(inner); ok {
				return s[:open], l, c, nil
			}
		}
	}

	base := s
	var nums [2]int
	count := 0
	for count < 2 {
		colon := strings.LastIndexByte(base, ':')
		if colon <= 1 {
			break
		}
		tail := base[colon+1:]
		n, ok := parsePositiveInt(tail)
		if !ok {
			break
		}
		nums[count] = n
		count++
		base = base[:colon]
	}

	switch count {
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
	if dash := strings.IndexByte(rest, '-'); dash > 0 {
		rest = rest[:dash]
	}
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
	left, right, hasComma := strings.Cut(inner, ",")
	if !hasComma {
		l, lok := parsePositiveInt(strings.TrimSpace(left))
		return l, 0, lok
	}
	if strings.IndexByte(right, ',') >= 0 {
		return 0, 0, false
	}
	l, lok := parsePositiveInt(strings.TrimSpace(left))
	c, cok := parsePositiveInt(strings.TrimSpace(right))
	if lok && cok {
		return l, c, true
	}
	return 0, 0, false
}

func decodeFileURI(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", fmt.Errorf("%w: malformed file URI %q", ErrInvalidLink, raw)
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		if strings.EqualFold(u.Host, "wsl.localhost") || strings.EqualFold(u.Host, "wsl$") {
			return `\\` + u.Host + strings.ReplaceAll(p, "/", `\`), nil
		}
		return "", fmt.Errorf("%w: remote file URI host %q rejected", ErrUnsafeLink, u.Host)
	}
	return stripLeadingSlashWindowsDrive(p), nil
}

func stripLeadingSlashWindowsDrive(p string) string {
	if len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' {
		return p[1:]
	}
	return p
}

func resolveHostAndNativePaths(
	rawPath, cwd string,
	host workspace.Host,
	mapper workspace.PathMapper,
) (hostPath, nativePath string, err error) {
	kind := workspace.ClassifyPath(rawPath)
	switch host.Kind {
	case workspace.HostWSL:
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

	default:
		switch kind {
		case workspace.PathWindowsUNC:
			return "", "", fmt.Errorf("%w: remote UNC share %q rejected on local host", ErrUnsafeLink, rawPath)
		case workspace.PathWindowsExtendedUNC:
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
	switch workspace.ClassifyPath(cwd) {
	case workspace.PathWindowsNative:
		joined := strings.TrimRight(strings.ReplaceAll(cwd, `\`, "/"), "/") + "/" +
			strings.ReplaceAll(rel, `\`, "/")
		return cleanWindowsDrivePath(joined), nil
	case workspace.PathLinux:
		return path.Clean(path.Join(cwd, strings.ReplaceAll(rel, `\`, "/"))), nil
	default:
		return filepath.Clean(filepath.Join(cwd, rel)), nil
	}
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
