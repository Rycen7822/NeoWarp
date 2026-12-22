package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// EnvDataDir overrides the default NeoWarp ADE local data directory.
	EnvDataDir = "NEOWARP_ADE_DATA_DIR"

	// DefaultDataDirName isolates Go ADE data from legacy Rust 0.2.x
	// (%APPDATA%/neowarp/NeoWarp) so both builds coexist safely.
	DefaultDataDirName = "neowarp-ade"

	// SettingsFileName is the local JSON file storing non-layout user settings.
	SettingsFileName = "settings.json"

	// LayoutFileName is the local JSON file storing window and tab layout state.
	LayoutFileName = "layout.json"
)

// ErrCorruptFile indicates that a local JSON file was malformed and preserved
// as a timestamped .corrupt.<ts> backup instead of being silently overwritten.
var ErrCorruptFile = errors.New("config: corrupt JSON file preserved as backup")

// ErrInvalidSettings indicates that a Settings value failed semantic validation.
var ErrInvalidSettings = errors.New("config: invalid settings")

// CorruptFileError records the original corrupt file path, the preserved
// backup path, and the underlying JSON decode error.
type CorruptFileError struct {
	Path       string
	BackupPath string
	Err        error
}

func (e *CorruptFileError) Error() string {
	return fmt.Sprintf("config: corrupt file %s preserved at %s: %v", e.Path, e.BackupPath, e.Err)
}

func (e *CorruptFileError) Unwrap() error {
	return ErrCorruptFile
}

// ResolveDataDir returns the isolated NeoWarp ADE data directory.
// It honors NEOWARP_ADE_DATA_DIR when set and otherwise defaults to
// <UserConfigDir>/neowarp-ade (%APPDATA%/neowarp-ade on Windows).
func ResolveDataDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv(EnvDataDir)); override != "" {
		return filepath.Clean(override), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve user config dir: %w", err)
	}
	return filepath.Join(base, DefaultDataDirName), nil
}

// FileStore implements ConfigStore using atomic local JSON files
// (settings.json and layout.json) with zero SQLite or daemon dependencies.
type FileStore struct {
	mu  sync.Mutex
	dir string
	now func() time.Time
}

var _ ConfigStore = (*FileStore)(nil)

// NewFileStore creates a FileStore rooted at dataDir.
// If dataDir is empty, ResolveDataDir is used.
func NewFileStore(dataDir string) (*FileStore, error) {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		resolved, err := ResolveDataDir()
		if err != nil {
			return nil, err
		}
		dir = resolved
	}
	return &FileStore{
		dir: filepath.Clean(dir),
		now: time.Now,
	}, nil
}

// NewDefaultFileStore creates a FileStore using ResolveDataDir.
func NewDefaultFileStore() (*FileStore, error) {
	return NewFileStore("")
}

func (s *FileStore) DataDir() string {
	return s.dir
}

// Path returns the full path to settings.json.
func (s *FileStore) Path() string {
	return filepath.Join(s.dir, SettingsFileName)
}

// LayoutPath returns the full path to layout.json.
func (s *FileStore) LayoutPath() string {
	return filepath.Join(s.dir, LayoutFileName)
}

type schemaEnvelope struct {
	SchemaVersion *int `json:"schema_version"`
}

type settingsFileDoc struct {
	Settings
	Layout *WindowLayout `json:"layout,omitempty"`
}

type layoutFileDoc struct {
	SchemaVersion int `json:"schema_version"`
	WindowLayout
}

