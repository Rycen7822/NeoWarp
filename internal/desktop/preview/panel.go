package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/files"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/internal/workspace/lsp"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	// ZoomMin, ZoomMax, ZoomDefault, and ZoomStep govern independent preview text zoom.
	ZoomMin     float32 = 0.5
	ZoomMax     float32 = 2.5
	ZoomDefault float32 = 1.0
	ZoomStep    float32 = 0.1

	defaultPreviewBaseFontDIP float32 = 13.0
)

// PreviewMode identifies the active body state of the right preview panel.
type PreviewMode uint8

const (
	ModeEmpty PreviewMode = iota
	ModeLoading
	ModeText
	ModeImage
	ModeError
)

// PreviewError describes a structured in-panel error card without crashing UI.
type PreviewError struct {
	Code   string
	Title  string
	Detail string
	Path   string
}

// ErrLargeFileReadOnly is returned when attempting to enable editing on a
// truncated >4 MiB file preview.
var ErrLargeFileReadOnly = errors.New("preview: large truncated file is read-only")

// PanelConfig configures a right-hand preview PanelState.
type PanelConfig struct {
	Tokens       kit.Tokens
	Host         workspace.Host
	Workspace    workspace.Workspace
	Mapper       workspace.PathMapper
	LSP          workspace.LSPManager
	MaxTextBytes int64
	ImageLimits  ImageLimits
	// ImageDecoder optionally overrides DecodeBoundedImage (useful for deterministic
	// cancellation tests).
	ImageDecoder func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error)
	// ImageFileDecoder optionally overrides DecodeBoundedImageFile.
	ImageFileDecoder func(ctx context.Context, nativePath string, limits ImageLimits) (*DecodedImage, error)
	// OnCopy receives formatted clipboard text from the header Copy Path button.
	OnCopy func(text string) error
	// OnOpenExternal handles opening the current preview target in the OS default app.
	OnOpenExternal func(link ResolvedLink) error
	// OnClose is invoked after ClosePreview runs.
	OnClose func()
}

// PanelState owns the reactive state, editor buffer, bounded image buffer,
// async decode cancellation, zoom scale, and word-wrap toggle for the right preview pane.
type PanelState struct {
	tokens       kit.Tokens
	host         workspace.Host
	workspace    workspace.Workspace
	mapper       workspace.PathMapper
	lspManager   workspace.LSPManager
	maxTextBytes int64
	imageLimits  ImageLimits
	imageDecoder func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error)
	imageFileDec func(ctx context.Context, nativePath string, limits ImageLimits) (*DecodedImage, error)
	onCopy       func(string) error
	onExternal   func(ResolvedLink) error
	onClose      func()
	baseFontSize float32
	baseFontFam  string
	baseLineH    float32
	editorTheme  *editor.Theme
	editorState  *editor.State

	mu           sync.Mutex
	mode         PreviewMode
	currentLink  ResolvedLink
	truncated    bool
	readOnly     bool
	totalBytes   int64
	displayBytes int64
	previewErr   *PreviewError
	activeImage  *DecodedImage
	lspConn      workspace.LSPConn
	lspRelease   func()
	zoomScale    float32
	wordWrap     bool

	decodeGen    uint64
	decodeCancel context.CancelFunc

	activeDecodedBytes atomic.Int64
	releasedImageCount atomic.Int64

	// Reactive signals driving the MyGo view.
	modeSig     *ui.Signal[PreviewMode]
	pathSig     *ui.Signal[string]
	zoomSig     *ui.Signal[float32]
	wrapSig     *ui.Signal[bool]
	metaSig     *ui.Signal[string]
	truncSig    *ui.Signal[bool]
	errSig      *ui.Signal[*PreviewError]
	imageSrcSig *ui.Signal[ui.ImageSource]
}

