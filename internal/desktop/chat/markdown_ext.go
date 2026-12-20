package chat

import (
	"container/list"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"
)

const (
	// DefaultImageLRUCapacity bounds cached markdown images per chat view.
	DefaultImageLRUCapacity = 64
	// DefaultOversizeParagraphBytes thresholds plain-text downgrade for static rows.
	DefaultOversizeParagraphBytes = 32 << 10

	markdownImageMaxHeightPX float32 = 384
	codeCopyConfirmDuration          = 1500 * time.Millisecond
)

type imageLRUEntry struct {
	url string
	src ui.ImageSource
}

// ImageLRU bounds markdown.Options' internal sync.Map image cache by calling
// Options.SetImage(url, nil) on eviction.
type ImageLRU struct {
	mu      sync.Mutex
	cap     int
	opts    *markdown.Options
	order   *list.List
	entries map[string]*list.Element
	subs    map[string]map[int]func(ui.ImageSource)
	nextSub int
	loading map[string]bool
}

// NewImageLRU constructs a bounded LRU image cache attached to opts.
func NewImageLRU(opts *markdown.Options, capacity int) *ImageLRU {
	if capacity <= 0 {
		capacity = DefaultImageLRUCapacity
	}
	return &ImageLRU{
		cap:     capacity,
		opts:    opts,
		order:   list.New(),
		entries: make(map[string]*list.Element, capacity),
	}
}

// BindOptions associates the LRU cache with opts for SetImage notifications.
func (c *ImageLRU) BindOptions(opts *markdown.Options) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.opts = opts
	c.mu.Unlock()
}

// WrapLoadImage wraps an image loader so every decoded URL is tracked in the
// bounded LRU and old URLs are evicted via Options.SetImage(url, nil).
func (c *ImageLRU) WrapLoadImage(
	loader func(url string) (ui.ImageSource, error),
) func(url string) (ui.ImageSource, error) {
	if loader == nil {
		return nil
	}
	return func(url string) (ui.ImageSource, error) {
		src, err := loader(url)
		if err != nil || src == nil {
			return src, err
		}
		c.Put(url, src)
		return src, nil
	}
}

// Get returns a cached decoded image for url, or nil if absent.
func (c *ImageLRU) Get(url string) ui.ImageSource {
	if c == nil || url == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[url]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*imageLRUEntry).src
	}
	return nil
}

func (c *ImageLRU) subscribe(url string, fn func(ui.ImageSource)) func() {
	if c == nil || url == "" || fn == nil {
		return func() {}
	}
	c.mu.Lock()
	if c.subs == nil {
		c.subs = make(map[string]map[int]func(ui.ImageSource))
	}
	byURL := c.subs[url]
	if byURL == nil {
		byURL = make(map[int]func(ui.ImageSource))
		c.subs[url] = byURL
	}
	id := c.nextSub
	c.nextSub++
	byURL[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		if m := c.subs[url]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(c.subs, url)
			}
		}
		c.mu.Unlock()
	}
}

func (c *ImageLRU) beginLoad(url string) bool {
	if c == nil || url == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loading == nil {
		c.loading = make(map[string]bool)
	}
	if c.loading[url] {
		return false
	}
	c.loading[url] = true
	return true
}

func (c *ImageLRU) endLoad(url string) {
	if c == nil || url == "" {
		return
	}
	c.mu.Lock()
	delete(c.loading, url)
	c.mu.Unlock()
}

// Put records a decoded image for url, evicting the least-recently used entry
// and releasing its reference inside markdown.Options when over capacity.
func (c *ImageLRU) Put(url string, src ui.ImageSource) []string {
	if c == nil || url == "" || src == nil {
		return nil
	}
	c.mu.Lock()
	var evicted []string
	if elem, ok := c.entries[url]; ok {
		ent := elem.Value.(*imageLRUEntry)
		ent.src = src
		c.order.MoveToFront(elem)
	} else {
		elem := c.order.PushFront(&imageLRUEntry{url: url, src: src})
		c.entries[url] = elem
		for c.order.Len() > c.cap {
			back := c.order.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*imageLRUEntry)
			c.order.Remove(back)
			delete(c.entries, ent.url)
			evicted = append(evicted, ent.url)
		}
	}
	opts := c.opts
	var notify []func(ui.ImageSource)
	if m := c.subs[url]; len(m) > 0 {
		notify = make([]func(ui.ImageSource), 0, len(m))
		for _, fn := range m {
			notify = append(notify, fn)
		}
	}
	c.mu.Unlock()

	if opts != nil {
		opts.SetImage(url, src)
		for _, oldURL := range evicted {
			opts.SetImage(oldURL, nil)
		}
	}
	for _, fn := range notify {
		fn(src)
	}
	return evicted
}

// Len returns the number of cached image entries currently retained.
func (c *ImageLRU) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Clear evicts all tracked URLs from markdown.Options.
func (c *ImageLRU) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	urls := make([]string, 0, len(c.entries))
	for u := range c.entries {
		urls = append(urls, u)
	}
	c.order.Init()
	clear(c.entries)
	clear(c.loading)
	opts := c.opts
	c.mu.Unlock()

	if opts != nil {
		for _, u := range urls {
			opts.SetImage(u, nil)
		}
		unregisterChatMarkdownMeta(opts)
	}
}

type chatMarkdownMeta struct {
	tokens kit.Tokens
	scale  int
	state  *SessionState
}

var (
	chatMarkdownMetaMu sync.RWMutex
	chatMarkdownMetas  = make(map[*markdown.Options]*chatMarkdownMeta)
)

func registerChatMarkdownMeta(opts *markdown.Options, t kit.Tokens, scale int) {
	if opts == nil {
		return
	}
	chatMarkdownMetaMu.Lock()
	meta := chatMarkdownMetas[opts]
	if meta == nil {
		meta = &chatMarkdownMeta{}
		chatMarkdownMetas[opts] = meta
	}
	meta.tokens = t
	meta.scale = ClampFontScale(scale)
	chatMarkdownMetaMu.Unlock()
}

func unregisterChatMarkdownMeta(opts *markdown.Options) {
	if opts == nil {
		return
	}
	chatMarkdownMetaMu.Lock()
	delete(chatMarkdownMetas, opts)
	chatMarkdownMetaMu.Unlock()
}

// BindChatMarkdownLightbox binds state to opts so clickable markdown images
// open in state's native image lightbox or gallery.
func BindChatMarkdownLightbox(opts *markdown.Options, state *SessionState) {
	if opts == nil || state == nil {
		return
	}
	chatMarkdownMetaMu.Lock()
	meta := chatMarkdownMetas[opts]
	if meta == nil {
		meta = &chatMarkdownMeta{scale: DefaultFontScale}
		chatMarkdownMetas[opts] = meta
	}
	meta.state = state
	chatMarkdownMetaMu.Unlock()
}

func lookupMarkdownLightboxState(opts *markdown.Options) *SessionState {
	if opts == nil {
		return nil
	}
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[opts]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return nil
	}
	return meta.state
}

