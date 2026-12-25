package desktop

import (
	"context"
	"strings"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func (sh *Shell) swarmStateFor(sessionID string) *swarmui.PanelState {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" {
		return nil
	}
	sh.swarmMu.Lock()
	defer sh.swarmMu.Unlock()
	if sh.swarmStates == nil {
		sh.swarmStates = make(map[string]*swarmui.PanelState)
	}
	if st, ok := sh.swarmStates[sid]; ok {
		return st
	}
	st := swarmui.NewPanelState(sid)
	sh.swarmStates[sid] = st
	return st
}

func (sh *Shell) handleSwarmEvent(sessionID string, snap swarmcore.Snapshot) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" {
		return
	}
	st := sh.swarmStateFor(sid)
	if st == nil {
		return
	}
	sh.postUI(func() {
		st.ApplySnapshot(snap)
		if worker := strings.TrimSpace(st.SelectedWorker.Peek()); worker != "" {
			sh.fetchSwarmWorkerTranscriptAsync(sid, worker)
		}
	})
}

func (sh *Shell) ensureSwarmWatchAsync(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.swarmMu.Lock()
	if sh.swarmWatched == nil {
		sh.swarmWatched = make(map[string]bool)
	}
	if sh.swarmWatched[sid] {
		sh.swarmMu.Unlock()
		return
	}
	sh.swarmWatched[sid] = true
	sh.swarmMu.Unlock()

	st := sh.swarmStateFor(sid)
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			sh.swarmMu.Lock()
			delete(sh.swarmWatched, sid)
			sh.swarmMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var snap swarmcore.Snapshot
		err := client.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": sid}, &snap)
		if err != nil {
			sh.swarmMu.Lock()
			delete(sh.swarmWatched, sid)
			sh.swarmMu.Unlock()
			return
		}
		if snap.HasSwarm && st != nil {
			sh.postUI(func() { st.ApplySnapshot(snap) })
		}
	}()
}

func (sh *Shell) fetchSwarmWorkerTranscriptAsync(sessionID, memberName string) {
	sid := strings.TrimSpace(sessionID)
	worker := strings.TrimSpace(memberName)
	if sh == nil || sid == "" || worker == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	st := sh.swarmStateFor(sid)
	if st == nil {
		return
	}
	sh.swarmMu.Lock()
	if sh.swarmWorkerGen == nil {
		sh.swarmWorkerGen = make(map[string]uint64)
	}
	sh.swarmWorkerGen[sid]++
	gen := sh.swarmWorkerGen[sid]
	sh.swarmMu.Unlock()

	sh.postUI(func() {
		if strings.EqualFold(st.SelectedWorker.Peek(), worker) {
			st.WorkerLoading.Set(true)
		}
	})

	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			sh.postUI(func() { st.WorkerLoading.Set(false) })
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var page swarmcore.WorkerTranscriptPage
		err := client.Call(ctx, rpcv1.MethodChatSwarmWorkerTranscript, map[string]any{
			"session_id": sid,
			"worker_id":  worker,
			"after_step": -1,
			"limit":      250,
		}, &page)

		sh.swarmMu.Lock()
		stale := sh.swarmWorkerGen[sid] != gen
		sh.swarmMu.Unlock()
		if stale {
			return
		}
		sh.postUI(func() {
			st.WorkerLoading.Set(false)
			if err == nil && strings.EqualFold(st.SelectedWorker.Peek(), worker) {
				st.WorkerTranscript.Set(page)
			}
		})
	}()
}

func (sh *Shell) swarmPanelActions(sessionID string) swarmui.Actions {
	sid := strings.TrimSpace(sessionID)
	return swarmui.Actions{
		OnSelectWorker: func(memberName string) {
			sh.fetchSwarmWorkerTranscriptAsync(sid, memberName)
		},
		OnRefreshWorker: func(memberName string) {
			sh.fetchSwarmWorkerTranscriptAsync(sid, memberName)
		},
		OnExportSVG: func(svgContent string) {
			if strings.TrimSpace(svgContent) == "" {
				return
			}
			sh.copyToClipboard(svgContent)
		},
		OnOpenURL: func(dest string) {
			if ui.SafeToOpen(dest) {
				if c := ui.Current(); c != nil {
					c.OpenURL(dest)
				}
			}
		},
	}
}

func (sh *Shell) openSwarmPanel() {
	if sh == nil {
		return
	}
	if sh.activeChatTab != nil {
		if tabID := sh.activeChatTab.Peek(); tabID != "" {
			if sess := sh.ChatSessionForTab(tabID); sess != nil {
				sh.ensureSwarmWatchAsync(sess.SessionID)
			}
		}
	}
	sh.OpenRightSidebar(RightSubagent)
}
