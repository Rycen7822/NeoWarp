package dataview

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	// MaxNotebookBytes caps accepted .ipynb file size to prevent excessive memory use.
	MaxNotebookBytes = 8 * 1024 * 1024
	// MaxNotebookCells caps the number of cells parsed into a Notebook.
	MaxNotebookCells = 500
	// MaxCellOutputs caps outputs decoded per code cell.
	MaxCellOutputs = 32
	// MaxInlineImageBytes caps a single decoded base64 output image.
	MaxInlineImageBytes = 4 * 1024 * 1024

	notebookMaxMediaHeight float32 = 360
)

var (
	// ErrInvalidNotebook reports malformed or non-notebook JSON input.
	ErrInvalidNotebook = errors.New("dataview: invalid jupyter notebook json")
	// ErrNotebookTooLarge reports an .ipynb payload exceeding MaxNotebookBytes.
	ErrNotebookTooLarge = errors.New("dataview: notebook exceeds max byte budget")
)

// Notebook represents a parsed read-only Jupyter Notebook document.
type Notebook struct {
	NBFormat       int
	NBFormatMinor  int
	KernelName     string
	Language       string
	Cells          []NotebookCell
	TruncatedCells int
}

// NotebookCell holds one Markdown, code, or raw cell in a Notebook.
type NotebookCell struct {
	CellType       string
	ExecutionCount *int
	Source         string
	Outputs        []NotebookOutput
}

// NotebookOutput holds one sanitized cell execution output. Raw text/html
// script payloads are never rendered and are flagged via SkippedHTML.
type NotebookOutput struct {
	OutputType  string
	Name        string
	Text        string
	PNG         []byte
	JPEG        []byte
	SVG         string
	JSON        string
	ErrorName   string
	ErrorValue  string
	Traceback   []string
	SkippedHTML bool
}

type rawNotebookJSON struct {
	NBFormat      int                 `json:"nbformat"`
	NBFormatMinor int                 `json:"nbformat_minor"`
	Metadata      rawNotebookMetadata `json:"metadata"`
	Cells         []rawNotebookCell   `json:"cells"`
}

type rawNotebookMetadata struct {
	KernelSpec struct {
		DisplayName string `json:"display_name"`
		Name        string `json:"name"`
		Language    string `json:"language"`
	} `json:"kernelspec"`
	LanguageInfo struct {
		Name string `json:"name"`
	} `json:"language_info"`
}

type rawNotebookCell struct {
	CellType       string              `json:"cell_type"`
	ExecutionCount *int                `json:"execution_count"`
	Source         json.RawMessage     `json:"source"`
	Outputs        []rawNotebookOutput `json:"outputs"`
}

type rawNotebookOutput struct {
	OutputType string                     `json:"output_type"`
	Name       string                     `json:"name"`
	Text       json.RawMessage            `json:"text"`
	Data       map[string]json.RawMessage `json:"data"`
	EName      string                     `json:"ename"`
	EValue     string                     `json:"evalue"`
	Traceback  []string                   `json:"traceback"`
}

// ParseNotebook parses raw .ipynb JSON bytes into a read-only Notebook while
// stripping ANSI sequences from tracebacks and omitting unsafe text/html output.
func ParseNotebook(raw []byte) (*Notebook, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, ErrInvalidNotebook
	}
	if len(raw) > MaxNotebookBytes {
		return nil, fmt.Errorf("%w (%d > %d)", ErrNotebookTooLarge, len(raw), MaxNotebookBytes)
	}

	var doc rawNotebookJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidNotebook, err)
	}
	if doc.NBFormat <= 0 && len(doc.Cells) == 0 {
		return nil, ErrInvalidNotebook
	}

	kernel := strings.TrimSpace(doc.Metadata.KernelSpec.DisplayName)
	if kernel == "" {
		kernel = strings.TrimSpace(doc.Metadata.KernelSpec.Name)
	}
	lang := strings.TrimSpace(doc.Metadata.LanguageInfo.Name)
	if lang == "" {
		lang = strings.TrimSpace(doc.Metadata.KernelSpec.Language)
	}

	nb := &Notebook{
		NBFormat:      doc.NBFormat,
		NBFormatMinor: doc.NBFormatMinor,
		KernelName:    kernel,
		Language:      lang,
	}

	limit := len(doc.Cells)
	if limit > MaxNotebookCells {
		nb.TruncatedCells = limit - MaxNotebookCells
		limit = MaxNotebookCells
	}
	nb.Cells = make([]NotebookCell, 0, limit)

	for i := 0; i < limit; i++ {
		rc := doc.Cells[i]
		cellType := strings.ToLower(strings.TrimSpace(rc.CellType))
		if cellType == "" {
			cellType = "raw"
		}
		cell := NotebookCell{
			CellType:       cellType,
			ExecutionCount: rc.ExecutionCount,
			Source:         decodeNBStringOrLines(rc.Source),
		}
		outLimit := min(len(rc.Outputs), MaxCellOutputs)
		if outLimit > 0 {
			cell.Outputs = make([]NotebookOutput, 0, outLimit)
			for j := 0; j < outLimit; j++ {
				cell.Outputs = append(cell.Outputs, decodeNBOutput(rc.Outputs[j]))
			}
		}
		nb.Cells = append(nb.Cells, cell)
	}
	return nb, nil
}

