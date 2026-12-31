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

	"github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/dataview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	ZoomMin     float32 = 0.5
	ZoomMax     float32 = 2.5
	ZoomDefault float32 = 1.0
	ZoomStep    float32 = 0.1

	defaultPreviewBaseFontDIP float32 = 13.0
)

type PreviewMode uint8

const (
	ModeEmpty PreviewMode = iota
	ModeLoading
	ModeText
	ModeImage
	ModeError
	ModeNotebook
	ModeTabular
	ModeSQLite
)

type PreviewError struct {
	Code   string
	Title  string
	Detail string
	Path   string
}

var ErrLargeFileReadOnly = errors.New("preview: large truncated file is read-only")

type PanelConfig struct {
	Tokens           kit.Tokens
	Host             workspace.Host
	Workspace        workspace.Workspace
	Mapper           workspace.PathMapper
	LSP              workspace.LSPManager
	MaxTextBytes     int64
	ImageLimits      ImageLimits
	ImageDecoder     func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error)
	ImageFileDecoder func(ctx context.Context, nativePath string, limits ImageLimits) (*DecodedImage, error)
	SQLiteInspector  func(ctx context.Context, dbPath, table string, limit int) (*dataview.SQLiteSnapshot, error)
	PostUI           func(func()) bool
	OnCopy           func(text string) error
	OnOpenExternal   func(link ResolvedLink) error
	OnReveal         func(link ResolvedLink) error
	OnClose          func()
	RootDir          string
}

type PanelState struct {
	workspace     workspace.Workspace
	mapper        workspace.PathMapper
	lspManager    workspace.LSPManager
	maxTextBytes  int64
	imageLimits   ImageLimits
	imageDecoder  func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error)
	imageFileDec  func(ctx context.Context, nativePath string, limits ImageLimits) (*DecodedImage, error)
	sqliteInspect func(ctx context.Context, dbPath, table string, limit int) (*dataview.SQLiteSnapshot, error)
	postUI        func(func()) bool
	onCopy        func(string) error
	onExternal    func(ResolvedLink) error
	onReveal      func(ResolvedLink) error
	onClose       func()
	baseFontSize  float32
	baseFontFam   string
	editorState   *editor.State

	uiCtx     kit.ContextBinder
	pendingMu sync.Mutex
	pendingUI func()

	mu            sync.Mutex
	rootDir       string
	mode          PreviewMode
	currentLink   ResolvedLink
	truncated     bool
	readOnly      bool
	totalBytes    int64
	displayBytes  int64
	previewErr    *PreviewError
	activeImage   *DecodedImage
	notebook      *dataview.Notebook
	tabular       *dataview.TabularData
	sqliteSnap    *dataview.SQLiteSnapshot
	rawDataSource string
	rawDataLang   *editor.Language
	lspConn       workspace.LSPConn
	lspRelease    func()
	zoomScale     float32
	wordWrap      bool

	decodeGen    uint64
	decodeCancel context.CancelFunc

	activeDecodedBytes atomic.Int64
	releasedImageCount atomic.Int64

	modeSig        *ui.Signal[PreviewMode]
	pathSig        *ui.Signal[string]
	wrapSig        *ui.Signal[bool]
	zoomSig        *ui.Signal[float32]
	metaSig        *ui.Signal[string]
	truncSig       *ui.Signal[bool]
	errSig         *ui.Signal[*PreviewError]
	imageSrcSig    *ui.Signal[ui.ImageSource]
	dataRevSig     *ui.Signal[uint64]
	dataShowRawSig *ui.Signal[bool]
}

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

	baseFontSize, edTh := resolveEditorAppearance(t)
	edState := &editor.State{
		Buffer:         editor.NewBuffer(""),
		ReadOnly:       true,
		SoftWrap:       false,
		KeepScrollbars: true,
		NoActiveLine:   true,
		Font: editor.Font{
			Family: t.TerminalFont.Family,
			Size:   baseFontSize,
		},
		LineHeight: t.TerminalFont.LineHeight,
		Theme:      edTh,
		Label:      "File preview editor",
	}

	mapper := cfg.Mapper
	if mapper == nil {
		mapper = wspath.DefaultPathMapper(host)
	}
	return &PanelState{
		workspace:      cfg.Workspace,
		mapper:         mapper,
		lspManager:     cfg.LSP,
		maxTextBytes:   maxText,
		imageLimits:    imgLim,
		imageDecoder:   imgDec,
		imageFileDec:   imgFileDec,
		sqliteInspect:  cfg.SQLiteInspector,
		postUI:         cfg.PostUI,
		onCopy:         cfg.OnCopy,
		onExternal:     cfg.OnOpenExternal,
		onReveal:       cfg.OnReveal,
		onClose:        cfg.OnClose,
		rootDir:        strings.TrimSpace(cfg.RootDir),
		baseFontSize:   baseFontSize,
		baseFontFam:    t.TerminalFont.Family,
		editorState:    edState,
		mode:           ModeEmpty,
		readOnly:       true,
		zoomScale:      ZoomDefault,
		modeSig:        ui.NewSignal(ModeEmpty),
		pathSig:        ui.NewSignal(""),
		wrapSig:        ui.NewSignal(false),
		zoomSig:        ui.NewSignal(ZoomDefault),
		metaSig:        ui.NewSignal(""),
		truncSig:       ui.NewSignal(false),
		errSig:         ui.NewSignal[*PreviewError](nil),
		imageSrcSig:    ui.NewSignal[ui.ImageSource](nil),
		dataRevSig:     ui.NewSignal[uint64](0),
		dataShowRawSig: ui.NewSignal(false),
	}
}

