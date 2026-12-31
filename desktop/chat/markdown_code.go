package chat

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
)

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

// DetectInlineCodePath parses inline file refs ("pkg/foo.go:42"), rejecting non-file dotted identifiers.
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
	type cachedCodeLine struct {
		text     string
		inState  uint64
		outState uint64
		spans    []ui.Span
	}
	var (
		cachedCode  string
		cachedLines []cachedCodeLine
		cachedOut   []ui.Span
	)
	tokenizeLine := func(line string, inState uint64) (cachedCodeLine, uint64) {
		toks, outState := tok.Tokenize(line, inState, nil)
		lineSpans := make([]ui.Span, 0, len(toks)+1)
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
				lineSpans = append(lineSpans, ui.Span{Text: line[start:end], Style: st})
			}
			start = max(start, end)
		}
		if start < len(line) {
			lineSpans = append(lineSpans, ui.Span{Text: line[start:], Style: s.TextColor(cc.Text)})
		}
		return cachedCodeLine{
			text:     line,
			inState:  inState,
			outState: outState,
			spans:    lineSpans,
		}, outState
	}
	sameSpanSlice := func(a, b []ui.Span) bool {
		if len(a) != len(b) {
			return false
		}
		if len(a) == 0 {
			return true
		}
		return &a[0] == &b[0]
	}
	spans := ui.NewMemoFunc(func() []ui.Span {
		code := strings.TrimSuffix(b.Code(), "\n")
		if cachedOut != nil && code == cachedCode {
			return cachedOut
		}
		cachedCode = code
		if code == "" {
			cachedLines = nil
			cachedOut = []ui.Span{{Text: " "}}
			return cachedOut
		}
		if tok == nil {
			cachedLines = nil
			cachedOut = []ui.Span{{Text: code, Style: s.TextColor(cc.Text)}}
			return cachedOut
		}
		lines := strings.Split(code, "\n")
		nextLines := make([]cachedCodeLine, len(lines))
		var state uint64
		totalSpans := 0
		for li, line := range lines {
			if li < len(cachedLines) && cachedLines[li].text == line && cachedLines[li].inState == state {
				nextLines[li] = cachedLines[li]
				state = cachedLines[li].outState
			} else {
				var entry cachedCodeLine
				entry, state = tokenizeLine(line, state)
				nextLines[li] = entry
			}
			totalSpans += len(nextLines[li].spans) + 1
		}
		cachedLines = nextLines
		out := make([]ui.Span, 0, max(totalSpans, 1))
		for li, entry := range cachedLines {
			if li > 0 {
				out = append(out, ui.Span{Text: "\n"})
			}
			out = append(out, entry.spans...)
		}
		if len(out) == 0 {
			out = append(out, ui.Span{Text: " "})
		}
		cachedOut = out
		return cachedOut
	}, sameSpanSlice)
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
	renderChatCodeBlockFor(t, opts, b, actions, plain, lookupMarkdownRowID(opts), lookupMarkdownBaseLine(opts))
}

func renderChatCodeBlockFor(
	t kit.Tokens,
	opts *markdown.Options,
	b *markdown.CodeBlockView,
	actions ChatActions,
	plain bool,
	rowID string,
	baseLine int,
) {
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	var wrapped *ui.Signal[bool]
	if st := lookupMarkdownLightboxState(opts); st != nil && rowID != "" {
		if baseLine < 1 {
			baseLine = 1
		}
		absLine := baseLine - 1 + b.SourceLine()
		key := rowID + ":code:" + strconv.Itoa(absLine) + ":" + b.Language
		wrapped = st.CodeWrapSignal(key)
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
				openChatFileFromClick(actions, filePath, fileLine)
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