// NewPanelState constructs an empty right preview panel state.
func NewPanelState(cfg PanelConfig) *PanelState {
	t := kit.ResolveTokens(cfg.Tokens)
	host := cfg.Host
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	maxText := cfg.MaxTextBytes
	if maxText <= 0 {
		maxText = DefaultMaxTextPreviewBytes
	}
	imgLim := resolveImageLimits(cfg.ImageLimits)
	imgDec := cfg.ImageDecoder
	if imgDec == nil {
		imgDec = DecodeBoundedImage
	}
	imgFileDec := cfg.ImageFileDecoder
	if imgFileDec == nil {
		imgFileDec = DecodeBoundedImageFile
	}

	baseFontSize := t.TerminalFont.Size
	if baseFontSize <= 0 {
		baseFontSize = defaultPreviewBaseFontDIP
	}
	uiTh := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	edTh := theme.ToEditorTheme(t.Palette, uiTh)
	edState := &editor.State{
		Buffer:   editor.NewBuffer(""),
		ReadOnly: true,
		SoftWrap: false,
		Font: editor.Font{
			Family: t.TerminalFont.Family,
			Size:   baseFontSize,
		},
		LineHeight: t.TerminalFont.LineHeight,
		Theme:      edTh,
		Label:      "File preview editor",
	}

	return &PanelState{
		tokens:       t,
		host:         host,
		workspace:    cfg.Workspace,
		mapper:       resolvePanelMapper(host, cfg.Mapper),
		lspManager:   cfg.LSP,
		maxTextBytes: maxText,
		imageLimits:  imgLim,
		imageDecoder: imgDec,
		imageFileDec: imgFileDec,
		onCopy:       cfg.OnCopy,
		onExternal:   cfg.OnOpenExternal,
		onClose:      cfg.OnClose,
		baseFontSize: baseFontSize,
		baseFontFam:  t.TerminalFont.Family,
		baseLineH:    t.TerminalFont.LineHeight,
		editorTheme:  edTh,
		editorState:  edState,
		mode:         ModeEmpty,
		readOnly:     true,
		zoomScale:    ZoomDefault,
		modeSig:      ui.NewSignal(ModeEmpty),
		pathSig:      ui.NewSignal(""),
		zoomSig:      ui.NewSignal(ZoomDefault),
		wrapSig:      ui.NewSignal(false),
		metaSig:      ui.NewSignal(""),
		truncSig:     ui.NewSignal(false),
		errSig:       ui.NewSignal[*PreviewError](nil),
		imageSrcSig:  ui.NewSignal[ui.ImageSource](nil),
	}
}

func resolvePanelMapper(host workspace.Host, m workspace.PathMapper) workspace.PathMapper {
	if m != nil {
		return m
	}
	return files.DefaultPathMapper(host)
}

// SetTokens updates the preview panel's design-system palette and terminal font
// live (e.g. when switching between Dark/Campbell/Light themes or changing font).
func (ps *PanelState) SetTokens(tokens kit.Tokens) {
	t := kit.ResolveTokens(tokens)
	baseFontSize := t.TerminalFont.Size
	if baseFontSize <= 0 {
		baseFontSize = defaultPreviewBaseFontDIP
	}
	uiTh := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	edTh := theme.ToEditorTheme(t.Palette, uiTh)

	ps.mu.Lock()
	ps.tokens = t
	ps.baseFontSize = baseFontSize
	ps.baseFontFam = t.TerminalFont.Family
	ps.baseLineH = t.TerminalFont.LineHeight
	ps.editorTheme = edTh
	zoom := ps.zoomScale
	ps.mu.Unlock()

	if ps.editorState != nil {
		ps.editorState.Theme = edTh
		ps.editorState.Font = editor.Font{
			Family: t.TerminalFont.Family,
			Size:   baseFontSize * zoom,
		}
		ps.editorState.LineHeight = t.TerminalFont.LineHeight
		ps.editorState.Refresh()
	}
}

// OpenLink opens link in either bounded text preview or async bounded image preview.
func (ps *PanelState) OpenLink(ctx context.Context, link ResolvedLink) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if link.Kind == TargetImage {
		done := ps.OpenImageAsync(ctx, link)
		return <-done
	}
	return ps.OpenTextFile(ctx, link)
}