func resolveEditorAppearance(t kit.Tokens) (float32, *editor.Theme) {
	baseFontSize := t.TerminalFont.Size
	if baseFontSize <= 0 {
		baseFontSize = defaultPreviewBaseFontDIP
	}
	uiTh := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	return baseFontSize, theme.ToEditorTheme(t.Palette, uiTh)
}

func (ps *PanelState) SetTokens(tokens kit.Tokens) {
	t := kit.ResolveTokens(tokens)
	baseFontSize, edTh := resolveEditorAppearance(t)

	ps.mu.Lock()
	ps.baseFontSize = baseFontSize
	ps.baseFontFam = t.TerminalFont.Family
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

func (ps *PanelState) OpenLink(ctx context.Context, link ResolvedLink) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(displayPath(link), err))
		return err
	}
	if _, err := ResolveLocalPath(link); err != nil {
		ps.setError(link, classifyPreviewError(displayPath(link), err))
		return err
	}
	kind := link.Kind
	if kind == TargetOther {
		kind = ClassifyTargetKind(link.HostPath)
	}
	switch kind {
	case TargetImage:
		done := ps.OpenImageAsync(ctx, link)
		return <-done
	case TargetNotebook:
		return ps.OpenNotebookFile(ctx, link)
	case TargetTabular:
		return ps.OpenTabularFile(ctx, link)
	case TargetSQLite:
		return ps.OpenSQLiteFile(ctx, link, "")
	default:
		return ps.OpenTextFile(ctx, link)
	}
}

func (ps *PanelState) OpenTextFile(ctx context.Context, link ResolvedLink) error {
	return ps.openText(link, func() (TextLoadResult, error) {
		targetPath, err := ResolveLocalPath(link)
		if err != nil {
			return TextLoadResult{}, err
		}
		return LoadBoundedTextFile(ctx, targetPath, ps.maxTextBytes)
	})
}

func (ps *PanelState) OpenTextBytes(link ResolvedLink, data []byte, knownTotal int64) error {
	return ps.openText(link, func() (TextLoadResult, error) {
		return LoadBoundedText(context.Background(), bytes.NewReader(data), knownTotal, ps.maxTextBytes, link.HostPath)
	})
}

func (ps *PanelState) openText(link ResolvedLink, load func() (TextLoadResult, error)) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	ps.cancelAndReleaseImageLockedWrap()

	res, err := load()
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
	ps.clearStructuredDataLocked()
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
	ps.editorState.NoActiveLine = true
	ps.editorState.SoftWrap = wrap
	ps.editorState.Font = editor.Font{
		Family: ps.baseFontFam,
		Size:   ps.baseFontSize * zoom,
	}
	ps.editorState.Buffer.SetLanguage(res.Language)
	ps.editorState.Buffer.Reset(res.Content)
	ps.editorState.Buffer.ClearHistory()
	if link.Line > 0 {
		col := 0
		if link.Column > 0 {
			col = link.Column - 1
		}
		ps.editorState.GoTo(editor.Pos{Line: link.Line - 1, Col: col})
	}
	ps.editorState.Refresh()

	ps.publishFullSignals(ModeText, displayPath(link), formatTextMeta(res), res.Truncated, nil)
}

// SetEditable toggles edit mode for non-truncated text previews, acquiring/releasing on-demand LSP refs.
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
		ps.editorState.NoActiveLine = true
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
	ps.editorState.NoActiveLine = false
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

