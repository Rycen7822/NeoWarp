package sessions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	// CatalogSchemaVersion is the persisted ADE catalog file version.
	CatalogSchemaVersion = 1
	// ImportStateSchemaVersion is the persisted 0.2.0 import manifest version.
	ImportStateSchemaVersion = 1
	// MaxImportBytes caps read size for 0.2.0 project_sessions.json imports.
	MaxImportBytes = 16 << 20

	// Canonical filenames inside NeoWarp ADE's isolated sessions data directory.
	CatalogFileName     = "catalog.json"
	ImportStateFileName = "import_state.json"
	SourceCopyFileName  = "source_020_project_sessions.json"
)

// Importer and catalog errors.
var (
	ErrCorruptCatalog  = errors.New("sessions: corrupt or invalid 0.2.0 project_sessions.json")
	ErrCatalogTooLarge = errors.New("sessions: 0.2.0 project_sessions.json exceeds size limit")
	ErrSourceInDestDir = errors.New("sessions: destination data dir must be isolated from 0.2.0 source dir")
)

// ImportState records the one-way 0.2.0 import provenance and idempotency manifest.
type ImportState struct {
	SchemaVersion  int               `json:"schema_version"`
	SourcePath     string            `json:"source_path"`
	SourceSHA256   string            `json:"source_sha256"`
	ImportedAt     time.Time         `json:"imported_at"`
	CatalogFile    string            `json:"catalog_file"`
	SourceCopyFile string            `json:"source_copy_file"`
	ProjectCount   int               `json:"project_count"`
	SessionCount   int               `json:"session_count"`
	IDMapping      map[string]string `json:"id_mapping,omitempty"`
}

// CatalogFile is the versioned ADE catalog stored in NeoWarp ADE's isolated data dir.
type CatalogFile struct {
	SchemaVersion int            `json:"schema_version"`
	ShowHistory   bool           `json:"show_history,omitempty"`
	Catalog       domain.Catalog `json:"catalog"`
}

// ImportOptions configures one-way import from NeoWarp 0.2.0 project_sessions.json.
type ImportOptions struct {
	// ShowHistory sets the initial show-history toggle stored in the ADE catalog.
	ShowHistory bool
	// Force allows re-importing when source_sha256 differs from a prior import.
	// When source_sha256 matches an existing valid import, import is always an
	// idempotent no-op regardless of Force.
	Force bool
	// Now overrides the import timestamp for deterministic tests.
	Now func() time.Time
}

// ImportResult reports the outcome of Import020.
type ImportResult struct {
	Catalog domain.Catalog
	File    CatalogFile
	State   ImportState
	Skipped bool
}

