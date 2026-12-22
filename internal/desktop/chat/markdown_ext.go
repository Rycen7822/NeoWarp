package chat

import (
	"container/list"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"weak"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"
)

const (
	// DefaultImageLRUCapacity bounds cached markdown images per chat view.
	DefaultImageLRUCapacity = 64
	// DefaultImageLRUBytes caps total decoded RGBA memory retained by ImageLRU.
	DefaultImageLRUBytes int64 = 64 << 20
	// DefaultOversizeParagraphBytes thresholds plain-text downgrade for static rows.
	DefaultOversizeParagraphBytes = 32 << 10

	markdownImageMaxHeightPX   float32 = 384
	openuiStreamCoalesceWindow         = 40 * time.Millisecond
)

type imageLRUEntry struct {
	url   string
	src   ui.ImageSource
	bytes int64
}

// ImageLRU bounds markdown.Options' internal sync.Map image cache by calling
// Options.SetImage(url, nil) on eviction.
type ImageLRU struct {
	mu         sync.Mutex
	cap        int
	maxBytes   int64
	totalBytes int64
	opts       *markdown.Options
	order      *list.List
	entries    map[string]*list.Element
	subs       map[string]map[int]func(ui.ImageSource)
	nextSub    int
	loading    map[string]bool
}

// NewImageLRU constructs a bounded LRU image cache attached to opts.
func NewImageLRU(opts *markdown.Options, capacity int) *ImageLRU {
	if capacity <= 0 {
		capacity = DefaultImageLRUCapacity
	}
	return &ImageLRU{
		cap:      capacity,
		maxBytes: DefaultImageLRUBytes,
		opts:     opts,
		order:    list.New(),
		entries:  make(map[string]*list.Element, capacity),
	}
}

// SetMaxBytes overrides the decoded RGBA byte ceiling (<= 0 disables byte cap).
func (c *ImageLRU) SetMaxBytes(limit int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.maxBytes = limit
	var evicted []string
	for c.maxBytes > 0 && c.totalBytes > c.maxBytes {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*imageLRUEntry)
		c.order.Remove(back)
		delete(c.entries, ent.url)
		c.totalBytes -= ent.bytes
		evicted = append(evicted, ent.url)
	}
	opts := c.opts
	c.mu.Unlock()
	if opts != nil {
		for _, oldURL := range evicted {
			opts.SetImage(oldURL, nil)
		}
	}
}

func imageSourceBytes(src ui.ImageSource) int64 {
	if src == nil {
		return 0
	}
	if sizer, ok := src.(interface{ Size() (int, int) }); ok {
		w, h := sizer.Size()
		if w > 0 && h > 0 {
			return int64(w) * int64(h) * 4
		}
	}
	return 256 << 10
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
	sz := imageSourceBytes(src)
	if c.maxBytes > 0 && sz > c.maxBytes {
		if elem, ok := c.entries[url]; ok {
			ent := elem.Value.(*imageLRUEntry)
			c.order.Remove(elem)
			delete(c.entries, ent.url)
			c.totalBytes -= ent.bytes
			evicted = append(evicted, ent.url)
		}
		opts := c.opts
		c.mu.Unlock()
		if opts != nil {
			for _, oldURL := range evicted {
				opts.SetImage(oldURL, nil)
			}
		}
		return evicted
	}
	if elem, ok := c.entries[url]; ok {
		ent := elem.Value.(*imageLRUEntry)
		c.totalBytes -= ent.bytes
		ent.src = src
		ent.bytes = sz
		c.totalBytes += sz
		c.order.MoveToFront(elem)
	} else {
		elem := c.order.PushFront(&imageLRUEntry{url: url, src: src, bytes: sz})
		c.entries[url] = elem
		c.totalBytes += sz
	}
	for c.order.Len() > c.cap || (c.maxBytes > 0 && c.totalBytes > c.maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*imageLRUEntry)
		c.order.Remove(back)
		delete(c.entries, ent.url)
		c.totalBytes -= ent.bytes
		evicted = append(evicted, ent.url)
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
	clear(c.subs)
	c.totalBytes = 0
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
	scale     int
	state     *SessionState
	rowID     string
	cache     weak.Pointer[ImageLRU]
	loadImage func(url string) (ui.ImageSource, error)
}

var (
	chatMarkdownMetaMu sync.RWMutex
	chatMarkdownMetas  = make(map[weak.Pointer[markdown.Options]]*chatMarkdownMeta)
)

func cleanupChatMarkdownMeta(wp weak.Pointer[markdown.Options]) {
	chatMarkdownMetaMu.Lock()
	delete(chatMarkdownMetas, wp)
	chatMarkdownMetaMu.Unlock()
}

func updateChatMarkdownMeta(opts *markdown.Options, update func(*chatMarkdownMeta)) {
	if opts == nil {
		return
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	meta := chatMarkdownMetas[wp]
	created := meta == nil
	if created {
		meta = &chatMarkdownMeta{scale: DefaultFontScale}
		chatMarkdownMetas[wp] = meta
	}
	update(meta)
	chatMarkdownMetaMu.Unlock()
	if created {
		runtime.AddCleanup(opts, cleanupChatMarkdownMeta, wp)
	}
}

func registerChatMarkdownMeta(opts *markdown.Options, scale int) {
	clamped := ClampFontScale(scale)
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.scale = clamped
	})
}

func unregisterChatMarkdownMeta(opts *markdown.Options) {
	if opts == nil {
		return
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	delete(chatMarkdownMetas, wp)
	chatMarkdownMetaMu.Unlock()
}

// BindChatMarkdownLightbox binds state to opts so clickable markdown images
// open in state's native image lightbox or gallery.
func BindChatMarkdownLightbox(opts *markdown.Options, state *SessionState) {
	if opts == nil || state == nil {
		return
	}
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.state = state
	})
}

func bindMarkdownRowID(opts *markdown.Options, rowID string) {
	if opts == nil || rowID == "" {
		return
	}
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.rowID = rowID
	})
}

func lookupMarkdownRowID(opts *markdown.Options) string {
	if opts == nil {
		return ""
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return ""
	}
	return meta.rowID
}

func lookupMarkdownImageLoader(opts *markdown.Options) (*ImageLRU, func(url string) (ui.ImageSource, error)) {
	if opts == nil {
		return nil, nil
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return nil, nil
	}
	return meta.cache.Value(), meta.loadImage
}

func bindMarkdownImageLoader(opts *markdown.Options, cache *ImageLRU, loadImage func(url string) (ui.ImageSource, error)) {
	if opts == nil || (cache == nil && loadImage == nil) {
		return
	}
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		if cache != nil {
			meta.cache = weak.Make(cache)
		} else {
			meta.cache = weak.Pointer[ImageLRU]{}
		}
		meta.loadImage = loadImage
	})
}