// OpenTextFile loads a bounded read-only text/code preview from disk, degrading
// files larger than MaxTextBytes cleanly without OOMing UI.
func (ps *PanelState) OpenTextFile(ctx context.Context, link ResolvedLink) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	ps.cancelAndReleaseImageLockedWrap()

	target := link.NativePath
	if target == "" {
		target = link.HostPath
	}
	res, err := LoadBoundedTextFile(ctx, target, ps.maxTextBytes)
	if err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	ps.applyTextResult(link, res)
	return nil
}

// OpenTextBytes loads a bounded read-only text/code preview from in-memory bytes.
func (ps *PanelState) OpenTextBytes(link ResolvedLink, data []byte, knownTotal int64) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	ps.cancelAndReleaseImageLockedWrap()

	res, err := LoadBoundedText(context.Background(), bytes.NewReader(data), knownTotal, ps.maxTextBytes, link.HostPath)
	if err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	ps.applyTextResult(link, res)
	return nil
}

func (ps *PanelState) applyTextResult(link ResolvedLink, res TextLoadResult) {
	ps.releaseLSP()

	ps.mu.Lock()
	ps.mode = ModeText
	ps.currentLink = link
	ps.truncated = res.Truncated
	ps.readOnly = true
	ps.totalBytes = res.TotalBytes
	ps.displayBytes = res.DisplayedBytes
	ps.previewErr = nil
	zoom := ps.zoomScale
	wrap := ps.wordWrap
	ps.mu.Unlock()

	ps.editorState.ReadOnly = true
	ps.editorState.SoftWrap = wrap
	ps.editorState.Font = editor.Font{
		Family: ps.baseFontFam,
		Size:   ps.baseFontSize * zoom,
	}
	ps.editorState.Buffer.SetLanguage(res.Language)
	ps.editorState.Buffer.Reset(res.Content)
	if link.Line > 0 {
		col := 0
		if link.Column > 0 {
			col = link.Column - 1
		}
		ps.editorState.GoTo(editor.Pos{Line: link.Line - 1, Col: col})
	}
	ps.editorState.Refresh()

	meta := formatTextMeta(res)
	ps.imageSrcSig.Set(nil)
	ps.errSig.Set(nil)
	ps.pathSig.Set(displayPath(link))
	ps.metaSig.Set(meta)
	ps.truncSig.Set(res.Truncated)
	ps.modeSig.Set(ModeText)
}

// SetEditable transitions a loaded non-truncated text preview between
// read-only preview mode and editable code editor mode. Entering editable mode
// lazily acquires an on-demand LSP reference (when LSPManager is configured);
// returning to read-only mode or switching/closing releases it cleanly.
func (ps *PanelState) SetEditable(ctx context.Context, editable bool) error {
	ps.mu.Lock()
	if ps.mode != ModeText {
		ps.mu.Unlock()
		return ErrInvalidLink
	}
	if editable && ps.truncated {
		ps.mu.Unlock()
		return ErrLargeFileReadOnly
	}
	link := ps.currentLink
	if !editable {
		ps.readOnly = true
		ps.mu.Unlock()
		ps.editorState.ReadOnly = true
		ps.editorState.Refresh()
		ps.releaseLSP()
		return nil
	}
	mgr := ps.lspManager
	ws := ps.workspace
	alreadyHasLSP := ps.lspRelease != nil
	ps.readOnly = false
	ps.mu.Unlock()

	ps.editorState.ReadOnly = false
	ps.editorState.Refresh()

	if mgr != nil && !alreadyHasLSP && ws.ID != "" {
		if lang := lsp.LanguageForPath(link.HostPath); lang != "" {
			conn, rel, err := mgr.Acquire(ctx, lang, ws)
			if err != nil {
				return err
			}
			ps.mu.Lock()
			if ps.mode == ModeText && !ps.readOnly && ps.currentLink.HostPath == link.HostPath {
				ps.lspConn = conn
				ps.lspRelease = rel
				ps.mu.Unlock()
			} else {
				ps.mu.Unlock()
				if rel != nil {
					rel()
				}
			}
		}
	}
	return nil
}

func (ps *PanelState) releaseLSP() {
	ps.mu.Lock()
	rel := ps.lspRelease
	ps.lspRelease = nil
	ps.lspConn = nil
	ps.mu.Unlock()
	if rel != nil {
		rel()
	}
}