// Import020 performs a read-only one-way import of NeoWarp 0.2.0 project_sessions.json
// into NeoWarp ADE's isolated dataDir. It NEVER modifies the source file, its parent
// directory, or any third-party CLI store directories.
func Import020(sourcePath, dataDir string, opts ImportOptions) (ImportResult, error) {
	if strings.TrimSpace(sourcePath) == "" {
		return ImportResult{}, fmt.Errorf("%w: empty source path", ErrCorruptCatalog)
	}
	if strings.TrimSpace(dataDir) == "" {
		return ImportResult{}, errors.New("sessions: empty destination data dir")
	}
	absSrc, err := filepath.Abs(sourcePath)
	if err != nil {
		return ImportResult{}, fmt.Errorf("sessions: resolve source path: %w", err)
	}
	absDest, err := filepath.Abs(dataDir)
	if err != nil {
		return ImportResult{}, fmt.Errorf("sessions: resolve data dir: %w", err)
	}
	if sameCleanPath(filepath.Dir(absSrc), absDest) {
		return ImportResult{}, ErrSourceInDestDir
	}

	raw, err := readBoundedFile(absSrc, MaxImportBytes)
	if err != nil {
		return ImportResult{}, err
	}
	sum := sha256.Sum256(raw)
	srcSHA := hex.EncodeToString(sum[:])

	catalog, idMap, sessionCount, err := Parse020Catalog(raw)
	if err != nil {
		return ImportResult{}, err
	}

	statePath := filepath.Join(absDest, ImportStateFileName)
	catalogPath := filepath.Join(absDest, CatalogFileName)
	storeMu := storeLockFor(catalogPath)
	storeMu.Lock()
	defer storeMu.Unlock()
	if prevState, err := readImportState(statePath); err == nil {
		if prevFile, cerr := readCatalogFile(catalogPath); cerr == nil {
			if prevState.SourceSHA256 == srcSHA || !opts.Force {
				return ImportResult{
					Catalog: prevFile.Catalog,
					File:    prevFile,
					State:   prevState,
					Skipped: true,
				}, nil
			}
		}
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	importedAt := nowFn().UTC()

	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return ImportResult{}, fmt.Errorf("sessions: create isolated data dir: %w", err)
	}

	sourceCopyPath := filepath.Join(absDest, SourceCopyFileName)
	if err := pathguard.WriteFileAtomic(sourceCopyPath, raw, 0o600); err != nil {
		return ImportResult{}, fmt.Errorf("sessions: copy source snapshot: %w", err)
	}

	catFile := CatalogFile{
		SchemaVersion: CatalogSchemaVersion,
		ShowHistory:   opts.ShowHistory,
		Catalog:       catalog,
	}
	if err := writeJSONAtomic(catalogPath, catFile); err != nil {
		return ImportResult{}, fmt.Errorf("sessions: write catalog: %w", err)
	}

	state := ImportState{
		SchemaVersion:  ImportStateSchemaVersion,
		SourcePath:     absSrc,
		SourceSHA256:   srcSHA,
		ImportedAt:     importedAt,
		CatalogFile:    CatalogFileName,
		SourceCopyFile: SourceCopyFileName,
		ProjectCount:   len(catalog.Projects),
		SessionCount:   sessionCount,
		IDMapping:      idMap,
	}
	if err := writeJSONAtomic(statePath, state); err != nil {
		return ImportResult{}, fmt.Errorf("sessions: write import state: %w", err)
	}

	return ImportResult{
		Catalog: catalog,
		File:    catFile,
		State:   state,
		Skipped: false,
	}, nil
}

// Parse020Catalog parses raw Rust NeoWarp 0.2.0 project_sessions.json bytes into
// domain.Catalog and returns a 1:1 ID preservation mapping and total session count.
func Parse020Catalog(raw []byte) (domain.Catalog, map[string]string, int, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return domain.Catalog{}, nil, 0, fmt.Errorf("%w: empty document", ErrCorruptCatalog)
	}
	var doc raw020Catalog
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&doc); err != nil {
		return domain.Catalog{}, nil, 0, fmt.Errorf("%w: %v", ErrCorruptCatalog, err)
	}
	if err := ensureEOF(dec); err != nil {
		return domain.Catalog{}, nil, 0, fmt.Errorf("%w: trailing content", ErrCorruptCatalog)
	}
	if doc.Projects == nil {
		return domain.Catalog{}, nil, 0, fmt.Errorf("%w: missing projects array", ErrCorruptCatalog)
	}

	idMap := make(map[string]string)
	out := domain.Catalog{
		ManualOrder: doc.ManualOrder,
		Projects:    make([]domain.Project, 0, len(doc.Projects)),
	}
	totalSessions := 0
	seenProjects := make(map[string]struct{}, len(doc.Projects))
	seenSessions := make(map[string]struct{})

	for pi, rp := range doc.Projects {
		proj, err := convert020Project(rp, pi)
		if err != nil {
			return domain.Catalog{}, nil, 0, err
		}
		if _, dup := seenProjects[proj.ID]; dup {
			return domain.Catalog{}, nil, 0, fmt.Errorf("%w: duplicate project id %q", ErrCorruptCatalog, proj.ID)
		}
		seenProjects[proj.ID] = struct{}{}
		idMap["project:"+proj.ID] = proj.ID

		for _, sess := range proj.Sessions {
			if _, dup := seenSessions[sess.ID]; dup {
				return domain.Catalog{}, nil, 0, fmt.Errorf("%w: duplicate session id %q", ErrCorruptCatalog, sess.ID)
			}
			seenSessions[sess.ID] = struct{}{}
			idMap["session:"+sess.ID] = sess.ID
			totalSessions++
		}
		out.Projects = append(out.Projects, proj)
	}

	return out, idMap, totalSessions, nil
}