func lookupMarkdownLightboxState(opts *markdown.Options) *SessionState {
	if opts == nil {
		return nil
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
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
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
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
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	if meta := chatMarkdownMetas[wp]; meta != nil {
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

func isKnownInlineCodeFileExt(ext string) bool {
	if len(ext) == 0 || len(ext) > 10 {
		return false
	}
	hasUpper := false
	for i := 0; i < len(ext); i++ {
		if ext[i] >= 'A' && ext[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return knownInlineCodeFileExts[ext]
	}
	var buf [10]byte
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return knownInlineCodeFileExts[string(buf[:len(ext)])]
}

func parsePositiveIntASCII(s string) (int, bool) {
	if len(s) == 0 || len(s) > 9 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n > 0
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
		if n, ok := parsePositiveIntASCII(tail); ok {
			lineNum = n
			pathPart = raw[:idx]
			if idx2 := strings.LastIndexByte(pathPart, ':'); idx2 > 1 {
				if n2, ok2 := parsePositiveIntASCII(pathPart[idx2+1:]); ok2 {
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
		if stem == "" && !hasPrefix && !isKnownInlineCodeFileExt(ext) {
			return "", 0, false
		}
		return pathPart, lineNum, true
	}
	if stem == "" || isVersionStem(stem) {
		return "", 0, false
	}
	if !isKnownInlineCodeFileExt(ext) {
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

type importantInkCacheKey struct {
	isLight bool
	canvas  theme.RGBA
}

type codeColorsCacheKey struct {
	isLight    bool
	bg         theme.RGBA
	bodyInk    s.Color
	linkInk    s.Color
	successInk s.Color
	errorInk   s.Color
}

var (
	chatColorCacheMu    sync.RWMutex
	importantInkCache   = make(map[importantInkCacheKey]s.Color, 8)
	chatCodeColorsCache = make(map[codeColorsCacheKey]markdown.CodeColors, 8)
)

func cachedImportantInk(isLight bool, canvas theme.RGBA) s.Color {
	key := importantInkCacheKey{isLight: isLight, canvas: canvas}
	chatColorCacheMu.RLock()
	col, ok := importantInkCache[key]
	chatColorCacheMu.RUnlock()
	if ok {
		return col
	}
	importantRGBA := theme.RGBA{R: 0xAB, G: 0x7D, B: 0xF8, A: 255}
	if isLight {
		importantRGBA = theme.RGBA{R: 0x82, G: 0x50, B: 0xDF, A: 255}
	}
	col = kit.Color(
		theme.ForegroundColorWithMinimumContrast(importantRGBA, canvas, theme.MinContrastText),
	)
	chatColorCacheMu.Lock()
	if len(importantInkCache) >= 64 {
		clear(importantInkCache)
	}
	importantInkCache[key] = col
	chatColorCacheMu.Unlock()
	return col
}

func buildChatMarkdownTheme(ct chatTokens, plain bool) *markdown.Theme {
	importantInk := cachedImportantInk(ct.IsLight, ct.CanvasRGBA)
	mt := &markdown.Theme{
		FontSize:            ct.BodySize,
		Font:                ct.UIFontFamily,
		CodeFont:            ct.MonoFontFamily,
		LineHeight:          1.5,
		BlockSpacing:        0.77,
		ItemSpacing:         0.23,
		ListIndent:          1.5,
		CodeSize:            0.9,
		InlineCodeSize:      0.9,
		CodeLineHeight:      1.38,
		StrongWeight:        s.Semibold,
		QuoteBarWidth:       2,
		QuoteBar:            ct.HairlineStrong,
		Rule:                ct.HairlineSubtle,
		TableBorder:         ct.HairlineSubtle,
		TableHeader:         ct.CodeBG,
		TableStripe:         s.Color{},
		TableCellPadding:    [2]float32{0.6, 0.4},
		TableMaxColumn:      16,
		CodeBlockBackground: ct.CodeBG,
		CodeBlockBorder:     ct.HairlineSubtle,
		CodeBlockRadius:     ChatRadiusMD,
		CodeBlockPadding:    0.85,
		Mark:                ct.FindMatchBG,
		Checkbox:            ct.PrimaryFill,
		Alerts: [5]markdown.Color{
			ct.LinkInk,
			ct.SuccessInk,
			importantInk,
			ct.WarnInk,
			ct.ErrorInk,
		},
	}

	headingSizes := [6]float32{1.2857, 1.1429, 1.0714, 1.0, 1.0, 1.0}
	headingColor := ct.StrongInk
	if plain {
		mt.Text = ct.MutedInk
		mt.Strong = ct.MutedInk
		mt.Muted = ct.HintInk
		mt.QuoteText = ct.HintInk
		mt.Link = ct.MutedInk
		mt.Code = ct.MutedInk
		mt.CodeBackground = ct.SubtleFill
		mt.CodeColors = buildPlainCodeColors(ct)
		headingColor = ct.MutedInk
	} else {
		mt.Text = ct.BodyInk
		mt.Strong = ct.StrongInk
		mt.Muted = ct.MutedInk
		mt.QuoteText = ct.MutedInk
		mt.Link = ct.LinkInk
		mt.Code = ct.BodyInk
		mt.CodeBackground = ct.InlineCodeBG
		mt.CodeColors = buildChatCodeColorsFromTokens(ct)
	}
	for i, sz := range headingSizes {
		mt.Headings[i] = markdown.HeadingStyle{
			Size:   sz,
			Weight: s.Semibold,
			Color:  headingColor,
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
		Extensions:         parser.Default | parser.ExtDollarMath,
		PreserveLineBreaks: true,
	}
	registerChatMarkdownMeta(opts, ct.FontScale)
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(ct.Tokens, opts, b, nil, true)
	}
	opts.Math = func(tex string) {
		renderChatMathBlock(ct.Tokens, opts, tex, true)
	}
	opts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		return renderChatInlineMath(ct.Tokens, opts, tex, size, true)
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
	_ func(string),
) (*markdown.Options, *ImageLRU) {
	return buildChatMarkdownOptionsWithLoader(tokens, fontScale, actions, nil, nil)
}

func chatMarkdownCodeLink(code string) (string, bool) {
	p, ln, ok := DetectInlineCodePath(code)
	if !ok {
		return "", false
	}
	if ln > 0 {
		return "neowarp-file:" + p + ":" + strconv.Itoa(ln), true
	}
	return "neowarp-file:" + p, true
}

func chatMarkdownOnLink(actions ChatActions) func(string) {
	return func(dest string) {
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
	}
}

func buildChatMarkdownOptionsWithLoader(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
) (*markdown.Options, *ImageLRU) {
	ct := resolveChatTokens(tokens, fontScale)
	t := ct.Tokens
	mt := buildChatMarkdownTheme(ct, false)

	opts := &markdown.Options{
		Theme:              mt,
		Extensions:         parser.Default | parser.ExtDollarMath,
		PreserveLineBreaks: true,
		CodeLink:           chatMarkdownCodeLink,
		OnLink:             chatMarkdownOnLink(actions),
	}
	registerChatMarkdownMeta(opts, ct.FontScale)

	if cache == nil {
		cache = NewImageLRU(opts, DefaultImageLRUCapacity)
	} else {
		cache.BindOptions(opts)
	}
	bindMarkdownImageLoader(opts, cache, loadImage)
	if loadImage != nil {
		opts.LoadImage = cache.WrapLoadImage(loadImage)
	}
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(t, opts, b, actions, false)
	}
	opts.Code = buildChatCodeFenceHandlers(t, opts, actions)
	opts.Math = func(tex string) {
		renderChatMathBlock(t, opts, tex, false)
	}
	opts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		return renderChatInlineMath(t, opts, tex, size, false)
	}
	opts.OnTask = buildChatTaskHandler(opts, actions)
	opts.Block = buildChatBlockHandler(t, opts, actions, cache, loadImage)
	opts.Preview = func(dest string) func(tip ui.Element) {
		return buildMarkdownLinkPreview(t, opts, cache, dest)
	}
	return opts, cache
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
	return buildChatCodeColorsFromTokens(ct)
}

func buildChatCodeColorsFromTokens(ct chatTokens) *markdown.CodeColors {
	p := ct.Tokens.Palette
	bg := chatRGBA(ct.CodeBG.R, ct.CodeBG.G, ct.CodeBG.B)
	if ct.IsLight && p.Surface1.A > 0 {
		bg = p.Surface1.Solid()
	}
	key := codeColorsCacheKey{
		isLight:    ct.IsLight,
		bg:         bg,
		bodyInk:    ct.BodyInk,
		linkInk:    ct.LinkInk,
		successInk: ct.SuccessInk,
		errorInk:   ct.ErrorInk,
	}
	chatColorCacheMu.RLock()
	cached, ok := chatCodeColorsCache[key]
	chatColorCacheMu.RUnlock()
	if ok {
		cp := cached
		return &cp
	}

	legible := func(r, g, b uint8) s.Color {
		c := theme.RGBA{R: r, G: g, B: b, A: 255}
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c, bg, theme.MinContrastText))
	}
	cc := markdown.CodeColors{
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

	chatColorCacheMu.Lock()
	if len(chatCodeColorsCache) >= 64 {
		clear(chatCodeColorsCache)
	}
	chatCodeColorsCache[key] = cc
	chatColorCacheMu.Unlock()
	cp := cc
	return &cp
}

func codeIconButton(
	ct chatTokens,
	label, tooltip string,
	onClick func(),
	content func(),
	extra ...s.Attr,
) ui.Element {
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().
		Style(ct.ghostIconButtonStyle(24, ChatRadiusSM, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func markdownCodeFrameStyle(ct chatTokens) []s.Attr {
	return []s.Attr{
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Overflow(s.Clip),
	}
}

func renderMarkdownCopyButton(
	ct chatTokens,
	copied *ui.Signal[bool],
	label, tooltip string,
	getText func() string,
) {
	c := ui.Current()
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	codeIconButton(ct, label, tooltip, func() {
		if c != nil {
			c.WriteClipboard(getText())
		}
		copied.Set(true)
		if cancel != nil {
			cancel()
		}
		if c != nil {
			cancel = c.After(kit.CopyConfirmDuration, func() { copied.Set(false) })
		}
	}, func() {
		ui.Show(copied, func() {
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
				icons.Render(icons.Check, 14)
			})
		}, func() {
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
				icons.Render(icons.Copy, 14)
			})
		})
	}, s.When(copied, s.TextColor(ct.SuccessInk)))
}

func renderReasoningCodeBlock(t kit.Tokens, opts *markdown.Options, b *markdown.CodeBlockView) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ui.Box().Style(
		s.Width(s.Fill),
		s.Padding(2, 0, 2, 10),
		s.BorderWidth(0, 0, 0, ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		ui.Text(b.Code).Style(
			ct.monoStyle(ct.CodeSize),
			s.TextColor(ct.MutedInk),
			s.Width(s.Fill),
		)
	})
}

func renderWrappedCodeBody(ct chatTokens, opts *markdown.Options, b *markdown.CodeBlockView) {
	var cc *markdown.CodeColors
	if opts != nil && opts.Theme != nil && opts.Theme.CodeColors != nil {
		cc = opts.Theme.CodeColors
	} else {
		cc = buildChatCodeColorsFromTokens(ct)
	}
	var tok syntax.Tokenizer
	if lang := syntax.LanguageNamed(b.Language); lang != nil && b.Language != "" {
		tok = lang.Tokenizer
	}
	spans := ui.NewMemoFunc(func() []ui.Span {
		code := strings.TrimSuffix(b.Code(), "\n")
		if code == "" {
			return []ui.Span{{Text: " "}}
		}
		if tok == nil {
			return []ui.Span{{Text: code, Style: s.TextColor(cc.Text)}}
		}
		lines := strings.Split(code, "\n")
		out := make([]ui.Span, 0, len(lines)*4)
		var state uint64
		for li, line := range lines {
			if li > 0 {
				out = append(out, ui.Span{Text: "\n"})
			}
			var toks []syntax.Token
			toks, state = tok.Tokenize(line, state, nil)
			start := 0
			for _, tk := range toks {
				end := min(tk.End, len(line))
				if end > start {
					col := cc.Tokens[tk.Kind].Color
					if !col.IsSet() {
						col = cc.Text
					}
					st := s.TextColor(col)
					if cc.Tokens[tk.Kind].Bold {
						st = s.Of(st, s.FontWeight(s.Semibold))
					} else if cc.Tokens[tk.Kind].Italic {
						st = s.Of(st, s.Italic(true))
					}
					out = append(out, ui.Span{Text: line[start:end], Style: st})
				}
				start = max(start, end)
			}
			if start < len(line) {
				out = append(out, ui.Span{Text: line[start:], Style: s.TextColor(cc.Text)})
			}
		}
		if len(out) == 0 {
			out = append(out, ui.Span{Text: " "})
		}
		return out
	}, nil)
	ui.Box().Style(
		s.Width(s.Fill),
		s.Padding(4, 12, 12, 12),
	).Children(func() {
		ui.Spans(spans).Style(
			ct.monoStyle(ct.CodeSize),
			s.LineHeight(1.38),
			s.TextColor(cc.Text),
			s.Width(s.Fill),
		)
	})
}

func renderChatCodeBlock(
	t kit.Tokens,
	opts *markdown.Options,
	b *markdown.CodeBlockView,
	actions ChatActions,
	plain bool,
) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	var wrapped *ui.Signal[bool]
	if st := lookupMarkdownLightboxState(opts); st != nil {
		if rowID := lookupMarkdownRowID(opts); rowID != "" {
			key := rowID + ":code:" + strconv.Itoa(b.SourceLine()) + ":" + b.Language
			wrapped = st.CodeWrapSignal(key)
		}
	}
	if wrapped == nil {
		wrapped = ui.NewSignal(false)
	}
	copied := ui.NewSignal(false)

	filePath, fileLine, hasFile := extractCodeBlockFileTarget(b.Info)
	friendlyLang := codeFenceLanguageLabel(b.Language)
	if friendlyLang == "Plain text" {
		friendlyLang = t.T(i18n.KeyChatPlainText)
	}
	hasLang := friendlyLang != "" || hasFile
	ariaLabel := friendlyLang
	if ariaLabel == "" {
		ariaLabel = "code"
	}

	renderActions := func(includeExtras bool) {
		if includeExtras && !plain && hasFile && actions != nil {
			codeIconButton(ct, "Open file "+filePath, t.Tf(i18n.KeyChatOpenS, filePath), func() {
				actions.OpenFile(filePath, fileLine)
			}, func() {
				icons.Render(icons.ExternalLink, 14)
			})
		}
		if includeExtras && !plain && isRunnableCodeLanguage(b.Language) && actions != nil {
			codeIconButton(ct, "Run code in terminal", t.T(i18n.KeyChatRunInTerminal), func() {
				actions.RunInTerminal(ui.Untrack(b.Code), b.Language)
			}, func() {
				icons.Render(icons.Terminal, 14)
			})
		}
		codeIconButton(ct, "Toggle line wrap", t.T(i18n.KeyChatWrapLines), func() {
			wrapped.Set(!wrapped.Peek())
		}, func() {
			icons.Render(icons.WordWrap, 14)
		}, s.When(wrapped, s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk)))

		renderMarkdownCopyButton(ct, copied, "Copy code", t.T(i18n.KeyChatCopyCode), func() string {
			return ui.Untrack(b.Code)
		})
	}

	box := ui.Column().Group().Role(ui.RoleGroup).Label("Code block " + ariaLabel).
		Style(markdownCodeFrameStyle(ct)...)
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
						ct.sansStyle(ct.CaptionSize, s.Regular),
						s.TextColor(ct.MutedInk),
						s.SingleLine(true),
						s.NoShrink(true),
					)
				}
				if hasFile {
					ui.Text(filePath).Style(
						ct.sansStyle(ct.CaptionSize, s.Regular),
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
			bodyWrapAttrs = append(bodyWrapAttrs, s.Padding(4, 0, 0, 0))
		}
		ui.Box().Style(bodyWrapAttrs...).Children(func() {
			ui.Show(wrapped, func() {
				renderWrappedCodeBody(ct, opts, b)
			}, func() {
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
				s.Padding(2),
				s.Radius(ChatRadiusSM),
				s.Background(ct.CodeBG.Alpha(0.92)),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
				s.When(copied, s.Opacity(1)),
				s.When(wrapped, s.Opacity(1)),
				kit.HoverOpacityMotion(),
			).Children(func() {
				renderActions(false)
			})
		}
	})
}

