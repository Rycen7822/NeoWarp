package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// LookAroundRequest wraps BotLookAroundRunParams with an optional trigger ID.
type LookAroundRequest struct {
	rpcv1.BotLookAroundRunParams
	TriggerID string `json:"trigger_id,omitempty"`
}

// SkillProposalApproveResult summarizes an approved skill proposal and optional skill path.
type SkillProposalApproveResult struct {
	Proposal  maintenance.SkillProposal `json:"proposal"`
	SkillPath string                    `json:"skill_path,omitempty"`
}

// LookAround executes one manual or scheduled read-only look-around evaluation.
func (s *Service) LookAround(ctx context.Context, req LookAroundRequest) (rpcv1.BotLookAroundRunResult, error) {
	if strings.TrimSpace(req.BotID) == "" {
		return rpcv1.BotLookAroundRunResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(req.BotID))
	if err != nil {
		return rpcv1.BotLookAroundRunResult{}, err
	}
	return s.executeLookAround(ctx, bot, req.BotLookAroundRunParams, strings.TrimSpace(req.TriggerID))
}

func (s *Service) executeLookAround(
	ctx context.Context,
	bot bots.Bot,
	params rpcv1.BotLookAroundRunParams,
	triggerID string,
) (rpcv1.BotLookAroundRunResult, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if bot.Paused && !params.Scheduled {
		return rpcv1.BotLookAroundRunResult{}, fmt.Errorf("%w: bot is paused", ErrOperationConflict)
	}

	var gate *maintenance.RunGate
	if params.Scheduled {
		watch := s.power.WatchRun(5 * time.Minute)
		defer watch.End()
		mayStart := func() bool {
			if s.isSuspended() {
				return false
			}
			cur, gerr := s.manager.Get(ctx, bot.ID)
			return gerr == nil && !cur.Paused
		}
		gate = maintenance.NewRunGate(s.power, watch, true, mayStart)
		if err := gate.BeforeFirstMessage(ctx); err != nil {
			return rpcv1.BotLookAroundRunResult{
				BotID:   bot.ID,
				Allowed: false,
				Status:  "deferred",
				Reason:  err.Error(),
				RanAt:   nowStr,
			}, nil
		}
		defer gate.Finish()
	}

	toolName := strings.TrimSpace(params.ToolName)
	cmd := strings.TrimSpace(params.Command)
	if toolName != "" || cmd != "" {
		if toolName == "" {
			toolName = "Bash"
		}
		dec := maintenance.LookAroundToolCallDecision(toolName, params.Command, runtime.GOOS == "windows")
		if !dec.Allowed {
			return rpcv1.BotLookAroundRunResult{
				BotID:   bot.ID,
				Allowed: false,
				Status:  "denied",
				Reason:  dec.Reason,
				RanAt:   nowStr,
			}, nil
		}
	}

	if gate != nil && !gate.BeforeDelivery() {
		return rpcv1.BotLookAroundRunResult{
			BotID:   bot.ID,
			Allowed: false,
			Status:  "withheld",
			Reason:  maintenance.ErrRunWithheld.Error(),
			RanAt:   nowStr,
		}, nil
	}

	quiet := false
	status := "ok"
	summary := ""
	sessionID := ""
	suggestionsAdded := 0
	replyText := strings.TrimSpace(params.ReplyText)

	if replyText == "" && toolName == "" && cmd == "" && s.turnRunner != nil {
		lookChatID := "look-" + randomSessionHex()
		lookSessionID := formatBotSessionID(bot.ID, lookChatID)
		s.recordLookRunState(bot.Folder, lookSessionID, true, nowStr)
		prompt := s.buildLookAroundPrompt(ctx, bot)
		res, runErr := s.turnRunner(ctx, BotTurnRequest{
			Bot:       bot,
			SessionID: lookSessionID,
			Title:     "Look around",
			Prompt:    prompt,
			ReadOnly:  true,
			Kind:      "automation",
		})
		s.recordLookRunState(bot.Folder, firstNonEmptyStr(res.SessionID, lookSessionID), false, nowStr)
		if runErr != nil {
			if params.Scheduled && triggerID != "" {
				s.recordScheduleOutcome(ctx, triggerID, runErr)
			}
			return rpcv1.BotLookAroundRunResult{
				BotID:     bot.ID,
				Allowed:   true,
				Status:    "failed",
				Reason:    runErr.Error(),
				RanAt:     nowStr,
				SessionID: firstNonEmptyStr(res.SessionID, lookSessionID),
			}, nil
		}
		sessionID = firstNonEmptyStr(res.SessionID, lookSessionID)
		replyText = strings.TrimSpace(res.ReplyText)
		if replyText == "" {
			status = "running"
		}
	}

	if replyText != "" {
		if maintenance.IsQuietBotResult(replyText) {
			quiet = true
			status = "quiet"
		} else {
			parsed := parseLookAroundSuggestions(replyText)
			for _, sug := range parsed {
				sug.BotID = bot.ID
				if _, addErr := s.AddSuggestion(ctx, sug); addErr == nil {
					suggestionsAdded++
				}
			}
			summary = strings.TrimSpace(maintenance.StripQuietBotMarker(replyText))
		}
	}

	if params.Scheduled && triggerID != "" {
		s.recordScheduleOutcome(ctx, triggerID, nil)
	}
	return rpcv1.BotLookAroundRunResult{
		BotID:            bot.ID,
		Allowed:          true,
		Quiet:            quiet,
		Status:           status,
		Summary:          summary,
		RanAt:            nowStr,
		SessionID:        sessionID,
		SuggestionsAdded: suggestionsAdded,
	}, nil
}