// OpenImageAsync cancels any prior decode, releases resident pixel buffers, and decodes link asynchronously.
func (ps *PanelState) OpenImageAsync(ctx context.Context, link ResolvedLink) <-chan error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.releaseLSP()
		ps.setError(link, classifyPreviewError(displayPath(link), err))
		done := make(chan error, 1)
		done <- err
		close(done)
		return done
	}
	targetPath, err := ResolveLocalPath(link)
	if err != nil {
		ps.releaseLSP()
		ps.setError(link, classifyPreviewError(displayPath(link), err))
		done := make(chan error, 1)
		done <- err
		close(done)
		return done
	}
	return ps.startImageDecode(ctx, link, func(runCtx context.Context) (*DecodedImage, error) {
		return ps.imageFileDec(runCtx, targetPath, ps.imageLimits)
	})
}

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
	ps.cancelDecodeAndReleaseImageLocked()
	ps.clearStructuredDataLocked()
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

	ps.resetEditorBuffer()
	ps.publishFullSignals(ModeLoading, displayPath(link), "Loading...", false, nil)

	go func() {
		defer cancel()
		decoded, err := decodeFn(runCtx)

		ps.mu.Lock()
		if gen != ps.decodeGen {
			ps.mu.Unlock()
			ps.releaseDetachedImage(decoded)
			done <- context.Canceled
			close(done)
			return
		}
		ps.decodeCancel = nil

		if err != nil {
			ps.releaseDetachedImage(decoded)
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

			ps.postOrDeferUI(func() {
				ps.mu.Lock()
				stale := gen != ps.decodeGen
				ps.mu.Unlock()
				if stale {
					return
				}
				ps.imageSrcSig.Set(nil)
				ps.metaSig.Set("")
				ps.errSig.Set(pErr)
				ps.modeSig.Set(ModeError)
			})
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

		ps.postOrDeferUI(func() {
			ps.mu.Lock()
			stale := gen != ps.decodeGen
			ps.mu.Unlock()
			if stale {
				return
			}
			ps.errSig.Set(nil)
			ps.metaSig.Set(meta)
			ps.imageSrcSig.Set(bm)
			ps.modeSig.Set(ModeImage)
		})
		done <- nil
		close(done)
	}()

	return done
}

func (ps *PanelState) bindContext(c *ui.Context) func() {
	ps.pendingMu.Lock()
	unbind := ps.uiCtx.Bind(c)
	pending := ps.pendingUI
	ps.pendingUI = nil
	ps.pendingMu.Unlock()
	if pending != nil && !ps.uiCtx.Post(pending) {
		ps.pendingMu.Lock()
		if ps.pendingUI == nil {
			ps.pendingUI = pending
		}
		ps.pendingMu.Unlock()
	}
	return unbind
}

func (ps *PanelState) clearPendingUI() {
	ps.pendingMu.Lock()
	ps.pendingUI = nil
	ps.pendingMu.Unlock()
}

func (ps *PanelState) postOrDeferUI(fn func()) {
	if fn == nil {
		return
	}
	if ps.uiCtx.Post(fn) {
		return
	}
	if ps.postUI != nil && ps.postUI(fn) {
		return
	}
	ps.pendingMu.Lock()
	ctx := ps.uiCtx.Live()
	if ctx == nil {
		ps.pendingUI = fn
	}
	ps.pendingMu.Unlock()
	if ctx != nil {
		ctx.Post(fn)
	}
}

func (ps *PanelState) resetEditorBuffer() {
	if ps.editorState == nil {
		return
	}
	ps.editorState.ReadOnly = true
	ps.editorState.NoActiveLine = true
	if ps.editorState.Buffer != nil && ps.editorState.Buffer.Len() > 0 {
		ps.editorState.Buffer.SetLanguage(nil)
		ps.editorState.Buffer.Reset("")
		ps.editorState.Buffer.ClearHistory()
	}
}

// ClearPreview cancels any decode, releases pixel buffers and LSP refs, and resets to ModeEmpty without invoking OnClose.
func (ps *PanelState) ClearPreview() {
	ps.releaseLSP()
	ps.mu.Lock()
	ps.cancelDecodeAndReleaseImageLocked()
	ps.clearStructuredDataLocked()
	ps.mode = ModeEmpty
	ps.currentLink = ResolvedLink{}
	ps.truncated = false
	ps.readOnly = true
	ps.totalBytes = 0
	ps.displayBytes = 0
	ps.previewErr = nil
	ps.mu.Unlock()

	ps.resetEditorBuffer()
	ps.dataShowRawSig.Set(false)
	ps.publishFullSignals(ModeEmpty, "", "", false, nil)
}