func currentMarkdownScale(opts *markdown.Options, fallback int) int {
	if opts == nil {
		return ClampFontScale(fallback)
	}
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[opts]
	chatMarkdownMetaMu.RUnlock()
	if meta != nil && meta.scale > 0 {
		return ClampFontScale(meta.scale)
	}
	return ClampFontScale(fallback)
}

func updateMarkdownScale(t kit.Tokens, opts *markdown.Options, scale int) {
	clamped := ClampFontScale(scale)
	if opts == nil {
		return
	}
	chatMarkdownMetaMu.Lock()
	if meta := chatMarkdownMetas[opts]; meta != nil {
		meta.scale = clamped
	}
	chatMarkdownMetaMu.Unlock()
	if opts.Theme != nil {
		ct := resolveChatTokens(t, clamped)
		opts.Theme.FontSize = ct.BodySize
	}
}

var knownInlineCodeFileExts = map[string]bool{
	".astro": true, ".bash": true, ".bat": true, ".c": true, ".cc": true,
	".cfg": true, ".cjs": true, ".clj": true, ".cmake": true, ".cmd": true,
	".conf": true, ".cpp": true, ".cs": true, ".css": true, ".csv": true,
	".cts": true, ".cue": true, ".cxx": true, ".dart": true, ".diff": true,
	".env": true, ".erl": true, ".ets": true, ".ex": true, ".exs": true,
	".fish": true, ".fs": true, ".gif": true, ".glsl": true, ".go": true,
	".gql": true, ".graphql": true, ".groovy": true, ".h": true, ".hcl": true,
	".hlsl": true, ".hpp": true, ".hs": true, ".htm": true, ".html": true,
	".ico": true, ".ini": true, ".iss": true, ".java": true, ".jl": true,
	".jpeg": true, ".jpg": true, ".js": true, ".json": true, ".json5": true,
	".jsonc": true, ".jsonl": true, ".jsx": true, ".kt": true, ".kts": true,
	".less": true, ".lock": true, ".log": true, ".lua": true, ".md": true,
	".mdx": true, ".mjs": true, ".ml": true, ".mod": true, ".mts": true,
	".nix": true, ".patch": true, ".pdf": true, ".php": true, ".pl": true,
	".pm": true, ".png": true, ".prisma": true, ".proto": true, ".ps1": true,
	".psd1": true, ".psm1": true, ".py": true, ".r": true, ".rb": true,
	".rs": true, ".sass": true, ".scala": true, ".scss": true, ".sh": true,
	".sol": true, ".sql": true, ".sum": true, ".sv": true, ".svelte": true,
	".svg": true, ".swift": true, ".tex": true, ".tf": true, ".toml": true,
	".ts": true, ".tsv": true, ".tsx": true, ".txt": true, ".typ": true,
	".v": true, ".vb": true, ".vhd": true, ".vhdl": true, ".vue": true,
	".wasm": true, ".wat": true, ".webp": true, ".wgsl": true, ".xml": true,
	".yaml": true, ".yml": true, ".zig": true, ".zsh": true,
}

func isVersionStem(stem string) bool {
	if stem == "" {
		return false
	}
	s := stem
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
		if s == "" {
			return false
		}
	}
	hasDigit := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= '0' && ch <= '9' {
			hasDigit = true
			continue
		}
		if ch == '.' || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return hasDigit
}

func isCleanFileExt(ext string) bool {
	if len(ext) < 2 || len(ext) > 10 || ext[0] != '.' {
		return false
	}
	hasLetter := false
	for _, r := range ext[1:] {
		if unicode.IsLetter(r) {
			hasLetter = true
			continue
		}
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return hasLetter
}

func hasDisallowedPathChars(pathPart string) bool {
	if strings.Contains(pathPart, "://") {
		return true
	}
	if strings.ContainsAny(pathPart, "()[]{}<>\"'`,;=!@$&|^%*?") {
		return true
	}
	if idx := strings.IndexByte(pathPart, ':'); idx >= 0 {
		isWinDrive := idx == 1 && len(pathPart) > 2 &&
			((pathPart[0] >= 'a' && pathPart[0] <= 'z') || (pathPart[0] >= 'A' && pathPart[0] <= 'Z')) &&
			(pathPart[2] == '\\' || pathPart[2] == '/')
		if !isWinDrive || strings.IndexByte(pathPart[2:], ':') >= 0 {
			return true
		}
	}
	return false
}

// DetectInlineCodePath recognizes inline code references like "pkg/foo.go:42"
// and splits them into a file path and optional 1-based line number while
// rejecting non-file dotted identifiers such as "fmt.Println" or "v1.2.3".
func DetectInlineCodePath(code string) (string, int, bool) {
	raw := strings.TrimSpace(code)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", 0, false
	}
	pathPart := raw
	lineNum := 0
	if idx := strings.LastIndexByte(raw, ':'); idx > 1 {
		tail := raw[idx+1:]
		if n, err := strconv.Atoi(tail); err == nil && n > 0 {
			lineNum = n
			pathPart = raw[:idx]
			if idx2 := strings.LastIndexByte(pathPart, ':'); idx2 > 1 {
				if n2, err2 := strconv.Atoi(pathPart[idx2+1:]); err2 == nil && n2 > 0 {
					lineNum = n2
					pathPart = pathPart[:idx2]
				}
			}
		}
	}
	if pathPart == "" || hasDisallowedPathChars(pathPart) {
		return "", 0, false
	}
	lastCh := pathPart[len(pathPart)-1]
	if lastCh == '/' || lastCh == '\\' || lastCh == '.' {
		return "", 0, false
	}
	hasSep := strings.ContainsAny(pathPart, `/\`)
	hasPrefix := strings.HasPrefix(pathPart, "./") ||
		strings.HasPrefix(pathPart, "../") ||
		strings.HasPrefix(pathPart, "~/") ||
		strings.HasPrefix(pathPart, `.\`) ||
		strings.HasPrefix(pathPart, `..\`)
	base := pathPart
	if i := strings.LastIndexAny(pathPart, `/\`); i >= 0 {
		base = pathPart[i+1:]
	}
	ext := filepath.Ext(base)
	if !isCleanFileExt(ext) {
		return "", 0, false
	}
	stem := strings.TrimSuffix(base, ext)
	if hasSep || hasPrefix {
		if stem == "" && !hasPrefix && !knownInlineCodeFileExts[strings.ToLower(ext)] {
			return "", 0, false
		}
		return pathPart, lineNum, true
	}
	if stem == "" || isVersionStem(stem) {
		return "", 0, false
	}
	if !knownInlineCodeFileExts[strings.ToLower(ext)] {
		return "", 0, false
	}
	return pathPart, lineNum, true
}

func isRunnableCodeLanguage(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "sh", "bash", "zsh", "shell", "pwsh", "powershell", "ps1", "cmd", "bat", "fish":
		return true
	default:
		return false
	}
}

func extractCodeBlockFileTarget(info string) (string, int, bool) {
	fields := strings.Fields(info)
	for _, f := range fields[min(1, len(fields)):] {
		cleaned := strings.TrimPrefix(f, "path=")
		cleaned = strings.TrimPrefix(cleaned, "file=")
		cleaned = strings.Trim(cleaned, `"'`)
		if p, ln, ok := DetectInlineCodePath(cleaned); ok {
			return p, ln, true
		}
	}
	return "", 0, false
}

