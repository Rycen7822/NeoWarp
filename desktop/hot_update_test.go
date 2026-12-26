package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestHotUpdateDaemonUpgradePollerRetriesOnBusyTOCTOUAndTransientError(t *testing.T) {
	loadGhosttyForTest(t)

	cases := []struct {
		name           string
		firstDrainBusy bool
		firstDrainErr  error
	}{
		{
			name:           "busy_toctou_race",
			firstDrainBusy: true,
		},
		{
			name:          "transient_drain_error",
			firstDrainErr: errors.New("transient drain failure"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var busyTurns atomic.Int32
			busyTurns.Store(1)
			var drainCalls atomic.Int32
			var curHash atomic.Value
			oldHash := strings.Repeat("a", 64)
			newHash := strings.Repeat("b", 64)
			curHash.Store(oldHash)

			var srvConnMu sync.Mutex
			var activeSrvConn net.Conn
			newSrv := func() *ipc.Server {
				s := ipc.NewServer(ipc.ServerConfig{
					Version:    "1.0.0",
					BinaryHash: curHash.Load().(string),
				})
				s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"ok": true}, nil
				})
				s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"ok": true}, nil
				})
				s.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"boards": []any{}}, nil
				})
				s.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"templates": []any{}}, nil
				})
				s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
					return rpcv1.DaemonStatusResult{
						BinaryHash:      curHash.Load().(string),
						ActiveChatTurns: int(busyTurns.Load()),
					}, nil
				})
				s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, _ json.RawMessage) (any, error) {
					call := drainCalls.Add(1)
					if call == 1 {
						if tc.firstDrainErr != nil {
							return nil, tc.firstDrainErr
						}
						if tc.firstDrainBusy {
							return rpcv1.DaemonDrainResult{
								DrainedCleanly:  false,
								Busy:            true,
								ActiveChatTurns: 1,
							}, nil
						}
					}
					curHash.Store(newHash)
					go func() {
						time.Sleep(15 * time.Millisecond)
						srvConnMu.Lock()
						if activeSrvConn != nil {
							_ = activeSrvConn.Close()
						}
						srvConnMu.Unlock()
					}()
					return rpcv1.DaemonDrainResult{
						DrainedCleanly:     true,
						WriterLockReleased: true,
					}, nil
				})
				return s
			}

			sh, err := NewShell(ShellConfig{
				AppVersion:  "1.0.0",
				DataDir:     t.TempDir(),
				ConnFactory: pipeConnFactory,
				DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
					return newFakeDaemonProc(nil), nil
				},
				DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
					cSide, sSide := net.Pipe()
					srvConnMu.Lock()
					activeSrvConn = sSide
					srvConnMu.Unlock()
					srvInst := newSrv()
					go func() {
						_ = srvInst.ServeConn(ctx, sSide)
					}()
					return ipc.NewClient(cSide, cfg), nil
				},
			})
			if err != nil {
				t.Fatalf("NewShell: %v", err)
			}
			defer func() { _ = sh.Close() }()

			hc := sh.HotUpdate()
			hc.mu.Lock()
			hc.daemonPollGap = 30 * time.Millisecond
			hc.stagedDaemonHash = func() (string, error) { return newHash, nil }
			hc.mu.Unlock()

			tt := ui.NewTester(sh.View, 1280, 720)
			tt.Frame()

			sh.ADE().ActivateProjects()
			ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-daemon-upgrade-retry-` + tc.name}
			if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
				t.Fatalf("ConnectDaemon: %v", err)
			}

			dl := time.Now().Add(3 * time.Second)
			for time.Now().Before(dl) {
				tt.Frame()
				if hc.daemonUpgradePending.Peek() {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !hc.daemonUpgradePending.Peek() {
				t.Fatal("expected daemonUpgradePending=true while daemon is busy")
			}

			busyTurns.Store(0)
			dl = time.Now().Add(4 * time.Second)
			for time.Now().Before(dl) {
				tt.Frame()
				if drainCalls.Load() >= 2 && sh.ADE().DaemonBinaryHash() == newHash && !hc.daemonUpgradePending.Peek() {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if drainCalls.Load() < 2 || sh.ADE().DaemonBinaryHash() != newHash || hc.daemonUpgradePending.Peek() {
				t.Fatalf(
					"expected poller to stay alive and retry drain after %s: drains=%d hash=%q pending=%v",
					tc.name, drainCalls.Load(), sh.ADE().DaemonBinaryHash(), hc.daemonUpgradePending.Peek(),
				)
			}
		})
	}
}