// OpenImageAsync starts a cancelable background decode of link's image file.
// Any prior in-flight decode is canceled and any resident image pixel buffer is
// released immediately on switch.
func (ps *PanelState) OpenImageAsync(ctx context.Context, link ResolvedLink) <-chan error {
	return ps.startImageDecode(ctx, link, func(runCtx context.Context) (*DecodedImage, error) {
		target := link.NativePath
		if target == "" {
			target = link.HostPath
		}
		return ps.imageFileDec(runCtx, target, ps.imageLimits)
	})
}

// OpenImageBytesAsync starts a cancelable background decode of raw image bytes.
func (ps *PanelState) OpenImageBytesAsync(
	ctx context.Context,
	link ResolvedLink,
	data []byte,
) <-chan error {
	payload := data
	return ps.startImageDecode(ctx, link, func(runCtx context.Context) (*DecodedImage, error) {
		return ps.imageDecoder(runCtx, payload, ps.imageLimits)
	})
}

func (ps *PanelState) startImageDecode(
	ctx context.Context,
	link ResolvedLink,
	decodeFn func(runCtx context.Context) (*DecodedImage, error),
) <-chan error {
	done := make(chan error, 1)
	if ctx == nil {
		ctx = context.Background()
	}
	ps.releaseLSP()

	ps.mu.Lock()
	// Cancel previous async decode and immediately release any resident pixel buffer.
	if ps.decodeCancel != nil {
		ps.decodeCancel()
		ps.decodeCancel = nil
	}
	ps.releaseActiveImageLocked()
	ps.decodeGen++
	gen := ps.decodeGen
	runCtx, cancel := context.WithCancel(ctx)
	ps.decodeCancel = cancel
	ps.currentLink = link
	ps.mode = ModeLoading
	ps.previewErr = nil
	ps.truncated = false
	ps.totalBytes = 0
	ps.displayBytes = 0
	ps.mu.Unlock()

	ps.imageSrcSig.Set(nil)
	ps.errSig.Set(nil)
	ps.pathSig.Set(displayPath(link))
	ps.metaSig.Set("Loading...")
	ps.truncSig.Set(false)
	ps.modeSig.Set(ModeLoading)

	go func() {
		defer cancel()
		decoded, err := decodeFn(runCtx)

		ps.mu.Lock()
		if gen != ps.decodeGen {
			// Stale decode superseded by a switch or close: release immediately!
			ps.mu.Unlock()
			if decoded != nil {
				decoded.Release()
				ps.releasedImageCount.Add(1)
			}
			done <- context.Canceled
			close(done)
			return
		}
		ps.decodeCancel = nil

		if err != nil {
			if decoded != nil {
				decoded.Release()
				ps.releasedImageCount.Add(1)
			}
			if errors.Is(err, context.Canceled) {
				ps.mu.Unlock()
				done <- err
				close(done)
				return
			}
			pErr := classifyPreviewError(displayPath(link), err)
			ps.mode = ModeError
			ps.previewErr = pErr
			ps.mu.Unlock()

			ps.imageSrcSig.Set(nil)
			ps.metaSig.Set("")
			ps.errSig.Set(pErr)
			ps.modeSig.Set(ModeError)
			done <- err
			close(done)
			return
		}

		ps.activeImage = decoded
		ps.activeDecodedBytes.Store(decoded.DecodedBytes)
		ps.mode = ModeImage
		ps.previewErr = nil
		ps.totalBytes = decoded.DecodedBytes
		ps.displayBytes = decoded.DecodedBytes
		meta := fmt.Sprintf("%dx%d %s", decoded.Width, decoded.Height, strings.ToUpper(decoded.Format))
		bm := decoded.Bitmap()
		ps.mu.Unlock()

		ps.errSig.Set(nil)
		ps.metaSig.Set(meta)
		ps.imageSrcSig.Set(bm)
		ps.modeSig.Set(ModeImage)
		done <- nil
		close(done)
	}()

	return done
}