func decodeNBOutput(ro rawNotebookOutput) NotebookOutput {
	out := NotebookOutput{
		OutputType: strings.ToLower(strings.TrimSpace(ro.OutputType)),
		Name:       strings.ToLower(strings.TrimSpace(ro.Name)),
	}
	switch out.OutputType {
	case "stream":
		out.Text = stripANSI(decodeNBStringOrLines(ro.Text))
	case "error":
		out.ErrorName = stripANSI(ro.EName)
		out.ErrorValue = stripANSI(ro.EValue)
		if len(ro.Traceback) > 0 {
			out.Traceback = make([]string, len(ro.Traceback))
			for i, line := range ro.Traceback {
				out.Traceback[i] = stripANSI(line)
			}
		}
	default:
		if len(ro.Data) == 0 {
			out.Text = stripANSI(decodeNBStringOrLines(ro.Text))
			return out
		}
		if rawPNG, ok := ro.Data["image/png"]; ok {
			out.PNG = decodeNBBase64Image(rawPNG)
		}
		if rawJPEG, ok := ro.Data["image/jpeg"]; ok {
			out.JPEG = decodeNBBase64Image(rawJPEG)
		}
		if rawSVG, ok := ro.Data["image/svg+xml"]; ok {
			out.SVG = decodeNBStringOrLines(rawSVG)
		}
		if rawJSON, ok := ro.Data["application/json"]; ok {
			out.JSON = formatPrettyJSON(rawJSON)
		}
		if rawText, ok := ro.Data["text/plain"]; ok {
			out.Text = stripANSI(decodeNBStringOrLines(rawText))
		}
		if _, ok := ro.Data["text/html"]; ok {
			out.SkippedHTML = true
		}
	}
	return out
}

func decodeNBStringOrLines(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var single string
	if err := json.Unmarshal(trimmed, &single); err == nil {
		return single
	}
	var lines []string
	if err := json.Unmarshal(trimmed, &lines); err == nil {
		return strings.Join(lines, "")
	}
	return ""
}

func decodeNBBase64Image(raw json.RawMessage) []byte {
	b64 := decodeNBStringOrLines(raw)
	if b64 == "" {
		return nil
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, b64)
	if base64.StdEncoding.DecodedLen(len(cleaned)) > MaxInlineImageBytes {
		return nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
		return decoded
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(cleaned); err == nil {
		return decoded
	}
	return nil
}

func formatPrettyJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, trimmed, "", "  "); err == nil {
		return buf.String()
	}
	return string(trimmed)
}