func estimateTableCellWeight(text string) float32 {
	var w float32
	for _, r := range text {
		if r > 0x7F {
			w += 1.75
		} else {
			w += 1.0
		}
	}
	return w
}

func buildTableCellSpans(
	ct chatTokens,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
) []ui.Span {
	in := d.Inlines(cellIdx)
	if len(in) == 0 {
		return []ui.Span{{Text: ""}}
	}
	markCol := ct.FindMatchBG
	if opts != nil && opts.Theme != nil && opts.Theme.Mark.IsSet() {
		markCol = opts.Theme.Mark
	}
	var out []ui.Span
	type spanCtx struct {
		bold   bool
		italic bool
		strike bool
		code   bool
		mark   bool
		inLink bool
	}
	add := func(text string, sc spanCtx) {
		if text == "" {
			return
		}
		attrs := make([]s.Attr, 0, 6)
		if sc.bold || header {
			attrs = append(attrs, s.FontWeight(s.Semibold))
		}
		if sc.italic {
			attrs = append(attrs, s.Italic(true))
		}
		if sc.strike {
			attrs = append(attrs, s.Strikethrough(true))
		}
		if sc.code {
			attrs = append(attrs, ct.monoStyle(ct.CodeSize))
			if !sc.mark {
				attrs = append(attrs, s.Background(ct.InlineCodeBG), s.Radius(3))
			}
		}
		if sc.inLink {
			attrs = append(attrs, s.TextColor(ct.LinkInk))
		} else if sc.bold || header {
			attrs = append(attrs, s.TextColor(ct.StrongInk))
		}
		if sc.mark {
			attrs = append(attrs, s.Background(markCol), s.Radius(2))
		}
		out = append(out, ui.Span{Text: text, Style: s.Of(attrs...)})
	}
	var htmlStack []string
	applyHTML := func(sc spanCtx) spanCtx {
		for _, tag := range htmlStack {
			switch tag {
			case "mark":
				sc.mark = true
			case "b", "strong":
				sc.bold = true
			case "i", "em":
				sc.italic = true
			case "code", "kbd", "samp":
				sc.code = true
			case "s", "del", "strike":
				sc.strike = true
			}
		}
		return sc
	}
	var walk func(from, to int, sc spanCtx)
	walk = func(from, to int, sc spanCtx) {
		for k := from; k < to; k = in[k].Next {
			n := &in[k]
			switch n.Kind {
			case parser.Text:
				add(n.Text, applyHTML(sc))
			case parser.SoftBreak:
				add(" ", applyHTML(sc))
			case parser.LineBreak:
				add("\n", applyHTML(sc))
			case parser.Code:
				cs := applyHTML(sc)
				cs.code = true
				add(n.Text, cs)
			case parser.Strong:
				cs := sc
				cs.bold = true
				walk(k+1, n.Next, cs)
			case parser.Emphasis:
				cs := sc
				cs.italic = true
				walk(k+1, n.Next, cs)
			case parser.Strikethrough:
				cs := sc
				cs.strike = true
				walk(k+1, n.Next, cs)
			case parser.Link:
				cs := sc
				cs.inLink = true
				walk(k+1, n.Next, cs)
			case parser.HTML:
				raw := strings.TrimSpace(n.Text)
				low := strings.ToLower(strings.Trim(raw, "<>/ \t\n"))
				if sp := strings.IndexAny(low, " \t\n"); sp >= 0 {
					low = low[:sp]
				}
				if low == "br" {
					add("\n", applyHTML(sc))
					continue
				}
				switch low {
				case "mark", "b", "strong", "i", "em", "code", "kbd", "samp", "s", "del", "strike":
					if strings.HasPrefix(raw, "</") {
						for idx := len(htmlStack) - 1; idx >= 0; idx-- {
							if htmlStack[idx] == low {
								htmlStack = append(htmlStack[:idx], htmlStack[idx+1:]...)
								break
							}
						}
					} else if !strings.HasSuffix(raw, "/>") {
						htmlStack = append(htmlStack, low)
					}
				default:
					add(n.Text, applyHTML(sc))
				}
			default:
				if txt := parser.PlainText(in[k:n.Next]); txt != "" {
					add(txt, applyHTML(sc))
				}
			}
		}
	}
	walk(0, len(in), spanCtx{})
	if len(out) == 0 {
		out = append(out, ui.Span{Text: ""})
	}
	return out
}

