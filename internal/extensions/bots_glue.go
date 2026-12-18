package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// BotSummary is the read-only local bot descriptor exposed to TS glue plugins.
type BotSummary struct {
	ID             string `json:"id"`
	Slug           string `json:"slug"`
	Name           string `json:"name"`
	Agent          string `json:"agent"`
	PermissionMode string `json:"permissionMode"`
	Paused         bool   `json:"paused"`
}

// BotsListRequest requests local bot summaries through host.bots.list.
type BotsListRequest struct {
	IncludePaused bool `json:"includePaused,omitempty"`
}

// BotsListResult returns local bot summaries for host.bots.list.
type BotsListResult struct {
	Bots []BotSummary `json:"bots"`
}

// BotDeliverMessageRequest delivers a local message to a bot via host.bots.deliverMessage.
type BotDeliverMessageRequest struct {
	BotID       string            `json:"botId"`
	Text        string            `json:"text"`
	SessionID   string            `json:"sessionId,omitempty"`
	OperationID string            `json:"operationId,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// BotDeliverMessageResult reports acceptance of a local bot message delivery.
type BotDeliverMessageResult struct {
	BotID     string `json:"botId"`
	SessionID string `json:"sessionId"`
	MessageID string `json:"messageId"`
	Accepted  bool   `json:"accepted"`
}

// BotItemUpdateRequest updates a local bot work item via host.bots.itemUpdate.
type BotItemUpdateRequest struct {
	ItemUID         string `json:"itemUid"`
	ExpectedVersion int64  `json:"expectedVersion,omitempty"`
	Status          string `json:"status,omitempty"`
	Title           string `json:"title,omitempty"`
	Comment         string `json:"comment,omitempty"`
	Note            string `json:"note,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// BotItemUpdateResult reports the updated local bot work item state.
type BotItemUpdateResult struct {
	ItemUID string `json:"itemUid"`
	Version int64  `json:"version"`
	Status  string `json:"status"`
	Updated bool   `json:"updated"`
}

// BotsSubscribeRequest subscribes a local plugin to local bot runtime topics.
type BotsSubscribeRequest struct {
	BotIDs []string `json:"botIds,omitempty"`
	Topics []string `json:"topics,omitempty"`
}

// BotsSubscribeResult confirms an active local bot event subscription.
type BotsSubscribeResult struct {
	SubscriptionID string   `json:"subscriptionId"`
	Topics         []string `json:"topics"`
	Active         bool     `json:"active"`
}

// BotsBridge connects capability-gated host.bots.* RPC calls to the local Go
// bot runtime without exposing external messaging channels.
type BotsBridge interface {
	ListBots(ctx context.Context, pluginID string, req BotsListRequest) (BotsListResult, error)
	DeliverBotMessage(
		ctx context.Context,
		pluginID string,
		req BotDeliverMessageRequest,
	) (BotDeliverMessageResult, error)
	UpdateBotItem(
		ctx context.Context,
		pluginID string,
		req BotItemUpdateRequest,
	) (BotItemUpdateResult, error)
	SubscribeBots(
		ctx context.Context,
		pluginID string,
		req BotsSubscribeRequest,
	) (BotsSubscribeResult, error)
}

var allowedLocalBotTopics = map[string]struct{}{
	"items":     {},
	"messages":  {},
	"workers":   {},
	"groups":    {},
	"proposals": {},
}

// RegisterBotsHostHandlers registers the four local capability-gated host.bots.*
// handlers on proxy. Callers rely on CapabilityProxy.Dispatch to enforce
// CapBotsRead (list, subscribe) and CapBotsDeliver (deliverMessage, itemUpdate).
func RegisterBotsHostHandlers(proxy *CapabilityProxy, bridge BotsBridge) error {
	if proxy == nil || bridge == nil {
		return errors.New("extensions: capability proxy and bots bridge are required")
	}
	proxy.Handle(rpcv1.MethodHostBotsList, func(
		ctx context.Context, pluginID, _ string, raw json.RawMessage,
	) (any, error) {
		var req BotsListRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, invalidHostParams(err)
			}
		}
		res, err := bridge.ListBots(ctx, pluginID, req)
		if err != nil {
			return nil, err
		}
		if res.Bots == nil {
			res.Bots = []BotSummary{}
		}
		return res, nil
	})

	proxy.Handle(rpcv1.MethodHostBotsDeliverMessage, func(
		ctx context.Context, pluginID, _ string, raw json.RawMessage,
	) (any, error) {
		var req BotDeliverMessageRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, invalidHostParams(err)
		}
		req.BotID = strings.TrimSpace(req.BotID)
		req.Text = strings.TrimSpace(req.Text)
		if req.BotID == "" || req.Text == "" {
			return nil, invalidHostParams(errors.New("botId and text are required"))
		}
		return bridge.DeliverBotMessage(ctx, pluginID, req)
	})

	proxy.Handle(rpcv1.MethodHostBotsItemUpdate, func(
		ctx context.Context, pluginID, _ string, raw json.RawMessage,
	) (any, error) {
		var req BotItemUpdateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, invalidHostParams(err)
		}
		req.ItemUID = strings.TrimSpace(req.ItemUID)
		if req.ItemUID == "" {
			return nil, invalidHostParams(errors.New("itemUid is required"))
		}
		if strings.TrimSpace(req.Status) == "" &&
			strings.TrimSpace(req.Title) == "" &&
			strings.TrimSpace(req.Comment) == "" &&
			strings.TrimSpace(req.Note) == "" &&
			strings.TrimSpace(req.Reason) == "" {
			return nil, invalidHostParams(errors.New("at least one update field is required"))
		}
		return bridge.UpdateBotItem(ctx, pluginID, req)
	})

	proxy.Handle(rpcv1.MethodHostBotsSubscribe, func(
		ctx context.Context, pluginID, _ string, raw json.RawMessage,
	) (any, error) {
		var req BotsSubscribeRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, invalidHostParams(err)
			}
		}
		normTopics, err := normalizeLocalBotTopics(req.Topics)
		if err != nil {
			return nil, invalidHostParams(err)
		}
		req.Topics = normTopics
		return bridge.SubscribeBots(ctx, pluginID, req)
	})
	return nil
}

func normalizeLocalBotTopics(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{"items", "messages", "workers", "groups", "proposals"}, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		t := strings.ToLower(strings.TrimSpace(item))
		if _, ok := allowedLocalBotTopics[t]; !ok {
			return nil, fmt.Errorf("unsupported local bot topic %q", item)
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

func invalidHostParams(err error) *rpcv1.Error {
	return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
}