type raw020Catalog struct {
	ManualOrder bool            `json:"manual_order"`
	Projects    []raw020Project `json:"projects"`
}

type raw020Project struct {
	ID          *string         `json:"id"`
	Host        json.RawMessage `json:"host"`
	Directory   *string         `json:"directory"`
	Pinned      bool            `json:"pinned"`
	LastUsed    *int64          `json:"last_used"`
	ManualOrder bool            `json:"manual_order"`
	Sessions    []raw020Session `json:"sessions"`
}

type raw020Session struct {
	ID            *string           `json:"id"`
	Title         *string           `json:"title"`
	Provider      *string           `json:"provider"`
	Shell         *raw020SavedShell `json:"shell"`
	Environment   map[string]string `json:"environment"`
	Activation    json.RawMessage   `json:"activation"`
	Command       *string           `json:"command"`
	Identity      *raw020Identity   `json:"identity"`
	ResumeCommand *string           `json:"resume_command"`
	Pinned        bool              `json:"pinned"`
	LastUsed      *int64            `json:"last_used"`
}

type raw020SavedShell struct {
	Program *string `json:"program"`
	Kind    *string `json:"kind"`
}

type raw020Identity struct {
	ID         *string `json:"id"`
	Transcript *string `json:"transcript"`
}

func convert020Project(rp raw020Project, idx int) (domain.Project, error) {
	if rp.ID == nil || strings.TrimSpace(*rp.ID) == "" {
		return domain.Project{}, fmt.Errorf("%w: project[%d] missing id", ErrCorruptCatalog, idx)
	}
	if rp.Directory == nil || strings.TrimSpace(*rp.Directory) == "" {
		return domain.Project{}, fmt.Errorf("%w: project[%d] missing directory", ErrCorruptCatalog, idx)
	}
	if rp.LastUsed == nil {
		return domain.Project{}, fmt.Errorf("%w: project[%d] missing last_used", ErrCorruptCatalog, idx)
	}
	if rp.Sessions == nil {
		return domain.Project{}, fmt.Errorf("%w: project[%d] missing sessions array", ErrCorruptCatalog, idx)
	}
	host, err := parse020Host(rp.Host)
	if err != nil {
		return domain.Project{}, fmt.Errorf("%w: project[%d]: %v", ErrCorruptCatalog, idx, err)
	}
	sessions := make([]domain.Session, 0, len(rp.Sessions))
	for si, rs := range rp.Sessions {
		sess, err := convert020Session(rs, host, *rp.Directory, idx, si)
		if err != nil {
			return domain.Project{}, err
		}
		sessions = append(sessions, sess)
	}
	return domain.Project{
		ID:          *rp.ID,
		Host:        host,
		Directory:   *rp.Directory,
		Pinned:      rp.Pinned,
		LastUsed:    time.UnixMilli(*rp.LastUsed).UTC(),
		ManualOrder: rp.ManualOrder,
		Sessions:    sessions,
	}, nil
}