func renderChatMarkdownTable(t kit.Tokens, opts *markdown.Options, d *parser.Document, i int) bool {
	if d == nil {
		return false
	}
	tb := d.Block(i)
	if tb.Kind != parser.Table || len(tb.Align) == 0 {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	cols := len(tb.Align)
	type tableRowData struct {
		header bool
		cells  []int
	}
	var rows []tableRowData
	weights := make([]float32, cols)
	for k := i + 1; k < tb.Next; k = d.Block(k).Next {
		rb := d.Block(k)
		if rb.Kind != parser.TableRow {
			continue
		}
		cells := make([]int, 0, cols)
		colIdx := 0
		for cell := k + 1; cell < rb.Next && colIdx < cols; cell = d.Block(cell).Next {
			cells = append(cells, cell)
			plain := strings.TrimSpace(parser.PlainText(d.Inlines(cell)))
			w := estimateTableCellWeight(plain)
			if w > weights[colIdx] {
				weights[colIdx] = w
			}
			colIdx++
		}
		rows = append(rows, tableRowData{header: rb.Header, cells: cells})
	}
	if len(rows) == 0 {
		return false
	}
	for ci := range weights {
		weights[ci] = min(max(weights[ci], 8), 34)
	}

	needScrollX := cols > 5
	renderGrid := func() {
		gridAttrs := []s.Attr{
			s.Width(s.Fill),
			s.Radius(ChatRadiusMD),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Overflow(s.Clip),
		}
		if needScrollX {
			gridAttrs = append(gridAttrs, s.MinWidth(s.Percent(100)))
		}
		ui.Column().Role(ui.RoleTable).Style(gridAttrs...).Children(func() {
			for ri, tr := range rows {
				rowAttrs := []s.Attr{
					s.Width(s.Fill),
					s.Align(s.Stretch),
				}
				if tr.header {
					rowAttrs = append(rowAttrs, s.Background(ct.CodeBG))
				}
				if ri > 0 {
					rowAttrs = append(rowAttrs, s.BorderWidth(ct.BorderWidth, 0, 0, 0), s.BorderColor(ct.HairlineSubtle))
				}
				ui.Row().Role(ui.RoleRow).Style(rowAttrs...).Children(func() {
					for ci := 0; ci < cols; ci++ {
						role := ui.RoleCell
						if tr.header {
							role = ui.RoleColumnHeader
						}
						cellAttrs := []s.Attr{
							s.Grow(weights[ci]),
							s.MinWidth(0),
							s.Padding(6, 8),
						}
						if needScrollX {
							cellAttrs[1] = s.MinWidth(84)
						}
						if ci > 0 {
							cellAttrs = append(cellAttrs, s.BorderWidth(0, 0, 0, ct.BorderWidth), s.BorderColor(ct.HairlineSubtle))
						}
						align := s.Start
						if ci < len(tb.Align) {
							switch tb.Align[ci] {
							case parser.AlignCenter:
								align = s.Center
							case parser.AlignRight:
								align = s.End
							}
						}
						ui.Box().Role(role).Style(cellAttrs...).Children(func() {
							var spans []ui.Span
							if ci < len(tr.cells) {
								spans = buildTableCellSpans(ct, opts, d, tr.cells[ci], tr.header)
							} else {
								spans = []ui.Span{{Text: ""}}
							}
							ink := ct.BodyInk
							if tr.header {
								ink = ct.StrongInk
							}
							ui.Spans(spans).Style(
								ct.sansStyle(ct.UISize, s.Regular),
								s.LineHeight(1.42),
								s.TextColor(ink),
								s.TextAlign(align),
								s.Width(s.Fill),
							)
						})
					}
				})
			}
		})
	}
	if needScrollX {
		ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(renderGrid)
		return true
	}
	renderGrid()
	return true
}

func activeFindQuery(state *SessionState) string {
	if state == nil || state.Find == nil || !state.Find.Open.Get() {
		return ""
	}
	return strings.TrimSpace(state.Find.Query.Get())
}

func isActiveFindRow(state *SessionState, rowID string) bool {
	if state == nil || state.Find == nil || rowID == "" || !state.Find.Open.Get() {
		return false
	}
	res := state.Find.Result.Get()
	if res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
		return false
	}
	return res.Matches[res.ActiveIndex].MessageID == rowID
}

func injectFindMarks(src, query string) string {
	q := strings.TrimSpace(query)
	if src == "" || q == "" {
		return src
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	if _, _, ok := findFirstSubstringFold(src, qLow, qASCII); !ok {
		return src
	}

	var out strings.Builder
	out.Grow(len(src) + 32)
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	inMathBlock := false
	mathCloseTok := ""

	lines := strings.Split(src, "\n")
	for li, ln := range lines {
		if li > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimLeft(ln, " \t")
		if inFence {
			out.WriteString(ln)
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == fenceChar {
					cnt++
				}
				if cnt >= fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
					inFence = false
				}
			}
			continue
		}
		if inMathBlock {
			out.WriteString(ln)
			if strings.Contains(trimmed, mathCloseTok) {
				inMathBlock = false
				mathCloseTok = ""
			}
			continue
		}
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			cnt := 0
			for cnt < len(trimmed) && trimmed[cnt] == ch {
				cnt++
			}
			if cnt >= 3 {
				inFence = true
				fenceChar = ch
				fenceLen = cnt
				out.WriteString(ln)
				continue
			}
		}
		if strings.HasPrefix(trimmed, "$$") {
			rest := trimmed[2:]
			if !strings.Contains(rest, "$$") {
				inMathBlock = true
				mathCloseTok = "$$"
				out.WriteString(ln)
				continue
			}
		}
		if strings.HasPrefix(trimmed, `\[`) {
			rest := trimmed[2:]
			if !strings.Contains(rest, `\]`) {
				inMathBlock = true
				mathCloseTok = `\]`
				out.WriteString(ln)
				continue
			}
		}
		writeFindMarkedLine(&out, ln, qLow, qASCII)
	}
	return out.String()
}