// ClosePreview clears preview state and invokes the configured OnClose callback.
func (ps *PanelState) ClosePreview() {
	ps.ClearPreview()
	if ps.onClose != nil {
		ps.onClose()
	}
}

func (ps *PanelState) cancelDecodeAndReleaseImageLocked() {
	if ps.decodeCancel != nil {
		ps.decodeCancel()
		ps.decodeCancel = nil
	}
	ps.decodeGen++
	ps.releaseActiveImageLocked()
}

func (ps *PanelState) cancelAndReleaseImageLockedWrap() {
	ps.mu.Lock()
	ps.cancelDecodeAndReleaseImageLocked()
	ps.mu.Unlock()
}

func (ps *PanelState) releaseDetachedImage(img *DecodedImage) {
	if img != nil {
		img.Release()
		ps.releasedImageCount.Add(1)
	}
}

func (ps *PanelState) releaseActiveImageLocked() {
	if ps.activeImage != nil {
		ps.activeImage.Release()
		ps.activeImage = nil
		ps.activeDecodedBytes.Store(0)
		ps.releasedImageCount.Add(1)
	}
}

func (ps *PanelState) publishFullSignals(
	mode PreviewMode,
	path, meta string,
	truncated bool,
	pErr *PreviewError,
) {
	ps.clearPendingUI()
	ps.imageSrcSig.Set(nil)
	ps.pathSig.Set(path)
	ps.metaSig.Set(meta)
	ps.truncSig.Set(truncated)
	ps.errSig.Set(pErr)
	ps.modeSig.Set(mode)
}

func (ps *PanelState) setError(link ResolvedLink, pErr *PreviewError) {
	ps.mu.Lock()
	ps.cancelDecodeAndReleaseImageLocked()
	ps.clearStructuredDataLocked()
	ps.mode = ModeError
	ps.currentLink = link
	ps.previewErr = pErr
	ps.truncated = false
	ps.totalBytes = 0
	ps.displayBytes = 0
	ps.mu.Unlock()

	ps.resetEditorBuffer()
	ps.publishFullSignals(ModeError, displayPath(link), "", false, pErr)
}

// SetZoom clamps independent preview text zoom to [ZoomMin, ZoomMax] without altering global fonts.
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

func (ps *PanelState) ZoomIn() float32 {
	return ps.SetZoom(ps.ZoomScale() + ZoomStep)
}

func (ps *PanelState) ZoomOut() float32 {
	return ps.SetZoom(ps.ZoomScale() - ZoomStep)
}

func (ps *PanelState) ResetZoom() float32 {
	return ps.SetZoom(ZoomDefault)
}

func (ps *PanelState) ZoomScale() float32 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.zoomScale
}

func (ps *PanelState) EffectiveFontSize() float32 {
	return ps.baseFontSize * ps.ZoomScale()
}

func (ps *PanelState) SetWordWrap(on bool) {
	ps.mu.Lock()
	ps.wordWrap = on
	ps.mu.Unlock()

	ps.editorState.SoftWrap = on
	ps.editorState.Refresh()
	ps.wrapSig.Set(on)
}

func (ps *PanelState) ToggleWordWrap() bool {
	next := !ps.WordWrap()
	ps.SetWordWrap(next)
	return next
}

func (ps *PanelState) WordWrap() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.wordWrap
}

func (ps *PanelState) SetLineNumbers(mode editor.LineNumbers) {
	ps.editorState.LineNumbers = mode
	ps.editorState.Refresh()
}

func (ps *PanelState) LineNumbers() editor.LineNumbers {
	return ps.editorState.LineNumbers
}

func (ps *PanelState) SetRootDir(root string) {
	ps.mu.Lock()
	ps.rootDir = strings.TrimSpace(root)
	ps.mu.Unlock()
}

func (ps *PanelState) CurrentLink() ResolvedLink {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.currentLink
}

