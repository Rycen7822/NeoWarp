package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/groups"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/importexport"
	"github.com/Rycen7822/NeoWarp/core/bots/items"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type ItemAddRequest struct {
	BotID       string            `json:"bot_id"`
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	DoneMeans   string            `json:"done_means,omitempty"`
	Status      string            `json:"status,omitempty"`
	Urgency     items.Urgency     `json:"urgency,omitempty"`
	Links       []items.LinkInput `json:"links,omitempty"`
	Actor       items.Actor       `json:"actor,omitempty"`
	QueueMail   bool              `json:"queue_mail,omitempty"`
}

type ItemListRequest struct {
	BotID         string             `json:"bot_id,omitempty"`
	Statuses      []items.ItemStatus `json:"statuses,omitempty"`
	IncludeClosed bool               `json:"include_closed,omitempty"`
	LinkRef       string             `json:"link_ref,omitempty"`
	Limit         int                `json:"limit,omitempty"`
}

type ItemShowResult struct {
	Item   items.Item        `json:"item"`
	Events []items.ItemEvent `json:"events"`
	Links  []items.ItemLink  `json:"links"`
}

type ItemSetRequest struct {
	ItemUID         string              `json:"item_uid"`
	ExpectedVersion int64               `json:"expected_version,omitempty"`
	Title           *string             `json:"title,omitempty"`
	Description     *string             `json:"description,omitempty"`
	DoneMeans       *string             `json:"done_means,omitempty"`
	Status          *string             `json:"status,omitempty"`
	Urgency         *items.Urgency      `json:"urgency,omitempty"`
	Comment         string              `json:"comment,omitempty"`
	Asks            []items.AskQuestion `json:"asks,omitempty"`
	Note            string              `json:"note,omitempty"`
	WaitWhy         string              `json:"wait_why,omitempty"`
	Reason          string              `json:"reason,omitempty"`
	Force           bool                `json:"force,omitempty"`
	ClearSnooze     bool                `json:"clear_snooze,omitempty"`
	Actor           items.Actor         `json:"actor,omitempty"`
	QueueMail       bool                `json:"queue_mail,omitempty"`
}

type ItemDoneRequest struct {
	ItemUID         string      `json:"item_uid"`
	ExpectedVersion int64       `json:"expected_version,omitempty"`
	Note            string      `json:"note,omitempty"`
	Reason          string      `json:"reason,omitempty"`
	Force           bool        `json:"force,omitempty"`
	Actor           items.Actor `json:"actor,omitempty"`
}

type ItemCancelRequest struct {
	ItemUID         string      `json:"item_uid"`
	ExpectedVersion int64       `json:"expected_version,omitempty"`
	Reason          string      `json:"reason"`
	Force           bool        `json:"force,omitempty"`
	Actor           items.Actor `json:"actor,omitempty"`
}

type ItemLinkRequest struct {
	ItemUID string            `json:"item_uid"`
	Links   []items.LinkInput `json:"links"`
	Actor   items.Actor       `json:"actor,omitempty"`
}

type OrchRunCreateRequest struct {
	BotID                string `json:"bot_id"`
	Objective            string `json:"objective"`
	CoordinatorSessionID string `json:"coordinator_session_id,omitempty"`
	CallerFingerprint    string `json:"caller_fingerprint,omitempty"`
	RequestID            string `json:"request_id,omitempty"`
}

type OrchWorkerStartRequest struct {
	RunID             string         `json:"run_id,omitempty"`
	BotID             string         `json:"bot_id"`
	ItemUID           string         `json:"item_uid,omitempty"`
	ChatSessionID     string         `json:"chat_session_id,omitempty"`
	Agent             string         `json:"agent"`
	Spec              string         `json:"spec"`
	WorktreeID        string         `json:"worktree_id,omitempty"`
	CreateWorktree    bool           `json:"create_worktree,omitempty"`
	BaseBranch        string         `json:"base_branch,omitempty"`
	Branch            string         `json:"branch,omitempty"`
	KeepOpen          bool           `json:"keep_open,omitempty"`
	StartOptions      map[string]any `json:"start_options,omitempty"`
	CallerFingerprint string         `json:"caller_fingerprint,omitempty"`
	RequestID         string         `json:"request_id,omitempty"`
}