func writeFindMarkedLine(out *strings.Builder, line, qLow string, qASCII bool) {
	if _, _, ok := findFirstSubstringFold(line, qLow, qASCII); !ok {
		out.WriteString(line)
		return
	}
	var segStart int
	flushPlain := func(end int) {
		if end <= segStart {
			return
		}
		seg := line[segStart:end]
		_, positions := findAllSubstringsFoldInto(seg, qLow, qASCII, nil)
		if len(positions) == 0 {
			out.WriteString(seg)
			return
		}
		nLen := len(qLow)
		cursor := 0
		for _, pos := range positions {
			if pos < cursor || pos+nLen > len(seg) {
				continue
			}
			out.WriteString(seg[cursor:pos])
			out.WriteString("<mark>")
			out.WriteString(seg[pos : pos+nLen])
			out.WriteString("</mark>")
			cursor = pos + nLen
		}
		out.WriteString(seg[cursor:])
	}

	i := 0
	for i < len(line) {
		switch line[i] {
		case '`':
			flushPlain(i)
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			closePos := -1
			j := i + ticks
			for j < len(line) {
				if line[j] == '`' {
					c := 0
					for j+c < len(line) && line[j+c] == '`' {
						c++
					}
					if c == ticks {
						closePos = j + c
						break
					}
					j += c
					continue
				}
				j++
			}
			if closePos < 0 {
				out.WriteString(line[i : i+ticks])
				i += ticks
				segStart = i
				continue
			}
			span := line[i:closePos]
			if len(span) > 2*ticks {
				if _, _, matched := findFirstSubstringFold(span[ticks:len(span)-ticks], qLow, qASCII); matched {
					out.WriteString("<mark>")
					out.WriteString(span)
					out.WriteString("</mark>")
				} else {
					out.WriteString(span)
				}
			} else {
				out.WriteString(span)
			}
			i = closePos
			segStart = i
		case '$':
			if end, ok := findInlineMathSpanEnd(line, i); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case '\\':
			if i+1 < len(line) && (line[i+1] == '(' || line[i+1] == '[') {
				closer := `\)`
				if line[i+1] == '[' {
					closer = `\]`
				}
				if rel := strings.Index(line[i+2:], closer); rel >= 0 {
					flushPlain(i)
					end := i + 2 + rel + 2
					out.WriteString(line[i:end])
					i = end
					segStart = i
					continue
				}
			}
			i++
		case '<':
			if closeIdx := strings.IndexByte(line[i+1:], '>'); closeIdx >= 0 {
				flushPlain(i)
				end := i + 1 + closeIdx + 1
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case ']':
			if i+1 < len(line) && line[i+1] == '(' {
				flushPlain(i + 2)
				depth := 1
				j := i + 2
				for j < len(line) && depth > 0 {
					if line[j] == '\\' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == '(' {
						depth++
					} else if line[j] == ')' {
						depth--
					}
					j++
				}
				out.WriteString(line[i+2 : j])
				i = j
				segStart = i
				continue
			}
			i++
		default:
			i++
		}
	}
	flushPlain(len(line))
}

func renderFindHighlightedText(text, query string, baseStyle s.Attr, highlightBG s.Color) {
	q := strings.TrimSpace(query)
	if q == "" || text == "" {
		ui.Text(text).Style(baseStyle)
		return
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	_, positions := findAllSubstringsFoldInto(text, qLow, qASCII, nil)
	if len(positions) == 0 {
		ui.Text(text).Style(baseStyle)
		return
	}
	nLen := len(qLow)
	spans := make([]ui.Span, 0, len(positions)*2+1)
	cursor := 0
	hlStyle := s.Of(s.Background(highlightBG), s.Radius(2))
	for _, pos := range positions {
		if pos < cursor || pos+nLen > len(text) {
			continue
		}
		if pos > cursor {
			spans = append(spans, ui.Span{Text: text[cursor:pos]})
		}
		spans = append(spans, ui.Span{Text: text[pos : pos+nLen], Style: hlStyle})
		cursor = pos + nLen
	}
	if cursor < len(text) {
		spans = append(spans, ui.Span{Text: text[cursor:]})
	}
	ui.Spans(spans).Style(baseStyle)
}

func findInlineMathSpanEnd(line string, start int) (int, bool) {
	if start >= len(line) || line[start] != '$' {
		return 0, false
	}
	if start > 0 && line[start-1] == '\\' {
		return 0, false
	}
	if start+1 < len(line) && line[start+1] == '$' {
		for j := start + 2; j+1 < len(line); j++ {
			if line[j] == '\\' {
				j++
				continue
			}
			if line[j] == '$' && line[j+1] == '$' {
				return j + 2, true
			}
		}
		return 0, false
	}
	if start+1 >= len(line) || line[start+1] == ' ' || line[start+1] == '\t' {
		return 0, false
	}
	for j := start + 1; j < len(line); j++ {
		if line[j] == '\\' {
			j++
			continue
		}
		if line[j] != '$' {
			continue
		}
		if line[j-1] == ' ' || line[j-1] == '\t' {
			return 0, false
		}
		if j+1 < len(line) && line[j+1] >= '0' && line[j+1] <= '9' {
			return 0, false
		}
		return j + 1, true
	}
	return 0, false
}

func renderChatInlineMath(
	t kit.Tokens,
	opts *markdown.Options,
	tex string,
	size float32,
	plain bool,
) (markdown.InlineObject, bool) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ink := ct.BodyInk
	if plain {
		ink = ct.MutedInk
	}
	return mathview.InlineObject(tex, size, ink, ct.Tokens)
}

func renderChatMathBlock(t kit.Tokens, opts *markdown.Options, tex string, plain bool) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ink := ct.StrongInk
	if plain {
		ink = ct.MutedInk
	}
	mathview.BlockView(mathview.BlockProps{
		Tokens:        ct.Tokens,
		TeX:           tex,
		FontSize:      max(ct.BodySize*1.12, kit.UIFontMinSize),
		Ink:           ink,
		Plain:         plain,
		CopyLabel:     t.T(i18n.KeyChatCopyTex),
		CopyTooltip:   t.T(i18n.KeyChatCopyTex),
		SourceLabel:   t.T(i18n.KeyChatMathSource),
		SourceTooltip: t.T(i18n.KeyChatMathSource),
		RenderLabel:   t.T(i18n.KeyChatMathRender),
		RenderTooltip: t.T(i18n.KeyChatMathRender),
	})
}

type taskToggleAction interface {
	ToggleTask(rowID string, line int, checked bool)
}

type promptSendAction interface {
	SendPrompt(prompt string)
}

// FollowUpChip describes a parsed :followup[Label]{prompt="..."} action chip.
type FollowUpChip struct {
	Label  string
	Prompt string
}

// SplitCarouselSlides splits a ```carousel fence body on <!-- slide --> markers.
func SplitCarouselSlides(src string) []string {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	var slides []string
	var cur strings.Builder
	flush := func() {
		if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
			slides = append(slides, trimmed)
		}
		cur.Reset()
	}
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.EqualFold(strings.TrimSpace(line), "<!-- slide -->") {
			flush()
			continue
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	flush()
	return slides
}

// ParseFollowUpDirectives extracts inline :followup[Label]{prompt="..."} chips
// and returns the remaining prose text with directives stripped.
func ParseFollowUpDirectives(src string) (string, []FollowUpChip) {
	if !strings.Contains(src, ":followup[") {
		return src, nil
	}
	var out strings.Builder
	var chips []FollowUpChip
	i := 0
	for i < len(src) {
		rel := strings.Index(src[i:], ":followup[")
		if rel < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+rel])
		pos := i + rel + len(":followup[")
		labelEnd := strings.IndexByte(src[pos:], ']')
		if labelEnd < 0 {
			out.WriteString(src[i+rel:])
			break
		}
		label := strings.TrimSpace(src[pos : pos+labelEnd])
		next := pos + labelEnd + 1
		prompt := label
		if next < len(src) && src[next] == '{' {
			if val, endPos, ok := parseFollowUpAttrBlock(src, next); ok {
				if val != "" {
					prompt = val
				}
				next = endPos
			}
		}
		if label != "" {
			chips = append(chips, FollowUpChip{Label: label, Prompt: prompt})
		}
		i = next
	}
	return strings.TrimSpace(out.String()), chips
}

func parseFollowUpAttrBlock(src string, start int) (string, int, bool) {
	if start >= len(src) || src[start] != '{' {
		return "", start, false
	}
	i := start + 1
	inQuote := byte(0)
	for i < len(src) {
		ch := src[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(src) {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}
		if ch == '}' {
			body := strings.TrimSpace(src[start+1 : i])
			return extractFollowUpPromptValue(body), i + 1, true
		}
		i++
	}
	return "", start, false
}

func extractFollowUpPromptValue(body string) string {
	low := strings.ToLower(body)
	idx := strings.Index(low, "prompt=")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(body[idx+len("prompt="):])
	if rest == "" {
		return ""
	}
	if rest[0] == '"' || rest[0] == '\'' {
		q := rest[0]
		var b strings.Builder
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				b.WriteByte(rest[i+1])
				i++
				continue
			}
			if rest[i] == q {
				break
			}
			b.WriteByte(rest[i])
		}
		return strings.TrimSpace(b.String())
	}
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		return strings.TrimSpace(rest[:sp])
	}
	return strings.TrimSpace(rest)
}

// ToggleMarkdownTaskLine toggles the 1-based task checkbox line in src to
// checked ([x]) or unchecked ([ ]).
func ToggleMarkdownTaskLine(src string, line int, checked bool) string {
	if line < 1 || src == "" {
		return src
	}
	lines := strings.Split(src, "\n")
	if line > len(lines) {
		return src
	}
	idx := line - 1
	ln := lines[idx]
	want := "[ ]"
	if checked {
		want = "[x]"
	}
	for _, old := range []string{"[ ]", "[x]", "[X]"} {
		if pos := strings.Index(ln, old); pos >= 0 {
			lines[idx] = ln[:pos] + want + ln[pos+len(old):]
			return strings.Join(lines, "\n")
		}
	}
	return src
}

func buildChatTaskHandler(opts *markdown.Options, actions ChatActions) func(line int, checked bool) {
	return func(line int, checked bool) {
		st := lookupMarkdownLightboxState(opts)
		rowID := lookupMarkdownRowID(opts)
		if st != nil && rowID != "" {
			if row := st.Row(rowID); row != nil && row.Text != nil {
				cur := row.Text.Peek()
				if next := ToggleMarkdownTaskLine(cur, line, checked); next != cur {
					row.Text.Set(next)
				}
			}
		}
		if tt, ok := actions.(taskToggleAction); ok {
			tt.ToggleTask(rowID, line, checked)
		}
		if st != nil && st.OnTaskToggle != nil {
			st.OnTaskToggle(rowID, line, checked)
		}
	}
}

func buildChatCodeFenceHandlers(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
) map[string]func(b *markdown.CodeBlockView) {
	return map[string]func(b *markdown.CodeBlockView){
		"svg": func(b *markdown.CodeBlockView) {
			renderChatSVGFence(t, opts, b)
		},
		"carousel": func(b *markdown.CodeBlockView) {
			renderChatCarouselFence(t, opts, actions, b)
		},
	}
}

