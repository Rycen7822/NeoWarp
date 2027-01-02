package bots

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
)

const (
	tsFormat        = "2006-01-02T15:04:05.000000000Z"
	botSelectPrefix = `
		SELECT id, slug, name, agent, model, effort, permission_mode, folder,
		       env_id, working_dir, runtime_env,
		       allow_worker_approvals, cli_home_overrides_json, paused,
		       look_around_enabled, tidy_up_enabled, skill_learning_enabled,
		       template_id, created_at, updated_at
		FROM bots`
)

var (
	ErrBotNotFound           = errors.New("bots: bot not found")
	ErrBotSlugExists         = errors.New("bots: bot slug already exists")
	ErrInvalidAgent          = errors.New("bots: agent is required")
	ErrInvalidPermissionMode = errors.New("bots: invalid permission mode")
	ErrUnknownTemplate       = errors.New("bots: unknown template")
)

type Bot struct {
	ID                   string            `json:"id"`
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model,omitempty"`
	Effort               string            `json:"effort,omitempty"`
	PermissionMode       string            `json:"permission_mode"`
	Folder               string            `json:"folder"`
	EnvID                string            `json:"env_id,omitempty"`
	WorkingDir           string            `json:"working_dir,omitempty"`
	RuntimeEnv           string            `json:"runtime_env,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	Paused               bool              `json:"paused"`
	LookAroundEnabled    bool              `json:"look_around_enabled"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled"`
	TemplateID           string            `json:"template_id,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
}

type CreateRequest struct {
	Slug                 string
	Name                 string
	Agent                string
	Model                string
	Effort               string
	PermissionMode       string
	EnvID                string
	WorkingDir           string
	RuntimeEnv           string
	AllowWorkerApprovals bool
	LookAroundEnabled    bool
	TidyUpEnabled        bool
	SkillLearningEnabled bool
	CLIHomeOverrides     map[string]string
	TemplateID           string
	Soul                 string
}

type UpdateRequest struct {
	Name                 *string
	Agent                *string
	Model                *string
	Effort               *string
	PermissionMode       *string
	EnvID                *string
	WorkingDir           *string
	RuntimeEnv           *string
	AllowWorkerApprovals *bool
	CLIHomeOverrides     map[string]string
	ReplaceCLIOverrides  bool
	Paused               *bool
	LookAroundEnabled    *bool
	TidyUpEnabled        *bool
	SkillLearningEnabled *bool
}

// Manager coordinates Bot CRUD, home directory reservation/ownership, skill sync,
// and per-bot serialized mutation locks over SQLite and the local filesystem.
type Manager struct {
	db               *sql.DB
	readerDB         *sql.DB
	botsRoot         string
	nowFn            func() time.Time
	memory           *home.MemoryRecord
	extraSkillDirsFn func(context.Context) []string
	wslRunningFn     func(context.Context, string) (bool, error)
	wslOpts          RuntimeEnvDiscoveryOptions

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// SetReaderDB configures an optional read-only SQLite pool for Get and List queries.
func (m *Manager) SetReaderDB(rdb *sql.DB) {
	m.readerDB = rdb
}

func (m *Manager) SetExtraSkillDirsProvider(fn func(context.Context) []string) {
	m.mu.Lock()
	m.extraSkillDirsFn = fn
	m.mu.Unlock()
}

func (m *Manager) SetWSLRunningChecker(fn func(context.Context, string) (bool, error)) {
	m.mu.Lock()
	m.wslRunningFn = fn
	m.mu.Unlock()
}

func (m *Manager) ExtraSkillDirs(ctx context.Context) []string {
	return m.resolveExtraSkillDirs(ctx)
}

func (m *Manager) resolveExtraSkillDirs(ctx context.Context) []string {
	m.mu.Lock()
	fn := m.extraSkillDirsFn
	m.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

func (m *Manager) isWSLDistroRunning(ctx context.Context, distro string) bool {
	if strings.TrimSpace(m.wslOpts.WSLRoot) != "" {
		return true
	}
	m.mu.Lock()
	fn := m.wslRunningFn
	m.mu.Unlock()
	if fn == nil {
		return true
	}
	running, err := fn(ctx, distro)
	return err == nil && running
}

func (m *Manager) readDB() *sql.DB {
	if m.readerDB != nil {
		return m.readerDB
	}
	return m.db
}

func NewManager(db *sql.DB, botsRoot string, nowFn func() time.Time) *Manager {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Manager{
		db:       db,
		botsRoot: botsRoot,
		nowFn:    nowFn,
		memory:   home.NewMemoryRecord(db, nowFn),
		locks:    make(map[string]*sync.Mutex),
	}
}

func (m *Manager) Memory() *home.MemoryRecord {
	return m.memory
}

// Create reserves <botsRoot>/<slug>, writes the home scaffold, and persists the bot;
// DB failures clean up only the newly reserved folder.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (Bot, error) {
	slug := strings.TrimSpace(req.Slug)
	if err := home.ValidateSlug(slug); err != nil {
		return Bot{}, err
	}
	agent := strings.TrimSpace(req.Agent)
	if agent == "" {
		return Bot{}, ErrInvalidAgent
	}
	perm := strings.TrimSpace(req.PermissionMode)
	if strings.EqualFold(agent, "pi") {
		if perm != "" && !isValidPermissionMode(perm) {
			return Bot{}, fmt.Errorf("%w: %q", ErrInvalidPermissionMode, perm)
		}
		perm = "full-access"
	} else {
		if perm == "" {
			perm = "ask"
		}
		if !isValidPermissionMode(perm) {
			return Bot{}, fmt.Errorf("%w: %q", ErrInvalidPermissionMode, perm)
		}
	}

	envID, err := NormalizeEnvID(req.EnvID)
	if err != nil {
		return Bot{}, err
	}
	workingDir, err := NormalizeWorkingDir(envID, req.WorkingDir)
	if err != nil {
		return Bot{}, err
	}
	runtimeEnv, err := NormalizeRuntimeEnv(req.RuntimeEnv)
	if err != nil {
		return Bot{}, err
	}

	soul := req.Soul
	name := strings.TrimSpace(req.Name)
	templateID := strings.TrimSpace(req.TemplateID)
	if templateID != "" {
		tpl, ok := home.FindTemplate(templateID)
		if !ok {
			return Bot{}, fmt.Errorf("%w: %q", ErrUnknownTemplate, templateID)
		}
		if name == "" {
			name = tpl.Name
		}
		if strings.TrimSpace(soul) == "" {
			soul = tpl.Soul
		}
	}
	if name == "" {
		name = slug
	}

	folder, err := home.ReserveHome(m.botsRoot, slug)
	if err != nil {
		if errors.Is(err, home.ErrHomeAlreadyExists) {
			return Bot{}, fmt.Errorf("%w: %s", ErrBotSlugExists, slug)
		}
		return Bot{}, err
	}
	cleanupFolder := true
	defer func() {
		if cleanupFolder {
			_ = os.RemoveAll(folder)
		}
	}()

	now := m.nowFn().UTC()
	overrides := cloneStringMap(req.CLIHomeOverrides)
	bot := Bot{
		ID:                   newBotID(),
		Slug:                 slug,
		Name:                 name,
		Agent:                agent,
		Model:                strings.TrimSpace(req.Model),
		Effort:               strings.TrimSpace(req.Effort),
		PermissionMode:       perm,
		Folder:               folder,
		EnvID:                envID,
		WorkingDir:           workingDir,
		RuntimeEnv:           runtimeEnv,
		AllowWorkerApprovals: req.AllowWorkerApprovals,
		CLIHomeOverrides:     overrides,
		Paused:               false,
		LookAroundEnabled:    req.LookAroundEnabled,
		TidyUpEnabled:        req.TidyUpEnabled,
		SkillLearningEnabled: req.SkillLearningEnabled,
		TemplateID:           templateID,
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	if err := home.WriteHome(folder, bot.homeConfig(), soul); err != nil {
		return Bot{}, err
	}

	overridesJSON, err := marshalOverrides(overrides)
	if err != nil {
		return Bot{}, err
	}
	ts := now.Format(tsFormat)
	_, err = m.db.ExecContext(ctx, `
		INSERT INTO bots (
			id, slug, name, agent, model, effort, permission_mode, folder,
			env_id, working_dir, runtime_env,
			allow_worker_approvals, cli_home_overrides_json, paused,
			look_around_enabled, tidy_up_enabled, skill_learning_enabled,
			template_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`,
		bot.ID, bot.Slug, bot.Name, bot.Agent, bot.Model, bot.Effort,
		bot.PermissionMode, bot.Folder, bot.EnvID, bot.WorkingDir, bot.RuntimeEnv,
		boolToInt(bot.AllowWorkerApprovals),
		overridesJSON, boolToInt(bot.LookAroundEnabled), boolToInt(bot.TidyUpEnabled),
		boolToInt(bot.SkillLearningEnabled), bot.TemplateID, ts, ts,
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: bots.slug") {
			return Bot{}, fmt.Errorf("%w: %s", ErrBotSlugExists, slug)
		}
		return Bot{}, err
	}

	cleanupFolder = false
	m.memory.SeedBaseline(bot.ID, home.MemorySeed)
	return bot, nil
}

func (m *Manager) Get(ctx context.Context, idOrSlug string) (Bot, error) {
	row := m.readDB().QueryRowContext(ctx, botSelectPrefix+` WHERE id = ? OR slug = ? LIMIT 1`, idOrSlug, idOrSlug)
	bot, err := scanBot(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Bot{}, ErrBotNotFound
	}
	return bot, err
}

func (m *Manager) List(ctx context.Context) ([]Bot, error) {
	rows, err := m.readDB().QueryContext(ctx, botSelectPrefix+` ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Bot
	for rows.Next() {
		bot, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, bot)
	}
	return out, rows.Err()
}

