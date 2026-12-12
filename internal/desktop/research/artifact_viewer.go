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

// Artifact viewer sentinel errors.
var (
	ErrUnsupportedArtifactFormat = errors.New("research: only static PNG and SVG artifacts are supported (zero WebView)")
	ErrArtifactChecksumMismatch  = errors.New("research: artifact sha256 mismatch")
	ErrArtifactLimitExceeded     = errors.New("research: artifact exceeds size or dimension limit")
	ErrUnsafeArtifactPath        = errors.New("research: unsafe artifact path")
)

// ArtifactLimits bounds memory usage when decoding PNG/SVG artifacts.
type ArtifactLimits struct {
	MaxFileBytes    int64
	MaxWidth        int
	MaxHeight       int
	MaxDecodedBytes int64
	MaxCached       int
}

// DefaultArtifactLimits returns bounded decoding limits for PNG/SVG artifacts.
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

// CachedArtifact holds a decoded native PNG bitmap or SVG vector image.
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

// ArtifactViewerConfig configures ArtifactViewerState.
type ArtifactViewerConfig struct {
	Tokens kit.Tokens
	Limits ArtifactLimits
	OnCopy func(text string) error
}

// ArtifactViewerState owns bounded PNG/SVG artifact caches and the active
// reproducible command bundle with deterministic Release().
type ArtifactViewerState struct {
	mu          sync.Mutex
	tokens      kit.Tokens
	limits      ArtifactLimits
	onCopy      func(string) error
	cache       map[string]*CachedArtifact
	order       []string
	activeID    string
	repro       *ReproCommandBundle
	lastError   string
	copyStatus  string
	closed      bool
	releasedSum int64

	revision *ui.Signal[uint64]
}

// NewArtifactViewerState constructs an ArtifactViewerState.
func NewArtifactViewerState(cfg ArtifactViewerConfig) *ArtifactViewerState {
	return &ArtifactViewerState{
		tokens:   resolveTokensOrDefault(cfg.Tokens),
		limits:   resolveArtifactLimits(cfg.Limits),
		onCopy:   cfg.OnCopy,
		cache:    make(map[string]*CachedArtifact),
		revision: ui.NewSignal[uint64](1),
	}
}

// SetTokens updates the theme tokens for the artifact viewer.
func (av *ArtifactViewerState) SetTokens(tokens kit.Tokens) {
	av.mu.Lock()
	if av.closed {
		av.mu.Unlock()
		return
	}
	av.tokens = resolveTokensOrDefault(tokens)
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
		av.releasedSum += prev.release()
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
			av.releasedSum += old.release()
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

// SetReproRun validates and installs the reproducible command bundle for a run.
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

// CopyReproCommand invokes the configured clipboard callback with the active
// reproducible command script.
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

// ActiveArtifact returns the currently displayed CachedArtifact, if any.
func (av *ArtifactViewerState) ActiveArtifact() (*CachedArtifact, bool) {
	av.mu.Lock()
	defer av.mu.Unlock()
	art, ok := av.cache[av.activeID]
	return art, ok
}

// ReproBundle returns the active ReproCommandBundle, if set.
func (av *ArtifactViewerState) ReproBundle() (ReproCommandBundle, bool) {
	av.mu.Lock()
	defer av.mu.Unlock()
	if av.repro == nil {
		return ReproCommandBundle{}, false
	}
	return *av.repro, true
}

// CachedBytes returns total decoded bytes currently retained by cached artifacts.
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
	av.releasedSum += released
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

	root := ui.Column().Label("Artifact & Reproducibility Panel").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		r := t.Ruler
		p := t.Palette
		return s.Of(
			s.Width(s.Fill),
			s.Gap(float32(r.PanelRadius)),
			s.Padding(float32(r.PanelRadius)),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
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

			ui.Text("Artifact Viewer & Reproducibility").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)

			if lastErr != "" {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   lastErr,
					Tone:   kit.BadgeError,
				})
			}

			// 1. Native PNG / SVG artifact preview card.
			ui.Column().Label("Artifact Preview Card").Style(
				s.Width(s.Fill),
				s.Gap(float32(r.ControlRadius)),
				s.Padding(float32(r.PanelRadius)),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				if art == nil {
					ui.Text("No PNG/SVG artifact selected").Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				} else {
					ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   strings.ToUpper(string(art.Format)),
							Tone:   kit.BadgeAccent,
						})
						kit.TabularText(
							fmt.Sprintf("%s  |  %dx%d px  |  %d bytes", art.ArtifactID, art.WidthPx, art.HeightPx, art.FileBytes),
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextMain)),
						)
					})
					if art.Bitmap != nil {
						ui.Image(art.Bitmap).Label("Artifact PNG "+art.ArtifactID).Style(
							s.Width(min(float32(art.WidthPx), 480)),
							s.Height(min(float32(art.HeightPx), 280)),
						)
					} else if art.SVG != nil {
						ui.Image(art.SVG).Label("Artifact SVG "+art.ArtifactID).Style(
							s.Width(min(float32(max(art.WidthPx, 120)), 480)),
							s.Height(min(float32(max(art.HeightPx, 80)), 280)),
						)
					}
					kit.TabularText(
						fmt.Sprintf("SHA-256: %s", art.SHA256),
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			// 2. Reproducible command copy panel.
			ui.Column().Label("Reproducible Command Panel").Style(
				s.Width(s.Fill),
				s.Gap(float32(r.ControlRadius)),
				s.Padding(float32(r.PanelRadius)),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				if repro == nil {
					ui.Text("Select a run to inspect snapshot ref and environment fingerprint").Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
					return
				}
				ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.PanelRadius))).Children(func() {
					ui.Text("Reproduce Run "+repro.RunID).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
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
					ui.Button("Copy Repro Command").OnClick(func() {
						_, _ = state.CopyReproCommand()
					})
				})
				kit.TabularText(
					fmt.Sprintf("Interpreter: %s  |  Freeze: %s", repro.Env.InterpreterPath, repro.Env.PackagesFreezeHash),
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
				ui.Text(repro.CopyableScript).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.TextColor(kit.Color(p.TextMain)),
				)
				if copyStatus != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   copyStatus,
						Tone:   kit.BadgeSuccess,
					})
				}
			})
		})
	})

	return root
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
