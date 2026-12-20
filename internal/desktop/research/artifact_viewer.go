package research

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	defaultMaxArtifactFileBytes    int64 = 16 << 20
	defaultMaxArtifactDimension          = 8192
	defaultMaxArtifactDecodedBytes int64 = 64 << 20
	defaultMaxCachedArtifacts            = 4
)

var (
	ErrUnsupportedArtifactFormat = errors.New("research: only static PNG and SVG artifacts are supported (zero WebView)")
	ErrArtifactChecksumMismatch  = errors.New("research: artifact sha256 mismatch")
	ErrArtifactLimitExceeded     = errors.New("research: artifact exceeds size or dimension limit")
	ErrUnsafeArtifactPath        = errors.New("research: unsafe artifact path")
)

type ArtifactLimits struct {
	MaxFileBytes    int64
	MaxWidth        int
	MaxHeight       int
	MaxDecodedBytes int64
	MaxCached       int
}

func DefaultArtifactLimits() ArtifactLimits {
	return ArtifactLimits{
		MaxFileBytes:    defaultMaxArtifactFileBytes,
		MaxWidth:        defaultMaxArtifactDimension,
		MaxHeight:       defaultMaxArtifactDimension,
		MaxDecodedBytes: defaultMaxArtifactDecodedBytes,
		MaxCached:       defaultMaxCachedArtifacts,
	}
}

func resolveArtifactLimits(l ArtifactLimits) ArtifactLimits {
	def := DefaultArtifactLimits()
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = def.MaxFileBytes
	}
	if l.MaxWidth <= 0 {
		l.MaxWidth = def.MaxWidth
	}
	if l.MaxHeight <= 0 {
		l.MaxHeight = def.MaxHeight
	}
	if l.MaxDecodedBytes <= 0 {
		l.MaxDecodedBytes = def.MaxDecodedBytes
	}
	if l.MaxCached <= 0 {
		l.MaxCached = def.MaxCached
	}
	return l
}

type CachedArtifact struct {
	ArtifactID   string
	RunID        string
	Format       researchv1.ArtifactImageFormat
	Path         string
	SHA256       string
	WidthPx      int
	HeightPx     int
	FileBytes    int64
	DecodedBytes int64
	Bitmap       *ui.Bitmap
	SVG          *ui.SVG
}

func (c *CachedArtifact) release() int64 {
	if c == nil {
		return 0
	}
	released := c.DecodedBytes
	if c.Bitmap != nil {
		c.Bitmap.ReleasePixels()
		c.Bitmap = nil
	}
	c.SVG = nil
	c.DecodedBytes = 0
	return released
}

// ReproCommandBundle contains the reproducible git snapshot ref, environment
// fingerprint, dataset checksums, and copyable command string for a run.
type ReproCommandBundle struct {
	RunID          string
	SnapshotRef    string
	CommitSHA      string
	SnapshotMode   domain.SnapshotMode
	Env            domain.EnvFingerprint
	Datasets       []domain.DatasetRef
	CommandArgv    []string
	CopyableScript string
}