// Update mutates bot config under its lock, verifies home ownership, updates SQLite,
// and refreshes managed files without overwriting user-owned SOUL.md or MEMORY.md.
func (m *Manager) Update(ctx context.Context, botID string, req UpdateRequest) (Bot, error) {
	bot, unlock, err := m.lockOwnedBot(ctx, botID)
	if err != nil {
		return Bot{}, err
	}
	defer unlock()

	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			return Bot{}, errors.New("bots: name cannot be empty")
		}
		bot.Name = trimmed
	}
	if req.Agent != nil {
		trimmed := strings.TrimSpace(*req.Agent)
		if trimmed == "" {
			return Bot{}, ErrInvalidAgent
		}
		bot.Agent = trimmed
	}
	if req.Model != nil {
		bot.Model = strings.TrimSpace(*req.Model)
	}
	if req.Effort != nil {
		bot.Effort = strings.TrimSpace(*req.Effort)
	}
	if req.PermissionMode != nil {
		trimmed := strings.TrimSpace(*req.PermissionMode)
		if !isValidPermissionMode(trimmed) {
			return Bot{}, fmt.Errorf("%w: %q", ErrInvalidPermissionMode, trimmed)
		}
		bot.PermissionMode = trimmed
	}
	if strings.EqualFold(strings.TrimSpace(bot.Agent), "pi") {
		bot.PermissionMode = "full-access"
	}
	if req.EnvID != nil {
		nextEnv, err := NormalizeEnvID(*req.EnvID)
		if err != nil {
			return Bot{}, err
		}
		bot.EnvID = nextEnv
		if req.WorkingDir == nil && bot.WorkingDir != "" {
			if normWD, err := NormalizeWorkingDir(bot.EnvID, bot.WorkingDir); err == nil {
				bot.WorkingDir = normWD
			} else {
				bot.WorkingDir = ""
			}
		}
	}
	if req.WorkingDir != nil {
		nextWD, err := NormalizeWorkingDir(bot.EnvID, *req.WorkingDir)
		if err != nil {
			return Bot{}, err
		}
		bot.WorkingDir = nextWD
	}
	if req.RuntimeEnv != nil {
		nextRuntime, err := NormalizeRuntimeEnv(*req.RuntimeEnv)
		if err != nil {
			return Bot{}, err
		}
		bot.RuntimeEnv = nextRuntime
	}
	if req.AllowWorkerApprovals != nil {
		bot.AllowWorkerApprovals = *req.AllowWorkerApprovals
	}
	if req.ReplaceCLIOverrides || len(req.CLIHomeOverrides) > 0 {
		bot.CLIHomeOverrides = MergeCLIHomeOverrides(bot.CLIHomeOverrides, req.CLIHomeOverrides, req.ReplaceCLIOverrides)
	}
	if req.Paused != nil {
		bot.Paused = *req.Paused
	}
	if req.LookAroundEnabled != nil {
		bot.LookAroundEnabled = *req.LookAroundEnabled
	}
	if req.TidyUpEnabled != nil {
		bot.TidyUpEnabled = *req.TidyUpEnabled
	}
	if req.SkillLearningEnabled != nil {
		bot.SkillLearningEnabled = *req.SkillLearningEnabled
	}

	bot.UpdatedAt = m.nowFn().UTC()
	overridesJSON, err := marshalOverrides(bot.CLIHomeOverrides)
	if err != nil {
		return Bot{}, err
	}
	if err := home.WriteHome(bot.Folder, bot.homeConfig(), ""); err != nil {
		return Bot{}, err
	}
	_, err = m.db.ExecContext(ctx, `
		UPDATE bots
		SET name = ?, agent = ?, model = ?, effort = ?, permission_mode = ?,
		    env_id = ?, working_dir = ?, runtime_env = ?,
		    allow_worker_approvals = ?, cli_home_overrides_json = ?, paused = ?,
		    look_around_enabled = ?, tidy_up_enabled = ?, skill_learning_enabled = ?,
		    updated_at = ?
		WHERE id = ?`,
		bot.Name, bot.Agent, bot.Model, bot.Effort, bot.PermissionMode,
		bot.EnvID, bot.WorkingDir, bot.RuntimeEnv,
		boolToInt(bot.AllowWorkerApprovals), overridesJSON, boolToInt(bot.Paused),
		boolToInt(bot.LookAroundEnabled), boolToInt(bot.TidyUpEnabled),
		boolToInt(bot.SkillLearningEnabled), bot.UpdatedAt.Format(tsFormat), bot.ID,
	)
	if err != nil {
		return Bot{}, err
	}
	return bot, nil
}