func stripANSI(input string) string {
	if !strings.ContainsRune(input, '\x1b') {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	for i := 0; i < len(input); {
		if input[i] != '\x1b' {
			b.WriteByte(input[i])
			i++
			continue
		}
		if i+1 >= len(input) {
			break
		}
		next := input[i+1]
		switch next {
		case '[':
			i += 2
			for i < len(input) && (input[i] < 0x40 || input[i] > 0x7e) {
				i++
			}
			if i < len(input) {
				i++
			}
		case ']':
			i += 2
			for i < len(input) {
				if input[i] == '\x07' {
					i++
					break
				}
				if input[i] == '\x1b' && i+1 < len(input) && input[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
		default:
			i += 2
		}
	}
	return b.String()
}

// NotebookLabels customizes user-facing labels for NotebookView.
type NotebookLabels struct {
	Title             string
	Empty             string
	CellsFmt          string
	RawBadge          string
	JSONBadge         string
	OutputSkippedHTML string
	TruncatedFmt      string
}

// NotebookProps configures NotebookView.
type NotebookProps struct {
	Tokens         kit.Tokens
	Notebook       *Notebook
	Title          string
	Label          string
	Labels         NotebookLabels
	OnOpenLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
}

func resolveNotebookLabels(in NotebookLabels) NotebookLabels {
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "Jupyter Notebook"
	}
	if strings.TrimSpace(in.Empty) == "" {
		in.Empty = "Empty notebook."
	}
	if strings.TrimSpace(in.CellsFmt) == "" {
		in.CellsFmt = "%d cells"
	}
	if strings.TrimSpace(in.RawBadge) == "" {
		in.RawBadge = "RAW"
	}
	if strings.TrimSpace(in.JSONBadge) == "" {
		in.JSONBadge = "JSON"
	}
	if strings.TrimSpace(in.OutputSkippedHTML) == "" {
		in.OutputSkippedHTML = "HTML output omitted (native-only viewer)"
	}
	if strings.TrimSpace(in.TruncatedFmt) == "" {
		in.TruncatedFmt = "%d additional cells omitted"
	}
	return in
}

func cardSurfaceColors(p theme.DerivedPalette) (cardBg, innerBg theme.RGBA) {
	if p.Raw.IsLight {
		return p.Surface1, p.Raw.Background.Solid()
	}
	return p.Surface3, p.Surface2
}

// NotebookView renders a read-only native MyGo viewer for a parsed Jupyter
// Notebook, including Markdown + LaTeX math + native SVG, numbered code cells,
// PNG/JPEG/SVG/JSON/text outputs, and ANSI-stripped error tracebacks.
func NotebookView(props NotebookProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	labels := resolveNotebookLabels(props.Labels)
	cardBg, innerBg := cardSurfaceColors(p)

	title := strings.TrimSpace(props.Title)
	if title == "" {
		title = labels.Title
	}
	rootLabel := strings.TrimSpace(props.Label)
	if rootLabel == "" {
		rootLabel = title
	}

	root := ui.Column().Label(rootLabel).Style(
		s.Width(s.Fill),
		s.Gap(10),
		s.Padding(12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(cardBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	)

	nb := props.Notebook
	mdOpts := buildNotebookMarkdownOptions(t, props.OnOpenLightbox)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(6),
		).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if nb != nil {
				if nb.NBFormat > 0 {
					kit.Badge(kit.BadgeProps{
						Tokens:  t,
						Text:    fmt.Sprintf("nbformat %d.%d", nb.NBFormat, nb.NBFormatMinor),
						Tone:    kit.BadgeNeutral,
						Tabular: true,
					})
				}
				if nb.KernelName != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   nb.KernelName,
						Tone:   kit.BadgeAccent,
					})
				} else if nb.Language != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   nb.Language,
						Tone:   kit.BadgeAccent,
					})
				}
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf(labels.CellsFmt, len(nb.Cells)),
					Tone:    kit.BadgeMuted,
					Tabular: true,
				})
			}
		})

		if nb == nil || len(nb.Cells) == 0 {
			ui.Text(labels.Empty).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		for idx, cell := range nb.Cells {
			renderNotebookCell(t, innerBg, mdOpts, idx, cell, labels, props.OnOpenLightbox)
		}

		if nb.TruncatedCells > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    fmt.Sprintf(labels.TruncatedFmt, nb.TruncatedCells),
				Tone:    kit.BadgeWarning,
				Tabular: true,
			})
		}
	})

	return root
}

func buildNotebookMarkdownOptions(
	t kit.Tokens,
	onLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32),
) *markdown.Options {
	ink := kit.Color(t.Palette.TextMain)
	return &markdown.Options{
		Theme:      declarative.BuildMarkdownTheme(t),
		Extensions: parser.Default | parser.ExtDollarMath,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return mathview.InlineObject(tex, size, ink, t)
		},
		Math: func(tex string) {
			mathview.BlockView(mathview.BlockProps{
				Tokens:       t,
				TeX:          tex,
				HideControls: true,
			})
		},
		Code: map[string]func(*markdown.CodeBlockView){
			"svg": func(b *markdown.CodeBlockView) {
				svgview.View(svgview.Props{
					Tokens:         t,
					Source:         b.Code(),
					Streaming:      b.Open(),
					OnOpenLightbox: onLightbox,
				})
			},
		},
	}
}

