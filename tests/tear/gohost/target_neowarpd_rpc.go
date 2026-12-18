package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var daemonSeq atomic.Uint64

type neowarpdRPCTarget struct {
	dir    string
	ownDir bool
	cmd    *exec.Cmd
	client *ipc.Client
	sessID string
	msgSeq atomic.Int64
	done   chan struct{}
}

type neowarpdRPCAction struct {
	Op         string `json:"op"`
	Slug       string `json:"slug,omitempty"`
	Suspended  bool   `json:"suspended,omitempty"`
	ForceQueue bool   `json:"forceQueue,omitempty"`
	MessageID  string `json:"messageId,omitempty"`
}

type neowarpdRPCReply struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
}

type neowarpdRPCSnap struct {
	BotSlugs     []string `json:"botSlugs"`
	Suspended    bool     `json:"suspended"`
	ChatClosed   bool     `json:"chatClosed"`
	QueueIDs     []string `json:"queueIds"`
	HistoryCount int      `json:"historyCount"`
	LastSequence int64    `json:"lastSequence"`
}

func init() {
	registerTarget("neowarpd_rpc", openNeowarpdRPCTarget)
}

func resolveTestDaemonBinary() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("TEAR_NEOWARPD_BIN")); explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit, nil
		}
	}
	name := "neowarpd"
	if runtime.GOOS == "windows" {
		name = "neowarpd.exe"
	}
	cand := filepath.Join(".work", "tmp", name)
	if abs, err := filepath.Abs(cand); err == nil {
		if _, statErr := os.Stat(abs); statErr == nil {
			return abs, nil
		}
	}
	return exec.LookPath(name)
}

func openNeowarpdRPCTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	bin, err := resolveTestDaemonBinary()
	if err != nil {
		return nil, fmt.Errorf("resolve neowarpd binary (build .work/tmp/neowarpd.exe): %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	seq := daemonSeq.Add(1)
	var ep ipc.Endpoint
	var args []string
	args = append(args, "-data-dir", dir, "-idle-timeout", "2m")
	if runtime.GOOS == "windows" {
		pipeName := fmt.Sprintf(`\\.\pipe\neowarp-tear-%d-%d`, os.Getpid(), seq)
		ep = ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: pipeName}
		args = append(args, "-pipe", pipeName)
	} else {
		sockPath := filepath.Join(dir, fmt.Sprintf("neowarp-tear-%d.sock", seq))
		ep = ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: sockPath}
		args = append(args, "-socket", sockPath)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "NEOWARP_DISABLE_LIVE_ADAPTERS=1")
	procutil.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, fmt.Errorf("start neowarpd: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	var client *ipc.Client
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := ipc.Dial(ctx, ep, ipc.ClientConfig{})
		if derr == nil {
			client = c
			break
		}
		select {
		case <-done:
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, fmt.Errorf("neowarpd exited before accepting IPC: %w", derr)
		case <-time.After(30 * time.Millisecond):
		}
	}
	if client == nil {
		_ = cmd.Process.Kill()
		<-done
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, fmt.Errorf("timed out dialing neowarpd at %s", ep.Address)
	}

	sessID := "rpc-chat-1"
	if err := client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            sessID,
		"workspace_dir": dir,
		"provider_kind": "codex",
		"title":         "Tear RPC Chat",
	}, nil); err != nil {
		_ = client.Close()
		_ = cmd.Process.Kill()
		<-done
		return nil, fmt.Errorf("create initial chat session: %w", err)
	}

	return &neowarpdRPCTarget{
		dir:    dir,
		ownDir: ownDir,
		cmd:    cmd,
		client: client,
		sessID: sessID,
		done:   done,
	}, nil
}

