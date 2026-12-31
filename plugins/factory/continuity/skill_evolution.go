package continuity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

// Skill evolution limits, modes, and two-stage transactional states.
const (
	MaxAgentsMDChars   = 2_800
	EvolutionsFileName = "evolutions.json"

	ModeOff     = "off"
	ModePropose = "propose"
	ModeApply   = "apply"

	StateProposed    = "PROPOSED"
	StatePrepared    = "PREPARED"
	StateApplied     = "APPLIED"
	StateAborted     = "ABORTED"
	StateNeedsRepair = "NEEDS_REPAIR"
	StateRejected    = "REJECTED"
)

// Sentinel errors returned by the skill evolution manager.
var (
	ErrEvolutionDisabled     = errors.New("continuity: skill evolution is disabled")
	ErrHumanApprovalRequired = errors.New("continuity: L3 human approval is required before applying skill evolution")
	ErrBotL3Forbidden        = errors.New("continuity: bot caller forbidden from L3 skill evolution approval or apply")
	ErrAgentsMDTooLong       = errors.New("continuity: AGENTS.md exceeds 2800 character hard cap")
	ErrRevisionConflict      = errors.New("continuity: target file changed since evolution proposal was staged")
	ErrNeedsRepair           = errors.New("continuity: target file diverged during publication and needs repair")
	ErrInvalidTargetPath     = errors.New("continuity: invalid or unsafe evolution target path")
	ErrPendingOperation      = errors.New("continuity: unresolved PREPARED or NEEDS_REPAIR operation blocks mutation")
	ErrEvolutionNotFound     = errors.New("continuity: evolution record not found")
)

// EvolutionOptions configures non-destructive skill evolution journaling and apply safety.
type EvolutionOptions struct {
	Mode             string
	MaxAgentsMDChars int
	JournalPath      string
	PreWriteHook     func(opID string) error
}

// ProposeRequest stages a candidate skill or AGENTS.md update without mutating disk files.
type ProposeRequest struct {
	TargetPath   string   `json:"target_path"`
	AfterContent string   `json:"after_content"`
	Rationale    string   `json:"rationale,omitempty"`
	SourceRunIDs []string `json:"source_run_ids,omitempty"`
}

// EvolutionRecord is one durable, non-destructive entry persisted in evolutions.json.
type EvolutionRecord struct {
	ID                 string           `json:"id"`
	TargetPath         string           `json:"target_path"`
	Mode               string           `json:"mode"`
	State              string           `json:"state"`
	RiskLevel          model.RiskLevel  `json:"risk_level"`
	Rationale          string           `json:"rationale,omitempty"`
	SourceRunIDs       []string         `json:"source_run_ids,omitempty"`
	BeforeExisted      bool             `json:"before_existed"`
	BeforeSHA256       string           `json:"before_sha256"`
	BeforeContent      string           `json:"before_content"`
	AfterSHA256        string           `json:"after_sha256"`
	AfterContent       string           `json:"after_content"`
	ApprovedBy         string           `json:"approved_by,omitempty"`
	ApprovalCallerKind model.CallerKind `json:"approval_caller_kind,omitempty"`
	ApprovedAtMS       int64            `json:"approved_at_ms,omitempty"`
	ErrorDetail        string           `json:"error_detail,omitempty"`
	CreatedAtMS        int64            `json:"created_at_ms"`
	UpdatedAtMS        int64            `json:"updated_at_ms"`
}

// EvolutionJournal is the serialized evolutions.json manifest structure.
type EvolutionJournal struct {
	SchemaVersion int               `json:"schema_version"`
	Records       []EvolutionRecord `json:"records"`
}

// SkillEvolutionManager manages non-destructive evolutions.json and two-stage applies.
type SkillEvolutionManager struct {
	mu           sync.Mutex
	rootDir      string
	journalPath  string
	mode         string
	maxAgents    int
	preWriteHook func(opID string) error
}

// NewSkillEvolutionManager creates a manager defaulting to propose mode with L3 human gating.
func NewSkillEvolutionManager(rootDir string, opts EvolutionOptions) (*SkillEvolutionManager, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, fmt.Errorf("%w: root directory is required", ErrInvalidTargetPath)
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = ModePropose
	}
	if mode != ModeOff && mode != ModePropose && mode != ModeApply {
		return nil, fmt.Errorf("continuity: unsupported skill evolution mode %q", opts.Mode)
	}
	maxAgents := opts.MaxAgentsMDChars
	if maxAgents <= 0 {
		maxAgents = MaxAgentsMDChars
	}
	jPath := strings.TrimSpace(opts.JournalPath)
	if jPath == "" {
		jPath = filepath.Join(absRoot, EvolutionsFileName)
	}
	return &SkillEvolutionManager{
		rootDir:      absRoot,
		journalPath:  jPath,
		mode:         mode,
		maxAgents:    maxAgents,
		preWriteHook: opts.PreWriteHook,
	}, nil
}