func (ps *PanelState) RelativePath() (string, bool) {
	ps.mu.Lock()
	link := ps.currentLink
	root := ps.rootDir
	ps.mu.Unlock()
	if root == "" || link.HostPath == "" {
		return "", false
	}
	if link.Host.Kind == workspace.HostWSL || link.Host.Kind == workspace.HostRemote ||
		strings.HasPrefix(root, "/") || strings.HasPrefix(link.HostPath, "/") {
		cleanRoot := strings.TrimRight(strings.ReplaceAll(root, `\`, "/"), "/")
		cleanPath := strings.ReplaceAll(link.HostPath, `\`, "/")
		if cleanRoot == "" || !strings.HasPrefix(cleanPath, cleanRoot+"/") {
			return "", false
		}
		rel := strings.TrimPrefix(cleanPath, cleanRoot+"/")
		if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
			return "", false
		}
		return rel, true
	}
	rel, err := filepath.Rel(root, link.HostPath)
	if err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// CopyPath copies the active path via PathMapper.ClipboardForm (Linux paths on WSL).
func (ps *PanelState) CopyPath() (string, error) {
	ps.mu.Lock()
	link := ps.currentLink
	ps.mu.Unlock()

	formatted := link.ClipboardPath
	if formatted == "" {
		if link.HostPath == "" {
			return "", ErrInvalidLink
		}
		formatted = ps.mapper.ClipboardForm(link.HostPath)
	}
	if ps.onCopy != nil {
		if err := ps.onCopy(formatted); err != nil {
			return formatted, err
		}
	}
	return formatted, nil
}

func (ps *PanelState) CopyRelativePath() (string, error) {
	rel, ok := ps.RelativePath()
	if !ok {
		return ps.CopyPath()
	}
	if ps.onCopy != nil {
		if err := ps.onCopy(rel); err != nil {
			return rel, err
		}
	}
	return rel, nil
}

func (ps *PanelState) dispatchExternalAction(
	pickFn func() func(ResolvedLink) error,
	fallback func(target string) error,
) error {
	ps.mu.Lock()
	link := ps.currentLink
	fn := pickFn()
	ps.mu.Unlock()
	if fn != nil {
		return fn(link)
	}
	target, err := ResolveLocalPath(link)
	if err != nil {
		return err
	}
	return fallback(target)
}

func (ps *PanelState) OpenExternal() error {
	return ps.dispatchExternalAction(
		func() func(ResolvedLink) error { return ps.onExternal },
		OpenWithOSDefault,
	)
}

func (ps *PanelState) RevealInExplorer() error {
	return ps.dispatchExternalAction(
		func() func(ResolvedLink) error { return ps.onReveal },
		func(target string) error { return RevealInFileManager(target, false) },
	)
}

func (ps *PanelState) openExternalIfConfigured() {
	_ = ps.OpenExternal()
}

func (ps *PanelState) Mode() PreviewMode {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.mode
}

func (ps *PanelState) Error() *PreviewError {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.previewErr == nil {
		return nil
	}
	cp := *ps.previewErr
	return &cp
}

func (ps *PanelState) Truncated() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.truncated
}

func (ps *PanelState) ReadOnly() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.readOnly
}

func (ps *PanelState) TotalBytes() int64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.totalBytes
}

func (ps *PanelState) DisplayedBytes() int64 {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.displayBytes
}

func (ps *PanelState) ActiveDecodedBytes() int64 {
	return ps.activeDecodedBytes.Load()
}

func (ps *PanelState) ReleasedImageCount() int64 {
	return ps.releasedImageCount.Load()
}

func (ps *PanelState) CurrentImage() *DecodedImage {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.activeImage
}

func (ps *PanelState) EditorState() *editor.State {
	return ps.editorState
}

type PanelProps struct {
	Tokens       kit.Tokens
	State        *PanelState
	PathMaxRunes int
	Title        string
}

func Panel(props PanelProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	st := props.State
	if st == nil {
		st = NewPanelState(PanelConfig{Tokens: t})
	}
	unbind := st.bindContext(ui.Current())
	ui.OnCleanup(unbind)

	title := props.Title
	if title == "" {
		title = t.T(i18n.KeyFilesPreviewTitle)
	}
	pathMax := props.PathMaxRunes
	if pathMax <= 0 {
		pathMax = 48
	}

	gapM := float32(r.PanelRadius)

	root := ui.Column().Role(ui.RoleRegion).Label(title).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		ui.Row().Role(ui.RoleBanner).Label(title+" header").Style(
			s.Width(s.Fill),
			s.Height(float32(r.PanelHeaderHeight)),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(0, 12, 0, 14),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Align(s.Center),
				s.Gap(6),
				s.Overflow(s.ClipX),
			).Children(func() {
				ui.Dynamic(func() {
					mode := st.modeSig.Get()
					raw := strings.TrimSpace(st.pathSig.Get())
					ui.Untrack(func() struct{} {
						iconName := icons.FileCode
						switch mode {
						case ModeImage:
							iconName = icons.File
						case ModeError:
							iconName = icons.Warning
						case ModeTabular:
							iconName = icons.ListChecks
						case ModeSQLite:
							iconName = icons.Inbox
						}
						pathRow := ui.Row().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.Align(s.Center),
							s.Gap(6),
							s.Overflow(s.ClipX),
						)
						if raw != "" {
							pathRow.Tooltip(raw)
						}
						pathRow.Children(func() {
							ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
								if raw != "" && mode != ModeError {
									icons.RenderFileIcon(raw, kit.IconSizeControl)
									return
								}
								icons.Render(iconName, kit.IconSizeControl)
							})
							if raw == "" {
								ui.Text(title).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontWeight(s.Medium),
									s.TextColor(kit.Color(p.TextMain)),
									s.SingleLine(true),
									s.MinWidth(0),
								)
								return
							}
							base, parent := splitPreviewHeaderPath(raw, pathMax)
							baseStyle := s.Of(
								kit.ApplyUIFont(t.UIFont),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if parent == "" {
								baseStyle = s.Of(baseStyle, s.Shrink(1), s.MinWidth(0))
							} else {
								baseStyle = s.Of(baseStyle, s.NoShrink(true))
							}
							ui.Text(base).TruncateStart().Style(baseStyle)
							if parent != "" {
								ui.Text(parent).TruncateStart().Style(
									kit.MonoMicroAttrs(t, parent),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
									s.Shrink(1),
									s.MinWidth(0),
								)
							}
						})
						return struct{}{}
					})
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return st.modeSig.Get() == ModeText }, func() {
					renderIconAction(t, 15, "Zoom out", t.T(i18n.KeyPreviewZoomOut), icons.Minus, false, func() {
						st.ZoomOut()
					})
					ui.Dynamic(func() {
						z := st.zoomSig.Get()
						if math.Abs(float64(z-ZoomDefault)) < 0.01 {
							return
						}
						ui.Untrack(func() struct{} {
							zoomText := fmt.Sprintf("%.0f%%", z*100)
							ui.Row().
								Focusable().
								Role(ui.RoleButton).
								Label("Reset zoom").
								Tooltip(t.T(i18n.KeyPreviewResetZoomTo100)).
								Style(
									s.Height(kit.ControlHeightCompact),
									s.Padding(0, 8),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Radius(kit.RadiusSM),
									s.Background(kit.Color(p.TextMain).Alpha(0.06)),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.10))),
									s.Pressed(s.Background(kit.Color(p.TextMain).Alpha(0.14))),
									s.NoShrink(true),
									kit.FocusRingShadow(t),
								).
								OnClick(func() { st.ResetZoom() }).
								Children(func() {
									kit.TabularText(
										zoomText,
										kit.MonoMicroAttrs(t, zoomText),
										s.TextColor(kit.Color(p.TextMain)),
									)
								})
							return struct{}{}
						})
					})
					renderIconAction(t, 15, "Zoom in", t.T(i18n.KeyPreviewZoomIn), icons.Plus, false, func() {
						st.ZoomIn()
					})
					ui.Box().Style(
						s.Width(float32(r.PanelSeparatorWidth)),
						s.Height(18),
						s.Margin(0, 4),
						s.Background(kit.Color(p.Outline)),
						s.NoShrink(true),
					)
					ui.Show(func() bool { return strings.TrimSpace(st.pathSig.Get()) != "" }, func() {
						renderFileActionsButton(t, st)
					})
					ui.Dynamic(func() {
						wrapped := st.wrapSig.Get()
						ui.Untrack(func() struct{} {
							renderIconAction(t, kit.IconSizeControl, "Toggle word wrap", t.T(i18n.KeyPreviewToggleWordWrap), icons.WordWrap, wrapped, func() {
								st.ToggleWordWrap()
							})
							return struct{}{}
						})
					})
				})

				ui.Show(func() bool { return st.modeSig.Get() == ModeImage }, func() {
					kit.Badge(kit.BadgeProps{
						Tokens:   t,
						TextFunc: func() string { return localizedPreviewMeta(t, st.metaSig.Get()) },
						Tone:     kit.BadgeMuted,
						Tabular:  true,
						Label:    "Image metadata",
					})
					renderIconAction(
						t, kit.IconSizeControl, "Open externally", t.T(i18n.KeyPreviewOpenExternally),
						icons.ExternalLink, false, st.openExternalIfConfigured,
					)
				})

				ui.Show(func() bool { return isStructuredMode(st.modeSig.Get()) }, func() {
					kit.Badge(kit.BadgeProps{
						Tokens:   t,
						TextFunc: func() string { return localizedPreviewMeta(t, st.metaSig.Get()) },
						Tone:     kit.BadgeMuted,
						Tabular:  true,
						Label:    "Data preview metadata",
					})
					ui.Show(func() bool {
						m := st.modeSig.Get()
						return m == ModeNotebook || m == ModeTabular
					}, func() {
						ui.Dynamic(func() {
							showingRaw := st.dataShowRawSig.Get()
							ui.Untrack(func() struct{} {
								btnText := t.T(i18n.KeyDeclarativeSource)
								if showingRaw {
									btnText = t.T(i18n.KeyDeclarativePreview)
								}
								kit.Button(kit.ButtonProps{
									Tokens:  t,
									Text:    btnText,
									Label:   "Toggle preview source",
									Variant: kit.ButtonGhost,
									Compact: true,
									OnClick: func() { st.SetShowRawSource(!st.ShowRawSource()) },
								})
								return struct{}{}
							})
						})
					})
					renderIconAction(
						t, kit.IconSizeControl, "Open externally", t.T(i18n.KeyPreviewOpenExternally),
						icons.ExternalLink, false, st.openExternalIfConfigured,
					)
				})

				ui.Show(func() bool {
					return st.modeSig.Get() != ModeText && strings.TrimSpace(st.pathSig.Get()) != ""
				}, func() {
					renderFileActionsButton(t, st)
				})

				kit.CloseButton(t, "Close preview", kit.IconButtonStandard, func() {
					st.ClosePreview()
				})
			})
		})

		showLoading := kit.BindDelayedBool(func() bool {
			return st.modeSig.Get() == ModeLoading
		}, kit.LoadingRevealDelay)

		ui.Column().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Dynamic(func() {
				switch mode := st.modeSig.Get(); mode {
				case ModeText:
					ui.Show(func() bool { return st.truncSig.Get() }, func() {
						ui.Row().Label("Large file notice").Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Gap(8),
							s.Padding(6, 14),
							s.Background(kit.Color(p.Surface1)),
							s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
							s.BorderColor(kit.Color(p.Outline)),
							s.NoShrink(true),
						).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyPreviewReadOnlyTruncated),
								Tone:    kit.BadgeWarning,
								Tabular: true,
							})
							ui.Text(func() string { return localizedPreviewMeta(t, st.metaSig.Get()) }).Style(
								kit.MonoMicroAttrs(t, "0"),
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

				case ModeNotebook, ModeTabular, ModeSQLite:
					renderStructuredPreviewBody(t, st, mode)

				case ModeLoading:
					ui.Show(showLoading, func() {
						renderCenteredEmptyState(t, "Preview loading", icons.History, t.T(i18n.KeyPreviewLoadingPreview), "")
					})

				case ModeError:
					renderErrorCard(t, st.errSig.Get())

				default:
					renderCenteredEmptyState(t, "Preview empty", icons.FileCode, t.T(i18n.KeyPreviewNoFileOpen), t.T(i18n.KeyPreviewSelectAFileToPreview))
				}
			})
		})
	})

	return root
}

func splitPreviewHeaderPath(raw string, maxRunes int) (base, parent string) {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if cleaned == "" {
		return "", ""
	}
	base = filepath.Base(cleaned)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return kit.ElidePathStart(cleaned, maxRunes), ""
	}
	dir := filepath.Dir(cleaned)
	if dir == "" || dir == "." || dir == cleaned {
		return base, ""
	}
	dirName := filepath.Base(dir)
	if dirName == "" || dirName == "." || dirName == string(filepath.Separator) {
		return base, ""
	}
	return base, dirName + "/"
}

func renderCenteredEmptyState(t kit.Tokens, label, iconName, title, desc string) {
	ui.Box().Label(label).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(0, 16, 40, 16),
	).Children(func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        iconName,
			Title:       title,
			Description: desc,
			Centered:    true,
		})
	})
}

func renderErrorCard(t kit.Tokens, pErr *PreviewError) {
	p := t.Palette
	r := t.Ruler
	errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface1, theme.MinContrastText)

	title := t.T(i18n.KeyPreviewUnableToPreviewFile)
	detail := ""
	filePath := ""
	if pErr != nil {
		if pErr.Title != "" {
			title = localizedPreviewErrorTitle(t, pErr.Code, pErr.Title)
		}
		detail = pErr.Detail
		filePath = pErr.Path
	}

	ui.Box().Label("Preview error card").Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(20),
	).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(360),
			s.Gap(8),
			s.Padding(16),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusError).Alpha(0.55)),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				errSVG, _ := icons.Lookup(icons.Error)
				ui.Icon(errSVG).Style(
					s.Width(16),
					s.Height(16),
					s.TextColor(kit.Color(errFg)),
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
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
			if filePath != "" {
				elided := kit.ElidePathStart(filePath, 56)
				ui.Text(elided).TruncateStart().Style(
					kit.MonoMicroAttrs(t, elided),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			}
		})
	})
}

func renderFileActionsButton(t kit.Tokens, st *PanelState) {
	p := t.Palette
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label("Preview file actions").
		Tooltip(t.T(i18n.KeyPreviewMoreActions)).
		Style(
			s.Width(kit.IconButtonStandard),
			s.Height(kit.IconButtonStandard),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.06)), s.TextColor(kit.Color(p.TextMain))),
			s.Pressed(s.Background(kit.Color(p.TextMain).Alpha(0.10)), s.Scale(0.95)),
			kit.ButtonPressMotion(),
			kit.FocusRingShadow(t),
			s.NoShrink(true),
		).
		PopoverMenuButton(func(m *ui.Menu) {
			kit.MenuMotion(m)
			m.Item(t.T(i18n.KeyFilesCopyAbsolutePath)).OnClick(func() {
				_, _ = st.CopyPath()
			})
			if _, hasRel := st.RelativePath(); hasRel {
				m.Item(t.T(i18n.KeyFilesCopyRelativePath)).OnClick(func() {
					_, _ = st.CopyRelativePath()
				})
			}
			if link := st.CurrentLink(); link.NativePath != "" {
				m.Separator()
				m.Item(t.T(i18n.KeyFilesRevealInFileExplorer)).OnClick(func() {
					_ = st.RevealInExplorer()
				})
				m.Item(t.T(i18n.KeyFilesOpenWithDefaultApp)).OnClick(func() {
					_ = st.OpenExternal()
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}}).
		Children(func() {
			icons.Render(icons.MoreVertical, kit.IconSizeControl)
		})
}

func renderIconAction(t kit.Tokens, glyphSize float32, label, tooltip, iconName string, active bool, onClick func()) {
	fg := t.Palette.TextSub
	if active {
		fg = t.Palette.TextMain
	}
	kit.IconButton(kit.IconButtonProps{
		Tokens:     t,
		Label:      label,
		Tooltip:    tooltip,
		Active:     active,
		Size:       kit.IconButtonStandard,
		Foreground: fg,
		OnClick:    onClick,
		Content:    func() { icons.Render(iconName, glyphSize) },
	}).Style(
		s.Radius(kit.RadiusSM),
		s.Hover(s.TextColor(kit.Color(t.Palette.TextMain))),
		kit.FocusRing(t),
	)
}

func localizedPreviewMeta(t kit.Tokens, raw string) string {
	if raw == "Loading..." {
		return t.T(i18n.KeyCommonLoading)
	}
	if rest, ok := strings.CutPrefix(raw, "Showing "); ok {
		if a, b, hasOf := strings.Cut(rest, " of "); hasOf {
			return t.Tf(i18n.KeyPreviewMetaShowing, a, b)
		}
	}
	return raw
}

func localizedPreviewErrorTitle(t kit.Tokens, code, fallback string) string {
	switch code {
	case "image_dimensions_exceeded":
		return t.T(i18n.KeyPreviewErrImageDimensions)
	case "image_memory_limit":
		return t.T(i18n.KeyPreviewErrImageMemory)
	case "image_file_too_large":
		return t.T(i18n.KeyPreviewErrImageTooLarge)
	case "corrupt_image":
		return t.T(i18n.KeyPreviewErrCorruptImage)
	case "binary_file":
		return t.T(i18n.KeyPreviewErrBinaryFile)
	case "read_error":
		return t.T(i18n.KeyPreviewErrReadFailed)
	default:
		return fallback
	}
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
	code, title := "read_error", "Failed to open preview"
	switch {
	case errors.Is(err, ErrImageDimensionLimit):
		code, title = "image_dimensions_exceeded", "Image dimensions exceed preview cap"
	case errors.Is(err, ErrImageMemoryLimit):
		code, title = "image_memory_limit", "Image exceeds decoded memory budget"
	case errors.Is(err, ErrImageFileTooLarge):
		code, title = "image_file_too_large", "Image file exceeds size cap"
	case errors.Is(err, ErrCorruptImage), errors.Is(err, ErrUnsupportedImageFormat):
		code, title = "corrupt_image", "Corrupt or unsupported image"
	case errors.Is(err, ErrBinaryFile):
		code, title = "binary_file", "Binary file cannot be previewed as text"
	}
	return &PreviewError{
		Code:   code,
		Title:  title,
		Detail: err.Error(),
		Path:   filePath,
	}
}