// Load reads settings.json and layout.json and merges them over DefaultSettings.
// Missing files yield defaults without error. An unsupported future or invalid
// schema_version returns ErrUnsupportedSchemaVersion without modifying disk.
// A corrupt JSON file is preserved as <file>.corrupt.<ts> and returned with
// default settings and a *CorruptFileError wrapping ErrCorruptFile.
func (s *FileStore) Load(ctx context.Context) (Settings, error) {
	if err := checkContext(ctx); err != nil {
		return Settings{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	defaults := DefaultSettings()
	result := defaults

	var embeddedLayout *WindowLayout
	var corruptErr error

	settingsRaw, err := os.ReadFile(s.Path())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return Settings{}, fmt.Errorf("config: read %s: %w", s.Path(), err)
	default:
		doc, decErr := s.decodeSettingsBytes(s.Path(), settingsRaw, defaults)
		if decErr != nil {
			if errors.Is(decErr, ErrCorruptFile) {
				corruptErr = decErr
			} else {
				return Settings{}, decErr
			}
		} else {
			result = doc.Settings
			result.Keybindings = cloneSlice(doc.Keybindings)
			result.CustomSecretPatterns = cloneSlice(doc.CustomSecretPatterns)
			embeddedLayout = doc.Layout
		}
	}

	if err := checkContext(ctx); err != nil {
		return Settings{}, err
	}

	layout, layoutFound, layoutErr := s.loadLayoutLocked(defaults.Layout)
	if layoutErr != nil {
		if errors.Is(layoutErr, ErrCorruptFile) {
			if corruptErr == nil {
				corruptErr = layoutErr
			}
		} else {
			return Settings{}, layoutErr
		}
	}
	if layoutFound {
		result.Layout = layout
	} else if embeddedLayout != nil {
		result.Layout = normalizeLayout(*embeddedLayout, defaults.Layout)
	}

	result = normalizeSettings(result, defaults)
	return result, corruptErr
}

// Save validates settings and atomically persists settings.json and layout.json
// as separate files in DataDir.
func (s *FileStore) Save(ctx context.Context, settings Settings) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := validateSettingsForSave(&settings); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("config: create data dir %s: %w", s.dir, err)
	}

	sCopy := settings
	sCopy.Keybindings = cloneSlice(settings.Keybindings)
	sCopy.CustomSecretPatterns = cloneSlice(settings.CustomSecretPatterns)
	sDoc := settingsFileDoc{
		Settings: sCopy,
		Layout:   nil,
	}
	sBytes, err := marshalPrettyJSON(sDoc)
	if err != nil {
		return fmt.Errorf("config: marshal settings: %w", err)
	}
	if err := pathguard.WriteFileAtomic(s.Path(), sBytes, 0o600); err != nil {
		return fmt.Errorf("config: write %s: %w", s.Path(), err)
	}

	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := s.saveLayoutLocked(settings.Layout); err != nil {
		return err
	}
	return nil
}

// LoadLayout loads only layout.json, returning default WindowLayout if absent.
func (s *FileStore) LoadLayout(ctx context.Context) (WindowLayout, error) {
	if err := checkContext(ctx); err != nil {
		return WindowLayout{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	defaults := DefaultSettings().Layout
	layout, _, err := s.loadLayoutLocked(defaults)
	return layout, err
}

// SaveLayout atomically writes only layout.json without modifying settings.json.
func (s *FileStore) SaveLayout(ctx context.Context, layout WindowLayout) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("config: create data dir %s: %w", s.dir, err)
	}
	return s.saveLayoutLocked(layout)
}

func (s *FileStore) loadLayoutLocked(defaults WindowLayout) (WindowLayout, bool, error) {
	raw, err := os.ReadFile(s.LayoutPath())
	if errors.Is(err, os.ErrNotExist) {
		return defaults, false, nil
	}
	if err != nil {
		return WindowLayout{}, false, fmt.Errorf("config: read %s: %w", s.LayoutPath(), err)
	}

	if err := validateSchemaEnvelope(s.LayoutPath(), raw, s.backupCorruptFile); err != nil {
		if errors.Is(err, ErrCorruptFile) {
			return defaults, false, err
		}
		return WindowLayout{}, false, err
	}

	doc := layoutFileDoc{
		SchemaVersion: SchemaVersion,
		WindowLayout:  defaults,
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return defaults, false, wrapCorruptFileError(s.LayoutPath(), err, s.backupCorruptFile)
	}
	return normalizeLayout(doc.WindowLayout, defaults), true, nil
}

func (s *FileStore) saveLayoutLocked(layout WindowLayout) error {
	defaults := DefaultSettings().Layout
	doc := layoutFileDoc{
		SchemaVersion: SchemaVersion,
		WindowLayout:  normalizeLayout(layout, defaults),
	}
	raw, err := marshalPrettyJSON(doc)
	if err != nil {
		return fmt.Errorf("config: marshal layout: %w", err)
	}
	if err := pathguard.WriteFileAtomic(s.LayoutPath(), raw, 0o600); err != nil {
		return fmt.Errorf("config: write %s: %w", s.LayoutPath(), err)
	}
	return nil
}