// BuildReproCommand validates run & spec reproducibility invariants (enforcing
// clean worktree or refs/neowarp/exp/<run_id> and rejecting dirty patches) and
// formats a copyable reproduction script.
func BuildReproCommand(run domain.ResearchRun, spec *domain.ExperimentSpec) (ReproCommandBundle, error) {
	if err := run.Validate(); err != nil {
		return ReproCommandBundle{}, err
	}
	snapRef := run.Snapshot.Ref
	if run.Snapshot.Mode == domain.SnapshotExpRef && snapRef == "" {
		ref, err := domain.ExpSnapshotRef(run.RunID)
		if err != nil {
			return ReproCommandBundle{}, err
		}
		snapRef = ref
	}

	var argv []string
	var datasets []domain.DatasetRef
	if spec != nil {
		if err := spec.Validate(); err != nil {
			return ReproCommandBundle{}, err
		}
		argv = append([]string(nil), spec.Command...)
		datasets = append([]domain.DatasetRef(nil), spec.Datasets...)
	}

	var lines []string
	if snapRef != "" {
		lines = append(lines, fmt.Sprintf("git checkout --detach %s", shellQuote(snapRef)))
	} else if run.Snapshot.CommitSHA != "" {
		lines = append(lines, fmt.Sprintf("git checkout --detach %s", shellQuote(run.Snapshot.CommitSHA)))
	}
	lines = append(lines, fmt.Sprintf("# interpreter: %s", run.Env.InterpreterPath))
	lines = append(lines, fmt.Sprintf("# packages_freeze_hash: %s", run.Env.PackagesFreezeHash))
	if run.Env.VenvOrConda != "" {
		lines = append(lines, fmt.Sprintf("# env: %s", run.Env.VenvOrConda))
	}
	if run.Env.CUDAVersion != "" {
		lines = append(lines, fmt.Sprintf(
			"# gpu: cuda=%s cudnn=%s driver=%s",
			run.Env.CUDAVersion, run.Env.CuDNNVersion, run.Env.DriverVersion,
		))
	}
	for _, ds := range datasets {
		lines = append(lines, fmt.Sprintf(
			"# dataset(ro): %s path=%s sha256=%s",
			ds.DatasetID, ds.Path, ds.ManifestChecksum,
		))
	}
	switch {
	case strings.TrimSpace(run.ReproduceCommand) != "":
		lines = append(lines, strings.TrimSpace(run.ReproduceCommand))
	case len(argv) > 0:
		quoted := make([]string, len(argv))
		for i, a := range argv {
			quoted[i] = shellQuote(a)
		}
		lines = append(lines, strings.Join(quoted, " "))
	default:
		lines = append(lines, fmt.Sprintf("%s # run %s", shellQuote(run.Env.InterpreterPath), run.RunID))
	}

	return ReproCommandBundle{
		RunID:          run.RunID,
		SnapshotRef:    snapRef,
		CommitSHA:      run.Snapshot.CommitSHA,
		SnapshotMode:   run.Snapshot.Mode,
		Env:            run.Env,
		Datasets:       datasets,
		CommandArgv:    argv,
		CopyableScript: strings.Join(lines, "\n"),
	}, nil
}

type ArtifactViewerConfig struct {
	Tokens kit.Tokens
	Limits ArtifactLimits
	OnCopy func(text string) error
}

// ArtifactViewerState owns bounded PNG/SVG artifact caches and the active
// reproducible command bundle with deterministic Release().
type ArtifactViewerState struct {
	mu         sync.Mutex
	tokens     kit.Tokens
	limits     ArtifactLimits
	onCopy     func(string) error
	cache      map[string]*CachedArtifact
	order      []string
	activeID   string
	repro      *ReproCommandBundle
	lastError  string
	copyStatus string
	closed     bool

	revision *ui.Signal[uint64]
}

func NewArtifactViewerState(cfg ArtifactViewerConfig) *ArtifactViewerState {
	return &ArtifactViewerState{
		tokens:   kit.ResolveTokensOrDefault(cfg.Tokens),
		limits:   resolveArtifactLimits(cfg.Limits),
		onCopy:   cfg.OnCopy,
		cache:    make(map[string]*CachedArtifact),
		revision: ui.NewSignal[uint64](1),
	}
}

func (av *ArtifactViewerState) SetTokens(tokens kit.Tokens) {
	av.mu.Lock()
	if av.closed {
		av.mu.Unlock()
		return
	}
	av.tokens = kit.ResolveTokensOrDefault(tokens)
	av.mu.Unlock()
	av.bump()
}