var codeFenceLabels = map[string]string{
	"arkts":         "ArkTS",
	"asm":           "Assembly",
	"assembly":      "Assembly",
	"astro":         "Astro",
	"bash":          "Shell",
	"bat":           "Batch",
	"batch":         "Batch",
	"c":             "C",
	"c++":           "C++",
	"cc":            "C++",
	"cjs":           "JavaScript",
	"clj":           "Clojure",
	"clojure":       "Clojure",
	"cmake":         "CMake",
	"cmd":           "Batch",
	"coffee":        "CoffeeScript",
	"coffeescript":  "CoffeeScript",
	"cpp":           "C++",
	"cs":            "C#",
	"csharp":        "C#",
	"css":           "CSS",
	"csv":           "CSV",
	"cts":           "TypeScript",
	"cue":           "CUE",
	"cxx":           "C++",
	"dart":          "Dart",
	"diff":          "Diff",
	"docker":        "Dockerfile",
	"dockerfile":    "Dockerfile",
	"dotenv":        "dotenv",
	"elisp":         "Emacs Lisp",
	"elixir":        "Elixir",
	"elm":           "Elm",
	"env":           "dotenv",
	"erl":           "Erlang",
	"erlang":        "Erlang",
	"ets":           "ArkTS",
	"ex":            "Elixir",
	"exs":           "Elixir",
	"fish":          "Fish",
	"fortran":       "Fortran",
	"fs":            "F#",
	"fsharp":        "F#",
	"glsl":          "GLSL",
	"go":            "Go",
	"golang":        "Go",
	"gql":           "GraphQL",
	"graphql":       "GraphQL",
	"groovy":        "Groovy",
	"h":             "C",
	"handlebars":    "Handlebars",
	"haskell":       "Haskell",
	"hbs":           "Handlebars",
	"hcl":           "HCL",
	"hlsl":          "HLSL",
	"hpp":           "C++",
	"hs":            "Haskell",
	"htm":           "HTML",
	"html":          "HTML",
	"http":          "HTTP",
	"ini":           "INI",
	"j2":            "Jinja",
	"java":          "Java",
	"javascript":    "JavaScript",
	"jinja":         "Jinja",
	"jinja2":        "Jinja",
	"jl":            "Julia",
	"js":            "JavaScript",
	"json":          "JSON",
	"json5":         "JSON5",
	"jsonc":         "JSONC",
	"jsonl":         "JSONL",
	"jsx":           "JSX",
	"julia":         "Julia",
	"kotlin":        "Kotlin",
	"kt":            "Kotlin",
	"kts":           "Kotlin",
	"latex":         "LaTeX",
	"less":          "Less",
	"lisp":          "Lisp",
	"lua":           "Lua",
	"make":          "Makefile",
	"makefile":      "Makefile",
	"markdown":      "Markdown",
	"matlab":        "MATLAB",
	"md":            "Markdown",
	"mdx":           "MDX",
	"mermaid":       "Mermaid",
	"mjs":           "JavaScript",
	"ml":            "OCaml",
	"mts":           "TypeScript",
	"nginx":         "Nginx",
	"nim":           "Nim",
	"nix":           "Nix",
	"objc":          "Objective-C",
	"objective-c":   "Objective-C",
	"objective-cpp": "Objective-C++",
	"ocaml":         "OCaml",
	"odin":          "Odin",
	"patch":         "Diff",
	"perl":          "Perl",
	"php":           "PHP",
	"pl":            "Perl",
	"plain":         "Plain text",
	"plaintext":     "Plain text",
	"powershell":    "PowerShell",
	"prisma":        "Prisma",
	"properties":    "Properties",
	"proto":         "Protobuf",
	"protobuf":      "Protobuf",
	"ps":            "PowerShell",
	"ps1":           "PowerShell",
	"pug":           "Pug",
	"pwsh":          "PowerShell",
	"py":            "Python",
	"python":        "Python",
	"r":             "R",
	"rb":            "Ruby",
	"regex":         "RegExp",
	"regexp":        "RegExp",
	"rs":            "Rust",
	"ruby":          "Ruby",
	"rust":          "Rust",
	"sass":          "Sass",
	"scala":         "Scala",
	"scheme":        "Scheme",
	"scss":          "SCSS",
	"sh":            "Shell",
	"shell":         "Shell",
	"shellscript":   "Shell",
	"sol":           "Solidity",
	"solidity":      "Solidity",
	"sql":           "SQL",
	"svelte":        "Svelte",
	"svg":           "XML",
	"swift":         "Swift",
	"terraform":     "Terraform",
	"tex":           "TeX",
	"text":          "Plain text",
	"tf":            "Terraform",
	"toml":          "TOML",
	"ts":            "TypeScript",
	"tsv":           "TSV",
	"tsx":           "TSX",
	"txt":           "Plain text",
	"typescript":    "TypeScript",
	"typst":         "Typst",
	"vb":            "Visual Basic",
	"verilog":       "Verilog",
	"vhdl":          "VHDL",
	"vim":           "Vim Script",
	"viml":          "Vim Script",
	"vue":           "Vue",
	"wasm":          "WebAssembly",
	"wat":           "WebAssembly",
	"wgsl":          "WGSL",
	"xml":           "XML",
	"yaml":          "YAML",
	"yml":           "YAML",
	"zig":           "Zig",
	"zsh":           "Shell",
}

func codeFenceLanguageLabel(rawLang string) string {
	trimmed := strings.TrimSpace(rawLang)
	if trimmed == "" {
		return ""
	}
	if label, ok := codeFenceLabels[strings.ToLower(trimmed)]; ok {
		return label
	}
	return trimmed
}