func (s *FileStore) decodeSettingsBytes(
	path string,
	raw []byte,
	defaults Settings,
) (settingsFileDoc, error) {
	if err := validateSchemaEnvelope(path, raw, s.backupCorruptFile); err != nil {
		return settingsFileDoc{}, err
	}
	doc := settingsFileDoc{
		Settings: defaults,
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return settingsFileDoc{}, wrapCorruptFileError(path, err, s.backupCorruptFile)
	}
	return doc, nil
}

func validateSchemaEnvelope(
	path string,
	raw []byte,
	backupFn func(string) (string, error),
) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return wrapCorruptFileError(path, errors.New("expected JSON object"), backupFn)
	}
	var env schemaEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return wrapCorruptFileError(path, err, backupFn)
	}
	if env.SchemaVersion == nil {
		return fmt.Errorf("%w: missing schema_version in %s", ErrUnsupportedSchemaVersion, path)
	}
	if *env.SchemaVersion <= 0 || *env.SchemaVersion > SchemaVersion {
		return fmt.Errorf(
			"%w: got %d in %s (supported: 1..%d)",
			ErrUnsupportedSchemaVersion, *env.SchemaVersion, path, SchemaVersion,
		)
	}
	return nil
}

func wrapCorruptFileError(
	path string,
	cause error,
	backupFn func(string) (string, error),
) error {
	backupPath, backupErr := backupFn(path)
	if backupErr != nil {
		return fmt.Errorf("config: corrupt %s (backup failed: %w): %v", path, backupErr, cause)
	}
	return &CorruptFileError{
		Path:       path,
		BackupPath: backupPath,
		Err:        cause,
	}
}

func (s *FileStore) backupCorruptFile(path string) (string, error) {
	ts := s.now().UTC().Format("20060102T150405Z")
	base := fmt.Sprintf("%s.corrupt.%s", path, ts)
	candidate := base
	for i := 1; i <= 1000; i++ {
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			if err := os.Rename(path, candidate); err != nil {
				return "", err
			}
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s.%d", base, i)
	}
	return "", fmt.Errorf("exhausted corrupt backup suffixes for %s", path)
}

func validateSettingsForSave(settings *Settings) error {
	if settings.SchemaVersion == 0 {
		settings.SchemaVersion = SchemaVersion
	}
	if settings.SchemaVersion < 1 || settings.SchemaVersion > SchemaVersion {
		return fmt.Errorf(
			"%w: cannot save schema_version %d (supported: %d)",
			ErrUnsupportedSchemaVersion, settings.SchemaVersion, SchemaVersion,
		)
	}
	if settings.Locale == "" {
		settings.Locale = LocaleEN
	}
	if !settings.Locale.Valid() {
		return fmt.Errorf("%w: unsupported locale %q", ErrInvalidSettings, settings.Locale)
	}
	defaults := DefaultSettings()
	*settings = normalizeSettings(*settings, defaults)
	return nil
}