// TidyUp snapshots MEMORY.md and optionally validates/applies tidy-up operations.
func (s *Service) TidyUp(ctx context.Context, params rpcv1.BotTidyUpRunParams) (rpcv1.BotTidyUpRunResult, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotTidyUpRunResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotTidyUpRunResult{}, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return rpcv1.BotTidyUpRunResult{}, err
	}
	memPath := filepath.Join(bot.Folder, "MEMORY.md")
	memBytes, err := os.ReadFile(memPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return rpcv1.BotTidyUpRunResult{}, err
	}
	memoryText := string(memBytes)
	snapshot := maintenance.BuildMemorySnapshot(memoryText)
	memRec := s.manager.Memory()
	if strings.TrimSpace(params.ReplyText) == "" {
		return rpcv1.BotTidyUpRunResult{
			BotID:         bot.ID,
			SnapshotLines: len(snapshot),
			AppliedOps:    0,
			NewVersion:    memRec.Version(bot.ID),
		}, nil
	}
	rawOps, ok := maintenance.ParseTidyUpOps(params.ReplyText)
	if !ok {
		return rpcv1.BotTidyUpRunResult{}, maintenance.ErrTidyUpInvalidOps
	}
	applied, err := maintenance.ApplyTidyUpOps(ctx, s.db, nil, maintenance.TidyUpApplyRequest{
		BotID:  bot.ID,
		Folder: bot.Folder,
		Memory: memoryText,
		Reply:  params.ReplyText,
		Record: memRec,
	})
	if err != nil {
		if errors.Is(err, maintenance.ErrTidyUpAllSkipped) {
			return rpcv1.BotTidyUpRunResult{
				BotID:         bot.ID,
				SnapshotLines: len(snapshot),
				AppliedOps:    0,
				Errors:        applied.Skipped,
				NewVersion:    memRec.Version(bot.ID),
			}, nil
		}
		return rpcv1.BotTidyUpRunResult{}, err
	}
	appliedOps := 0
	if !applied.Change.Empty() {
		appliedOps = len(rawOps) - len(applied.Skipped)
		if appliedOps < 1 {
			appliedOps = len(applied.Change.Removed)
		}
	}
	return rpcv1.BotTidyUpRunResult{
		BotID:         bot.ID,
		SnapshotLines: len(snapshot),
		AppliedOps:    appliedOps,
		Errors:        applied.Skipped,
		NewVersion:    memRec.Version(bot.ID),
	}, nil
}