// LoadArtifactBytes validates PNG/SVG format, path safety, checksum, and memory
// bounds before decoding and activating the artifact.
func (av *ArtifactViewerState) LoadArtifactBytes(ref domain.ArtifactRef, raw []byte) (*CachedArtifact, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if err := validateSafeLocalArtifactPath(ref.Path); err != nil {
		return nil, err
	}
	format, err := detectArtifactImageFormat(ref.Kind, ref.Path)
	if err != nil {
		return nil, err
	}

	av.mu.Lock()
	limits := av.limits
	closed := av.closed
	av.mu.Unlock()
	if closed {
		return nil, nil
	}

	if int64(len(raw)) == 0 || int64(len(raw)) > limits.MaxFileBytes {
		return nil, fmt.Errorf("%w: size %d outside (0, %d]", ErrArtifactLimitExceeded, len(raw), limits.MaxFileBytes)
	}
	sum := sha256.Sum256(raw)
	gotHex := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotHex, ref.SHA256) {
		return nil, fmt.Errorf("%w: got %s want %s", ErrArtifactChecksumMismatch, gotHex, ref.SHA256)
	}

	entry := &CachedArtifact{
		ArtifactID: ref.ArtifactID,
		RunID:      ref.RunID,
		Format:     format,
		Path:       ref.Path,
		SHA256:     gotHex,
		FileBytes:  int64(len(raw)),
	}

	switch format {
	case researchv1.ArtifactFormatPNG:
		cfg, imgFmt, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || strings.ToLower(imgFmt) != "png" {
			return nil, fmt.Errorf("%w: invalid PNG payload", ErrUnsupportedArtifactFormat)
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > limits.MaxWidth || cfg.Height > limits.MaxHeight {
			return nil, fmt.Errorf(
				"%w: PNG dimensions %dx%d exceed %dx%d",
				ErrArtifactLimitExceeded, cfg.Width, cfg.Height, limits.MaxWidth, limits.MaxHeight,
			)
		}
		decodedBytes := int64(cfg.Width) * int64(cfg.Height) * 4
		if decodedBytes > limits.MaxDecodedBytes {
			return nil, fmt.Errorf(
				"%w: decoded RGBA %d > %d",
				ErrArtifactLimitExceeded, decodedBytes, limits.MaxDecodedBytes,
			)
		}
		bmp, err := ui.DecodeBitmap(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: decode PNG: %v", ErrUnsupportedArtifactFormat, err)
		}
		entry.WidthPx = cfg.Width
		entry.HeightPx = cfg.Height
		entry.DecodedBytes = decodedBytes
		entry.Bitmap = bmp

	case researchv1.ArtifactFormatSVG:
		svgDoc, err := ui.ParseSVG(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: parse SVG: %v", ErrUnsupportedArtifactFormat, err)
		}
		w, h := svgDoc.Size()
		entry.WidthPx = int(w)
		entry.HeightPx = int(h)
		entry.DecodedBytes = int64(len(raw))
		entry.SVG = svgDoc
	}

	av.mu.Lock()
	if av.closed {
		av.mu.Unlock()
		entry.release()
		return nil, nil
	}
	if prev, ok := av.cache[entry.ArtifactID]; ok {
		prev.release()
	} else {
		av.order = append(av.order, entry.ArtifactID)
	}
	av.cache[entry.ArtifactID] = entry
	av.activeID = entry.ArtifactID
	av.lastError = ""
	for len(av.order) > av.limits.MaxCached {
		evictID := av.order[0]
		av.order = av.order[1:]
		if evictID == av.activeID {
			av.order = append(av.order, evictID)
			continue
		}
		if old, ok := av.cache[evictID]; ok {
			old.release()
			delete(av.cache, evictID)
		}
	}
	av.mu.Unlock()
	av.bump()
	return entry, nil
}

// LoadArtifactFile reads a PNG/SVG artifact file from disk and loads it with
// full checksum and format verification.
func (av *ArtifactViewerState) LoadArtifactFile(ref domain.ArtifactRef, diskPath string) (*CachedArtifact, error) {
	if err := validateSafeLocalArtifactPath(ref.Path); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Clean(diskPath))
	if err != nil {
		return nil, err
	}
	return av.LoadArtifactBytes(ref, raw)
}

func (av *ArtifactViewerState) SetReproRun(run domain.ResearchRun, spec *domain.ExperimentSpec) (ReproCommandBundle, error) {
	bundle, err := BuildReproCommand(run, spec)
	av.mu.Lock()
	if av.closed {
		av.mu.Unlock()
		return ReproCommandBundle{}, nil
	}
	if err != nil {
		av.lastError = err.Error()
		av.mu.Unlock()
		av.bump()
		return ReproCommandBundle{}, err
	}
	bCopy := bundle
	av.repro = &bCopy
	av.lastError = ""
	av.copyStatus = ""
	av.mu.Unlock()
	av.bump()
	return bundle, nil
}

func (av *ArtifactViewerState) CopyReproCommand() (string, error) {
	av.mu.Lock()
	if av.repro == nil {
		av.mu.Unlock()
		return "", errors.New("research: no reproducible command loaded")
	}
	script := av.repro.CopyableScript
	onCopy := av.onCopy
	av.mu.Unlock()

	if onCopy != nil {
		if err := onCopy(script); err != nil {
			av.mu.Lock()
			av.copyStatus = "Copy failed: " + err.Error()
			av.mu.Unlock()
			av.bump()
			return "", err
		}
	}
	av.mu.Lock()
	av.copyStatus = "Copied reproducible command"
	av.mu.Unlock()
	av.bump()
	return script, nil
}