// ClosePreview cancels any in-flight decode, releases pixel buffers and any
// active LSP reference immediately, clears the preview editor buffer, and
// resets the panel to ModeEmpty.
func (ps *PanelState) ClosePreview() {
	ps.releaseLSP()
	ps.mu.Lock()
	if ps.decodeCancel != nil {
		ps.decodeCancel()
		ps.decodeCancel = nil
	}
	ps.decodeGen++
	ps.releaseActiveImageLocked()
	ps.mode = ModeEmpty
	ps.currentLink = ResolvedLink{}
	ps.truncated = false
	ps.totalBytes = 0
	ps.displayBytes = 0
	ps.previewErr = nil
	ps.mu.Unlock()

	ps.editorState.Buffer.SetLanguage(nil)
	ps.editorState.Buffer.Reset("")
	ps.imageSrcSig.Set(nil)
	ps.errSig.Set(nil)
	ps.pathSig.Set("")
	ps.metaSig.Set("")
	ps.truncSig.Set(false)
	ps.modeSig.Set(ModeEmpty)

	if ps.onClose != nil {
		ps.onClose()
	}
}

func (ps *PanelState) cancelAndReleaseImageLockedWrap() {
	ps.mu.Lock()
	if ps.decodeCancel != nil {
		ps.decodeCancel()
		ps.decodeCancel = nil
	}
	ps.decodeGen++
	ps.releaseActiveImageLocked()
	ps.mu.Unlock()
}

func (ps *PanelState) releaseActiveImageLocked() {
	if ps.activeImage != nil {
		ps.activeImage.Release()
		ps.activeImage = nil
		ps.activeDecodedBytes.Store(0)
		ps.releasedImageCount.Add(1)
	}
}

func (ps *PanelState) setError(link ResolvedLink, pErr *PreviewError) {
	ps.mu.Lock()
	ps.releaseActiveImageLocked()
	ps.mode = ModeError
	ps.currentLink = link
	ps.previewErr = pErr
	ps.truncated = false
	ps.totalBytes = 0
	ps.displayBytes = 0
	ps.mu.Unlock()

	ps.imageSrcSig.Set(nil)
	ps.pathSig.Set(displayPath(link))
	ps.metaSig.Set("")
	ps.truncSig.Set(false)
	ps.errSig.Set(pErr)
	ps.modeSig.Set(ModeError)
}

// SetZoom sets the preview panel's independent text zoom scale, clamped to
// [ZoomMin, ZoomMax]. Never alters global UIFont or TerminalFont tokens.
func (ps *PanelState) SetZoom(scale float32) float32 {
	clamped := clampZoom(scale)
	ps.mu.Lock()
	ps.zoomScale = clamped
	ps.mu.Unlock()

	ps.editorState.Font = editor.Font{
		Family: ps.baseFontFam,
		Size:   ps.baseFontSize * clamped,
	}
	ps.editorState.Refresh()
	ps.zoomSig.Set(clamped)
	return clamped
}

// ZoomIn increments the preview text zoom scale by ZoomStep.
func (ps *PanelState) ZoomIn() float32 {
	return ps.SetZoom(ps.ZoomScale() + ZoomStep)
}

// ZoomOut decrements the preview text zoom scale by ZoomStep.
func (ps *PanelState) ZoomOut() float32 {
	return ps.SetZoom(ps.ZoomScale() - ZoomStep)
}

// ResetZoom resets the preview text zoom scale to 1.0 (100%).
func (ps *PanelState) ResetZoom() float32 {
	return ps.SetZoom(ZoomDefault)
}

// ZoomScale returns the current independent text zoom multiplier.
func (ps *PanelState) ZoomScale() float32 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.zoomScale
}

// EffectiveFontSize returns the zoomed font size in DIPs applied to the preview editor.
func (ps *PanelState) EffectiveFontSize() float32 {
	return ps.baseFontSize * ps.ZoomScale()
}

// SetWordWrap toggles soft line wrapping in the preview text editor.
func (ps *PanelState) SetWordWrap(on bool) {
	ps.mu.Lock()
	ps.wordWrap = on
	ps.mu.Unlock()

	ps.editorState.SoftWrap = on
	ps.editorState.Refresh()
	ps.wrapSig.Set(on)
}