func convert020Session(
	rs raw020Session,
	host domain.Host,
	directory string,
	pi, si int,
) (domain.Session, error) {
	if rs.ID == nil || strings.TrimSpace(*rs.ID) == "" {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] missing id", ErrCorruptCatalog, pi, si)
	}
	if rs.Title == nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] missing title", ErrCorruptCatalog, pi, si)
	}
	if rs.Provider == nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] missing provider", ErrCorruptCatalog, pi, si)
	}
	prov, err := parse020Provider(*rs.Provider)
	if err != nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d]: %v", ErrCorruptCatalog, pi, si, err)
	}
	if rs.Shell == nil || rs.Shell.Program == nil || strings.TrimSpace(*rs.Shell.Program) == "" || rs.Shell.Kind == nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] invalid shell", ErrCorruptCatalog, pi, si)
	}
	shellKind, err := parse020ShellKind(*rs.Shell.Kind)
	if err != nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d]: %v", ErrCorruptCatalog, pi, si, err)
	}
	act, err := parse020Activation(rs.Activation)
	if err != nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d]: %v", ErrCorruptCatalog, pi, si, err)
	}
	if rs.Command == nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] missing command", ErrCorruptCatalog, pi, si)
	}
	if rs.LastUsed == nil {
		return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] missing last_used", ErrCorruptCatalog, pi, si)
	}

	var ident *domain.Identity
	if rs.Identity != nil {
		if rs.Identity.ID == nil || strings.TrimSpace(*rs.Identity.ID) == "" {
			return domain.Session{}, fmt.Errorf("%w: project[%d].sessions[%d] empty identity id", ErrCorruptCatalog, pi, si)
		}
		var transcript string
		if rs.Identity.Transcript != nil {
			transcript = *rs.Identity.Transcript
		}
		// Older NeoWarp 0.2.0 records persisted a Pi short ID selector as a
		// repo-relative path "<dir>/<id>".
		if prov == domain.ProviderPi && !piSessionIsPath(*rs.Identity.ID) && transcript != "" {
			repoJoined := strings.TrimRight(directory, `/\`) + "/" + *rs.Identity.ID
			if host.SamePath(transcript, repoJoined) {
				transcript = ""
			}
		}
		ident = &domain.Identity{
			ID:         *rs.Identity.ID,
			Transcript: transcript,
		}
	}

	var resumeCmd string
	if rs.ResumeCommand != nil {
		resumeCmd = *rs.ResumeCommand
	}

	var env map[string]string
	if len(rs.Environment) > 0 {
		env = make(map[string]string, len(rs.Environment))
		for k, v := range rs.Environment {
			env[k] = v
		}
	}

	return domain.Session{
		ID:       *rs.ID,
		Title:    *rs.Title,
		Provider: prov,
		Shell: domain.SavedShell{
			Program: *rs.Shell.Program,
			Kind:    shellKind,
		},
		Environment:   env,
		Activation:    act,
		Command:       *rs.Command,
		Identity:      ident,
		ResumeCommand: resumeCmd,
		Pinned:        rs.Pinned,
		LastUsed:      time.UnixMilli(*rs.LastUsed).UTC(),
	}, nil
}

func parse020Host(raw json.RawMessage) (domain.Host, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return domain.Host{}, errors.New("missing host")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return domain.Host{}, err
		}
		if s == "Local" {
			return domain.Host{}, nil
		}
		return domain.Host{}, fmt.Errorf("unknown host %q", s)
	}
	if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return domain.Host{}, err
		}
		rawDistro, ok := obj["Wsl"]
		if !ok || len(obj) != 1 {
			return domain.Host{}, errors.New("invalid host object")
		}
		var distro string
		if err := json.Unmarshal(rawDistro, &distro); err != nil || strings.TrimSpace(distro) == "" {
			return domain.Host{}, errors.New("invalid Wsl distro")
		}
		return domain.Host{Distro: distro}, nil
	}
	return domain.Host{}, errors.New("invalid host value")
}

func parse020Provider(raw string) (domain.Provider, error) {
	switch raw {
	case "Codex":
		return domain.ProviderCodex, nil
	case "Claude":
		return domain.ProviderClaude, nil
	case "Pi":
		return domain.ProviderPi, nil
	case "Hermes":
		return domain.ProviderHermes, nil
	case "Custom":
		return domain.ProviderCustom, nil
	default:
		return "", fmt.Errorf("unknown provider %q", raw)
	}
}

func parse020ShellKind(raw string) (domain.ShellKind, error) {
	switch raw {
	case "Bash":
		return domain.ShellBash, nil
	case "Zsh":
		return domain.ShellZsh, nil
	case "Fish":
		return domain.ShellFish, nil
	case "PowerShell":
		return domain.ShellPowerShell, nil
	default:
		return "", fmt.Errorf("unknown shell kind %q", raw)
	}
}

func parse020Activation(raw json.RawMessage) (domain.Activation, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return domain.Activation{}, errors.New("missing activation")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return domain.Activation{}, err
		}
		if s == "None" {
			return domain.Activation{Kind: domain.ActivationNone}, nil
		}
		return domain.Activation{}, fmt.Errorf("unknown activation %q", s)
	}
	if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return domain.Activation{}, err
		}
		if len(obj) != 1 {
			return domain.Activation{}, errors.New("invalid activation object")
		}
		if rawVenv, ok := obj["Venv"]; ok {
			var venv string
			if err := json.Unmarshal(rawVenv, &venv); err != nil || strings.TrimSpace(venv) == "" {
				return domain.Activation{}, errors.New("invalid Venv path")
			}
			return domain.Activation{Kind: domain.ActivationVenv, Venv: venv}, nil
		}
		if rawConda, ok := obj["Conda"]; ok {
			var conda struct {
				Environment *string `json:"environment"`
				Executable  *string `json:"executable"`
			}
			if err := json.Unmarshal(rawConda, &conda); err != nil {
				return domain.Activation{}, err
			}
			if conda.Environment == nil || strings.TrimSpace(*conda.Environment) == "" {
				return domain.Activation{}, errors.New("invalid Conda environment")
			}
			var exe string
			if conda.Executable != nil {
				exe = *conda.Executable
			}
			return domain.Activation{
				Kind:       domain.ActivationConda,
				Env:        *conda.Environment,
				Executable: exe,
			}, nil
		}
		return domain.Activation{}, errors.New("unknown activation variant")
	}
	return domain.Activation{}, errors.New("invalid activation value")
}

// FilterOptions controls project/session visibility per 0.2.0 rules.
type FilterOptions struct {
	Now            time.Time
	ShowHistory    bool
	ActiveSessions map[string]bool
}

// VisibleProject is a filtered, ordered project ready for display.
type VisibleProject struct {
	Project  domain.Project
	Sessions []domain.Session
	// TotalSessions is the full unfiltered session count in the catalog.
	TotalSessions int
}

// FilterCatalog applies the exact 0.2.0 visibility and sorting rules:
//   - Unpinned inactive sessions older than domain.HideAfter (72h) are hidden
//     unless ShowHistory is true.
//   - Projects with no visible sessions are hidden unless pinned or ShowHistory.
//   - Pinned items come first; otherwise sorted descending by LastUsed unless
//     ManualOrder preserves explicit ordering.
func FilterCatalog(catalog domain.Catalog, opts FilterOptions) []VisibleProject {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-domain.HideAfter)

	projects := append([]domain.Project(nil), catalog.Projects...)
	sort.SliceStable(projects, func(i, j int) bool {
		if projects[i].Pinned != projects[j].Pinned {
			return projects[i].Pinned
		}
		if catalog.ManualOrder {
			return false
		}
		return projects[i].LastUsed.After(projects[j].LastUsed)
	})

	var out []VisibleProject
	for _, proj := range projects {
		var visible []domain.Session
		for _, sess := range proj.Sessions {
			if opts.ShowHistory || sess.Pinned || !sess.LastUsed.Before(cutoff) || opts.ActiveSessions[sess.ID] {
				visible = append(visible, sess)
			}
		}
		if len(visible) == 0 && !proj.Pinned && !opts.ShowHistory {
			continue
		}
		sort.SliceStable(visible, func(i, j int) bool {
			if visible[i].Pinned != visible[j].Pinned {
				return visible[i].Pinned
			}
			if proj.ManualOrder {
				return false
			}
			return visible[i].LastUsed.After(visible[j].LastUsed)
		})
		out = append(out, VisibleProject{
			Project:       proj,
			Sessions:      visible,
			TotalSessions: len(proj.Sessions),
		})
	}
	return out
}

// HiddenSessionCount returns how many sessions are currently hidden by the 72h rule.
func HiddenSessionCount(catalog domain.Catalog, now time.Time, active map[string]bool) int {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-domain.HideAfter)
	hidden := 0
	for _, proj := range catalog.Projects {
		for _, sess := range proj.Sessions {
			if !sess.Pinned && sess.LastUsed.Before(cutoff) && !active[sess.ID] {
				hidden++
			}
		}
	}
	return hidden
}

var (
	storeLocksMu sync.Mutex
	storeLocks   = make(map[string]*sync.Mutex)
)

func storeLockFor(catalogPath string) *sync.Mutex {
	key := filepath.Clean(catalogPath)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	storeLocksMu.Lock()
	mu := storeLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		storeLocks[key] = mu
	}
	storeLocksMu.Unlock()
	return mu
}

// Store manages the ADE-isolated catalog.json and import_state.json.
type Store struct {
	dataDir string
}

// NewStore creates a Store rooted at NeoWarp ADE's isolated dataDir.
func NewStore(dataDir string) *Store {
	return &Store{dataDir: dataDir}
}

func (s *Store) catalogPath() string {
	return filepath.Join(s.dataDir, CatalogFileName)
}

func (s *Store) loadLocked() (CatalogFile, error) {
	file, err := readCatalogFile(s.catalogPath())
	if errors.Is(err, os.ErrNotExist) {
		return CatalogFile{SchemaVersion: CatalogSchemaVersion}, nil
	}
	return file, err
}

func (s *Store) saveLocked(file CatalogFile) error {
	if file.SchemaVersion == 0 {
		file.SchemaVersion = CatalogSchemaVersion
	}
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		return err
	}
	return writeJSONAtomic(s.catalogPath(), file)
}

// Load reads catalog.json from dataDir, returning an empty CatalogFile if absent.
func (s *Store) Load() (CatalogFile, error) {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	return s.loadLocked()
}

// Save atomically persists CatalogFile to catalog.json.
func (s *Store) Save(file CatalogFile) error {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	return s.saveLocked(file)
}

// ImportState reads import_state.json if present.
func (s *Store) ImportState() (ImportState, error) {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	return readImportState(filepath.Join(s.dataDir, ImportStateFileName))
}

// ToggleProjectPin flips Pinned on projectID and saves atomically.
func (s *Store) ToggleProjectPin(projectID string) (CatalogFile, error) {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		return CatalogFile{}, err
	}
	found := false
	for i := range doc.Catalog.Projects {
		if doc.Catalog.Projects[i].ID == projectID {
			doc.Catalog.Projects[i].Pinned = !doc.Catalog.Projects[i].Pinned
			found = true
			break
		}
	}
	if !found {
		return CatalogFile{}, fmt.Errorf("sessions: project %q not found", projectID)
	}
	if err := s.saveLocked(doc); err != nil {
		return CatalogFile{}, err
	}
	return doc, nil
}

// ToggleSessionPin flips Pinned on sessionID inside projectID and saves atomically.
func (s *Store) ToggleSessionPin(projectID, sessionID string) (CatalogFile, error) {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		return CatalogFile{}, err
	}
	found := false
	for pi := range doc.Catalog.Projects {
		if doc.Catalog.Projects[pi].ID != projectID {
			continue
		}
		for si := range doc.Catalog.Projects[pi].Sessions {
			if doc.Catalog.Projects[pi].Sessions[si].ID == sessionID {
				doc.Catalog.Projects[pi].Sessions[si].Pinned = !doc.Catalog.Projects[pi].Sessions[si].Pinned
				found = true
				break
			}
		}
	}
	if !found {
		return CatalogFile{}, fmt.Errorf("sessions: session %q not found in project %q", sessionID, projectID)
	}
	if err := s.saveLocked(doc); err != nil {
		return CatalogFile{}, err
	}
	return doc, nil
}

// SetShowHistory updates and persists the ShowHistory toggle.
func (s *Store) SetShowHistory(show bool) (CatalogFile, error) {
	mu := storeLockFor(s.catalogPath())
	mu.Lock()
	defer mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		return CatalogFile{}, err
	}
	doc.ShowHistory = show
	if err := s.saveLocked(doc); err != nil {
		return CatalogFile{}, err
	}
	return doc, nil
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrCatalogTooLarge
	}
	return data, nil
}

func readImportState(path string) (ImportState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ImportState{}, err
	}
	var st ImportState
	if err := json.Unmarshal(raw, &st); err != nil {
		return ImportState{}, err
	}
	if st.SchemaVersion != ImportStateSchemaVersion || st.SourceSHA256 == "" {
		return ImportState{}, fmt.Errorf("sessions: invalid import state in %s", path)
	}
	return st, nil
}

func readCatalogFile(path string) (CatalogFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CatalogFile{}, err
	}
	var doc CatalogFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return CatalogFile{}, err
	}
	if doc.SchemaVersion != CatalogSchemaVersion {
		return CatalogFile{}, fmt.Errorf("sessions: unsupported catalog schema version %d", doc.SchemaVersion)
	}
	return doc, nil
}

func writeJSONAtomic(dest string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return pathguard.WriteFileAtomic(dest, data, 0o600)
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("unexpected trailing JSON token")
}

func sameCleanPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	return (domain.Host{}).SamePath(ca, cb)
}