func renderChatSVGFence(t kit.Tokens, opts *markdown.Options, b *markdown.CodeBlockView) {
	ui.Dynamic(func() {
		src := b.Code()
		streaming := b.Open()
		ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
		svgview.View(svgview.Props{
			Tokens:    ct.Tokens,
			Source:    src,
			Streaming: streaming,
			Labels: svgview.Labels{
				Preview:  t.T(i18n.KeyDeclarativePreview),
				Source:   t.T(i18n.KeyDeclarativeSource),
				Copy:     t.T(i18n.KeyDeclarativeCopySource),
				Lightbox: t.T(i18n.KeyDeclarativeZoomLightbox),
				Warning:  t.T(i18n.KeyDeclarativeSvgUnsupported),
			},
			OnOpenLightbox: func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
				if st := lookupMarkdownLightboxState(opts); st != nil {
					st.OpenLightbox(&LightboxImage{
						Title:    title,
						Source:   doc,
						RawPNG:   rawPNG,
						NaturalW: w,
						NaturalH: h,
					})
				}
			},
		})
	})
}

func renderChatCarouselFence(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	b *markdown.CodeBlockView,
) {
	activeIdx := ui.NewSignal(0)
	slidesMemo := ui.NewMemoFunc(func() []string {
		return SplitCarouselSlides(b.Code())
	}, slices.Equal)
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))

	step := func(delta int) {
		slides := slidesMemo.Peek()
		if len(slides) == 0 {
			return
		}
		next := activeIdx.Peek() + delta
		if next < 0 {
			next = 0
		}
		if next >= len(slides) {
			next = len(slides) - 1
		}
		activeIdx.Set(next)
	}

	slideOpts := cloneMarkdownOptions(opts)
	if slideOpts != nil {
		if slideOpts.Code != nil {
			cp := make(map[string]func(*markdown.CodeBlockView), len(slideOpts.Code))
			for k, fn := range slideOpts.Code {
				if k != "carousel" {
					cp[k] = fn
				}
			}
			slideOpts.Code = cp
		}
		registerChatMarkdownMeta(slideOpts, currentMarkdownScale(opts, DefaultFontScale))
		if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(slideOpts, st)
		}
		if cache, loader := lookupMarkdownImageLoader(opts); cache != nil || loader != nil {
			bindMarkdownImageLoader(slideOpts, cache, loader)
			slideOpts.Block = buildChatBlockHandler(t, slideOpts, actions, cache, loader)
		}
	}

	card := ui.Column().Role(ui.RoleRegion).Label("Carousel").Focusable().Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Overflow(s.Clip),
	)
	card.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 {
			return false
		}
		if ev.Key == ui.KeyLeft {
			step(-1)
			return true
		}
		if ev.Key == ui.KeyRight {
			step(1)
			return true
		}
		return false
	})

	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 10),
			s.Align(s.Center),
			s.Gap(6),
			s.BorderWidth(0, 0, ct.BorderWidth, 0),
			s.BorderColor(ct.HairlineSubtle),
		).Children(func() {
			chatGhostIconButton(
				ct,
				icons.ChevronLeft,
				t.T(i18n.KeyChatPreviousImage),
				t.T(i18n.KeyChatPreviousImage),
				func() { step(-1) },
			)
			ui.Spacer()
			ui.Text(func() string {
				slides := slidesMemo.Get()
				if len(slides) == 0 {
					return ""
				}
				cur := activeIdx.Get()
				if cur >= len(slides) {
					cur = len(slides) - 1
				}
				if cur < 0 {
					cur = 0
				}
				return strconv.Itoa(cur+1) + " / " + strconv.Itoa(len(slides))
			}).Style(
				kit.MonoMicroAttrs(t, "1 / 1"),
				s.TextColor(ct.MutedInk),
				s.NoWrap(true),
			)
			ui.Spacer()
			chatGhostIconButton(
				ct,
				icons.ChevronRight,
				t.T(i18n.KeyChatNextImage),
				t.T(i18n.KeyChatNextImage),
				func() { step(1) },
			)
		})

		ui.Box().Label("Carousel slide").Style(
			s.Width(s.Fill),
			s.Padding(12, 14),
		).Children(func() {
			ui.Dynamic(func() {
				slides := slidesMemo.Get()
				if len(slides) == 0 {
					return
				}
				cur := activeIdx.Get()
				if cur >= len(slides) {
					cur = len(slides) - 1
				}
				if cur < 0 {
					cur = 0
				}
				markdown.View(slides[cur], slideOpts).Style(s.Width(s.Fill))
			})
		})
	})
}

func buildChatBlockHandler(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
) func(d *parser.Document, i int) bool {
	return func(d *parser.Document, i int) bool {
		if d == nil {
			return false
		}
		b := d.Block(i)
		switch b.Kind {
		case parser.Table:
			return renderChatMarkdownTable(t, opts, d, i)
		case parser.Quote:
			if b.Alert != parser.NoAlert {
				return renderChatAlertBlock(t, opts, actions, cache, loadImage, d, i)
			}
			return false
		case parser.Paragraph:
			if renderChatFollowUpBlock(t, opts, actions, d, i) {
				return true
			}
			return renderChatMarkdownImageBlock(t, opts, cache, loadImage, d, i)
		default:
			return false
		}
	}
}

func alertStyleForKind(ct chatTokens, a parser.Alert) (s.Color, string) {
	switch a {
	case parser.AlertTip:
		return ct.SuccessInk, icons.Zap
	case parser.AlertImportant:
		p := ct.Tokens.Palette
		bg := p.Surface1
		if bg.A == 0 {
			bg = p.Raw.Background
		}
		col := kit.Color(theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Magenta, bg, theme.MinContrastText))
		return col, icons.CheckCircle
	case parser.AlertWarning:
		return ct.WarnInk, icons.AlertTriangle
	case parser.AlertCaution:
		return ct.ErrorInk, icons.ShieldAlert
	default:
		return ct.LinkInk, icons.Info
	}
}

func extractAlertBodyMarkdown(d *parser.Document, i int) string {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return ""
	}
	raw := src[b.Start:b.End]
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	skippedMarker := false
	for _, ln := range lines {
		ln = strings.TrimSuffix(ln, "\r")
		trimmed := strings.TrimLeft(ln, " \t")
		if strings.HasPrefix(trimmed, ">") {
			trimmed = strings.TrimPrefix(trimmed, ">")
			if strings.HasPrefix(trimmed, " ") {
				trimmed = trimmed[1:]
			}
		}
		if !skippedMarker {
			cand := strings.TrimSpace(trimmed)
			if strings.HasPrefix(cand, "[!") && strings.HasSuffix(cand, "]") {
				skippedMarker = true
				continue
			}
		}
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func renderChatAlertBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	if b.Alert == parser.NoAlert {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	accent, iconName := alertStyleForKind(ct, b.Alert)
	bodyMD := extractAlertBodyMarkdown(d, i)

	innerOpts := cloneMarkdownOptions(opts)
	if innerOpts != nil {
		registerChatMarkdownMeta(innerOpts, currentMarkdownScale(opts, DefaultFontScale))
		if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(innerOpts, st)
		}
		bindMarkdownImageLoader(innerOpts, cache, loadImage)
		innerOpts.Block = buildChatBlockHandler(t, innerOpts, actions, cache, loadImage)
	}

	tintAlpha := float32(0.08)
	if ct.IsLight {
		tintAlpha = 0.06
	}
	ui.Row().Role(ui.RoleRegion).Label("Alert "+b.Alert.String()).Style(
		s.Width(s.Fill),
		s.Align(s.Stretch),
		s.Radius(ChatRadiusMD),
		s.Background(accent.Alpha(tintAlpha)),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(accent.Alpha(0.28)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Box().Style(
			s.Width(3),
			s.Background(accent),
			s.NoShrink(true),
		)
		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Gap(4),
			s.Padding(10, 12),
		).Children(func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(6),
				s.TextColor(accent),
			).Children(func() {
				icons.Render(iconName, 14)
				ui.Text(b.Alert.String()).Style(
					ct.sansStyle(ct.UISize, s.Semibold),
					s.TextColor(accent),
					s.NoWrap(true),
				)
			})
			if bodyMD != "" {
				markdown.View(bodyMD, innerOpts).Style(s.Width(s.Fill))
			}
		})
	})
	return true
}

func dispatchFollowUpPrompt(opts *markdown.Options, actions ChatActions, prompt string) {
	st := lookupMarkdownLightboxState(opts)
	if st != nil && st.OnFollowUp != nil {
		st.OnFollowUp(prompt)
		return
	}
	if cb, ok := actions.(*CallbackActions); ok {
		if cb.OnSendPrompt != nil {
			cb.OnSendPrompt(prompt)
			return
		}
		if cb.OnSend != nil {
			cb.Send(SendPayload{Text: prompt})
			return
		}
		if st != nil && st.Draft != nil {
			st.Draft.Set(prompt)
		}
		return
	}
	if ps, ok := actions.(promptSendAction); ok {
		ps.SendPrompt(prompt)
		return
	}
	if actions != nil {
		actions.Send(SendPayload{Text: prompt})
		return
	}
	if st != nil && st.Draft != nil {
		st.Draft.Set(prompt)
	}
}

func renderChatFollowUpBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return false
	}
	raw := src[b.Start:b.End]
	if !strings.Contains(raw, ":followup[") {
		return false
	}
	cleaned, chips := ParseFollowUpDirectives(raw)
	if len(chips) == 0 {
		return false
	}

	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		if cleaned != "" {
			proseOpts := cloneMarkdownOptions(opts)
			if proseOpts != nil {
				proseOpts.Block = nil
				registerChatMarkdownMeta(proseOpts, currentMarkdownScale(opts, DefaultFontScale))
				if st := lookupMarkdownLightboxState(opts); st != nil {
					BindChatMarkdownLightbox(proseOpts, st)
				}
			}
			markdown.View(cleaned, proseOpts).Style(s.Width(s.Fill))
		}
		ui.Row().Role(ui.RoleGroup).Label("Follow-up suggestions").Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(6),
			s.Align(s.Center),
		).Children(func() {
			for _, item := range chips {
				chip := item
				btn := ui.ButtonBase().Label(chip.Label).Style(
					s.Height(28),
					s.Padding(0, 10),
					s.Gap(6),
					s.Radius(kit.RadiusMD),
					s.Background(ct.CodeBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineStrong),
					s.TextColor(ct.StrongInk),
					s.Align(s.Center),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.ActiveBG), s.BorderColor(ct.LinkInk)),
					kit.ButtonPressMotion(),
				)
				btn.OnClick(func() {
					dispatchFollowUpPrompt(opts, actions, chip.Prompt)
				})
				btn.Children(func() {
					ui.Text(chip.Label).Style(
						ct.sansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.StrongInk),
						s.NoWrap(true),
					)
					ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ArrowUpRight, 12)
					})
				})
			}
		})
	})
	return true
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
				tip = t.T(i18n.KeyChatViewImage)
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
					fallback = t.T(i18n.KeyChatImage)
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
		tip.Style(ct.popoverCardMotionStyle(0, 240, ui.SideTop, s.Center)...).Style(s.Padding(6), s.Gap(4))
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

func containsOpenUILowerASCII(s string) bool {
	const needle = "openui"
	n := len(s)
	if n < len(needle) {
		return false
	}
	limit := n - len(needle)
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != 'o' && c != 'O' {
			continue
		}
		if (s[i+1]|0x20) == 'p' &&
			(s[i+2]|0x20) == 'e' &&
			(s[i+3]|0x20) == 'n' &&
			(s[i+4]|0x20) == 'u' &&
			(s[i+5]|0x20) == 'i' {
			return true
		}
	}
	return false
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
	norm := raw
	if strings.Contains(norm, "\r\n") {
		norm = strings.ReplaceAll(norm, "\r\n", "\n")
	}
	if !containsOpenUIFence(norm) {
		trimmed := strings.TrimSpace(norm)
		if trimmed == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: trimmed}}
	}

	var segs []BodySegment
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	segStart := -1
	segEnd := 0
	var ouiBuf strings.Builder
	useOUIBuf := false

	flushRange := func(kind BodySegmentKind) {
		if kind == BodySegmentOpenUI && useOUIBuf {
			joined := strings.TrimSpace(ouiBuf.String())
			ouiBuf.Reset()
			useOUIBuf = false
			if joined != "" {
				segs = append(segs, BodySegment{Kind: kind, Text: joined})
			}
			return
		}
		if segStart < 0 {
			return
		}
		joined := strings.TrimSpace(norm[segStart:segEnd])
		segStart = -1
		if joined != "" {
			segs = append(segs, BodySegment{Kind: kind, Text: joined})
		}
	}

	addRange := func(start, end int) {
		if segStart < 0 {
			segStart = start
		}
		segEnd = end
	}

	for pos := 0; pos <= len(norm); {
		nl := strings.IndexByte(norm[pos:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(norm)
		} else {
			lineEnd = pos + nl
		}
		ln := norm[pos:lineEnd]

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					flushRange(BodySegmentOpenUI)
					goto nextLine
				}
			}
			if useOUIBuf {
				if ouiBuf.Len() > 0 {
					ouiBuf.WriteByte('\n')
				}
				ouiBuf.WriteString(ln)
			} else {
				addRange(pos, lineEnd)
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			addRange(pos, lineEnd)
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			inlineCode := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				inlineCode = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				flushRange(BodySegmentMarkdown)
				inOpenUI = true
				openTicks = ticks
				quote = 0
				if inlineCode != "" {
					useOUIBuf = true
					ouiBuf.Reset()
					ouiBuf.WriteString(inlineCode)
					quote = advanceOpenUIQuote(inlineCode, 0)
				}
			} else {
				inOtherFence = true
				otherTicks = ticks
				addRange(pos, lineEnd)
			}
		} else {
			addRange(pos, lineEnd)
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
	}
	if inOpenUI {
		flushRange(BodySegmentOpenUI)
	} else {
		flushRange(BodySegmentMarkdown)
	}
	return segs
}

func containsOpenUIFence(raw string) bool {
	if !strings.Contains(raw, "```") || !containsOpenUILowerASCII(raw) {
		return false
	}
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	for pos := 0; ; {
		nl := strings.IndexByte(raw[pos:], '\n')
		var ln string
		if nl < 0 {
			ln = raw[pos:]
		} else {
			ln = raw[pos : pos+nl]
		}
		if len(ln) > 0 && ln[len(ln)-1] == '\r' {
			ln = ln[:len(ln)-1]
		}

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					goto nextLine
				}
			}
			if strings.TrimSpace(ln) != "" {
				return true
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			inlineCode := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				inlineCode = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				if inlineCode != "" {
					return true
				}
				inOpenUI = true
				openTicks = ticks
				quote = 0
			} else {
				inOtherFence = true
				otherTicks = ticks
			}
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos += nl + 1
	}
	return false
}

// RenderMarkdownBody renders actively streaming rows with markdown.Stream and
// all finished history rows with static markdown.View + oversize downgrade.
func RenderMarkdownBody(t kit.Tokens, opts *markdown.Options, row *MessageRow) {
	RenderMessageContent(t, opts, nil, row)
}

func openUILightboxHandler(state *SessionState) func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
	if state == nil {
		return nil
	}
	return func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
		state.OpenLightbox(&LightboxImage{
			Title:    title,
			Source:   doc,
			RawPNG:   rawPNG,
			NaturalW: w,
			NaturalH: h,
		})
	}
}

func formatQuoteAnnotateDraft(anchor, snippet, note string) string {
	header := strings.TrimSpace(snippet)
	if a := strings.TrimSpace(anchor); a != "" {
		if header != "" {
			header = "[" + a + "] " + header
		} else {
			header = "[" + a + "]"
		}
	}
	var b strings.Builder
	if header != "" {
		b.WriteString("> ")
		b.WriteString(header)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(n)
	}
	return b.String()
}

func openUIQuoteAnnotateHandler(state *SessionState) func(anchor, snippet, note string) {
	if state == nil {
		return nil
	}
	return func(anchor, snippet, note string) {
		if state.OnQuoteAnnotate != nil {
			state.OnQuoteAnnotate(anchor, snippet, note)
			return
		}
		if state.Draft == nil {
			return
		}
		block := formatQuoteAnnotateDraft(anchor, snippet, note)
		if block == "" {
			return
		}
		cur := strings.TrimRight(state.Draft.String(), "\n")
		if cur == "" {
			state.Draft.Set(block)
			return
		}
		state.Draft.Set(cur + "\n\n" + block)
	}
}

func openUIOpenCanvasHandler(state *SessionState) func(surfaceID, title, openuiSource string) {
	if state == nil {
		return nil
	}
	return func(surfaceID, title, openuiSource string) {
		state.OpenCanvas(surfaceID, title, openuiSource)
	}
}

func openUINotDrawnHandler(state *SessionState, surfaceID, sourceText string) func(diagnostics []openui.Diagnostic) {
	if state == nil || state.OnReportNotDrawn == nil {
		return nil
	}
	return func(diagnostics []openui.Diagnostic) {
		state.reportOpenUINotDrawn(surfaceID, sourceText, diagnostics)
	}
}

func openUISurfaceID(row *MessageRow, slot int) string {
	prefix := "openui"
	if row != nil && row.ID != "" {
		prefix = row.ID + ":openui"
	}
	if slot < 0 {
		return prefix
	}
	return prefix + ":" + strconv.Itoa(slot)
}

