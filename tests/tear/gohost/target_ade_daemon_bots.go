package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type adeDaemonBotsTarget struct {
	dir    string
	ownDir bool
	host   *desktop.ADEHost
	ep     ipc.Endpoint
}

type adeDaemonBotsAction struct {
	Op   string `json:"op"`
	Slug string `json:"slug,omitempty"`
}

type adeDaemonBotsReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type adeDaemonBotsSnap struct {
	BotsEnabled     bool     `json:"botsEnabled"`
	ChatSessions    int      `json:"chatSessions"`
	DaemonConnected bool     `json:"daemonConnected"`
	DaemonSuspended bool     `json:"daemonSuspended"`
	BotSlugs        []string `json:"botSlugs"`
	BasicModeClean  bool     `json:"basicModeClean"`
}

func init() {
	registerTarget("ade_daemon_bots", openADEDaemonBotsTarget)
}

func openADEDaemonBotsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	bin, err := resolveTestDaemonBinary()
	if err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	seq := daemonSeq.Add(1)
	var ep ipc.Endpoint
	if runtime.GOOS == "windows" {
		ep = ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: fmt.Sprintf(`\\.\pipe\neowarp-ade-tear-%d-%d`, os.Getpid(), seq)}
	} else {
		ep = ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: filepath.Join(dir, fmt.Sprintf("ade-%d.sock", seq))}
	}
	spawner := func(_ context.Context, dataDir string, endpoint ipc.Endpoint) (io.Closer, error) {
		args := []string{"-data-dir", dataDir, "-idle-timeout", "2m"}
		if endpoint.Kind == ipc.TransportNamedPipe {
			args = append(args, "-pipe", endpoint.Address)
		} else {
			args = append(args, "-socket", endpoint.Address)
		}
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "NEOWARP_DISABLE_LIVE_ADAPTERS=1")
		procutil.HideWindow(cmd)
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		return &simpleProcCloser{cmd: cmd, done: done}, nil
	}
	h, err := desktop.NewADEHost(desktop.ADEHostConfig{
		DataDir:       dir,
		WorkspaceRoot: dir,
		DaemonSpawner: spawner,
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	return &adeDaemonBotsTarget{dir: dir, ownDir: ownDir, host: h, ep: ep}, nil
}

type simpleProcCloser struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (c *simpleProcCloser) Close() error {
	if c.cmd == nil || c.cmd.Process == nil {
		return nil
	}
	select {
	case <-c.done:
		return nil
	case <-time.After(1500 * time.Millisecond):
		_ = c.cmd.Process.Kill()
		<-c.done
		return nil
	}
}

func (t *adeDaemonBotsTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a adeDaemonBotsAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "enable_bots":
		t.host.EnableBots(&botsui.CallbackActions{})
		return adeDaemonBotsReply{OK: true}, nil

	case "disable_bots":
		if err := t.host.DisableBots(ctx); err != nil {
			return adeDaemonBotsReply{OK: false, Error: err.Error()}, nil
		}
		return adeDaemonBotsReply{OK: true}, nil

	case "open_chat":
		t.host.OpenChatSession("chat-1", "Chat 1")
		return adeDaemonBotsReply{OK: true}, nil

	case "close_chat":
		t.host.CloseChatSession("chat-1")
		return adeDaemonBotsReply{OK: true}, nil

	case "rpc_bot_create":
		client, err := t.host.EnsureDaemonRunning(ctx, &t.ep)
		if err != nil {
			return adeDaemonBotsReply{OK: false, Error: err.Error()}, nil
		}
		if err := client.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
			"slug":  a.Slug,
			"name":  "Bot " + a.Slug,
			"agent": "codex",
		}, nil); err != nil {
			return adeDaemonBotsReply{OK: false, Error: err.Error()}, nil
		}
		return adeDaemonBotsReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown ade_daemon_bots op %q", a.Op)
	}
}

func (t *adeDaemonBotsTarget) Observe(ctx context.Context) (any, error) {
	diag := t.host.Diagnostics()
	suspended := false
	slugs := []string{}
	if diag.DaemonConnected {
		if client, err := t.host.EnsureDaemonRunning(ctx, &t.ep); err == nil {
			var res struct {
				Bots []struct {
					Slug string `json:"slug"`
				} `json:"bots"`
				Suspended bool `json:"suspended"`
			}
			if client.Call(ctx, rpcv1.MethodBotList, map[string]any{}, &res) == nil {
				suspended = res.Suspended
				for _, b := range res.Bots {
					slugs = append(slugs, b.Slug)
				}
				sort.Strings(slugs)
			}
		}
	}
	return adeDaemonBotsSnap{
		BotsEnabled:     t.host.BotsEnabled(),
		ChatSessions:    diag.ChatSessions,
		DaemonConnected: diag.DaemonConnected,
		DaemonSuspended: suspended,
		BotSlugs:        slugs,
		BasicModeClean:  diag.BasicModeClean,
	}, nil
}

func (t *adeDaemonBotsTarget) Close() error {
	var err error
	if t.host != nil {
		err = t.host.Close(context.Background())
		t.host = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}