func buildChatMarkdownTheme(ct chatTokens, plain bool) *markdown.Theme {
	mt := declarative.BuildMarkdownTheme(ct.Tokens)
	mt.FontSize = ct.BodySize
	if ct.UIFontFamily != "" {
		mt.Font = ct.UIFontFamily
	}
	if ct.MonoFontFamily != "" {
		mt.CodeFont = ct.MonoFontFamily
	}
	mt.LineHeight = 1.5
	mt.BlockSpacing = 0.77
	mt.ItemSpacing = 0.23
	mt.CodeSize = 0.88
	mt.InlineCodeSize = 0.88
	mt.CodeLineHeight = 1.38
	mt.StrongWeight = s.Semibold
	mt.QuoteBarWidth = 2
	mt.QuoteBar = ct.HairlineStrong
	mt.Rule = ct.HairlineSubtle
	mt.TableBorder = ct.HairlineSubtle
	mt.TableHeader = ct.CodeBG
	mt.TableStripe = s.Color{}
	mt.CodeBlockBackground = ct.CodeBG
	mt.CodeBlockBorder = ct.HairlineSubtle
	mt.CodeBlockRadius = ChatRadiusLG
	mt.CodeBlockPadding = 0.85
	mt.Mark = ct.SelectionBG
	mt.Checkbox = ct.PrimaryFill

	importantRGBA := theme.RGBA{R: 0xAB, G: 0x7D, B: 0xF8, A: 255}
	if ct.IsLight {
		importantRGBA = theme.RGBA{R: 0x82, G: 0x50, B: 0xDF, A: 255}
	}
	importantInk := kit.Color(
		theme.ForegroundColorWithMinimumContrast(importantRGBA, ct.CanvasRGBA, theme.MinContrastText),
	)
	mt.Alerts = [5]markdown.Color{
		ct.LinkInk,
		ct.SuccessInk,
		importantInk,
		ct.WarnInk,
		ct.ErrorInk,
	}

	headingSizes := [6]float32{1.2857, 1.1429, 1.0714, 1.0, 1.0, 1.0}
	if plain {
		mt.Text = ct.MutedInk
		mt.Strong = ct.MutedInk
		mt.Muted = ct.HintInk
		mt.QuoteText = ct.HintInk
		mt.Link = ct.MutedInk
		mt.Code = ct.MutedInk
		mt.CodeBackground = ct.SubtleFill
		mt.CodeColors = buildPlainCodeColors(ct)
		for i, sz := range headingSizes {
			mt.Headings[i] = markdown.HeadingStyle{
				Size:   sz,
				Weight: s.Semibold,
				Color:  ct.MutedInk,
				Top:    1.54,
				Bottom: 0.77,
			}
		}
		return mt
	}

	mt.Text = ct.BodyInk
	mt.Strong = ct.StrongInk
	mt.Muted = ct.MutedInk
	mt.QuoteText = ct.MutedInk
	mt.Link = ct.LinkInk
	mt.Code = ct.BodyInk
	mt.CodeBackground = ct.InlineCodeBG
	mt.CodeColors = buildChatCodeColors(ct.Tokens.Palette)
	for i, sz := range headingSizes {
		mt.Headings[i] = markdown.HeadingStyle{
			Size:   sz,
			Weight: s.Semibold,
			Color:  ct.StrongInk,
			Top:    1.54,
			Bottom: 0.77,
		}
	}
	return mt
}

// BuildChatPlainMarkdownOptions constructs muted *markdown.Options with
// unhighlighted plain code blocks for reasoning and system disclosure bodies.
func BuildChatPlainMarkdownOptions(tokens kit.Tokens, scale int) *markdown.Options {
	ct := resolveChatTokens(tokens, scale)
	mt := buildChatMarkdownTheme(ct, true)
	opts := &markdown.Options{
		Theme:              mt,
		PreserveLineBreaks: true,
	}
	registerChatMarkdownMeta(opts, ct.Tokens, ct.FontScale)
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(ct.Tokens, opts, b, nil, true)
	}
	opts.Math = func(tex string) {
		renderChatMathBlock(ct.Tokens, opts, tex, true)
	}
	return opts
}

// BuildChatMarkdownOptions constructs *markdown.Options reusing
// Orca-aligned chatTokens, CodeLink, custom CodeBlock actions, Math display,
// clickable Markdown images, and a bounded ImageLRU cache.
func BuildChatMarkdownOptions(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	onCopyFeedback func(string),
) (*markdown.Options, *ImageLRU) {
	return buildChatMarkdownOptionsWithLoader(tokens, fontScale, actions, nil, nil, onCopyFeedback)
}

func buildChatMarkdownOptionsWithLoader(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	_ func(string),
) (*markdown.Options, *ImageLRU) {
	ct := resolveChatTokens(tokens, fontScale)
	t := ct.Tokens
	mt := buildChatMarkdownTheme(ct, false)

	opts := &markdown.Options{
		Theme:              mt,
		PreserveLineBreaks: true,
		CodeLink: func(code string) (string, bool) {
			p, ln, ok := DetectInlineCodePath(code)
			if !ok {
				return "", false
			}
			if ln > 0 {
				return "neowarp-file:" + p + ":" + strconv.Itoa(ln), true
			}
			return "neowarp-file:" + p, true
		},
		OnLink: func(dest string) {
			if strings.HasPrefix(dest, "neowarp-file:") {
				rest := strings.TrimPrefix(dest, "neowarp-file:")
				p, ln, ok := DetectInlineCodePath(rest)
				if !ok {
					p = rest
				}
				if actions != nil {
					actions.OpenFile(p, ln)
				}
				return
			}
			if c := ui.Current(); c != nil {
				c.OpenURL(dest)
			}
		},
	}
	registerChatMarkdownMeta(opts, t, ct.FontScale)

	if cache == nil {
		cache = NewImageLRU(opts, DefaultImageLRUCapacity)
	} else {
		cache.BindOptions(opts)
	}
	if loadImage != nil {
		opts.LoadImage = cache.WrapLoadImage(loadImage)
	}
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(t, opts, b, actions, false)
	}
	opts.Math = func(tex string) {
		renderChatMathBlock(t, opts, tex, false)
	}
	opts.Block = func(d *parser.Document, i int) bool {
		return renderChatMarkdownImageBlock(t, opts, cache, loadImage, d, i)
	}
	opts.Preview = func(dest string) func(tip ui.Element) {
		return buildMarkdownLinkPreview(t, opts, cache, dest)
	}
	return opts, cache
}

func resolveCodeBlockBGRGBA(ct chatTokens) theme.RGBA {
	if ct.IsLight {
		return theme.RGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 255}
	}
	_, _, _, codeRGBA, _, _, _, _, _, _ := resolveDarkChatSurfaces(ct.Tokens.Palette)
	return codeRGBA
}

func buildPlainCodeColors(ct chatTokens) *markdown.CodeColors {
	cc := &markdown.CodeColors{Text: ct.MutedInk}
	cc.Tokens[syntax.TokenComment].Italic = true
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true
	return cc
}