func renderNotebookCell(
	t kit.Tokens,
	innerBg theme.RGBA,
	mdOpts *markdown.Options,
	idx int,
	cell NotebookCell,
	labels NotebookLabels,
	onLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32),
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	switch cell.CellType {
	case "markdown":
		ui.Box().Label(fmt.Sprintf("Markdown Cell %d", idx+1)).Style(
			s.Width(s.Fill),
			s.Padding(6, 8),
		).Children(func() {
			markdown.View(cell.Source, mdOpts)
		})

	case "code":
		prompt := "In [ ]:"
		if cell.ExecutionCount != nil {
			prompt = fmt.Sprintf("In [%d]:", *cell.ExecutionCount)
		}
		ui.Column().Label(fmt.Sprintf("Code Cell %d", idx+1)).Style(
			s.Width(s.Fill),
			s.Gap(6),
			s.Padding(10),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(innerBg)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.TabularText(
				prompt,
				kit.MonoMicroAttrs(t, prompt),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
				ui.Text(cell.Source).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			for outIdx, out := range cell.Outputs {
				renderNotebookOutput(t, innerBg, idx, outIdx, out, labels, onLightbox)
			}
		})

	default:
		ui.Column().Label(fmt.Sprintf("Raw Cell %d", idx+1)).Style(
			s.Width(s.Fill),
			s.Gap(4),
			s.Padding(8, 10),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(innerBg)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   labels.RawBadge,
				Tone:   kit.BadgeMuted,
			})
			ui.Text(cell.Source).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
	}
}

func renderNotebookOutput(
	t kit.Tokens,
	innerBg theme.RGBA,
	cellIdx, outIdx int,
	out NotebookOutput,
	labels NotebookLabels,
	onLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32),
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	if out.OutputType == "error" {
		errBg := theme.Blend(innerBg, theme.WithOpacity(p.StatusError, 10))
		errInk := p.UIDangerText(errBg)
		ui.Column().Label(fmt.Sprintf("Error Output %d.%d", cellIdx+1, outIdx+1)).Style(
			s.Width(s.Fill),
			s.Gap(4),
			s.Padding(8, 10),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(errBg)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(theme.WithOpacity(p.StatusError, 45))),
		).Children(func() {
			header := strings.TrimSpace(out.ErrorName + ": " + out.ErrorValue)
			if header != "" {
				ui.Text(header).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(errInk)),
				)
			}
			if len(out.Traceback) > 0 {
				ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
					ui.Text(strings.Join(out.Traceback, "\n")).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
			}
		})
		return
	}

	renderedRich := false
	if len(out.PNG) > 0 {
		if bmp, err := ui.DecodeBitmap(out.PNG); err == nil {
			renderNotebookBitmap(t, bmp, fmt.Sprintf("Output PNG %d.%d", cellIdx+1, outIdx+1))
			renderedRich = true
		}
	} else if len(out.JPEG) > 0 {
		if bmp, err := ui.DecodeBitmap(out.JPEG); err == nil {
			renderNotebookBitmap(t, bmp, fmt.Sprintf("Output JPEG %d.%d", cellIdx+1, outIdx+1))
			renderedRich = true
		}
	}

	if out.SVG != "" {
		svgview.View(svgview.Props{
			Tokens:         t,
			Source:         out.SVG,
			Title:          fmt.Sprintf("Cell %d SVG", cellIdx+1),
			OnOpenLightbox: onLightbox,
		})
		renderedRich = true
	}

	if out.JSON != "" {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(4),
			s.Padding(6, 8),
			s.Radius(kit.RadiusSM),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: labels.JSONBadge, Tone: kit.BadgeNeutral})
			ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
				ui.Text(out.JSON).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
		})
		renderedRich = true
	}

	if out.Text != "" && (!renderedRich || out.OutputType == "stream") {
		ink := kit.Color(p.TextSub)
		if out.Name == "stderr" {
			ink = kit.Color(p.UIDangerText(innerBg))
		}
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(4, 8),
			s.BorderWidth(0, 0, 0, 2),
			s.BorderColor(kit.Color(p.Outline)),
			s.Overflow(s.ScrollX),
		).Children(func() {
			ui.Text(out.Text).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(ink),
			)
		})
		renderedRich = true
	}

	if out.SkippedHTML && !renderedRich {
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   labels.OutputSkippedHTML,
			Tone:   kit.BadgeMuted,
		})
	}
}

func renderNotebookBitmap(t kit.Tokens, bmp *ui.Bitmap, label string) {
	if bmp == nil {
		return
	}
	w, h := bmp.Size()
	dispW := min(float32(max(w, 1)), 640)
	dispH := min(float32(max(h, 1)), notebookMaxMediaHeight)
	ui.Image(bmp).Fit(ui.ScaleDown).Label(label).Style(
		s.Width(s.Fill),
		s.MaxWidth(dispW),
		s.Height(dispH),
	)
}