func (t *neowarpdRPCTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a neowarpdRPCAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "bot_create":
		err := t.client.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
			"slug":  a.Slug,
			"name":  "Bot " + a.Slug,
			"agent": "codex",
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error()}, nil
		}
		return neowarpdRPCReply{OK: true}, nil

	case "bot_delete":
		err := t.client.Call(ctx, rpcv1.MethodBotDelete, map[string]any{
			"bot_id":       a.Slug,
			"remove_files": true,
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error()}, nil
		}
		return neowarpdRPCReply{OK: true}, nil

	case "bot_suspend":
		err := t.client.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{
			"suspended": a.Suspended,
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error()}, nil
		}
		return neowarpdRPCReply{OK: true}, nil

	case "chat_send":
		n := t.msgSeq.Add(1)
		msgID := fmt.Sprintf("rm-%d", n)
		var res struct {
			Admission struct {
				Outcome string `json:"Outcome"`
			} `json:"admission"`
		}
		err := t.client.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id":  t.sessID,
			"message_id":  msgID,
			"text":        "hello " + msgID,
			"force_queue": a.ForceQueue,
		}, &res)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error(), MessageID: msgID}, nil
		}
		return neowarpdRPCReply{OK: true, MessageID: msgID, Outcome: res.Admission.Outcome}, nil

	case "chat_stop":
		err := t.client.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{
			"session_id": t.sessID,
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error()}, nil
		}
		return neowarpdRPCReply{OK: true}, nil

	case "chat_close":
		err := t.client.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{
			"session_id": t.sessID,
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error()}, nil
		}
		return neowarpdRPCReply{OK: true}, nil

	case "chat_queue_remove":
		err := t.client.Call(ctx, rpcv1.MethodChatQueueRemove, map[string]any{
			"session_id": t.sessID,
			"message_id": a.MessageID,
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error(), MessageID: a.MessageID}, nil
		}
		return neowarpdRPCReply{OK: true, MessageID: a.MessageID}, nil

	case "chat_queue_reorder":
		err := t.client.Call(ctx, rpcv1.MethodChatQueueReorder, map[string]any{
			"session_id":  t.sessID,
			"message_ids": []string{a.MessageID},
		}, nil)
		if err != nil {
			return neowarpdRPCReply{OK: false, Error: err.Error(), MessageID: a.MessageID}, nil
		}
		return neowarpdRPCReply{OK: true, MessageID: a.MessageID}, nil

	default:
		return nil, fmt.Errorf("unknown neowarpd_rpc op %q", a.Op)
	}
}

func (t *neowarpdRPCTarget) Observe(ctx context.Context) (any, error) {
	var botsRes struct {
		Bots []struct {
			Slug string `json:"slug"`
		} `json:"bots"`
		Suspended bool `json:"suspended"`
	}
	if err := t.client.Call(ctx, rpcv1.MethodBotList, map[string]any{}, &botsRes); err != nil {
		return nil, err
	}
	slugs := make([]string, 0, len(botsRes.Bots))
	for _, b := range botsRes.Bots {
		slugs = append(slugs, b.Slug)
	}
	sort.Strings(slugs)

	var sessRes struct {
		Session struct {
			ClaimStatus string `json:"claim_status"`
		} `json:"session"`
		State struct {
			LastSequence int64 `json:"last_sequence"`
		} `json:"state"`
	}
	if err := t.client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{
		"session_id": t.sessID,
	}, &sessRes); err != nil {
		return nil, err
	}

	var qRes struct {
		Cards []struct {
			MessageID string `json:"message_id"`
		} `json:"cards"`
	}
	if err := t.client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{
		"session_id": t.sessID,
	}, &qRes); err != nil {
		return nil, err
	}
	qIDs := make([]string, 0, len(qRes.Cards))
	for _, c := range qRes.Cards {
		qIDs = append(qIDs, c.MessageID)
	}

	var hRes struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := t.client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
		"session_id": t.sessID,
		"limit":      100,
	}, &hRes); err != nil {
		return nil, err
	}

	return neowarpdRPCSnap{
		BotSlugs:     slugs,
		Suspended:    botsRes.Suspended,
		ChatClosed:   sessRes.Session.ClaimStatus == "closed",
		QueueIDs:     qIDs,
		HistoryCount: len(hRes.Items),
		LastSequence: sessRes.State.LastSequence,
	}, nil
}

func (t *neowarpdRPCTarget) Close() error {
	if t.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = t.client.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil)
		cancel()
		_ = t.client.Close()
		t.client = nil
	}
	if t.cmd != nil && t.cmd.Process != nil {
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
			_ = t.cmd.Process.Kill()
			<-t.done
		}
		t.cmd = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