func (m *Manager) SyncSkills(ctx context.Context, botID, platform string) (home.SkillSyncResult, error) {
	bot, unlock, err := m.lockOwnedBot(ctx, botID)
	if err != nil {
		return home.SkillSyncResult{}, err
	}
	defer unlock()
	sysDir, _ := home.InstallSystemSkills(bot.Folder)
	if dataRoot := filepath.Dir(m.botsRoot); dataRoot != "" && dataRoot != "." {
		if globalSys, gerr := home.InstallSystemSkills(dataRoot); gerr == nil && globalSys != "" {
			sysDir = globalSys
		}
	}
	extraDirs := m.resolveExtraSkillDirs(ctx)
	res, err := home.SyncOwnSkills(bot.Folder, home.SkillSyncOptions{
		Agent:           bot.Agent,
		Platform:        platform,
		SystemSkillsDir: sysDir,
		ExtraSkillDirs:  extraDirs,
	})
	if err != nil {
		return res, err
	}
	if distro, isWSL := ParseWSLDistro(bot.EnvID); isWSL && strings.TrimSpace(bot.WorkingDir) == "" {
		if m.isWSLDistroRunning(ctx, distro) {
			if hostDir := DefaultWSLBotWorkingHostDir(bot.EnvID, bot.ID, m.wslOpts); hostDir != "" {
				if info, serr := os.Stat(hostDir); serr == nil && info.IsDir() {
					_, _ = home.SyncTargetSkills(hostDir, res.PiSkillDirs)
				}
			}
		}
	}
	return res, nil
}