func buildChatCodeColors(p theme.DerivedPalette) *markdown.CodeColors {
	ct := resolveChatTokens(kit.Tokens{Palette: p}, DefaultFontScale)
	bg := resolveCodeBlockBGRGBA(ct)
	if ct.IsLight && p.Surface1.A > 0 {
		bg = p.Surface1.Solid()
	}
	legible := func(r, g, b uint8) s.Color {
		c := theme.RGBA{R: r, G: g, B: b, A: 255}
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c, bg, theme.MinContrastText))
	}
	cc := &markdown.CodeColors{
		Text: ct.BodyInk,
	}
	if ct.IsLight {
		cc.Tokens[syntax.TokenKeyword].Color = legible(0xAF, 0x00, 0xDB)
		cc.Tokens[syntax.TokenOperator].Color = legible(0x38, 0x3A, 0x42)
		cc.Tokens[syntax.TokenType].Color = legible(0x26, 0x7F, 0x99)
		cc.Tokens[syntax.TokenFunction].Color = legible(0x79, 0x5E, 0x26)
		cc.Tokens[syntax.TokenMeta].Color = legible(0xAF, 0x00, 0xDB)
		cc.Tokens[syntax.TokenProperty].Color = legible(0x00, 0x10, 0x80)
		cc.Tokens[syntax.TokenConstant].Color = legible(0x00, 0x70, 0xC1)
		cc.Tokens[syntax.TokenNumber].Color = legible(0x09, 0x86, 0x58)
		cc.Tokens[syntax.TokenAttribute].Color = legible(0x00, 0x70, 0xC1)
		cc.Tokens[syntax.TokenString].Color = legible(0xA3, 0x15, 0x15)
		cc.Tokens[syntax.TokenEscape].Color = legible(0xB5, 0x47, 0x08)
		cc.Tokens[syntax.TokenRegexp].Color = legible(0x81, 0x1F, 0x3F)
		cc.Tokens[syntax.TokenTag].Color = legible(0x80, 0x00, 0x00)
		cc.Tokens[syntax.TokenComment].Color = legible(0x6A, 0x73, 0x7D)
		cc.Tokens[syntax.TokenCode].Color = legible(0x09, 0x86, 0x58)
		cc.Tokens[syntax.TokenHeading].Color = legible(0x09, 0x4D, 0x9C)
		cc.Tokens[syntax.TokenLink].Color = legible(0x09, 0x4D, 0x9C)
	} else {
		cc.Tokens[syntax.TokenKeyword].Color = legible(0xC5, 0x86, 0xC0)
		cc.Tokens[syntax.TokenOperator].Color = legible(0xD4, 0xD4, 0xD4)
		cc.Tokens[syntax.TokenType].Color = legible(0x4E, 0xC9, 0xB0)
		cc.Tokens[syntax.TokenFunction].Color = legible(0xDC, 0xDC, 0xAA)
		cc.Tokens[syntax.TokenMeta].Color = legible(0xC5, 0x86, 0xC0)
		cc.Tokens[syntax.TokenProperty].Color = legible(0x9C, 0xDC, 0xFE)
		cc.Tokens[syntax.TokenConstant].Color = legible(0x4F, 0xC1, 0xFF)
		cc.Tokens[syntax.TokenNumber].Color = legible(0xB5, 0xCE, 0xA8)
		cc.Tokens[syntax.TokenAttribute].Color = legible(0x9C, 0xDC, 0xFE)
		cc.Tokens[syntax.TokenString].Color = legible(0xCE, 0x91, 0x78)
		cc.Tokens[syntax.TokenEscape].Color = legible(0xD7, 0xBA, 0x7D)
		cc.Tokens[syntax.TokenRegexp].Color = legible(0xD1, 0x69, 0x69)
		cc.Tokens[syntax.TokenTag].Color = legible(0x56, 0x9C, 0xD6)
		cc.Tokens[syntax.TokenComment].Color = legible(0x8A, 0x91, 0x99)
		cc.Tokens[syntax.TokenCode].Color = legible(0xCE, 0x91, 0x78)
		cc.Tokens[syntax.TokenHeading].Color = ct.LinkInk
		cc.Tokens[syntax.TokenLink].Color = ct.LinkInk
	}
	cc.Tokens[syntax.TokenComment].Italic = true
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenInserted].Color = ct.SuccessInk
	cc.Tokens[syntax.TokenDeleted].Color = ct.ErrorInk
	cc.Tokens[syntax.TokenInvalid].Color = ct.ErrorInk
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true
	return cc
}

func chatMonoMicroAttrs(t kit.Tokens, text string) s.Attr {
	clean := strings.NewReplacer("\u00b7", " ", "\u2212", "-", "\u2026", "...", "\u2192", "->").Replace(text)
	return kit.MonoMicroAttrs(t, clean)
}

func codeIconButton(
	ct chatTokens,
	label, tooltip string,
	onClick func(),
	content func(),
	extra ...s.Attr,
) ui.Element {
	attrs := make([]s.Attr, 0, 12+len(extra))
	attrs = append(attrs,
		s.Size(24),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ChatRadiusMD),
		s.Background(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.TextColor(ct.MutedInk),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		ct.focusRingAttr(),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().
		Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func renderChatCodeBlock(
	t kit.Tokens,
	opts *markdown.Options,
	b *markdown.CodeBlockView,
	actions ChatActions,
	plain bool,
) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	c := ui.Current()
	wrapped := ui.NewSignal(false)
	copied := ui.NewSignal(false)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})

	filePath, fileLine, hasFile := extractCodeBlockFileTarget(b.Info)
	friendlyLang := codeFenceLanguageLabel(b.Language)
	hasLang := friendlyLang != "" || hasFile
	ariaLabel := friendlyLang
	if ariaLabel == "" {
		ariaLabel = "code"
	}

	renderActions := func(includeExtras bool) {
		if includeExtras && !plain && hasFile && actions != nil {
			codeIconButton(ct, "Open file "+filePath, "Open "+filePath, func() {
				actions.OpenFile(filePath, fileLine)
			}, func() {
				icons.Render(icons.ExternalLink, 14)
			})
		}
		if includeExtras && !plain && isRunnableCodeLanguage(b.Language) && actions != nil {
			codeIconButton(ct, "Run code in terminal", "Run in terminal", func() {
				actions.RunInTerminal(ui.Untrack(b.Code), b.Language)
			}, func() {
				icons.Render(icons.Terminal, 14)
			})
		}
		codeIconButton(ct, "Toggle line wrap", "Wrap lines", func() {
			wrapped.Set(!wrapped.Peek())
		}, func() {
			icons.Render(icons.WordWrap, 14)
		}, s.When(wrapped, s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk)))

		codeIconButton(ct, "Copy code", "Copy code", func() {
			text := ui.Untrack(b.Code)
			if c != nil {
				c.WriteClipboard(text)
			}
			copied.Set(true)
			if cancel != nil {
				cancel()
			}
			if c != nil {
				cancel = c.After(codeCopyConfirmDuration, func() { copied.Set(false) })
			}
		}, func() {
			ui.Show(copied, func() {
				icons.Render(icons.Check, 14)
			}, func() {
				icons.Render(icons.Copy, 14)
			})
		}, s.When(copied, s.TextColor(ct.SuccessInk)))
	}

	box := ui.Column().Group().Role(ui.RoleGroup).Label("Code block "+ariaLabel).Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusLG),
		s.Overflow(s.Clip),
	)
	box.Children(func() {
		if hasLang {
			ui.Row().Style(
				s.Width(s.Fill),
				s.MinHeight(30),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(6, 8, 2, 12),
			).Children(func() {
				if friendlyLang != "" {
					ui.Text(friendlyLang).Style(
						ct.sansStyle(ct.scaled(12), s.Regular),
						s.TextColor(ct.MutedInk),
						s.SingleLine(true),
						s.NoShrink(true),
					)
				}
				if hasFile {
					ui.Text(filePath).Style(
						ct.sansStyle(ct.scaled(12), s.Regular),
						s.TextColor(ct.HintInk),
						s.SingleLine(true),
						s.MinWidth(0),
						s.Shrink(1),
					)
				}
				ui.Spacer()
				ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
					renderActions(true)
				})
			})
		}

		bodyWrapAttrs := []s.Attr{s.Width(s.Fill)}
		if !hasLang {
			bodyWrapAttrs = append(bodyWrapAttrs, s.Padding(6, 64, 0, 0))
		}
		ui.Box().Style(bodyWrapAttrs...).Children(func() {
			ui.Dynamic(func() {
				wrap := wrapped.Get()
				if opts != nil {
					prev := opts.WrapCode
					opts.WrapCode = wrap
					b.Body()
					opts.WrapCode = prev
					return
				}
				b.Body()
			})
		})

		if !hasLang {
			ui.Row().Style(
				s.Position(s.Absolute),
				s.Top(6),
				s.Right(8),
				s.Align(s.Center),
				s.Gap(2),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
				s.When(copied, s.Opacity(1)),
				s.When(wrapped, s.Opacity(1)),
			).Children(func() {
				renderActions(false)
			})
		}
	})
}