// ToggleWordWrap flips word-wrap state and returns the new setting.
func (ps *PanelState) ToggleWordWrap() bool {
	next := !ps.WordWrap()
	ps.SetWordWrap(next)
	return next
}

// WordWrap reports whether preview editor soft wrapping is active.
func (ps *PanelState) WordWrap() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.wordWrap
}

// CopyPath copies the active preview file path formatted via PathMapper.ClipboardForm
// (WSL paths become Linux absolute paths).
func (ps *PanelState) CopyPath() (string, error) {
	ps.mu.Lock()
	link := ps.currentLink
	ps.mu.Unlock()

	raw := link.ClipboardPath
	if raw == "" {
		raw = link.HostPath
	}
	if raw == "" {
		return "", ErrInvalidLink
	}
	formatted := ps.mapper.ClipboardForm(raw)
	if ps.onCopy != nil {
		if err := ps.onCopy(formatted); err != nil {
			return formatted, err
		}
	}
	return formatted, nil
}

// Mode returns the current PreviewMode.
func (ps *PanelState) Mode() PreviewMode {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.mode
}

// Error returns the active in-panel error card details, if any.
func (ps *PanelState) Error() *PreviewError {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.previewErr == nil {
		return nil
	}
	cp := *ps.previewErr
	return &cp
}

// Truncated reports whether the active text preview was degraded/truncated.
func (ps *PanelState) Truncated() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.truncated
}

// ReadOnly reports whether the preview editor is in read-only mode.
func (ps *PanelState) ReadOnly() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.readOnly
}

// TotalBytes returns the full file size (text) or decoded RGBA byte count (image).
func (ps *PanelState) TotalBytes() int64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.totalBytes
}

// DisplayedBytes returns the bounded byte count loaded into the editor or image buffer.
func (ps *PanelState) DisplayedBytes() int64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.displayBytes
}

// ActiveDecodedBytes returns the currently resident decoded image pixel buffer size.
func (ps *PanelState) ActiveDecodedBytes() int64 {
	return ps.activeDecodedBytes.Load()
}

// ReleasedImageCount returns how many decoded image buffers have been explicitly released.
func (ps *PanelState) ReleasedImageCount() int64 {
	return ps.releasedImageCount.Load()
}

// CurrentImage returns the live DecodedImage (nil when not showing an image).
func (ps *PanelState) CurrentImage() *DecodedImage {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.activeImage
}

// EditorState returns the underlying MyGo ui/editor.State.
func (ps *PanelState) EditorState() *editor.State {
	return ps.editorState
}

// PanelProps configures the right-hand Preview MyGo view.
type PanelProps struct {
	Tokens       kit.Tokens
	State        *PanelState
	PathMaxRunes int
	Title        string
}