func (av *ArtifactViewerState) ActiveArtifact() (*CachedArtifact, bool) {
	av.mu.Lock()
	defer av.mu.Unlock()
	art, ok := av.cache[av.activeID]
	return art, ok
}

func (av *ArtifactViewerState) ReproBundle() (ReproCommandBundle, bool) {
	av.mu.Lock()
	defer av.mu.Unlock()
	if av.repro == nil {
		return ReproCommandBundle{}, false
	}
	return *av.repro, true
}

func (av *ArtifactViewerState) CachedBytes() int64 {
	av.mu.Lock()
	defer av.mu.Unlock()
	var sum int64
	for _, a := range av.cache {
		sum += a.DecodedBytes
	}
	return sum
}

// Release frees all decoded PNG/SVG artifact buffers immediately and idempotently.
func (av *ArtifactViewerState) Release(permanent bool) int64 {
	av.mu.Lock()
	var released int64
	for id, art := range av.cache {
		released += art.release()
		delete(av.cache, id)
	}
	av.order = nil
	av.activeID = ""
	if permanent {
		av.closed = true
		av.repro = nil
	}
	av.mu.Unlock()
	if !permanent {
		av.bump()
	}
	return released
}

func (av *ArtifactViewerState) bump() {
	av.revision.Update(func(v uint64) uint64 { return v + 1 })
}

// RenderArtifactViewer renders the PNG/SVG artifact preview and reproducible
// command copy panel using strictly theme.DerivedPalette tokens.
func RenderArtifactViewer(state *ArtifactViewerState) ui.Element {
	if state == nil {
		state = NewArtifactViewerState(ArtifactViewerConfig{})
	}

	return renderSurfacePanel("Artifact & Reproducibility Panel", state.revision, func() kit.Tokens {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.tokens
	}, false, func() {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		art := state.cache[state.activeID]
		repro := state.repro
		lastErr := state.lastError
		copyStatus := state.copyStatus
		state.mu.Unlock()

		r := t.Ruler
		p := t.Palette
		sep := float32(r.PanelSeparatorWidth)

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Padding(0, 0, 8, 0),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(t.L("Artifact Viewer & Reproducibility", "工件预览与可复现性")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})

		if lastErr != "" {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   lastErr,
				Tone:   kit.BadgeError,
			})
		}

		if art == nil {
			ui.Text(t.L("No PNG/SVG artifact selected", "未选择 PNG/SVG 工件")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		} else {
			metaText := t.Lf(
				"%s  |  %dx%d px  |  %d bytes",
				"%s  |  %dx%d px  |  %d 字节",
				art.ArtifactID, art.WidthPx, art.HeightPx, art.FileBytes,
			)
			ui.Column().Label("Artifact Preview Card").Style(
				s.Width(s.Fill),
				s.Gap(8),
				s.Padding(10, 12),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Wrap(true),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(0, 0, 6, 0),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					kit.MicroLabel(t, t.L("Artifact Preview", "工件预览"))
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   strings.ToUpper(string(art.Format)),
						Tone:   kit.BadgeAccent,
					})
					kit.TabularText(
						metaText,
						kit.MonoMicroAttrs(t, metaText),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
				if art.Bitmap != nil {
					ui.Image(art.Bitmap).Fit(ui.ScaleDown).Label("Artifact PNG "+art.ArtifactID).Style(
						s.Width(s.Fill),
						s.MaxWidth(min(float32(art.WidthPx), 480)),
						s.Height(min(float32(art.HeightPx), 280)),
					)
				} else if art.SVG != nil {
					ui.Image(art.SVG).Fit(ui.ScaleDown).Label("Artifact SVG "+art.ArtifactID).Style(
						s.Width(s.Fill),
						s.MaxWidth(min(float32(max(art.WidthPx, 120)), 480)),
						s.Height(min(float32(max(art.HeightPx, 80)), 280)),
					)
				}
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(8)).Children(func() {
					kit.MicroLabel(t, "SHA-256", s.FontSize(kit.MicroFontMinSize))
					kit.TabularText(
						art.SHA256,
						kit.MonoMicroAttrs(t, art.SHA256),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
			})
		}

		if repro == nil {
			ui.Text(t.L("Select a run to inspect snapshot ref and environment fingerprint", "选择一次实验运行以查看快照引用与环境指纹")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}
		ui.Column().Label("Reproducible Command Panel").Style(
			s.Width(s.Fill),
			s.Gap(8),
			s.Padding(10, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Wrap(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(0, 0, 6, 0),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				kit.MicroLabel(t, t.L("Reproduce Run", "复现运行"))
				kit.TabularText(
					repro.RunID,
					kit.MonoMicroAttrs(t, repro.RunID),
					s.TextColor(kit.Color(p.TextMain)),
				)
				if repro.SnapshotRef != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   repro.SnapshotRef,
						Tone:   kit.BadgeSuccess,
					})
				}
				ui.Spacer()
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.L("Copy Repro Command", "复制复现命令"),
					Icon:    icons.Copy,
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() {
						_, _ = state.CopyReproCommand()
					},
				})
			})
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
				ui.Column().Style(s.MinWidth(140), s.Grow(1), s.Gap(2)).Children(func() {
					kit.MicroLabel(t, t.L("Interpreter", "解释器"), s.FontSize(kit.MicroFontMinSize))
					ui.Text(repro.Env.InterpreterPath).TruncateStart().Style(
						kit.MonoMicroAttrs(t, repro.Env.InterpreterPath),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				})
				ui.Column().Style(s.MinWidth(140), s.Grow(1), s.Gap(2)).Children(func() {
					kit.MicroLabel(t, t.L("Freeze Hash", "环境锁定哈希"), s.FontSize(kit.MicroFontMinSize))
					kit.TabularText(
						repro.Env.PackagesFreezeHash,
						kit.MonoMicroAttrs(t, repro.Env.PackagesFreezeHash),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
			})
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(10, 12),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
				s.Overflow(s.Scroll),
			).Children(func() {
				ui.Text(repro.CopyableScript).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(max(t.TerminalFont.Size-1, 12)),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			if copyStatus != "" {
				statusText := copyStatus
				switch {
				case copyStatus == "Copied reproducible command":
					statusText = t.L(copyStatus, "已复制复现命令")
				case strings.HasPrefix(copyStatus, "Copy failed: "):
					statusText = t.L("Copy failed: ", "复制失败：") + strings.TrimPrefix(copyStatus, "Copy failed: ")
				}
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   statusText,
					Tone:   kit.BadgeSuccess,
				})
			}
		})
	})
}