// ChiefDigest builds the Chief of Staff needs-you summary and highlight digest.
func (s *Service) ChiefDigest(ctx context.Context, lookbackHours int) (rpcv1.BotChiefDigestResult, error) {
	var lookback time.Duration
	if lookbackHours > 0 {
		lookback = time.Duration(lookbackHours) * time.Hour
	}
	needsYou, err := s.chief.AggregateNeedsYou(ctx)
	if err != nil {
		return rpcv1.BotChiefDigestResult{}, err
	}
	digest, err := s.chief.BuildDigest(ctx, lookback)
	if err != nil {
		return rpcv1.BotChiefDigestResult{}, err
	}
	nyOut := make([]rpcv1.BotChiefNeedsYou, 0, len(needsYou))
	for _, ny := range needsYou {
		summary := strings.TrimSpace(ny.Title)
		if extra := strings.TrimSpace(ny.Summary); extra != "" {
			if summary != "" {
				summary += ": " + extra
			} else {
				summary = extra
			}
		}
		nyOut = append(nyOut, rpcv1.BotChiefNeedsYou{
			ID:      ny.ID,
			Kind:    string(ny.Kind),
			BotID:   ny.BotID,
			Summary: summary,
			Urgency: ny.Urgency,
		})
	}
	var highlights []rpcv1.BotChiefEntry
	appendBucket := func(entries []maintenance.DigestEntry) {
		for _, e := range entries {
			highlights = append(highlights, rpcv1.BotChiefEntry{
				Section: string(e.Section),
				BotID:   e.BotID,
				Summary: strings.TrimSpace(e.Title),
			})
		}
	}
	appendBucket(digest.Now)
	appendBucket(digest.Today)
	appendBucket(digest.BeingHandled)
	appendBucket(digest.Done)
	return rpcv1.BotChiefDigestResult{
		GeneratedAt:   digest.GeneratedAt.UTC().Format(time.RFC3339Nano),
		NeedsYouCount: len(nyOut),
		NeedsYou:      nyOut,
		Highlights:    highlights,
	}, nil
}

// ListSkillProposals lists pending or status-filtered skill proposals.
func (s *Service) ListSkillProposals(
	ctx context.Context,
	params rpcv1.BotSkillProposalListParams,
) ([]maintenance.SkillProposal, error) {
	status := strings.TrimSpace(params.Status)
	if status == "" || status == "pending" {
		list, err := s.proposals.ListPending(ctx, params.BotID)
		if err != nil {
			return nil, err
		}
		return nonNilSlice(list), nil
	}
	var where []string
	var args []any
	if b := strings.TrimSpace(params.BotID); b != "" {
		where = append(where, "bot_id = ?")
		args = append(args, b)
	}
	where = append(where, "status = ?")
	args = append(args, status)
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id FROM bot_skill_proposals WHERE `+strings.Join(where, " AND ")+` ORDER BY created_at DESC, rowid DESC`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]maintenance.SkillProposal, 0, len(ids))
	for _, id := range ids {
		p, err := s.proposals.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// ApproveSkillProposal atomically approves and installs a pending skill proposal.
func (s *Service) ApproveSkillProposal(ctx context.Context, proposalID string) (SkillProposalApproveResult, error) {
	id := strings.TrimSpace(proposalID)
	if id == "" {
		return SkillProposalApproveResult{}, fmt.Errorf("%w: proposal_id is required", ErrInvalidArgument)
	}
	s.proposalMu.Lock()
	defer s.proposalMu.Unlock()
	prop, err := s.proposals.Get(ctx, id)
	if err != nil {
		return SkillProposalApproveResult{}, err
	}
	bot, err := s.manager.Get(ctx, prop.BotID)
	if err != nil {
		return SkillProposalApproveResult{}, err
	}
	updated, err := s.proposals.ApproveProposal(ctx, prop.ID, bot.Folder)
	if err != nil {
		return SkillProposalApproveResult{}, err
	}
	if _, err := s.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
		return SkillProposalApproveResult{}, err
	}
	res := SkillProposalApproveResult{Proposal: updated}
	if updated.Operation != maintenance.SkillOpRemove {
		res.SkillPath = filepath.Join(bot.Folder, "skills", updated.SkillName, "SKILL.md")
	}
	return res, nil
}

// RejectSkillProposal marks a pending skill proposal rejected.
func (s *Service) RejectSkillProposal(ctx context.Context, proposalID string) (maintenance.SkillProposal, error) {
	id := strings.TrimSpace(proposalID)
	if id == "" {
		return maintenance.SkillProposal{}, fmt.Errorf("%w: proposal_id is required", ErrInvalidArgument)
	}
	s.proposalMu.Lock()
	defer s.proposalMu.Unlock()
	return s.proposals.RejectProposal(ctx, id)
}