// Panel renders the right-hand file/image preview panel with a 34px
// kit.PanelHeader, start-elided path, independent text zoom controls, word-wrap
// toggle, copy-path action, bounded editor, bounded image canvas, and graceful
// in-panel error card.
func Panel(props PanelProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	st := props.State
	if st == nil {
		st = NewPanelState(PanelConfig{Tokens: t})
	}

	title := props.Title
	if title == "" {
		title = "Preview"
	}
	pathMax := props.PathMaxRunes
	if pathMax <= 0 {
		pathMax = 48
	}

	gapS := float32(r.ControlRadius)
	gapM := float32(r.PanelRadius)
	btnSize := float32(r.IconButtonSize)
	glyphSize := float32(r.IconGlyphSize)

	root := ui.Column().Role(ui.RoleRegion).Label(title).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		// Rust 0.2.0 3-column Code Preview header: [- +]  centered filename  [wrap copy close]
		ui.Row().Role(ui.RoleBanner).Label(title+" header").Style(
			s.Width(s.Fill),
			s.Height(float32(r.PanelHeaderHeight)),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(gapM),
			s.Padding(0, gapM),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			// Left slot: compact zoom out / zoom in icon buttons (balanced width to keep title centered).
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.MinWidth(76), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return st.modeSig.Get() == ModeText }, func() {
					renderIconAction(t, btnSize, glyphSize-2, "Zoom out", icons.Minus, false, func() {
						st.ZoomOut()
					})
					renderIconAction(t, btnSize, glyphSize-2, "Zoom in", icons.Plus, false, func() {
						st.ZoomIn()
					})
				})
			})

			// Center slot: clean centered file basename.
			ui.Row().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Overflow(s.ClipX),
			).Children(func() {
				ui.Text(func() string {
					raw := strings.TrimSpace(st.pathSig.Get())
					if raw == "" {
						return title
					}
					base := filepath.Base(raw)
					if base != "" && base != "." && base != string(filepath.Separator) {
						return base
					}
					return kit.ElidePathStart(raw, pathMax)
				}).TruncateStart().Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.MinWidth(0),
				)
			})

			// Right slot: wrap icon, copy path icon, close icon.
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return st.modeSig.Get() == ModeText }, func() {
					ui.Dynamic(func() {
						wrapped := st.wrapSig.Get()
						ui.Untrack(func() struct{} {
							renderIconAction(t, btnSize, glyphSize-1, "Toggle word wrap", icons.WordWrap, wrapped, func() {
								st.ToggleWordWrap()
							})
							return struct{}{}
						})
					})
				})

				ui.Show(func() bool { return st.modeSig.Get() == ModeImage }, func() {
					kit.Badge(kit.BadgeProps{
						Tokens:   t,
						TextFunc: func() string { return st.metaSig.Get() },
						Tone:     kit.BadgeMuted,
						Tabular:  true,
						Label:    "Image metadata",
					})
					renderIconAction(t, btnSize, glyphSize-1, "Open externally", icons.ExternalLink, false, func() {
						st.mu.Lock()
						link := st.currentLink
						st.mu.Unlock()
						if st.onExternal != nil {
							_ = st.onExternal(link)
						}
					})
				})

				renderIconAction(t, btnSize, glyphSize-1, "Copy path", icons.Copy, false, func() {
					_, _ = st.CopyPath()
				})
				renderIconAction(t, btnSize, glyphSize-2, "Close preview", icons.Close, false, func() {
					st.ClosePreview()
				})
			})
		})

		ui.Column().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Dynamic(func() {
				switch st.modeSig.Get() {
				case ModeText:
					ui.Show(func() bool { return st.truncSig.Get() }, func() {
						ui.Row().Label("Large file notice").Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Gap(gapM),
							s.Padding(gapS, gapM),
							s.Background(kit.Color(p.Surface2)),
							s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
							s.BorderColor(kit.Color(p.Outline)),
							s.NoShrink(true),
						).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    "Read-only · Truncated",
								Tone:    kit.BadgeWarning,
								Tabular: true,
							})
							ui.Text(func() string { return st.metaSig.Get() }).Style(
								kit.ApplyUIFont(t.UIFont),
								s.TextColor(kit.Color(p.TextSub)),
								s.SingleLine(true),
							)
						})
					})
					editor.View(st.editorState).Style(
						s.Grow(1),
						s.Width(s.Fill),
						s.MinHeight(0),
					)

				case ModeImage:
					ui.Box().Label("Image preview viewport").Style(
						s.Grow(1),
						s.Width(s.Fill),
						s.MinHeight(0),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Padding(gapM),
						s.Background(kit.Color(p.Raw.Background)),
						s.Overflow(s.Clip),
					).Children(func() {
						ui.Image(st.imageSrcSig).Fit(ui.ScaleDown).Style(
							s.Width(s.Fill),
							s.Height(s.Fill),
						)
					})

				case ModeLoading:
					ui.Box().Label("Preview loading").Style(
						s.Grow(1),
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.Center),
					).Children(func() {
						ui.Text("Loading preview...").Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})

				case ModeError:
					renderErrorCard(t, st.errSig.Get())

				default:
					ui.Box().Label("Preview empty").Style(
						s.Grow(1),
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.Center),
					).Children(func() {
						ui.Text("Select a file to preview").Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextHint)),
						)
					})
				}
			})
		})
	})

	return root
}