func (m *Manager) SyncAllSkills(ctx context.Context) {
	list, err := m.List(ctx)
	if err != nil {
		return
	}
	for _, bot := range list {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		_, _ = m.SyncSkills(ctx, bot.ID, "")
	}
}

// Delete verifies home ownership before deleting the SQLite record (cascading child
// tables) and optionally removing the local bot folder.
func (m *Manager) Delete(ctx context.Context, botID string, removeFiles bool) error {
	bot, unlock, err := m.lockOwnedBot(ctx, botID)
	if err != nil {
		return err
	}
	defer unlock()
	res, err := m.db.ExecContext(ctx, `DELETE FROM bots WHERE id = ?`, bot.ID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrBotNotFound
	}
	m.memory.ForgetBot(bot.ID)
	if removeFiles && bot.Folder != "" {
		if err := os.RemoveAll(bot.Folder); err != nil {
			return err
		}
	}
	return nil
}

func (b Bot) homeConfig() home.BotConfig {
	return home.BotConfig{
		ID:                   b.ID,
		Slug:                 b.Slug,
		Name:                 b.Name,
		Agent:                b.Agent,
		EnvID:                b.EnvID,
		WorkingDir:           b.WorkingDir,
		RuntimeEnv:           b.RuntimeEnv,
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		CLIHomeOverrides:     cloneStringMap(b.CLIHomeOverrides),
		TemplateID:           b.TemplateID,
	}
}