// Mode returns the configured evolution mode (defaulting to ModePropose).
func (m *SkillEvolutionManager) Mode() string {
	return m.mode
}

// Journal reads the current non-destructive evolutions.json journal from disk.
func (m *SkillEvolutionManager) Journal() (EvolutionJournal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadJournalLocked()
}

// Propose validates caps and paths, snapshots baseline bytes, and appends a PROPOSED entry.
func (m *SkillEvolutionManager) Propose(req ProposeRequest) (EvolutionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mode == ModeOff {
		return EvolutionRecord{}, ErrEvolutionDisabled
	}
	relTarget, absTarget, err := m.resolveTargetPathLocked(req.TargetPath)
	if err != nil {
		return EvolutionRecord{}, err
	}
	if strings.TrimSpace(req.AfterContent) == "" {
		return EvolutionRecord{}, fmt.Errorf("%w: candidate content cannot be empty", ErrInvalidTargetPath)
	}
	if err := m.checkAgentsCapLocked(relTarget, req.AfterContent); err != nil {
		return EvolutionRecord{}, err
	}

	journal, err := m.loadJournalLocked()
	if err != nil {
		return EvolutionRecord{}, err
	}
	if hasUnresolvedOp(journal.Records, relTarget) {
		return EvolutionRecord{}, ErrPendingOperation
	}

	existed, beforeContent, beforeSHA, err := readTargetSnapshot(absTarget)
	if err != nil {
		return EvolutionRecord{}, err
	}
	nowMS := model.NowMS()
	rec := EvolutionRecord{
		ID:            model.NewUUIDv7(),
		TargetPath:    relTarget,
		Mode:          m.mode,
		State:         StateProposed,
		RiskLevel:     model.RiskL3,
		Rationale:     strings.TrimSpace(req.Rationale),
		SourceRunIDs:  append([]string(nil), req.SourceRunIDs...),
		BeforeExisted: existed,
		BeforeSHA256:  beforeSHA,
		BeforeContent: beforeContent,
		AfterSHA256:   sha256Hex([]byte(req.AfterContent)),
		AfterContent:  req.AfterContent,
		CreatedAtMS:   nowMS,
		UpdatedAtMS:   nowMS,
	}
	journal.Records = append(journal.Records, rec)
	if err := m.saveJournalLocked(journal); err != nil {
		return EvolutionRecord{}, err
	}
	return rec, nil
}

// Approve records verified human L3 approval for a proposed evolution and blocks bot callers.
func (m *SkillEvolutionManager) Approve(opID string, callerKind model.CallerKind, actor string) (EvolutionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := verifyHumanL3Caller(callerKind, actor); err != nil {
		return EvolutionRecord{}, err
	}
	journal, err := m.loadJournalLocked()
	if err != nil {
		return EvolutionRecord{}, err
	}
	idx := findRecordIndex(journal.Records, opID)
	if idx < 0 {
		return EvolutionRecord{}, ErrEvolutionNotFound
	}
	rec := journal.Records[idx]
	if rec.State != StateProposed {
		return EvolutionRecord{}, fmt.Errorf("continuity: cannot approve evolution in state %s", rec.State)
	}
	nowMS := model.NowMS()
	rec.ApprovedBy = strings.TrimSpace(actor)
	rec.ApprovalCallerKind = callerKind
	rec.ApprovedAtMS = nowMS
	rec.UpdatedAtMS = nowMS
	journal.Records[idx] = rec
	if err := m.saveJournalLocked(journal); err != nil {
		return EvolutionRecord{}, err
	}
	return rec, nil
}