func renderOpenUIDoc(
	t kit.Tokens,
	state *SessionState,
	doc *openui.Document,
	row *MessageRow,
	slot int,
	sourceText string,
	onAction func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	surfaceID := openUISurfaceID(row, slot)
	if doc == nil || doc.Root == nil {
		if doc != nil && !doc.Streaming && state != nil {
			state.reportOpenUINotDrawn(surfaceID, sourceText, doc.Errors)
		}
		return
	}
	if state != nil {
		state.clearOpenUINotDrawn(surfaceID)
	}
	openui.RenderDocument(openui.RenderProps{
		Tokens:            t,
		Doc:               doc,
		Runtime:           row.openuiRuntime(slot),
		OnAction:          onAction,
		OnBeforeToggle:    onBeforeToggle,
		OnPreviewLightbox: openUILightboxHandler(state),
		OnQuoteAnnotate:   openUIQuoteAnnotateHandler(state),
		OnOpenCanvas:      openUIOpenCanvasHandler(state),
		OnReportNotDrawn:  openUINotDrawnHandler(state, surfaceID, sourceText),
		SourceText:        sourceText,
		SurfaceID:         surfaceID,
	})
}

var chatOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

type streamSegmentSlot struct {
	index   int
	kind    BodySegmentKind
	ouiSlot int
}

func renderStaticMarkdownOnly(t kit.Tokens, scale int, opts *markdown.Options, raw, findQ string) {
	if raw == "" {
		return
	}
	updateMarkdownScale(t, opts, scale)
	for _, seg := range declarative.DowngradeOversizeMarkdown(raw, DefaultOversizeParagraphBytes) {
		if seg.Kind == declarative.SegmentPlainDowngraded {
			renderDowngradedBlock(t, scale, seg)
		} else {
			txt := seg.Text
			if findQ != "" {
				txt = injectFindMarks(txt, findQ)
			}
			markdown.View(txt, opts).Style(s.Width(s.Fill))
		}
	}
}

func renderStaticMessageSegments(
	t kit.Tokens,
	state *SessionState,
	scale int,
	opts *markdown.Options,
	row *MessageRow,
	raw, findQ string,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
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
			renderOpenUIDoc(st, state, doc, row, slot, bseg.Text, onOpenUI, onBeforeToggle)
			continue
		}
		renderStaticMarkdownOnly(t, scale, opts, bseg.Text, findQ)
	}
}

func renderOpenUIStreamingSkeleton(t kit.Tokens, scale int) {
	ct := resolveChatTokens(t, scale)
	ui.Row().Role(ui.RoleStatus).Label("OpenUI streaming skeleton").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 14),
		s.Radius(ChatRadiusMD),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
		ui.Text(t.T(i18n.KeyChatOpenuiStreaming)).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.SingleLine(true),
		)
	})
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
	state *SessionState,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	row *MessageRow,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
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
			rt := row.openuiRuntime(sl.ouiSlot)
			sp := openui.NewStreamParser(chatOpenUILib())
			var prevTxt string

			feed := func(txt string) *openui.Document {
				if txt == "" {
					prevTxt = ""
					return nil
				}
				var doc *openui.Document
				if prevTxt != "" && strings.HasPrefix(txt, prevTxt) {
					delta := txt[len(prevTxt):]
					if delta == "" {
						return sp.Snapshot()
					}
					doc = sp.WriteChunk(delta)
				} else {
					sp = openui.NewStreamParser(chatOpenUILib())
					doc = sp.WriteChunk(txt)
				}
				prevTxt = txt
				return doc
			}

			initDoc := feed(segText.Peek())
			prevDoc := initDoc
			hasRoot := ui.NewSignal(initDoc != nil && initDoc.Root != nil)
			c := ui.Current()
			var (
				pendingTxt  string
				hasPending  bool
				cancelFlush func()
			)
			applyText := func(txt string) {
				if txt == prevTxt {
					return
				}
				doc := feed(txt)
				if doc == nil || doc.Root == nil || doc == prevDoc {
					return
				}
				prevDoc = doc
				rt.SyncDocument(doc)
				if !hasRoot.Peek() {
					hasRoot.Set(true)
				}
			}
			flushPending := func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
				if !hasPending {
					return
				}
				txt := pendingTxt
				hasPending = false
				applyText(txt)
			}
			ui.OnCleanup(func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
			})

			ui.Watch(segText.Get, func(txt, _ string) {
				if txt == prevTxt {
					return
				}
				if c == nil || row.Done.Peek() || strings.HasSuffix(txt, "\n") || !hasRoot.Peek() {
					pendingTxt = txt
					hasPending = true
					flushPending()
					return
				}
				pendingTxt = txt
				hasPending = true
				if cancelFlush == nil {
					cancelFlush = c.After(openuiStreamCoalesceWindow, flushPending)
				}
			})
			ui.Watch(row.Done.Get, func(done, _ bool) {
				if done {
					flushPending()
					if finalDoc := sp.End(); finalDoc != nil {
						prevDoc = finalDoc
						rt.SyncDocument(finalDoc)
						if finalDoc.Root != nil && !hasRoot.Peek() {
							hasRoot.Set(true)
						}
					}
				}
			})

			ui.Show(hasRoot, func() {
				ui.Dynamic(func() {
					scale := DefaultFontScale
					if scaleSig != nil {
						scale = scaleSig.Get()
					}
					doc := rt.CurrentDocument()
					if doc == nil {
						doc = initDoc
					}
					renderOpenUIDoc(
						scaledChatTokens(t, scale),
						state,
						doc,
						row,
						sl.ouiSlot,
						segText.Peek(),
						onOpenUI,
						onBeforeToggle,
					)
				})
			}, func() {
				ui.Show(row.Streaming, func() {
					ui.Dynamic(func() {
						scale := DefaultFontScale
						if scaleSig != nil {
							scale = scaleSig.Get()
						}
						renderOpenUIStreamingSkeleton(t, scale)
					})
				})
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
	renderMessageContentScaled(t, nil, opts, actions, row, true)
}

func renderMessageContentScaled(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
	enableOpenUI bool,
) {
	if row == nil {
		return
	}
	var scaleSig *ui.Signal[int]
	var onBeforeToggle func()
	if state != nil {
		scaleSig = state.FontScale
		onBeforeToggle = state.HoldPlace
	}
	rowOpts := opts
	if opts != nil && (state != nil || row.ID != "") {
		scale := DefaultFontScale
		if scaleSig != nil {
			scale = scaleSig.Peek()
		}
		if state != nil {
			BindChatMarkdownLightbox(opts, state)
		}
		rowOpts = cloneMarkdownOptions(opts)
		registerChatMarkdownMeta(rowOpts, scale)
		if state != nil {
			BindChatMarkdownLightbox(rowOpts, state)
		} else if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(rowOpts, st)
		}
		bindMarkdownRowID(rowOpts, row.ID)
		cache, loader := lookupMarkdownImageLoader(opts)
		bindMarkdownImageLoader(rowOpts, cache, loader)
		rowOpts.CodeBlock = func(b *markdown.CodeBlockView) {
			renderChatCodeBlock(t, rowOpts, b, actions, false)
		}
		rowOpts.Code = buildChatCodeFenceHandlers(t, rowOpts, actions)
		rowOpts.Math = func(tex string) {
			renderChatMathBlock(t, rowOpts, tex, false)
		}
		rowOpts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
			return renderChatInlineMath(t, rowOpts, tex, size, false)
		}
		rowOpts.OnTask = buildChatTaskHandler(rowOpts, actions)
		rowOpts.Block = buildChatBlockHandler(t, rowOpts, actions, cache, loader)
	}
	if !enableOpenUI {
		ui.Show(row.Streaming, func() {
			renderScaledMarkdownStream(t, scaleSig, rowOpts, row.Text, row.Done)
		}, func() {
			ui.Dynamic(func() {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				findQ := activeFindQuery(state)
				renderStaticMarkdownOnly(t, scale, rowOpts, row.Text.Get(), findQ)
			})
		})
		return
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
			renderStreamingOpenUISegments(t, state, scaleSig, rowOpts, row, onOpenUI, onBeforeToggle)
		}, func() {
			renderScaledMarkdownStream(t, scaleSig, rowOpts, row.Text, row.Done)
		})
	}, func() {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			updateMarkdownScale(t, opts, scale)
			findQ := activeFindQuery(state)
			activeOpts := rowOpts
			if findQ != "" && activeOpts != nil && activeOpts.Theme != nil {
				ct := resolveChatTokens(t, scale)
				if isActiveFindRow(state, row.ID) {
					activeOpts.Theme.Mark = ct.FindMatchBG.Alpha(0.75)
				} else {
					activeOpts.Theme.Mark = ct.FindMatchBG
				}
			}
			renderStaticMessageSegments(t, state, scale, activeOpts, row, row.Text.Get(), findQ, onOpenUI, onBeforeToggle)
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
			renderOpenUIDoc(
				scaledChatTokens(t, scale),
				state,
				openui.ParseBatch(chatOpenUILib(), src),
				row,
				-1,
				src,
				onOpenUI,
				onBeforeToggle,
			)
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
		s.Radius(ChatRadiusMD),
		s.Padding(10, 12),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(ct.WarnInk)).Children(func() {
			icons.Render(icons.AlertTriangle, 14)
			ui.Text(t.T(i18n.KeyChatPlainTextFallback)).Style(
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