func detectArtifactImageFormat(kind, path string) (researchv1.ArtifactImageFormat, error) {
	lowerKind := strings.ToLower(strings.TrimSpace(kind))
	lowerPath := strings.ToLower(strings.TrimSpace(path))

	for _, forbidden := range []string{"html", "htm", "javascript", ".js", ".mjs", "webview", "iframe"} {
		if strings.Contains(lowerKind, forbidden) || strings.HasSuffix(lowerPath, forbidden) {
			return "", fmt.Errorf("%w: forbidden web artifact (%s / %s)", ErrUnsupportedArtifactFormat, kind, path)
		}
	}

	if strings.HasSuffix(lowerPath, ".png") || lowerKind == "png" || lowerKind == "image/png" {
		if !strings.HasSuffix(lowerPath, ".png") {
			return "", fmt.Errorf("%w: png artifact path %q must end with .png", ErrUnsupportedArtifactFormat, path)
		}
		return researchv1.ArtifactFormatPNG, nil
	}
	if strings.HasSuffix(lowerPath, ".svg") || lowerKind == "svg" || lowerKind == "image/svg+xml" {
		if !strings.HasSuffix(lowerPath, ".svg") {
			return "", fmt.Errorf("%w: svg artifact path %q must end with .svg", ErrUnsupportedArtifactFormat, path)
		}
		return researchv1.ArtifactFormatSVG, nil
	}
	return "", fmt.Errorf("%w: kind=%q path=%q", ErrUnsupportedArtifactFormat, kind, path)
}

func validateSafeLocalArtifactPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty path", ErrUnsafeArtifactPath)
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("%w: control characters in path", ErrUnsafeArtifactPath)
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: path traversal in %q", ErrUnsafeArtifactPath, p)
		}
	}
	return nil
}

func shellQuote(arg string) string {
	if arg == "" {
		return "''"
	}
	if !strings.ContainsAny(arg, " \t\n'\"\\$`|&;()<>") {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}