// Apply executes two-stage PREPARED -> APPLIED/NEEDS_REPAIR publication with L3 human enforcement.
func (m *SkillEvolutionManager) Apply(opID string, callerKind model.CallerKind, actor string) (EvolutionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.mode == ModeOff {
		return EvolutionRecord{}, ErrEvolutionDisabled
	}
	if err := verifyHumanL3Caller(callerKind, actor); err != nil {
		return EvolutionRecord{}, err
	}
	journal, err := m.loadJournalLocked()
	if err != nil {
		return EvolutionRecord{}, err
	}
	idx := findRecordIndex(journal.Records, opID)
	if idx < 0 {
		return EvolutionRecord{}, ErrEvolutionNotFound
	}
	rec := journal.Records[idx]
	if rec.State != StateProposed {
		return EvolutionRecord{}, fmt.Errorf("continuity: cannot apply evolution in state %s", rec.State)
	}
	if hasUnresolvedOp(journal.Records, rec.TargetPath) {
		return EvolutionRecord{}, ErrPendingOperation
	}
	if m.mode == ModePropose && strings.TrimSpace(rec.ApprovedBy) == "" {
		return EvolutionRecord{}, ErrHumanApprovalRequired
	}
	if err := m.checkAgentsCapLocked(rec.TargetPath, rec.AfterContent); err != nil {
		return EvolutionRecord{}, err
	}
	_, absTarget, err := m.resolveTargetPathLocked(rec.TargetPath)
	if err != nil {
		return EvolutionRecord{}, err
	}
	existed, _, curSHA, err := readTargetSnapshot(absTarget)
	if err != nil {
		return EvolutionRecord{}, err
	}
	if existed != rec.BeforeExisted || curSHA != rec.BeforeSHA256 {
		return EvolutionRecord{}, ErrRevisionConflict
	}

	rec.State = StatePrepared
	rec.UpdatedAtMS = model.NowMS()
	journal.Records[idx] = rec
	if err := m.saveJournalLocked(journal); err != nil {
		return EvolutionRecord{}, err
	}

	if m.preWriteHook != nil {
		if hookErr := m.preWriteHook(rec.ID); hookErr != nil {
			return rec, hookErr
		}
	}

	if writeErr := writeFileAtomicSync(absTarget, []byte(rec.AfterContent)); writeErr != nil {
		reconciled, recErr := m.reconcilePreparedLocked(&journal, idx, absTarget, writeErr.Error())
		if recErr != nil {
			return reconciled, recErr
		}
		return reconciled, writeErr
	}

	rec.State = StateApplied
	rec.ErrorDetail = ""
	rec.UpdatedAtMS = model.NowMS()
	journal.Records[idx] = rec
	if err := m.saveJournalLocked(journal); err != nil {
		return EvolutionRecord{}, err
	}
	return rec, nil
}

// Recover reconciles an interrupted PREPARED operation into ABORTED, APPLIED, or NEEDS_REPAIR.
func (m *SkillEvolutionManager) Recover(opID string) (EvolutionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	journal, err := m.loadJournalLocked()
	if err != nil {
		return EvolutionRecord{}, err
	}
	idx := findRecordIndex(journal.Records, opID)
	if idx < 0 {
		return EvolutionRecord{}, ErrEvolutionNotFound
	}
	rec := journal.Records[idx]
	if rec.State != StatePrepared {
		return rec, nil
	}
	_, absTarget, err := m.resolveTargetPathLocked(rec.TargetPath)
	if err != nil {
		return EvolutionRecord{}, err
	}
	return m.reconcilePreparedLocked(&journal, idx, absTarget, "recovered after interruption")
}

// RecoverAll reconciles every unresolved PREPARED record in evolutions.json.
func (m *SkillEvolutionManager) RecoverAll() ([]EvolutionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	journal, err := m.loadJournalLocked()
	if err != nil {
		return nil, err
	}
	var updated []EvolutionRecord
	var firstErr error
	for i := range journal.Records {
		if journal.Records[i].State != StatePrepared {
			continue
		}
		_, absTarget, pathErr := m.resolveTargetPathLocked(journal.Records[i].TargetPath)
		if pathErr != nil {
			if firstErr == nil {
				firstErr = pathErr
			}
			continue
		}
		rec, recErr := m.reconcilePreparedLocked(&journal, i, absTarget, "recovered after interruption")
		updated = append(updated, rec)
		if recErr != nil && firstErr == nil {
			firstErr = recErr
		}
	}
	return updated, firstErr
}

