package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	upNextFileName     = "up_next.json"
	maxStoredUpNext    = 40
	maxOpenSuggestions = 8
)

type upNextDocument struct {
	LastLookedAt  string                      `json:"last_looked_at,omitempty"`
	LastSessionID string                      `json:"last_session_id,omitempty"`
	Running       bool                        `json:"running,omitempty"`
	Items         []rpcv1.BotSuggestionRecord `json:"items,omitempty"`
}

func (s *Service) ListSuggestions(ctx context.Context, botID string) (rpcv1.BotSuggestListResult, error) {
	if strings.TrimSpace(botID) == "" {
		return rpcv1.BotSuggestListResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(botID))
	if err != nil {
		return rpcv1.BotSuggestListResult{}, err
	}
	s.suggestMu.Lock()
	doc, err := readUpNextDocument(bot.Folder)
	s.suggestMu.Unlock()
	if err != nil {
		return rpcv1.BotSuggestListResult{}, err
	}
	openItems := make([]rpcv1.BotSuggestionRecord, 0, len(doc.Items))
	for _, it := range doc.Items {
		if it.Status == "open" {
			openItems = append(openItems, it)
		}
	}
	return rpcv1.BotSuggestListResult{
		Suggestions:   openItems,
		LastLookedAt:  doc.LastLookedAt,
		LastSessionID: doc.LastSessionID,
		Running:       doc.Running,
	}, nil
}