func renderErrorCard(t kit.Tokens, pErr *PreviewError) {
	p := t.Palette
	r := t.Ruler
	gapM := float32(r.PanelRadius)
	gapS := float32(r.ControlRadius)
	glyphSize := float32(r.IconGlyphSize)

	title := "Unable to preview file"
	detail := ""
	filePath := ""
	if pErr != nil {
		if pErr.Title != "" {
			title = pErr.Title
		}
		detail = pErr.Detail
		filePath = pErr.Path
	}

	ui.Box().Label("Preview error card").Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(gapM*2),
	).Children(func() {
		ui.Column().Style(
			s.Gap(gapM),
			s.Padding(gapM*2),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusError)),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(gapS)).Children(func() {
				errSVG, _ := icons.Lookup(icons.Error)
				ui.Icon(errSVG).Style(
					s.Width(glyphSize),
					s.Height(glyphSize),
					s.TextColor(kit.Color(p.StatusError)),
					s.NoShrink(true),
				)
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			if detail != "" {
				ui.Text(detail).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
			if filePath != "" {
				ui.Text(kit.ElidePathStart(filePath, 56)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextHint)),
					s.SingleLine(true),
				)
			}
		})
	})
}

func renderIconAction(
	t kit.Tokens,
	btnSize, glyphSize float32,
	label, iconName string,
	active bool,
	onClick func(),
) {
	p := t.Palette
	r := t.Ruler
	svg, _ := icons.Lookup(iconName)
	bg := s.Transparent
	fg := p.TextSub
	if active {
		bg = kit.Color(p.Surface2)
		fg = p.TextMain
	}

	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Width(btnSize),
		s.Height(btnSize),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(float32(r.ControlRadius)),
		s.Background(bg),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2))),
		s.Pressed(s.Background(kit.Color(p.Surface3))),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(svg).Style(
			s.Width(glyphSize),
			s.Height(glyphSize),
			s.TextColor(kit.Color(fg)),
		)
	})
}

func clampZoom(scale float32) float32 {
	rounded := float32(math.Round(float64(scale)*100) / 100)
	if rounded < ZoomMin {
		return ZoomMin
	}
	if rounded > ZoomMax {
		return ZoomMax
	}
	return rounded
}

func displayPath(link ResolvedLink) string {
	if link.HostPath != "" {
		return link.HostPath
	}
	return link.Raw
}

func formatTextMeta(res TextLoadResult) string {
	if res.Truncated {
		return fmt.Sprintf("Showing %.1f MiB of %.1f MiB",
			float64(res.DisplayedBytes)/(1<<20),
			float64(res.TotalBytes)/(1<<20),
		)
	}
	return fmt.Sprintf("%d B", res.DisplayedBytes)
}

func classifyPreviewError(filePath string, err error) *PreviewError {
	switch {
	case errors.Is(err, ErrImageDimensionLimit):
		return &PreviewError{
			Code:   "image_dimensions_exceeded",
			Title:  "Image dimensions exceed preview cap",
			Detail: err.Error(),
			Path:   filePath,
		}
	case errors.Is(err, ErrImageMemoryLimit):
		return &PreviewError{
			Code:   "image_memory_limit",
			Title:  "Image exceeds decoded memory budget",
			Detail: err.Error(),
			Path:   filePath,
		}
	case errors.Is(err, ErrImageFileTooLarge):
		return &PreviewError{
			Code:   "image_file_too_large",
			Title:  "Image file exceeds size cap",
			Detail: err.Error(),
			Path:   filePath,
		}
	case errors.Is(err, ErrCorruptImage), errors.Is(err, ErrUnsupportedImageFormat):
		return &PreviewError{
			Code:   "corrupt_image",
			Title:  "Corrupt or unsupported image",
			Detail: err.Error(),
			Path:   filePath,
		}
	case errors.Is(err, ErrBinaryFile):
		return &PreviewError{
			Code:   "binary_file",
			Title:  "Binary file cannot be previewed as text",
			Detail: err.Error(),
			Path:   filePath,
		}
	default:
		return &PreviewError{
			Code:   "read_error",
			Title:  "Failed to open preview",
			Detail: err.Error(),
			Path:   filePath,
		}
	}
}