func (m *SkillEvolutionManager) reconcilePreparedLocked(
	journal *EvolutionJournal,
	idx int,
	absTarget string,
	detail string,
) (EvolutionRecord, error) {
	rec := journal.Records[idx]
	existed, _, curSHA, err := readTargetSnapshot(absTarget)
	if err != nil {
		rec.State = StateNeedsRepair
		rec.ErrorDetail = err.Error()
		rec.UpdatedAtMS = model.NowMS()
		journal.Records[idx] = rec
		_ = m.saveJournalLocked(*journal)
		return rec, ErrNeedsRepair
	}
	switch {
	case existed && curSHA == rec.AfterSHA256:
		rec.State = StateApplied
		rec.ErrorDetail = ""
	case existed == rec.BeforeExisted && curSHA == rec.BeforeSHA256:
		rec.State = StateAborted
		rec.ErrorDetail = detail
	default:
		rec.State = StateNeedsRepair
		rec.ErrorDetail = "on-disk file matches neither before nor after snapshot"
		rec.UpdatedAtMS = model.NowMS()
		journal.Records[idx] = rec
		if saveErr := m.saveJournalLocked(*journal); saveErr != nil {
			return rec, saveErr
		}
		return rec, ErrNeedsRepair
	}
	rec.UpdatedAtMS = model.NowMS()
	journal.Records[idx] = rec
	if saveErr := m.saveJournalLocked(*journal); saveErr != nil {
		return rec, saveErr
	}
	return rec, nil
}

func (m *SkillEvolutionManager) checkAgentsCapLocked(relTarget, content string) error {
	if strings.EqualFold(filepath.Base(relTarget), "AGENTS.md") {
		if utf8.RuneCountInString(content) > m.maxAgents {
			return fmt.Errorf("%w: got %d chars, max %d", ErrAgentsMDTooLong, utf8.RuneCountInString(content), m.maxAgents)
		}
	}
	return nil
}

func (m *SkillEvolutionManager) resolveTargetPathLocked(raw string) (string, string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" || filepath.IsAbs(cleaned) {
		return "", "", ErrInvalidTargetPath
	}
	slash := filepath.ToSlash(filepath.Clean(cleaned))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") {
		return "", "", ErrInvalidTargetPath
	}
	absTarget := filepath.Join(m.rootDir, filepath.FromSlash(slash))
	if !isWithinRoot(m.rootDir, absTarget) {
		return "", "", ErrInvalidTargetPath
	}
	cur := m.rootDir
	for _, seg := range strings.Split(slash, "/") {
		cur = filepath.Join(cur, seg)
		if info, err := os.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", "", fmt.Errorf("%w: symlink not allowed", ErrInvalidTargetPath)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	return slash, absTarget, nil
}

func (m *SkillEvolutionManager) loadJournalLocked() (EvolutionJournal, error) {
	raw, err := os.ReadFile(m.journalPath)
	if errors.Is(err, os.ErrNotExist) {
		return EvolutionJournal{SchemaVersion: 1}, nil
	}
	if err != nil {
		return EvolutionJournal{}, err
	}
	var j EvolutionJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return EvolutionJournal{}, fmt.Errorf("parse %s: %w", EvolutionsFileName, err)
	}
	if j.SchemaVersion == 0 {
		j.SchemaVersion = 1
	}
	return j, nil
}

func (m *SkillEvolutionManager) saveJournalLocked(j EvolutionJournal) error {
	if j.SchemaVersion == 0 {
		j.SchemaVersion = 1
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomicSync(m.journalPath, raw)
}

func verifyHumanL3Caller(callerKind model.CallerKind, actor string) error {
	if callerKind == model.CallerBot {
		return ErrBotL3Forbidden
	}
	if callerKind != model.CallerHumanDesktop && callerKind != model.CallerHumanChannel {
		return ErrBotL3Forbidden
	}
	if strings.TrimSpace(actor) == "" {
		return ErrHumanApprovalRequired
	}
	return nil
}

func hasUnresolvedOp(records []EvolutionRecord, targetPath string) bool {
	for _, r := range records {
		if r.TargetPath == targetPath && (r.State == StatePrepared || r.State == StateNeedsRepair) {
			return true
		}
	}
	return false
}

func findRecordIndex(records []EvolutionRecord, id string) int {
	for i := range records {
		if records[i].ID == id {
			return i
		}
	}
	return -1
}

func readTargetSnapshot(absPath string) (existed bool, content string, sum string, err error) {
	info, statErr := os.Lstat(absPath)
	if errors.Is(statErr, os.ErrNotExist) {
		return false, "", sha256Hex(nil), nil
	}
	if statErr != nil {
		return false, "", "", statErr
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, "", "", fmt.Errorf("%w: non-regular target file", ErrInvalidTargetPath)
	}
	raw, readErr := os.ReadFile(absPath)
	if readErr != nil {
		return false, "", "", readErr
	}
	return true, string(raw), sha256Hex(raw), nil
}

func writeFileAtomicSync(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".evo-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