func (s *Service) AddSuggestion(ctx context.Context, params rpcv1.BotSuggestAddParams) (rpcv1.BotSuggestionRecord, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotSuggestionRecord{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	title := sanitizeBotSessionTitle(params.Title)
	if title == "" {
		return rpcv1.BotSuggestionRecord{}, fmt.Errorf("%w: title is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotSuggestionRecord{}, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return rpcv1.BotSuggestionRecord{}, err
	}
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()

	doc, err := readUpNextDocument(bot.Folder)
	if err != nil {
		return rpcv1.BotSuggestionRecord{}, err
	}
	normTitle := strings.ToLower(title)
	for _, existing := range doc.Items {
		if strings.ToLower(strings.TrimSpace(existing.Title)) == normTitle &&
			(existing.Status == "open" || existing.Status == "dismissed") {
			return existing, nil
		}
	}
	rec := rpcv1.BotSuggestionRecord{
		ID:        newServiceID("sug"),
		BotID:     bot.ID,
		Title:     title,
		Why:       strings.TrimSpace(params.Why),
		Ask:       strings.TrimSpace(params.Ask),
		Link:      strings.TrimSpace(params.Link),
		Source:    strings.TrimSpace(params.Source),
		Status:    "open",
		CreatedAt: time.Now().UTC().Format(botScheduleTSFormat),
	}
	if rec.Ask == "" {
		rec.Ask = rec.Title
	}
	doc.Items = append([]rpcv1.BotSuggestionRecord{rec}, doc.Items...)
	doc.Items = trimUpNextItems(doc.Items)
	if err := writeUpNextDocument(bot.Folder, doc); err != nil {
		return rpcv1.BotSuggestionRecord{}, err
	}
	return rec, nil
}

func (s *Service) DismissSuggestion(ctx context.Context, params rpcv1.BotSuggestIDParams) (bool, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.SuggestionID) == "" {
		return false, fmt.Errorf("%w: bot_id and suggestion_id are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return false, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return false, err
	}
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()

	doc, err := readUpNextDocument(bot.Folder)
	if err != nil {
		return false, err
	}
	found := false
	for i := range doc.Items {
		if doc.Items[i].ID == strings.TrimSpace(params.SuggestionID) {
			doc.Items[i].Status = "dismissed"
			found = true
			break
		}
	}
	if !found {
		return false, ErrNotFound
	}
	if err := writeUpNextDocument(bot.Folder, doc); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) StartSuggestion(ctx context.Context, params rpcv1.BotSuggestIDParams) (rpcv1.BotSuggestStartResult, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.SuggestionID) == "" {
		return rpcv1.BotSuggestStartResult{}, fmt.Errorf("%w: bot_id and suggestion_id are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotSuggestStartResult{}, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return rpcv1.BotSuggestStartResult{}, err
	}

	s.suggestMu.Lock()
	doc, err := readUpNextDocument(bot.Folder)
	if err != nil {
		s.suggestMu.Unlock()
		return rpcv1.BotSuggestStartResult{}, err
	}
	idx := -1
	for i := range doc.Items {
		if doc.Items[i].ID == strings.TrimSpace(params.SuggestionID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.suggestMu.Unlock()
		return rpcv1.BotSuggestStartResult{}, ErrNotFound
	}
	sug := doc.Items[idx]
	doc.Items[idx].Status = "started"
	sug.Status = "started"
	if err := writeUpNextDocument(bot.Folder, doc); err != nil {
		s.suggestMu.Unlock()
		return rpcv1.BotSuggestStartResult{}, err
	}
	s.suggestMu.Unlock()

	sess, err := s.CreateSession(ctx, rpcv1.BotSessionCreateParams{
		BotID:        bot.ID,
		Title:        sug.Title,
		WorkspaceDir: bot.Folder,
	})
	if err != nil {
		return rpcv1.BotSuggestStartResult{}, err
	}
	ask := strings.TrimSpace(sug.Ask)
	if ask == "" {
		ask = sug.Title
	}
	if s.turnRunner != nil {
		_, _ = s.turnRunner(ctx, BotTurnRequest{
			Bot:       bot,
			SessionID: sess.SessionID,
			Title:     sess.Title,
			Prompt:    ask,
			Kind:      "chat",
		})
	}
	return rpcv1.BotSuggestStartResult{
		Suggestion: sug,
		Session:    sess,
	}, nil
}

func (s *Service) buildLookAroundPrompt(ctx context.Context, bot bots.Bot) string {
	s.suggestMu.Lock()
	doc, _ := readUpNextDocument(bot.Folder)
	s.suggestMu.Unlock()

	openItems, _ := s.items.List(ctx, toItemListFilterForBot(bot.ID))
	var b strings.Builder
	b.WriteString("Look around (read-only): inspect this workspace and active items for concrete next steps waiting on the owner.\n")
	b.WriteString("Rules: read-only commands and reads only. Never edit files or MEMORY.md.\n")
	b.WriteString("If you find actionable suggestions (up to 3), output each as a single line:\n")
	b.WriteString("SUGGEST: <short title> | <why it matters> | <concrete prompt to execute>\n")
	b.WriteString("If nothing needs attention, reply exactly: [BOT_QUIET]\n")
	if len(openItems) > 0 {
		b.WriteString("\nOpen work items:\n")
		for i, it := range openItems {
			if i >= 12 {
				break
			}
			fmt.Fprintf(&b, "- #%d [%s] %s\n", it.Number, it.Status, it.Title)
		}
	}
	var dismissed, started []string
	for _, it := range doc.Items {
		switch it.Status {
		case "dismissed":
			dismissed = append(dismissed, it.Title)
		case "started":
			started = append(started, it.Title)
		}
	}
	if len(dismissed) > 0 {
		b.WriteString("\nPreviously dismissed (do not suggest again):\n")
		for _, t := range dismissed {
			fmt.Fprintf(&b, "- %s\n", t)
		}
	}
	if len(started) > 0 {
		b.WriteString("\nAlready started (do not repeat):\n")
		for _, t := range started {
			fmt.Fprintf(&b, "- %s\n", t)
		}
	}
	return b.String()
}

func parseLookAroundSuggestions(reply string) []rpcv1.BotSuggestAddParams {
	var out []rpcv1.BotSuggestAddParams
	for _, rawLine := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(rawLine)
		body, ok := strings.CutPrefix(line, "SUGGEST:")
		if !ok {
			continue
		}
		parts := strings.Split(body, "|")
		title := sanitizeBotSessionTitle(parts[0])
		if title == "" {
			continue
		}
		var why, ask string
		if len(parts) >= 2 {
			why = strings.TrimSpace(parts[1])
		}
		if len(parts) >= 3 {
			ask = strings.TrimSpace(strings.Join(parts[2:], "|"))
		}
		if ask == "" {
			ask = title
		}
		out = append(out, rpcv1.BotSuggestAddParams{
			Title:  title,
			Why:    why,
			Ask:    ask,
			Source: "look-around",
		})
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func (s *Service) recordLookRunState(botFolder, sessionID string, running bool, lookedAt string) {
	if strings.TrimSpace(botFolder) == "" {
		return
	}
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()
	doc, _ := readUpNextDocument(botFolder)
	doc.Running = running
	if sessionID != "" {
		doc.LastSessionID = sessionID
	}
	if lookedAt != "" {
		doc.LastLookedAt = lookedAt
	}
	_ = writeUpNextDocument(botFolder, doc)
}

func trimUpNextItems(items []rpcv1.BotSuggestionRecord) []rpcv1.BotSuggestionRecord {
	openCount := 0
	out := make([]rpcv1.BotSuggestionRecord, 0, min(len(items), maxStoredUpNext))
	for _, it := range items {
		if it.Status == "open" {
			if openCount >= maxOpenSuggestions {
				continue
			}
			openCount++
		}
		out = append(out, it)
		if len(out) >= maxStoredUpNext {
			break
		}
	}
	return out
}

func readUpNextDocument(botFolder string) (upNextDocument, error) {
	if strings.TrimSpace(botFolder) == "" {
		return upNextDocument{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(botFolder, upNextFileName))
	if errors.Is(err, os.ErrNotExist) {
		return upNextDocument{}, nil
	}
	if err != nil {
		return upNextDocument{}, err
	}
	var doc upNextDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return upNextDocument{}, err
	}
	return doc, nil
}

func writeUpNextDocument(botFolder string, doc upNextDocument) error {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(filepath.Join(botFolder, upNextFileName), raw, 0o600)
}