func renderChatMathBlock(t kit.Tokens, opts *markdown.Options, tex string, plain bool) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	c := ui.Current()
	copied := ui.NewSignal(false)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	trimmed := strings.TrimSpace(tex)
	ink := ct.StrongInk
	if plain {
		ink = ct.MutedInk
	}

	ui.Column().Group().Role(ui.RoleGroup).Label("Display math").Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusLG),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(12, 44, 12, 16),
			s.Overflow(s.ScrollX),
			s.Align(s.Center),
		).Children(func() {
			ui.Box().Style(
				s.Grow(1),
				s.Align(s.Center),
				s.Justify(s.Center),
			).Children(func() {
				ui.Text(trimmed).Style(
					ct.monoStyle(ct.CodeSize),
					s.TextColor(ink),
					s.NoWrap(true),
				)
			})
		})

		ui.Row().Style(
			s.Position(s.Absolute),
			s.Top(6),
			s.Right(8),
			s.Opacity(0),
			s.GroupHover(s.Opacity(1)),
			s.GroupFocusWithin(s.Opacity(1)),
			s.When(copied, s.Opacity(1)),
		).Children(func() {
			codeIconButton(ct, "Copy TeX", "Copy TeX", func() {
				if c != nil {
					c.WriteClipboard(trimmed)
				}
				copied.Set(true)
				if cancel != nil {
					cancel()
				}
				if c != nil {
					cancel = c.After(codeCopyConfirmDuration, func() { copied.Set(false) })
				}
			}, func() {
				ui.Show(copied, func() {
					icons.Render(icons.Check, 14)
				}, func() {
					icons.Render(icons.Copy, 14)
				})
			}, s.When(copied, s.TextColor(ct.SuccessInk)))
		})
	})
}

type chatMarkdownImageRef struct {
	dest    string
	alt     string
	title   string
	pending bool
}