func normalizeSettings(s Settings, defaults Settings) Settings {
	if s.SchemaVersion == 0 {
		s.SchemaVersion = SchemaVersion
	}
	if !s.Locale.Valid() {
		s.Locale = defaults.Locale
	}
	if strings.TrimSpace(s.Theme.ID) == "" {
		s.Theme.ID = defaults.Theme.ID
	}
	if isNonFiniteFloat32(s.UIFont.Size) || s.UIFont.Size <= 0 {
		s.UIFont.Size = defaults.UIFont.Size
	}
	if s.UIFont.Weight <= 0 {
		s.UIFont.Weight = defaults.UIFont.Weight
	}
	if isNonFiniteFloat32(s.UIFont.LineHeight) || s.UIFont.LineHeight < 0 {
		s.UIFont.LineHeight = defaults.UIFont.LineHeight
	}
	if strings.TrimSpace(s.TerminalFont.Family) == "" {
		s.TerminalFont.Family = defaults.TerminalFont.Family
	}
	if isNonFiniteFloat32(s.TerminalFont.Size) || s.TerminalFont.Size <= 0 {
		s.TerminalFont.Size = defaults.TerminalFont.Size
	}
	if s.TerminalFont.Weight <= 0 {
		s.TerminalFont.Weight = defaults.TerminalFont.Weight
	}
	if isNonFiniteFloat32(s.TerminalFont.LineHeight) || s.TerminalFont.LineHeight <= 0 {
		s.TerminalFont.LineHeight = defaults.TerminalFont.LineHeight
	}
	if !s.InputMode.Valid() {
		s.InputMode = defaults.InputMode
	}
	s.WindowOpacity = s.EffectiveWindowOpacity()
	if s.UIZoom != 0 {
		s.UIZoom = s.EffectiveUIZoom()
	}
	if s.MotionMode != "" {
		s.MotionMode = s.EffectiveMotionMode()
	}
	if s.InputPosition != "" {
		s.InputPosition = s.EffectiveInputPosition()
	}
	if s.CursorType != "" {
		s.CursorType = s.EffectiveCursorType()
	}
	if s.TabClosePosition != "" {
		s.TabClosePosition = s.EffectiveTabClosePosition()
	}
	if s.NewTabPlacement != "" {
		s.NewTabPlacement = s.EffectiveNewTabPlacement()
	}
	if s.EditorLineNumbers != "" {
		s.EditorLineNumbers = s.EffectiveEditorLineNumbers()
	}
	if s.ReviewDiffLayout != "" {
		s.ReviewDiffLayout = s.EffectiveReviewDiffLayout()
	}
	if s.WorkingDirMode != "" {
		s.WorkingDirMode = s.EffectiveWorkingDirMode()
	}
	if s.RightClickAction != "" {
		s.RightClickAction = s.EffectiveRightClickAction()
	}
	if s.ClipboardPolicy != "" {
		s.ClipboardPolicy = s.EffectiveClipboardPolicy()
	}
	if s.GraphicsBackend != "" {
		s.GraphicsBackend = s.EffectiveGraphicsBackend()
	}
	if isNonFiniteFloat32(s.MinimumContrast) || s.MinimumContrast < 0 || s.MinimumContrast > 21 {
		s.MinimumContrast = 0
	}
	if s.ScrollMultiplier != 0 {
		s.ScrollMultiplier = s.EffectiveScrollMultiplier()
	}
	if s.ScrollbackMiB != 0 {
		s.ScrollbackMiB = s.EffectiveScrollbackMiB()
	}
	if s.UndoCloseMax != 0 {
		s.UndoCloseMax = s.EffectiveUndoCloseMax()
	}
	if s.CustomWindowCols != 0 {
		s.CustomWindowCols = s.EffectiveCustomWindowCols()
	}
	if s.CustomWindowRows != 0 {
		s.CustomWindowRows = s.EffectiveCustomWindowRows()
	}
	if s.TerminalPadding != nil {
		p := s.EffectiveTerminalPadding()
		s.TerminalPadding = &p
	}
	if s.AutoCollapseDiffLines != nil {
		n := s.EffectiveAutoCollapseDiffLines()
		s.AutoCollapseDiffLines = &n
	}
	if s.ChatDefaultAgent != "" {
		s.ChatDefaultAgent = s.EffectiveChatDefaultAgent()
	}
	if s.ChatContentWidth != "" {
		s.ChatContentWidth = s.EffectiveChatContentWidth()
	}
	if s.ChatFontScale != 0 {
		s.ChatFontScale = s.EffectiveChatFontScale()
	}
	s.Layout = normalizeLayout(s.Layout, defaults.Layout)
	return s
}

func normalizeLayout(l WindowLayout, defaults WindowLayout) WindowLayout {
	if l.Width <= 0 {
		l.Width = defaults.Width
	}
	if l.Height <= 0 {
		l.Height = defaults.Height
	}
	if l.SidebarWidth <= 0 {
		l.SidebarWidth = defaults.SidebarWidth
	}
	if l.ActiveTab < 0 {
		l.ActiveTab = 0
	}
	if len(l.Tabs) > 0 && l.ActiveTab >= len(l.Tabs) {
		l.ActiveTab = len(l.Tabs) - 1
	}
	if len(l.Tabs) == 0 {
		l.ActiveTab = 0
	} else {
		l.Tabs = append([]TabLayout(nil), l.Tabs...)
	}
	return l
}

func cloneSlice[T any](src []T) []T {
	if len(src) == 0 {
		return nil
	}
	out := make([]T, len(src))
	copy(out, src)
	return out
}

func marshalPrettyJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