type OrchWorkerReadRequest struct {
	DispatchID string `json:"dispatch_id"`
	Source     string `json:"source,omitempty"`
	Cursor     int    `json:"cursor,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type OrchWorkerListRequest struct {
	BotID  string                `json:"bot_id,omitempty"`
	RunID  string                `json:"run_id,omitempty"`
	States []control.WorkerState `json:"states,omitempty"`
}

type OrchWorkerActionRequest struct {
	DispatchID        string `json:"dispatch_id"`
	CallerFingerprint string `json:"caller_fingerprint,omitempty"`
	RequestID         string `json:"request_id,omitempty"`
}

type OrchWorkerDoneRequest struct {
	DispatchID        string              `json:"dispatch_id"`
	FromHandle        string              `json:"from_handle,omitempty"`
	Outcome           string              `json:"outcome"`
	Subject           string              `json:"subject,omitempty"`
	Body              string              `json:"body"`
	FilesModified     []string            `json:"files_modified,omitempty"`
	ReportPath        string              `json:"report_path,omitempty"`
	ArchiveKind       control.ArchiveKind `json:"archive_kind,omitempty"`
	ArchiveContent    string              `json:"archive_content,omitempty"`
	CallerFingerprint string              `json:"caller_fingerprint,omitempty"`
	RequestID         string              `json:"request_id,omitempty"`
}

type OrchSendRequest struct {
	RunID             string               `json:"run_id"`
	FromHandle        string               `json:"from_handle,omitempty"`
	ToHandle          string               `json:"to_handle"`
	Subject           string               `json:"subject"`
	Body              string               `json:"body,omitempty"`
	Type              string               `json:"type,omitempty"`
	Priority          string               `json:"priority,omitempty"`
	ThreadID          string               `json:"thread_id,omitempty"`
	Payload           map[string]any       `json:"payload,omitempty"`
	Delivery          control.DeliveryMode `json:"delivery,omitempty"`
	CallerFingerprint string               `json:"caller_fingerprint,omitempty"`
	RequestID         string               `json:"request_id,omitempty"`
}

type OrchCheckRequest struct {
	RunID             string   `json:"run_id,omitempty"`
	MailboxHandle     string   `json:"mailbox_handle,omitempty"`
	Peek              bool     `json:"peek,omitempty"`
	All               bool     `json:"all,omitempty"`
	Types             []string `json:"types,omitempty"`
	Wait              bool     `json:"wait,omitempty"`
	TimeoutMs         int64    `json:"timeout_ms,omitempty"`
	KeepaliveMs       int64    `json:"keepalive_ms,omitempty"`
	Limit             int      `json:"limit,omitempty"`
	CallerFingerprint string   `json:"caller_fingerprint,omitempty"`
	RequestID         string   `json:"request_id,omitempty"`
}

type OrchReplyRequest struct {
	MessageID         string `json:"message_id"`
	FromHandle        string `json:"from_handle,omitempty"`
	Body              string `json:"body"`
	CallerFingerprint string `json:"caller_fingerprint,omitempty"`
	RequestID         string `json:"request_id,omitempty"`
}

type OrchInboxRequest struct {
	RunID         string `json:"run_id,omitempty"`
	MailboxHandle string `json:"mailbox_handle,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

type OrchGateCreateRequest struct {
	RunID             string   `json:"run_id"`
	TaskID            string   `json:"task_id,omitempty"`
	FromHandle        string   `json:"from_handle,omitempty"`
	ToHandle          string   `json:"to_handle,omitempty"`
	Question          string   `json:"question"`
	Options           []string `json:"options,omitempty"`
	CallerFingerprint string   `json:"caller_fingerprint,omitempty"`
	RequestID         string   `json:"request_id,omitempty"`
}

type OrchGateResolveRequest struct {
	GateID            string `json:"gate_id"`
	Resolution        string `json:"resolution"`
	ResolvedBy        string `json:"resolved_by,omitempty"`
	CallerFingerprint string `json:"caller_fingerprint,omitempty"`
	RequestID         string `json:"request_id,omitempty"`
}

type OrchGateListRequest struct {
	RunID  string `json:"run_id,omitempty"`
	TaskID string `json:"task_id,omitempty"`
	Status string `json:"status,omitempty"`
}

type WorkerApprovalRequest struct {
	BotID             string               `json:"bot_id"`
	SessionID         string               `json:"session_id,omitempty"`
	Initiator         policy.InitiatorKind `json:"initiator,omitempty"`
	ApprovalID        string               `json:"approval_id"`
	DispatchID        string               `json:"dispatch_id"`
	Action            policy.ActionKind    `json:"action"`
	IsHumanQuestion   bool                 `json:"is_human_question,omitempty"`
	Scope             policy.ApprovalScope `json:"scope,omitempty"`
	Reason            string               `json:"reason,omitempty"`
	CallerFingerprint string               `json:"caller_fingerprint,omitempty"`
	RequestID         string               `json:"request_id,omitempty"`
}

type GroupCreateRequest struct {
	Slug         string           `json:"slug,omitempty"`
	Name         string           `json:"name"`
	MemberBotIDs []string         `json:"member_bot_ids"`
	Topic        string           `json:"topic,omitempty"`
	ReplyMode    groups.ReplyMode `json:"reply_mode,omitempty"`
}

type GroupSendRequest struct {
	GroupID           string `json:"group_id"`
	ThreadID          string `json:"thread_id,omitempty"`
	OperationID       string `json:"operation_id,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	ExpectedRevision  int64  `json:"expected_revision,omitempty"`
	SenderKind        string `json:"sender_kind,omitempty"`
	SenderID          string `json:"sender_id,omitempty"`
	Body              string `json:"body"`
	FollowUpCutIn     bool   `json:"follow_up_cut_in,omitempty"`
	SourceOperationID string `json:"source_operation_id,omitempty"`
	RootMessageID     string `json:"root_message_id,omitempty"`
	RootSequence      int64  `json:"root_sequence,omitempty"`
}

type GroupStopRequest struct {
	GroupID string `json:"group_id"`
	BotID   string `json:"bot_id,omitempty"`
}

func (s *Service) CreateBot(ctx context.Context, params rpcv1.BotCreateParams) (bots.Bot, error) {
	skills, err := home.NormalizeSelectedSkills(params.SelectedSkills)
	if err != nil {
		return bots.Bot{}, err
	}
	if err := validateAGUIOverrides(params.Agent, params.CLIHomeOverrides); err != nil {
		return bots.Bot{}, err
	}
	if strings.TrimSpace(params.AGUIAuthToken) != "" {
		if err := ValidateAGUIEndpoint(params.CLIHomeOverrides[AGUIEndpointOverrideKey]); err != nil {
			return bots.Bot{}, err
		}
	}
	bot, err := s.manager.Create(ctx, bots.CreateRequest{
		Slug:                 params.Slug,
		Name:                 params.Name,
		Agent:                params.Agent,
		Model:                params.Model,
		Effort:               params.Effort,
		PermissionMode:       params.PermissionMode,
		EnvID:                params.EnvID,
		WorkingDir:           params.WorkingDir,
		RuntimeEnv:           params.RuntimeEnv,
		AllowWorkerApprovals: params.AllowWorkerApprovals,
		LookAroundEnabled:    params.LookAroundEnabled,
		TidyUpEnabled:        params.TidyUpEnabled,
		SkillLearningEnabled: params.SkillLearningEnabled,
		CLIHomeOverrides:     params.CLIHomeOverrides,
		TemplateID:           params.TemplateID,
		Soul:                 params.Soul,
	})
	if err != nil {
		return bots.Bot{}, err
	}
	if tok := strings.TrimSpace(params.AGUIAuthToken); tok != "" {
		if err := s.saveAGUICredential(
			bot.Folder,
			bot.CLIHomeOverrides[AGUIEndpointOverrideKey],
			effectiveAGUIAuthHeader(bot.CLIHomeOverrides),
			tok,
		); err != nil {
			_ = s.manager.Delete(ctx, bot.ID, true)
			return bots.Bot{}, err
		}
	}
	if len(skills) > 0 {
		if err := home.InstallStarterSkills(bot.Folder, skills); err != nil {
			s.deleteAGUICredential(bot.Folder)
			_ = s.manager.Delete(ctx, bot.ID, true)
			return bots.Bot{}, err
		}
		if _, err := s.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
			s.deleteAGUICredential(bot.Folder)
			_ = s.manager.Delete(ctx, bot.ID, true)
			return bots.Bot{}, err
		}
	} else {
		_, _ = s.manager.SyncSkills(ctx, bot.ID, "")
	}
	return bot, nil
}

func (s *Service) SyncAllSkills(ctx context.Context) {
	if s == nil || s.manager == nil {
		return
	}
	s.manager.SyncAllSkills(ctx)
}

func (s *Service) ListBots(ctx context.Context) ([]bots.Bot, error) {
	list, err := s.manager.List(ctx)
	if err != nil {
		return nil, err
	}
	return nonNilSlice(list), nil
}

func (s *Service) GetBot(ctx context.Context, botID string) (bots.Bot, error) {
	if strings.TrimSpace(botID) == "" {
		return bots.Bot{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	return s.manager.Get(ctx, botID)
}

func (s *Service) UpdateBot(ctx context.Context, params rpcv1.BotUpdateParams) (bots.Bot, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return bots.Bot{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	prev, err := s.manager.Get(ctx, params.BotID)
	if err != nil {
		return bots.Bot{}, err
	}
	nextAgent := prev.Agent
	if params.Agent != nil {
		nextAgent = strings.TrimSpace(*params.Agent)
	}
	mergedOverrides := bots.MergeCLIHomeOverrides(prev.CLIHomeOverrides, params.CLIHomeOverrides, params.ReplaceCLIOverrides)
	if err := validateAGUIOverrides(nextAgent, mergedOverrides); err != nil {
		return bots.Bot{}, err
	}
	prevEndpoint := strings.TrimSpace(prev.CLIHomeOverrides[AGUIEndpointOverrideKey])
	nextEndpoint := strings.TrimSpace(mergedOverrides[AGUIEndpointOverrideKey])
	newToken := strings.TrimSpace(params.AGUIAuthToken)
	if newToken != "" {
		if err := ValidateAGUIEndpoint(nextEndpoint); err != nil {
			return bots.Bot{}, err
		}
	}
	updated, err := s.manager.Update(ctx, params.BotID, bots.UpdateRequest{
		Name:                 params.Name,
		Agent:                params.Agent,
		Model:                params.Model,
		Effort:               params.Effort,
		PermissionMode:       params.PermissionMode,
		EnvID:                params.EnvID,
		WorkingDir:           params.WorkingDir,
		RuntimeEnv:           params.RuntimeEnv,
		AllowWorkerApprovals: params.AllowWorkerApprovals,
		CLIHomeOverrides:     params.CLIHomeOverrides,
		ReplaceCLIOverrides:  params.ReplaceCLIOverrides,
		Paused:               params.Paused,
		LookAroundEnabled:    params.LookAroundEnabled,
		TidyUpEnabled:        params.TidyUpEnabled,
		SkillLearningEnabled: params.SkillLearningEnabled,
	})
	if err != nil {
		return bots.Bot{}, err
	}
	nextEndpoint = strings.TrimSpace(updated.CLIHomeOverrides[AGUIEndpointOverrideKey])
	switch {
	case params.ClearAGUIAuthToken:
		s.deleteAGUICredential(updated.Folder)
	case newToken != "":
		if err := s.saveAGUICredential(updated.Folder, nextEndpoint, effectiveAGUIAuthHeader(updated.CLIHomeOverrides), newToken); err != nil {
			return bots.Bot{}, err
		}
	case prevEndpoint != nextEndpoint:
		s.deleteAGUICredential(updated.Folder)
	case effectiveAGUIAuthHeader(prev.CLIHomeOverrides) != effectiveAGUIAuthHeader(updated.CLIHomeOverrides):
		if _, _, curTok := s.ResolveAGUICredentials(prev); curTok != "" && nextEndpoint != "" {
			if err := s.saveAGUICredential(updated.Folder, nextEndpoint, effectiveAGUIAuthHeader(updated.CLIHomeOverrides), curTok); err != nil {
				return bots.Bot{}, err
			}
		}
	}
	if updated.Agent != prev.Agent || updated.PermissionMode != prev.PermissionMode {
		s.syncIdleEmptyBotSessions(ctx, updated)
	}
	if updated.EnvID != prev.EnvID || updated.WorkingDir != prev.WorkingDir || updated.RuntimeEnv != prev.RuntimeEnv {
		s.syncBotSessionsWorkEnv(ctx, updated, updated.EnvID != prev.EnvID)
	}
	return updated, nil
}

func (s *Service) DeleteBot(ctx context.Context, botID string, removeFiles bool) (string, error) {
	if strings.TrimSpace(botID) == "" {
		return "", fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, botID)
	if err != nil {
		return "", err
	}
	s.relay.Revoke(bot.ID)
	s.relay.RevokeHostMCP(bot.ID)
	if s.credStore != nil && strings.TrimSpace(bot.Folder) != "" {
		_ = s.credStore.ForgetBot(bot.Folder)
	}
	s.relayMu.Lock()
	delete(s.relayOwners, bot.ID)
	s.relayMu.Unlock()
	s.removeBotSchedules(ctx, bot.ID)
	sessions, _ := s.ListSessions(ctx, rpcv1.BotSessionListParams{BotID: bot.ID})
	if err := s.manager.Delete(ctx, bot.ID, removeFiles); err != nil {
		return "", err
	}
	s.closeChatSessionRows(ctx, sessions)
	return bot.ID, nil
}

func (s *Service) ListSkills(ctx context.Context, botID string) (rpcv1.BotSkillsListResult, error) {
	if strings.TrimSpace(botID) == "" {
		return rpcv1.BotSkillsListResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(botID))
	if err != nil {
		return rpcv1.BotSkillsListResult{}, err
	}
	ownDirs, err := home.BotOwnSkillFolders(bot.Folder)
	if err != nil {
		return rpcv1.BotSkillsListResult{}, err
	}
	seen := make(map[string]bool, len(ownDirs)+2)
	own := make([]rpcv1.BotSkillRecord, 0, len(ownDirs)+1)
	for _, dir := range ownDirs {
		name := filepath.Base(dir)
		seen[name] = true
		own = append(own, rpcv1.BotSkillRecord{
			Name:        name,
			Description: readSkillDescription(filepath.Join(dir, "SKILL.md")),
			Source:      "own",
			Enabled:     true,
		})
	}
	extraDirs := home.ExtraSkillFolders(s.manager.ExtraSkillDirs(ctx))
	sysDirs, _ := home.SystemSkillFolders(s.dataDir)
	if len(sysDirs) == 0 {
		sysDirs, _ = home.SystemSkillFolders(bot.Folder)
	}
	linked := make([]rpcv1.BotSkillRecord, 0, len(extraDirs)+len(sysDirs))
	for _, dir := range extraDirs {
		name := filepath.Base(dir)
		if seen[name] {
			continue
		}
		seen[name] = true
		linked = append(linked, rpcv1.BotSkillRecord{
			Name:        name,
			Description: readSkillDescription(filepath.Join(dir, "SKILL.md")),
			Source:      "plugin",
			Enabled:     true,
		})
	}
	for _, dir := range sysDirs {
		name := filepath.Base(dir)
		if seen[name] {
			continue
		}
		seen[name] = true
		linked = append(linked, rpcv1.BotSkillRecord{
			Name:        name,
			Description: readSkillDescription(filepath.Join(dir, "SKILL.md")),
			Source:      "system",
			Enabled:     true,
		})
	}
	slices.SortFunc(linked, func(a, b rpcv1.BotSkillRecord) int {
		return strings.Compare(a.Name, b.Name)
	})
	return rpcv1.BotSkillsListResult{
		Own:    own,
		Linked: linked,
	}, nil
}

func (s *Service) ListMemory(ctx context.Context, botID string) (rpcv1.BotMemoryListResult, error) {
	if strings.TrimSpace(botID) == "" {
		return rpcv1.BotMemoryListResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(botID))
	if err != nil {
		return rpcv1.BotMemoryListResult{}, err
	}
	memText := ""
	if raw, rerr := os.ReadFile(filepath.Join(bot.Folder, "MEMORY.md")); rerr == nil {
		memText = string(raw)
	}
	topics := 0
	if entries, rerr := os.ReadDir(filepath.Join(bot.Folder, "memory")); rerr == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".md") {
				topics++
			}
		}
	}
	histRows, err := s.manager.Memory().ListHistory(ctx, bot.ID)
	if err != nil {
		return rpcv1.BotMemoryListResult{}, err
	}
	hist := make([]rpcv1.BotMemoryHistoryRecord, 0, len(histRows))
	for _, h := range histRows {
		hist = append(hist, rpcv1.BotMemoryHistoryRecord{
			ID:         h.ID,
			Version:    h.Version,
			AuthorKind: h.AuthorKind,
			Summary:    summarizeMemoryChange(h.Change),
			CreatedAt:  h.CreatedAt.UTC().Format(time.RFC3339),
			Undoable:   h.Undoable && h.UndoneByID == "",
		})
	}
	return rpcv1.BotMemoryListResult{
		MemoryText:  memText,
		TopicsCount: topics,
		History:     hist,
	}, nil
}

func (s *Service) UndoMemory(ctx context.Context, params rpcv1.BotMemoryUndoParams) (rpcv1.BotMemoryUndoResult, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.HistoryID) == "" {
		return rpcv1.BotMemoryUndoResult{}, fmt.Errorf("%w: bot_id and history_id are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotMemoryUndoResult{}, err
	}
	undone, err := s.manager.Memory().Undo(ctx, bot.ID, bot.Folder, strings.TrimSpace(params.HistoryID))
	if err != nil {
		return rpcv1.BotMemoryUndoResult{}, err
	}
	return rpcv1.BotMemoryUndoResult{Undone: undone}, nil
}

func readSkillDescription(skillMDPath string) string {
	raw, err := os.ReadFile(skillMDPath)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inFront := false
	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if i == 0 && line == "---" {
			inFront = true
			continue
		}
		if inFront {
			if line == "---" {
				inFront = false
				continue
			}
			if val, ok := strings.CutPrefix(line, "description:"); ok {
				return strings.Trim(strings.TrimSpace(val), `"'`)
			}
			continue
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			return sanitizeBotSessionTitle(line)
		}
	}
	return ""
}