func isImagesOnlyParagraph(in []parser.Inline) ([]chatMarkdownImageRef, bool) {
	var refs []chatMarkdownImageRef
	for k := 0; k < len(in); k = in[k].Next {
		n := &in[k]
		switch n.Kind {
		case parser.Image:
			refs = append(refs, chatMarkdownImageRef{
				dest:    n.Dest,
				alt:     parser.PlainText(in[k+1 : n.Next]),
				title:   n.Title,
				pending: n.Pending,
			})
		case parser.SoftBreak, parser.LineBreak:
		case parser.Text:
			if strings.TrimSpace(n.Text) != "" {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return refs, len(refs) > 0
}

func collectDocumentImageRefsWithOffset(d *parser.Document, targetBlock int) ([]chatMarkdownImageRef, int) {
	var all []chatMarkdownImageRef
	offset := 0
	for idx := 0; idx < d.Len(); idx++ {
		if d.Block(idx).Kind != parser.Paragraph {
			continue
		}
		if refs, ok := isImagesOnlyParagraph(d.Inlines(idx)); ok {
			if idx == targetBlock {
				offset = len(all)
			}
			all = append(all, refs...)
		}
	}
	return all, offset
}

func markdownImageDimensions(src ui.ImageSource) (float32, float32) {
	switch img := src.(type) {
	case *ui.Bitmap:
		if img == nil {
			return 0, 0
		}
		w, h := img.Size()
		return float32(w), float32(h)
	case *ui.SVG:
		if img == nil {
			return 0, 0
		}
		return img.Size()
	default:
		return 0, 0
	}
}

func buildLightboxImageFromRef(ref chatMarkdownImageRef, src ui.ImageSource) LightboxImage {
	title := strings.TrimSpace(ref.alt)
	if title == "" {
		title = strings.TrimSpace(ref.title)
	}
	path := ""
	if ref.dest != "" && !strings.Contains(ref.dest, "://") && !strings.HasPrefix(ref.dest, "data:") {
		path = strings.TrimPrefix(ref.dest, "file:")
	}
	if title == "" && path != "" {
		title = filepath.Base(path)
	}
	if title == "" {
		title = "Image"
	}
	w, h := markdownImageDimensions(src)
	return LightboxImage{
		Title:    title,
		Path:     path,
		Source:   src,
		NaturalW: w,
		NaturalH: h,
	}
}

func renderChatMarkdownImageBlock(
	t kit.Tokens,
	opts *markdown.Options,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	if d == nil || d.Block(i).Kind != parser.Paragraph {
		return false
	}
	refs, ok := isImagesOnlyParagraph(d.Inlines(i))
	if !ok {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	c := ui.Current()
	docRefs, blockOffset := collectDocumentImageRefsWithOffset(d, i)

	openImage := func(localIdx int, clicked chatMarkdownImageRef, clickedSrc ui.ImageSource) {
		st := lookupMarkdownLightboxState(opts)
		if st == nil {
			return
		}
		if len(docRefs) <= 1 {
			lb := buildLightboxImageFromRef(clicked, clickedSrc)
			st.OpenLightbox(&lb)
			return
		}
		activeIdx := blockOffset + localIdx
		if activeIdx < 0 || activeIdx >= len(docRefs) {
			activeIdx = 0
		}
		gallery := make([]LightboxImage, 0, len(docRefs))
		for idx, ref := range docRefs {
			var src ui.ImageSource
			if idx == activeIdx && clickedSrc != nil {
				src = clickedSrc
			} else if cache != nil {
				src = cache.Get(ref.dest)
			}
			gallery = append(gallery, buildLightboxImageFromRef(ref, src))
		}
		st.OpenLightboxGallery(gallery, activeIdx)
	}

	ui.Column().Style(s.Gap(8), s.Align(s.Start), s.Width(s.Fill)).Children(func() {
		for localIdx, ref := range refs {
			idx := localIdx
			item := ref
			var initial ui.ImageSource
			if cache != nil && !item.pending {
				initial = cache.Get(item.dest)
			}
			imgSig := ui.NewSignal(initial)
			alive := true
			var unsub func()
			if cache != nil && item.dest != "" && !item.pending {
				unsub = cache.subscribe(item.dest, func(src ui.ImageSource) {
					if c != nil {
						c.Post(func() {
							if alive {
								imgSig.Set(src)
							}
						})
					}
				})
			}
			ui.OnCleanup(func() {
				alive = false
				if unsub != nil {
					unsub()
				}
			})
			if initial == nil && !item.pending && item.dest != "" && loadImage != nil {
				if cache == nil || cache.beginLoad(item.dest) {
					dest := item.dest
					go func() {
						src, err := loadImage(dest)
						if cache != nil {
							cache.endLoad(dest)
						}
						if err != nil || src == nil {
							return
						}
						if cache != nil {
							cache.Put(dest, src)
							return
						}
						if c != nil {
							c.Post(func() {
								if alive {
									imgSig.Set(src)
								}
							})
						}
					}()
				}
			}

			tip := strings.TrimSpace(item.title)
			if tip == "" {
				tip = strings.TrimSpace(item.alt)
			}
			ariaLabel := "View image"
			if tip != "" {
				ariaLabel = "View image: " + tip
			} else {
				tip = "View image"
			}

			ui.Show(func() bool { return imgSig.Get() != nil }, func() {
				shown := func() ui.ImageSource {
					if v := imgSig.Get(); v != nil {
						return v
					}
					return imgSig.Peek()
				}
				btn := ui.Box().Role(ui.RoleButton).Label(ariaLabel).Tooltip(tip).Focusable().Style(
					s.MaxWidth(s.Percent(100)),
					s.MaxHeight(markdownImageMaxHeightPX),
					s.Radius(ChatRadiusMD),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Overflow(s.Clip),
					s.Cursor(s.CursorPointer),
					ct.focusRingAttr(),
				)
				btn.OnClick(func() {
					openImage(idx, item, imgSig.Peek())
				})
				btn.Children(func() {
					ui.Image(shown).Fit(ui.Contain).Label(item.alt).Style(
						s.MaxWidth(s.Percent(100)),
						s.MaxHeight(markdownImageMaxHeightPX),
						s.Dynamic(func() s.Attr {
							if w, h := markdownImageDimensions(shown()); w > 0 && h > 0 {
								return s.Of(s.Height(s.Auto), s.AspectRatio(w/h))
							}
							return s.Of()
						}),
					)
				})
			}, func() {
				fallback := strings.TrimSpace(item.alt)
				if fallback == "" {
					fallback = "Image"
				}
				chip := ui.Row().Role(ui.RoleButton).Label(ariaLabel).Focusable().Style(
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(6, 10),
					s.Radius(ChatRadiusMD),
					s.Background(ct.CodeBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorPointer),
					ct.focusRingAttr(),
				)
				chip.OnClick(func() {
					openImage(idx, item, nil)
				})
				chip.Children(func() {
					icons.Render(icons.Image, 14)
					ui.Text(fallback).Style(ct.sansStyle(ct.CaptionSize, s.Regular), s.SingleLine(true))
				})
			})
		}
	})
	return true
}

func buildMarkdownLinkPreview(
	t kit.Tokens,
	opts *markdown.Options,
	cache *ImageLRU,
	dest string,
) func(tip ui.Element) {
	if cache == nil || dest == "" {
		return nil
	}
	target := strings.TrimPrefix(dest, "neowarp-file:")
	src := cache.Get(target)
	if src == nil {
		src = cache.Get(dest)
	}
	if src == nil {
		return nil
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	name := filepath.Base(target)
	return func(tip ui.Element) {
		tip.Style(ct.popoverCardStyle(0, 240)...).Style(s.Padding(6), s.Gap(4))
		ui.Image(func() ui.ImageSource { return src }).Fit(ui.Contain).Style(
			s.MaxWidth(220),
			s.MaxHeight(160),
			s.Radius(ChatRadiusSM),
		)
		if name != "" && name != "." {
			ui.Text(name).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.SingleLine(true),
			)
		}
	}
}

func ghostActionButton(t kit.Tokens, label string, onClick func(), content func(), extra ...s.Attr) ui.Element {
	ct := resolveChatTokens(t, DefaultFontScale)
	attrs := make([]s.Attr, 0, 12+len(extra))
	attrs = append(attrs,
		s.Align(s.Center),
		s.NoShrink(true),
		s.Height(kit.IconButtonCompact),
		s.Gap(5),
		s.Padding(0, 8),
		s.Radius(ChatRadiusMD),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.TextColor(ct.MutedInk),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		ct.focusRingAttr(),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func codeHeaderAction(t kit.Tokens, iconName, text, label string, onClick func()) {
	ct := resolveChatTokens(t, DefaultFontScale)
	var extra []s.Attr
	if text == "" {
		extra = []s.Attr{s.Size(kit.IconButtonCompact), s.Justify(s.Center), s.Padding(0)}
	}
	ghostActionButton(t, label, onClick, func() {
		icons.Render(iconName, kit.IconSizeMicro)
		if text != "" {
			ui.Text(text).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.NoWrap(true),
			)
		}
	}, extra...)
}

func lightboxHeaderAction(t kit.Tokens, iconName, text, label string, onClick func()) {
	ct := resolveChatTokens(t, DefaultFontScale)
	ghostActionButton(t, label, onClick, func() {
		icons.Render(iconName, kit.IconSizeControl)
		if text != "" {
			ui.Text(text).Style(
				ct.sansStyle(ct.UISize, s.Regular),
				s.NoWrap(true),
			)
		}
	}, s.Height(kit.IconButtonStandard))
}

// BodySegmentKind distinguishes plain Markdown from embedded OpenUI Lang blocks.
type BodySegmentKind uint8

const (
	BodySegmentMarkdown BodySegmentKind = iota
	BodySegmentOpenUI
)

// BodySegment is one contiguous Markdown or OpenUI Lang segment within a row.
type BodySegment struct {
	Kind BodySegmentKind
	Text string
}

func parseBacktickFence(line string) (ticks int, rest string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	for ticks < len(trimmed) && trimmed[ticks] == '`' {
		ticks++
	}
	if ticks < 3 {
		return 0, "", false
	}
	rest = trimmed[ticks:]
	if strings.Contains(rest, "```") {
		return 0, "", false
	}
	return ticks, rest, true
}

func advanceOpenUIQuote(line string, quote byte) byte {
	esc := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '#' || (ch == '/' && i+1 < len(line) && line[i+1] == '/') {
			break
		}
		if ch == '"' || ch == '\'' {
			quote = ch
		}
	}
	return quote
}

// SplitOpenUISegments splits raw assistant text around fenced ```openui blocks
// (skipping ```openui-js) so Markdown and native OpenUI views render inline.
func SplitOpenUISegments(raw string) []BodySegment {
	if !strings.Contains(raw, "```") {
		if raw == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: raw}}
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var segs []BodySegment
	var mdBuf []string
	var ouiBuf []string
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	flush := func(buf *[]string, kind BodySegmentKind) {
		if len(*buf) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(*buf, "\n"))
		*buf = (*buf)[:0]
		if joined != "" {
			segs = append(segs, BodySegment{Kind: kind, Text: joined})
		}
	}

	for _, ln := range lines {
		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					flush(&ouiBuf, BodySegmentOpenUI)
					continue
				}
			}
			ouiBuf = append(ouiBuf, ln)
			quote = advanceOpenUIQuote(ln, quote)
			continue
		}
		if inOtherFence {
			mdBuf = append(mdBuf, ln)
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
			continue
		}
		if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			inlineCode := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				inlineCode = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.ToLower(tag) == "openui" {
				flush(&mdBuf, BodySegmentMarkdown)
				inOpenUI = true
				openTicks = ticks
				quote = 0
				if inlineCode != "" {
					ouiBuf = append(ouiBuf, inlineCode)
					quote = advanceOpenUIQuote(inlineCode, 0)
				}
				continue
			}
			inOtherFence = true
			otherTicks = ticks
			mdBuf = append(mdBuf, ln)
			continue
		}
		mdBuf = append(mdBuf, ln)
	}
	if inOpenUI {
		flush(&ouiBuf, BodySegmentOpenUI)
	}
	flush(&mdBuf, BodySegmentMarkdown)
	return segs
}