func (m *Manager) lockOwnedBot(ctx context.Context, idOrSlug string) (Bot, func(), error) {
	canonicalID, err := m.resolveBotID(ctx, idOrSlug)
	if err != nil {
		return Bot{}, nil, err
	}
	unlock := m.lockBot(canonicalID)
	bot, err := m.Get(ctx, canonicalID)
	if err != nil {
		unlock()
		return Bot{}, nil, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		unlock()
		return Bot{}, nil, err
	}
	return bot, unlock, nil
}

func (m *Manager) resolveBotID(ctx context.Context, idOrSlug string) (string, error) {
	var id string
	err := m.db.QueryRowContext(
		ctx,
		`SELECT id FROM bots WHERE id = ? OR slug = ? LIMIT 1`,
		idOrSlug, idOrSlug,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrBotNotFound
	}
	return id, err
}

func (m *Manager) lockBot(botID string) func() {
	m.mu.Lock()
	l, ok := m.locks[botID]
	if !ok {
		l = &sync.Mutex{}
		m.locks[botID] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBot(s rowScanner) (Bot, error) {
	var b Bot
	var allowInt, pausedInt, lookAroundInt, tidyUpInt, skillLearningInt int
	var overridesRaw, createdRaw, updatedRaw string
	err := s.Scan(
		&b.ID, &b.Slug, &b.Name, &b.Agent, &b.Model, &b.Effort,
		&b.PermissionMode, &b.Folder, &b.EnvID, &b.WorkingDir, &b.RuntimeEnv,
		&allowInt, &overridesRaw,
		&pausedInt, &lookAroundInt, &tidyUpInt, &skillLearningInt,
		&b.TemplateID, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return Bot{}, err
	}
	b.AllowWorkerApprovals = allowInt == 1
	b.Paused = pausedInt == 1
	b.LookAroundEnabled = lookAroundInt == 1
	b.TidyUpEnabled = tidyUpInt == 1
	b.SkillLearningEnabled = skillLearningInt == 1
	if strings.TrimSpace(overridesRaw) != "" && overridesRaw != "{}" {
		var m map[string]string
		if err := json.Unmarshal([]byte(overridesRaw), &m); err == nil && len(m) > 0 {
			b.CLIHomeOverrides = m
		}
	}
	b.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	b.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return b, nil
}

func isValidPermissionMode(mode string) bool {
	switch mode {
	case "ask", "accept-edits", "auto", "full-access", "own":
		return true
	default:
		return false
	}
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func MergeCLIHomeOverrides(prev, next map[string]string, replace bool) map[string]string {
	if !replace && len(next) == 0 {
		return cloneStringMap(prev)
	}
	merged := make(map[string]string, len(prev)+len(next))
	if !replace {
		for k, v := range prev {
			merged[k] = v
		}
	}
	for k, v := range next {
		clean := strings.TrimSpace(v)
		if clean == "" {
			delete(merged, k)
		} else {
			merged[k] = clean
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func marshalOverrides(in map[string]string) (string, error) {
	if len(in) == 0 {
		return "{}", nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func newBotID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "bot-" + hex.EncodeToString(b[:])
}

type AuditExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type AuditEvent struct {
	BotID         string
	SessionID     string
	InitiatorKind string
	Action        string
	RiskLevel     string
	Decision      string
	Detail        map[string]any
	CreatedAt     time.Time
}

func InsertAuditEvent(ctx context.Context, exec AuditExecer, ev AuditEvent) {
	if exec == nil {
		return
	}
	initiator := strings.TrimSpace(ev.InitiatorKind)
	if initiator == "" {
		initiator = "person"
	}
	raw, _ := json.Marshal(ev.Detail)
	var botArg any
	if strings.TrimSpace(ev.BotID) != "" {
		botArg = ev.BotID
	}
	_, _ = exec.ExecContext(ctx, `
		INSERT INTO bot_audit_events (
			bot_id, session_id, initiator_kind, action, risk_level, decision, detail_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		botArg, ev.SessionID, initiator, ev.Action, ev.RiskLevel, ev.Decision,
		string(raw), ev.CreatedAt.UTC().Format(tsFormat),
	)
}