func summarizeMemoryChange(ch home.MemoryChange) string {
	added := len(ch.Added)
	removed := len(ch.Removed)
	switch {
	case added > 0 && removed > 0:
		return fmt.Sprintf("+%d / -%d facts", added, removed)
	case added > 0:
		return fmt.Sprintf("+%d facts", added)
	case removed > 0:
		return fmt.Sprintf("-%d facts", removed)
	default:
		return "memory updated"
	}
}

func toItemListFilterForBot(botID string) items.ListFilter {
	return items.ListFilter{BotID: botID, Limit: 50}
}

func (s *Service) AddItem(ctx context.Context, req ItemAddRequest) (items.Item, error) {
	return s.items.Add(ctx, items.AddRequest(req))
}

func (s *Service) ListItems(ctx context.Context, req ItemListRequest) ([]items.Item, error) {
	list, err := s.items.List(ctx, items.ListFilter(req))
	if err != nil {
		return nil, err
	}
	return nonNilSlice(list), nil
}

func (s *Service) ShowItem(ctx context.Context, itemUID string) (ItemShowResult, error) {
	if strings.TrimSpace(itemUID) == "" {
		return ItemShowResult{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	item, err := s.items.Get(ctx, itemUID)
	if err != nil {
		return ItemShowResult{}, err
	}
	events, err := s.items.ListEvents(ctx, item.UID, 0, 100)
	if err != nil {
		return ItemShowResult{}, err
	}
	links, err := s.items.ListLinks(ctx, item.UID)
	if err != nil {
		return ItemShowResult{}, err
	}
	return ItemShowResult{Item: item, Events: events, Links: links}, nil
}

func (s *Service) SetItem(ctx context.Context, req ItemSetRequest) (items.Item, error) {
	if strings.TrimSpace(req.ItemUID) == "" {
		return items.Item{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	return s.items.Set(ctx, items.SetRequest(req))
}

func (s *Service) SnoozeItem(ctx context.Context, params rpcv1.BotItemSnoozeParams) (items.Item, error) {
	if strings.TrimSpace(params.ItemUID) == "" {
		return items.Item{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	untilRaw := strings.TrimSpace(params.SnoozedUntil)
	if untilRaw == "" {
		return items.Item{}, fmt.Errorf("%w: snoozed_until is required", ErrInvalidArgument)
	}
	until, err := time.Parse(time.RFC3339Nano, untilRaw)
	if err != nil {
		return items.Item{}, fmt.Errorf("%w: snoozed_until must be an RFC3339 timestamp", ErrInvalidArgument)
	}
	return s.items.Snooze(ctx, params.ItemUID, until.UTC(), params.ExpectedVersion, toItemsActor(params.Actor))
}

func (s *Service) CommentItem(ctx context.Context, params rpcv1.BotItemCommentParams) (items.ItemEvent, error) {
	if strings.TrimSpace(params.ItemUID) == "" {
		return items.ItemEvent{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	return s.items.Comment(ctx, items.CommentRequest{
		ItemUID:   params.ItemUID,
		Text:      params.Text,
		Why:       params.Why,
		Files:     params.Files,
		Actor:     toItemsActor(params.Actor),
		QueueMail: params.QueueMail,
	})
}

func (s *Service) DoneItem(ctx context.Context, req ItemDoneRequest) (items.Item, error) {
	if strings.TrimSpace(req.ItemUID) == "" {
		return items.Item{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	return s.items.Done(ctx, req.ItemUID, req.ExpectedVersion, req.Note, req.Reason, req.Force, req.Actor)
}

func (s *Service) CancelItem(ctx context.Context, req ItemCancelRequest) (items.Item, error) {
	if strings.TrimSpace(req.ItemUID) == "" {
		return items.Item{}, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	return s.items.Cancel(ctx, req.ItemUID, req.ExpectedVersion, req.Reason, req.Force, req.Actor)
}

func (s *Service) LinkItem(ctx context.Context, req ItemLinkRequest) ([]items.ItemLink, error) {
	if strings.TrimSpace(req.ItemUID) == "" {
		return nil, fmt.Errorf("%w: item_uid is required", ErrInvalidArgument)
	}
	return s.items.Link(ctx, req.ItemUID, req.Links, req.Actor)
}

func (s *Service) RunCreate(ctx context.Context, req OrchRunCreateRequest) (control.Run, error) {
	return s.orch.RunCreate(ctx, req.BotID, req.Objective, req.CoordinatorSessionID, req.CallerFingerprint, req.RequestID)
}

func (s *Service) WorkerStart(ctx context.Context, req OrchWorkerStartRequest) (control.WorkerDispatch, error) {
	w, err := s.orch.WorkerStart(ctx, control.WorkerStartRequest(req))
	if err == nil && isActiveWorkerState(w.State) {
		s.trackOwnedWorker(w.DispatchID)
	}
	return w, err
}

func (s *Service) WorkerShow(ctx context.Context, dispatchID string) (control.WorkerDispatch, error) {
	if strings.TrimSpace(dispatchID) == "" {
		return control.WorkerDispatch{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	return s.orch.WorkerShow(ctx, dispatchID)
}

func (s *Service) WorkerRead(ctx context.Context, req OrchWorkerReadRequest) (control.WorkerReadResult, error) {
	if strings.TrimSpace(req.DispatchID) == "" {
		return control.WorkerReadResult{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	return s.orch.WorkerRead(ctx, control.WorkerReadRequest(req))
}

func (s *Service) WorkerList(ctx context.Context, req OrchWorkerListRequest) ([]control.WorkerDispatch, error) {
	return s.orch.WorkerList(ctx, control.WorkerListFilter(req))
}

func (s *Service) WorkerStop(ctx context.Context, req OrchWorkerActionRequest) (control.WorkerDispatch, error) {
	if strings.TrimSpace(req.DispatchID) == "" {
		return control.WorkerDispatch{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	w, err := s.orch.WorkerStop(ctx, req.DispatchID, req.CallerFingerprint, req.RequestID)
	if err == nil && !isActiveWorkerState(w.State) {
		s.untrackOwnedWorker(w.DispatchID)
	}
	return w, err
}

func (s *Service) WorkerAbandon(ctx context.Context, req OrchWorkerActionRequest) (control.WorkerDispatch, error) {
	if strings.TrimSpace(req.DispatchID) == "" {
		return control.WorkerDispatch{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	w, err := s.orch.WorkerAbandon(ctx, req.DispatchID, req.CallerFingerprint, req.RequestID)
	if err == nil && !isActiveWorkerState(w.State) {
		s.untrackOwnedWorker(w.DispatchID)
	}
	return w, err
}

func (s *Service) WorkerRelease(ctx context.Context, req OrchWorkerActionRequest) (control.ReleaseResult, error) {
	if strings.TrimSpace(req.DispatchID) == "" {
		return control.ReleaseResult{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	res, err := s.orch.WorkerRelease(ctx, req.DispatchID, req.CallerFingerprint, req.RequestID)
	if err == nil {
		s.untrackOwnedWorker(req.DispatchID)
	}
	return res, err
}

func (s *Service) WorkerKeepOpen(ctx context.Context, req OrchWorkerActionRequest) (control.WorkerDispatch, error) {
	if strings.TrimSpace(req.DispatchID) == "" {
		return control.WorkerDispatch{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	return s.orch.WorkerKeepOpen(ctx, req.DispatchID, req.CallerFingerprint, req.RequestID)
}

func (s *Service) WorkerDone(ctx context.Context, req OrchWorkerDoneRequest) (control.WorkerSettlement, error) {
	res, err := s.orch.SettleWorkerDone(ctx, control.WorkerDoneRequest(req))
	if err == nil && !isActiveWorkerState(res.Dispatch.State) {
		s.untrackOwnedWorker(res.Dispatch.DispatchID)
	}
	return res, err
}

func (s *Service) OrchSend(ctx context.Context, req OrchSendRequest) (control.Message, error) {
	return s.orch.Send(ctx, control.SendRequest(req))
}

func (s *Service) OrchCheck(
	ctx context.Context,
	req OrchCheckRequest,
	onKeepalive func(control.KeepaliveEvent),
) (control.CheckResult, error) {
	if req.Wait {
		if !s.AcquireWaitSlot() {
			return control.CheckResult{}, ErrWaitPoolExhausted
		}
		defer s.ReleaseWaitSlot()
	}
	checkCtx := ctx
	if !req.Wait {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	} else if req.TimeoutMs > 0 {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutMs)*time.Millisecond+5*time.Second)
		defer cancel()
	}
	return s.orch.Check(checkCtx, control.CheckRequest{
		RunID:             req.RunID,
		MailboxHandle:     req.MailboxHandle,
		Peek:              req.Peek,
		All:               req.All,
		Types:             req.Types,
		Wait:              req.Wait,
		Timeout:           time.Duration(req.TimeoutMs) * time.Millisecond,
		KeepaliveInterval: time.Duration(req.KeepaliveMs) * time.Millisecond,
		OnKeepalive:       onKeepalive,
		Limit:             req.Limit,
		CallerFingerprint: req.CallerFingerprint,
		RequestID:         req.RequestID,
	})
}

func (s *Service) OrchReply(ctx context.Context, req OrchReplyRequest) (control.Message, error) {
	return s.orch.Reply(ctx, control.ReplyRequest(req))
}

func (s *Service) OrchInbox(ctx context.Context, req OrchInboxRequest) ([]control.Message, error) {
	msgs, err := s.orch.Inbox(ctx, control.InboxFilter(req))
	if err != nil {
		return nil, err
	}
	return nonNilSlice(msgs), nil
}

func (s *Service) GateCreate(ctx context.Context, req OrchGateCreateRequest) (control.DecisionGate, error) {
	return s.orch.GateCreate(ctx, control.GateCreateRequest(req))
}

func (s *Service) GateResolve(ctx context.Context, req OrchGateResolveRequest) (control.DecisionGate, error) {
	return s.orch.GateResolve(ctx, control.GateResolveRequest(req))
}

func (s *Service) GateList(ctx context.Context, req OrchGateListRequest) ([]control.DecisionGate, error) {
	gates, err := s.orch.GateList(ctx, control.GateListFilter(req))
	if err != nil {
		return nil, err
	}
	return nonNilSlice(gates), nil
}

func (s *Service) DecideWorkerApproval(
	ctx context.Context,
	req WorkerApprovalRequest,
	approve bool,
) (control.WorkerApprovalResult, error) {
	if req.Initiator == "" {
		req.Initiator = policy.InitiatorHandoff
	} else if !req.Initiator.Valid() {
		return control.WorkerApprovalResult{}, fmt.Errorf("%w: invalid initiator", ErrInvalidArgument)
	} else if req.Initiator == policy.InitiatorPerson {
		return control.WorkerApprovalResult{}, fmt.Errorf(
			"%w: worker approval cannot claim person initiator", ErrCapabilityDenied,
		)
	}
	decisionReq := control.WorkerApprovalDecisionRequest{
		BotID:     req.BotID,
		SessionID: req.SessionID,
		Initiator: req.Initiator,
		Prompt: control.WorkerApprovalPrompt{
			ApprovalID:      req.ApprovalID,
			DispatchID:      req.DispatchID,
			Action:          req.Action,
			IsHumanQuestion: req.IsHumanQuestion,
		},
		Scope:             req.Scope,
		Reason:            req.Reason,
		CallerFingerprint: req.CallerFingerprint,
		RequestID:         req.RequestID,
	}
	if approve {
		return s.orch.ApproveWorkerPrompt(ctx, decisionReq)
	}
	return s.orch.DenyWorkerPrompt(ctx, decisionReq)
}

func (s *Service) DispatchUIAction(ctx context.Context, req control.UIActionRequest) (control.UIActionOutcome, error) {
	if req.Initiator == "" {
		req.Initiator = policy.InitiatorEvent
	} else if !req.Initiator.Valid() {
		return control.UIActionOutcome{}, fmt.Errorf("%w: invalid initiator", ErrInvalidArgument)
	}
	if req.Initiator == policy.InitiatorPerson {
		if strings.TrimSpace(req.BotID) != "" ||
			strings.TrimSpace(req.SessionID) != "" ||
			strings.TrimSpace(req.WorktreeSelector) != "" {
			return control.UIActionOutcome{}, fmt.Errorf(
				"%w: bot/worker UI action cannot claim person initiator", ErrCapabilityDenied,
			)
		}
		isFS := req.Kind == control.UIActionFileOpen ||
			req.Kind == control.UIActionFileDiff ||
			req.Kind == control.UIActionFileOpenChanged
		if isFS && strings.TrimSpace(req.WorktreeRoot) == "" {
			return control.UIActionOutcome{}, fmt.Errorf(
				"%w: worktree_root is required for file UI actions", ErrCapabilityDenied,
			)
		}
	}
	return s.uiCtrl.Dispatch(ctx, req)
}

func (s *Service) CreateGroup(ctx context.Context, req GroupCreateRequest) (groups.Group, error) {
	if strings.TrimSpace(req.Name) == "" {
		return groups.Group{}, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}
	members := make([]string, 0, len(req.MemberBotIDs))
	seen := make(map[string]struct{}, len(req.MemberBotIDs))
	for _, m := range req.MemberBotIDs {
		bot, err := s.manager.Get(ctx, strings.TrimSpace(m))
		if err != nil {
			return groups.Group{}, err
		}
		if _, dup := seen[bot.ID]; !dup {
			seen[bot.ID] = struct{}{}
			members = append(members, bot.ID)
		}
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		slug = home.DeriveSlug(req.Name, "room")
	}
	return s.groupsStore.CreateGroup(ctx, groups.CreateGroupRequest{
		Slug:         slug,
		Name:         strings.TrimSpace(req.Name),
		MemberBotIDs: members,
		Topic:        strings.TrimSpace(req.Topic),
		ReplyMode:    req.ReplyMode,
	})
}

func (s *Service) ListGroups(ctx context.Context) ([]groups.Group, error) {
	list, err := s.groupsStore.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	return nonNilSlice(list), nil
}

func (s *Service) SendGroupMessage(ctx context.Context, req GroupSendRequest) (map[string]any, error) {
	if strings.TrimSpace(req.GroupID) == "" || strings.TrimSpace(req.Body) == "" {
		return nil, fmt.Errorf("%w: group_id and body are required", ErrInvalidArgument)
	}
	senderKind := strings.TrimSpace(req.SenderKind)
	if senderKind == "" {
		senderKind = "owner"
	}
	if senderKind != "owner" && senderKind != "bot" {
		return nil, fmt.Errorf("%w: sender_kind must be owner or bot", ErrInvalidArgument)
	}
	if senderKind == "bot" && strings.TrimSpace(req.SenderID) == "" {
		return nil, fmt.Errorf("%w: sender_id is required for bot replies", ErrInvalidArgument)
	}
	if senderKind == "owner" {
		res, err := s.groupsRT.SendOwnerMessage(ctx, groups.SendOwnerMessageRequest{
			GroupID:          strings.TrimSpace(req.GroupID),
			ThreadID:         strings.TrimSpace(req.ThreadID),
			OperationID:      strings.TrimSpace(req.OperationID),
			MessageID:        strings.TrimSpace(req.MessageID),
			ExpectedRevision: req.ExpectedRevision,
			Body:             req.Body,
			FollowUpCutIn:    req.FollowUpCutIn,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"group_id":         res.Message.GroupID,
			"message_id":       res.Message.ID,
			"message":          res.Message,
			"pending_handoffs": len(res.Queued),
			"queued":           res.Queued,
			"deduped":          res.Deduped,
		}, nil
	}
	res, err := s.groupsRT.HandleBotReply(ctx, groups.BotReplyRequest{
		GroupID:           strings.TrimSpace(req.GroupID),
		ThreadID:          strings.TrimSpace(req.ThreadID),
		OperationID:       strings.TrimSpace(req.OperationID),
		SourceOperationID: strings.TrimSpace(req.SourceOperationID),
		RootMessageID:     strings.TrimSpace(req.RootMessageID),
		RootSequence:      req.RootSequence,
		SpeakerBotID:      strings.TrimSpace(req.SenderID),
		ReplyText:         req.Body,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"group_id":         res.Message.GroupID,
		"message_id":       res.Message.ID,
		"message":          res.Message,
		"pending_handoffs": len(res.Woken),
		"woken":            res.Woken,
		"stopped_by_owner": res.StoppedByOwner,
	}, nil
}

func (s *Service) StopGroup(ctx context.Context, req GroupStopRequest) (map[string]any, error) {
	groupID := strings.TrimSpace(req.GroupID)
	if groupID == "" {
		return nil, fmt.Errorf("%w: group_id is required", ErrInvalidArgument)
	}
	res, err := s.groupsRT.Stop(ctx, groupID, strings.TrimSpace(req.BotID))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":                 true,
		"group_id":           groupID,
		"watermark_sequence": res.WatermarkSequence,
		"revision":           res.Revision,
		"canceled_pending":   len(res.CanceledPending),
		"canceled_bots":      res.CanceledBots,
	}, nil
}

// DetectImportSources inspects local external bot folders without touching SQLite.
func DetectImportSources(params rpcv1.BotImportDetectParams) rpcv1.BotImportDetectResult {
	homeDir := strings.TrimSpace(params.HomeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	appDataDir := strings.TrimSpace(params.AppDataDir)
	if appDataDir == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil {
			appDataDir = cfgDir
		}
	}
	detected := importexport.DetectImportSources(homeDir, appDataDir)
	sources := make([]rpcv1.BotImportSource, 0, len(detected))
	for _, s := range detected {
		sources = append(sources, rpcv1.BotImportSource{
			App:     string(s.App),
			Label:   s.Name,
			RootDir: s.Dir,
		})
	}
	return rpcv1.BotImportDetectResult{Sources: sources}
}

// PlanImport performs a read-only dry-run import inspection without touching SQLite.
func PlanImport(params rpcv1.BotImportPlanParams) (rpcv1.BotImportPlanResult, error) {
	if strings.TrimSpace(params.RootDir) == "" {
		return rpcv1.BotImportPlanResult{}, fmt.Errorf("%w: root_dir is required", ErrInvalidArgument)
	}
	app, err := importexport.ParseImportApp(params.App)
	if err != nil {
		return rpcv1.BotImportPlanResult{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	plan, err := importexport.BuildImportPlan(importexport.ImportSource{
		App:  app,
		Name: strings.TrimSpace(params.Label),
		Dir:  strings.TrimSpace(params.RootDir),
	})
	if err != nil {
		return rpcv1.BotImportPlanResult{}, err
	}
	return rpcv1.BotImportPlanResult{
		SourceKind:     string(plan.App),
		RootDir:        plan.SourceDir,
		ProposedName:   plan.Name,
		SoulPreview:    importexport.TruncateImportPreview(plan.Soul, 400),
		SkillsCount:    len(plan.Skills),
		SchedulesCount: len(plan.Schedules),
		RefusedSecrets: plan.RefusedPaths,
	}, nil
}

func (s *Service) ExecuteImport(ctx context.Context, params rpcv1.BotImportExecuteParams) (rpcv1.BotImportExecuteResult, error) {
	if strings.TrimSpace(params.RootDir) == "" {
		return rpcv1.BotImportExecuteResult{}, fmt.Errorf("%w: root_dir is required", ErrInvalidArgument)
	}
	app, err := importexport.ParseImportApp(params.App)
	if err != nil {
		return rpcv1.BotImportExecuteResult{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	plan, err := importexport.BuildImportPlan(importexport.ImportSource{
		App:  app,
		Name: strings.TrimSpace(params.Name),
		Dir:  strings.TrimSpace(params.RootDir),
	})
	if err != nil {
		return rpcv1.BotImportExecuteResult{}, err
	}
	name := firstNonEmpty(params.Name, plan.Name, "imported-bot")
	agent := firstNonEmpty(params.Agent, "codex")
	schedules := make([]importedScheduleSpec, 0, len(plan.Schedules))
	for _, sc := range plan.Schedules {
		schedules = append(schedules, importedScheduleSpec{name: sc.Name, schedule: sc.Schedule, prompt: sc.Prompt})
	}
	bot, skillsImported, schedulesImported, err := s.provisionImportedBot(
		ctx,
		bots.CreateRequest{
			Slug:  importexport.ResolveImportSlug(params.Slug, name, s.slugTaken(ctx)),
			Name:  name,
			Agent: agent,
			Model: strings.TrimSpace(params.Model),
			Soul:  plan.Soul,
		},
		func(folder string) (int, error) {
			return importexport.InstallImportedSkills(folder, plan.Skills)
		},
		schedules,
	)
	if err != nil {
		return rpcv1.BotImportExecuteResult{}, err
	}
	return rpcv1.BotImportExecuteResult{
		Bot:               ToBotRecord(bot),
		SkillsImported:    skillsImported,
		SchedulesImported: schedulesImported,
		RefusedSecrets:    plan.RefusedPaths,
	}, nil
}

func (s *Service) ExportPackage(ctx context.Context, params rpcv1.BotExportPackageParams) (rpcv1.BotExportPackageResult, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.OutputPath) == "" {
		return rpcv1.BotExportPackageResult{}, fmt.Errorf("%w: bot_id and output_path are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotExportPackageResult{}, err
	}
	var memTopics []string
	if params.IncludeMemory {
		memTopics = importexport.DiscoverExportMemoryTopics(bot.Folder)
	}
	pkgSchedules := s.exportBotSchedules(bot.ID)
	res, err := importexport.ExportBotPackage(importexport.ExportOptions{
		BotDir:              bot.Folder,
		ArchivePath:         strings.TrimSpace(params.OutputPath),
		Name:                bot.Name,
		AgentHint:           bot.Agent,
		Schedules:           pkgSchedules,
		IncludeMemoryTopics: memTopics,
		IncludeAvatar:       true,
	})
	if err != nil {
		return rpcv1.BotExportPackageResult{}, err
	}
	warnings := append([]string(nil), res.NotIncluded...)
	for _, fl := range res.Flags {
		warnings = append(warnings, fmt.Sprintf("%s:%d (%s)", fl.Where, fl.Line, fl.Kind))
	}
	return rpcv1.BotExportPackageResult{
		ArchivePath: res.ArchivePath,
		SHA256:      res.ArchiveSHA256,
		FileCount:   len(res.Manifest.Files),
		Bytes:       res.CompressedBytes,
		Warnings:    warnings,
	}, nil
}

func (s *Service) ImportArchive(ctx context.Context, params rpcv1.BotImportArchiveParams) (rpcv1.BotImportArchiveResult, error) {
	if strings.TrimSpace(params.ArchivePath) == "" {
		return rpcv1.BotImportArchiveResult{}, fmt.Errorf("%w: archive_path is required", ErrInvalidArgument)
	}
	if err := os.MkdirAll(s.dataDir, 0o700); err != nil {
		return rpcv1.BotImportArchiveResult{}, err
	}
	stageParent, err := os.MkdirTemp(s.dataDir, ".import-archive-*")
	if err != nil {
		return rpcv1.BotImportArchiveResult{}, err
	}
	defer func() { _ = os.RemoveAll(stageParent) }()

	destDir := filepath.Join(stageParent, "unpacked")
	var expect *importexport.ImportArchiveExpect
	if sha := strings.TrimSpace(params.ExpectedSHA256); sha != "" {
		expect = &importexport.ImportArchiveExpect{ArchiveSHA256: sha}
	}
	pkg, err := importexport.ImportBotPackageArchive(strings.TrimSpace(params.ArchivePath), destDir, expect)
	if err != nil {
		return rpcv1.BotImportArchiveResult{}, err
	}
	soulBytes, err := os.ReadFile(filepath.Join(destDir, importexport.BotPackageSoulPath))
	if err != nil {
		return rpcv1.BotImportArchiveResult{}, err
	}
	name := firstNonEmpty(params.Name, pkg.Bot.Name, "imported-bot")
	agent := firstNonEmpty(params.Agent, pkg.Bot.AgentHint, "codex")
	schedules := make([]importedScheduleSpec, 0, len(pkg.Bot.Schedules))
	for _, sc := range pkg.Bot.Schedules {
		schedules = append(schedules, importedScheduleSpec{name: sc.Name, schedule: sc.Schedule, prompt: sc.Prompt})
	}
	bot, skillsImported, schedulesImported, err := s.provisionImportedBot(
		ctx,
		bots.CreateRequest{
			Slug:  importexport.ResolveImportSlug(params.Slug, name, s.slugTaken(ctx)),
			Name:  name,
			Agent: agent,
			Model: strings.TrimSpace(params.Model),
			Soul:  string(soulBytes),
		},
		func(folder string) (int, error) {
			if err := importexport.CopyVerifiedArchiveFiles(destDir, folder, pkg.Manifest.Files); err != nil {
				return 0, err
			}
			return len(pkg.Bot.Skills), nil
		},
		schedules,
	)
	if err != nil {
		return rpcv1.BotImportArchiveResult{}, err
	}
	return rpcv1.BotImportArchiveResult{
		Bot:               ToBotRecord(bot),
		SkillsImported:    skillsImported,
		SchedulesImported: schedulesImported,
	}, nil
}

type importedScheduleSpec struct {
	name     string
	schedule string
	prompt   string
}

func (s *Service) provisionImportedBot(
	ctx context.Context,
	createReq bots.CreateRequest,
	installFiles func(botFolder string) (int, error),
	schedules []importedScheduleSpec,
) (bots.Bot, int, int, error) {
	bot, err := s.manager.Create(ctx, createReq)
	if err != nil {
		return bots.Bot{}, 0, 0, err
	}
	skillsImported, err := installFiles(bot.Folder)
	if err != nil {
		_ = s.manager.Delete(ctx, bot.ID, true)
		return bots.Bot{}, 0, 0, err
	}
	if skillsImported > 0 {
		if _, err := s.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
			_ = s.manager.Delete(ctx, bot.ID, true)
			return bots.Bot{}, 0, 0, err
		}
	}
	schedulesImported := 0
	for _, sc := range schedules {
		if err := s.registerDisabledImportedSchedule(ctx, bot.ID, sc.name, sc.schedule, sc.prompt); err != nil {
			s.removeBotSchedules(ctx, bot.ID)
			_ = s.manager.Delete(ctx, bot.ID, true)
			return bots.Bot{}, 0, 0, err
		}
		schedulesImported++
	}
	return bot, skillsImported, schedulesImported, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Service) slugTaken(ctx context.Context) func(string) bool {
	return func(slug string) bool {
		_, err := s.manager.Get(ctx, slug)
		return !errors.Is(err, bots.ErrBotNotFound)
	}
}

func toItemsActor(a rpcv1.BotActor) items.Actor {
	return items.Actor{Kind: a.Kind, ID: a.ID, SessionID: a.SessionID}
}

// ToBotRecord converts a stored bots.Bot record into the rpcv1.BotRecord wire DTO.
func ToBotRecord(b bots.Bot) rpcv1.BotRecord {
	return rpcv1.BotRecord{
		ID:                   b.ID,
		Slug:                 b.Slug,
		Name:                 b.Name,
		Agent:                b.Agent,
		Model:                b.Model,
		Effort:               b.Effort,
		PermissionMode:       b.PermissionMode,
		Folder:               b.Folder,
		EnvID:                b.EnvID,
		WorkingDir:           b.WorkingDir,
		RuntimeEnv:           b.RuntimeEnv,
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		CLIHomeOverrides:     b.CLIHomeOverrides,
		Paused:               b.Paused,
		LookAroundEnabled:    b.LookAroundEnabled,
		TidyUpEnabled:        b.TidyUpEnabled,
		SkillLearningEnabled: b.SkillLearningEnabled,
		TemplateID:           b.TemplateID,
	}
}