func containsOpenUIFence(raw string) bool {
	if !strings.Contains(raw, "```") {
		return false
	}
	for _, seg := range SplitOpenUISegments(raw) {
		if seg.Kind == BodySegmentOpenUI {
			return true
		}
	}
	return false
}

// RenderMarkdownBody renders actively streaming rows with markdown.Stream and
// all finished history rows with static markdown.View + oversize downgrade.
func RenderMarkdownBody(t kit.Tokens, opts *markdown.Options, row *MessageRow) {
	RenderMessageContent(t, opts, nil, row)
}

func renderOpenUIDoc(
	t kit.Tokens,
	doc *openui.Document,
	row *MessageRow,
	slot int,
	onAction func(openui.ActionEvent),
) {
	if doc == nil || doc.Root == nil {
		return
	}
	openui.RenderDocument(openui.RenderProps{
		Tokens:   t,
		Doc:      doc,
		Runtime:  row.openuiRuntime(slot),
		OnAction: onAction,
	})
}

var chatOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

type streamSegmentSlot struct {
	index   int
	kind    BodySegmentKind
	ouiSlot int
}

func renderStaticMessageSegments(
	t kit.Tokens,
	scale int,
	opts *markdown.Options,
	row *MessageRow,
	raw string,
	onOpenUI func(openui.ActionEvent),
) {
	if raw == "" {
		return
	}
	updateMarkdownScale(t, opts, scale)
	st := scaledChatTokens(t, scale)
	lib := chatOpenUILib()
	ouiIdx := 0
	for _, bseg := range SplitOpenUISegments(raw) {
		if bseg.Kind == BodySegmentOpenUI {
			slot := ouiIdx
			ouiIdx++
			doc := openui.ParseBatch(lib, bseg.Text)
			renderOpenUIDoc(st, doc, row, slot, onOpenUI)
			continue
		}
		for _, seg := range declarative.DowngradeOversizeMarkdown(bseg.Text, DefaultOversizeParagraphBytes) {
			if seg.Kind == declarative.SegmentPlainDowngraded {
				renderDowngradedBlock(t, scale, seg)
			} else {
				markdown.View(seg.Text, opts).Style(s.Width(s.Fill))
			}
		}
	}
}

func renderScaledMarkdownStream[V ui.StringValue, D ui.BoolValue](
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	src V,
	done D,
) {
	if scaleSig == nil {
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
		return
	}
	ui.Dynamic(func() {
		scale := scaleSig.Get()
		updateMarkdownScale(t, opts, scale)
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
	})
}

func renderStreamingOpenUISegments(
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	row *MessageRow,
	onOpenUI func(openui.ActionEvent),
) {
	parsedSegs := ui.NewMemoFunc(func() []BodySegment {
		return SplitOpenUISegments(row.Text.Get())
	}, slices.Equal)

	slots := ui.NewMemoFunc(func() []streamSegmentSlot {
		segs := parsedSegs.Get()
		out := make([]streamSegmentSlot, 0, len(segs))
		ouiIdx := 0
		for i, seg := range segs {
			slot := -1
			if seg.Kind == BodySegmentOpenUI {
				slot = ouiIdx
				ouiIdx++
			}
			out = append(out, streamSegmentSlot{index: i, kind: seg.Kind, ouiSlot: slot})
		}
		return out
	}, slices.Equal)

	ui.For(slots, func(sl streamSegmentSlot) streamSegmentSlot { return sl }, func(sl streamSegmentSlot) {
		segText := ui.NewMemo(func() string {
			segs := parsedSegs.Get()
			if sl.index < len(segs) {
				return segs[sl.index].Text
			}
			return ""
		})
		if sl.kind == BodySegmentOpenUI {
			ui.Dynamic(func() {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				txt := segText.Get()
				if txt == "" {
					return
				}
				doc := openui.NewStreamParser(chatOpenUILib()).WriteChunk(txt)
				renderOpenUIDoc(scaledChatTokens(t, scale), doc, row, sl.ouiSlot, onOpenUI)
			})
			return
		}
		segDone := ui.NewMemo(func() bool {
			if row.Done.Get() {
				return true
			}
			segs := parsedSegs.Get()
			return sl.index < len(segs)-1
		})
		renderScaledMarkdownStream(t, scaleSig, opts, segText, segDone)
	})
}

// RenderMessageContent renders a message row's Markdown text together with any
// embedded ```openui blocks or structured OpenUISource natively via openui.
func RenderMessageContent(t kit.Tokens, opts *markdown.Options, actions ChatActions, row *MessageRow) {
	renderMessageContentScaled(t, nil, opts, actions, row)
}

func renderMessageContentScaled(
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
) {
	if row == nil {
		return
	}
	if scaleSig != nil && opts != nil {
		if st := lookupSessionByFontScale(scaleSig); st != nil {
			BindChatMarkdownLightbox(opts, st)
		}
	}
	onOpenUI := func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction(row.ID, ev)
		}
	}
	hasStreamingOpenUI := ui.NewMemo(func() bool {
		return row.Streaming.Get() && containsOpenUIFence(row.Text.Get())
	})

	ui.Show(row.Streaming, func() {
		ui.Show(hasStreamingOpenUI, func() {
			renderStreamingOpenUISegments(t, scaleSig, opts, row, onOpenUI)
		}, func() {
			renderScaledMarkdownStream(t, scaleSig, opts, row.Text, row.Done)
		})
	}, func() {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			renderStaticMessageSegments(t, scale, opts, row, row.Text.Get(), onOpenUI)
		})
	})

	if row.OpenUISource != nil {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			src := strings.TrimSpace(row.OpenUISource.Get())
			if src == "" {
				return
			}
			renderOpenUIDoc(scaledChatTokens(t, scale), openui.ParseBatch(chatOpenUILib(), src), row, -1, onOpenUI)
		})
	}
}

func renderDowngradedBlock(t kit.Tokens, scale int, seg declarative.MarkdownSegment) {
	ct := resolveChatTokens(t, scale)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusLG),
		s.Padding(10, 12),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(ct.WarnInk)).Children(func() {
			icons.Render(icons.AlertTriangle, 14)
			ui.Text("Plain text fallback").Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.WarnInk),
			)
		})
		ui.Text(seg.Text).Style(
			ct.monoStyle(ct.CodeSize),
			s.TextColor(ct.BodyInk),
			s.Width(s.Fill),
		)
	})
}
