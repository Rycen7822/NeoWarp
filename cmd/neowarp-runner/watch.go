package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

type watchKey struct {
	root  string
	scope workspace.WatchScope
}

type rawWatchEvent struct {
	relPath  string
	overflow bool
	err      error
}

type osWatcher interface {
	Events() <-chan rawWatchEvent
	Close() error
}

type watchManager struct {
	srv    *runnerServer
	nextID atomic.Uint64

	mu      sync.Mutex
	shared  map[watchKey]*sharedWatch
	bySubID map[uint64]*sharedWatch
}

func newWatchManager(srv *runnerServer) *watchManager {
	return &watchManager{
		srv:     srv,
		shared:  make(map[watchKey]*sharedWatch),
		bySubID: make(map[uint64]*sharedWatch),
	}
}

func (wm *watchManager) handleWatchStart(_ context.Context, raw json.RawMessage) (any, error) {
	var p runnerv1.WatchStartParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid watch.start params"}
	}
	if p.Root == "" {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "watch root is required"}
	}
	var scope workspace.WatchScope
	switch p.Scope {
	case "repository":
		scope = workspace.WatchRepository
	case "directory":
		scope = workspace.WatchDirectory
	default:
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid watch scope"}
	}

	absRoot, err := filepath.Abs(p.Root)
	if err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: err.Error()}
	}
	if !info.IsDir() {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "watch root is not a directory"}
	}
	key := watchKey{root: filepath.Clean(absRoot), scope: scope}
	subID := wm.nextID.Add(1)

	wm.mu.Lock()
	sw, ok := wm.shared[key]
	if ok {
		sw.addSub(subID)
		wm.bySubID[subID] = sw
		wm.mu.Unlock()
		return runnerv1.WatchStartResult{WatchID: subID}, nil
	}
	wm.mu.Unlock()

	newSW, err := newSharedWatch(wm, key)
	if err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}

	wm.mu.Lock()
	if existing, raceOK := wm.shared[key]; raceOK {
		existing.addSub(subID)
		wm.bySubID[subID] = existing
		wm.mu.Unlock()
		newSW.stop()
		return runnerv1.WatchStartResult{WatchID: subID}, nil
	}
	newSW.addSub(subID)
	wm.shared[key] = newSW
	wm.bySubID[subID] = newSW
	wm.mu.Unlock()

	newSW.start()
	return runnerv1.WatchStartResult{WatchID: subID}, nil
}

func (wm *watchManager) handleWatchStop(_ context.Context, raw json.RawMessage) (any, error) {
	var p runnerv1.WatchStopParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid watch.stop params"}
	}
	wm.mu.Lock()
	sw := wm.bySubID[p.WatchID]
	if sw == nil {
		wm.mu.Unlock()
		return nil, nil
	}
	delete(wm.bySubID, p.WatchID)
	remaining := sw.removeSub(p.WatchID)
	shouldStop := remaining == 0
	if shouldStop && wm.shared[sw.key] == sw {
		delete(wm.shared, sw.key)
	}
	wm.mu.Unlock()

	if shouldStop {
		sw.stop()
	}
	return nil, nil
}

func (wm *watchManager) activeWatcherCount() int {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	return len(wm.shared)
}

func (wm *watchManager) closeAll() {
	wm.mu.Lock()
	all := make([]*sharedWatch, 0, len(wm.shared))
	for k, sw := range wm.shared {
		all = append(all, sw)
		delete(wm.shared, k)
	}
	wm.bySubID = make(map[uint64]*sharedWatch)
	wm.mu.Unlock()

	for _, sw := range all {
		sw.stop()
	}
}

type sharedWatch struct {
	wm      *watchManager
	key     watchKey
	watcher osWatcher
	matcher *ignoreMatcher

	mu      sync.Mutex
	subs    map[uint64]struct{}
	started bool
	stopCh  chan struct{}
	doneCh  chan struct{}
	once    sync.Once
}

func newSharedWatch(wm *watchManager, key watchKey) (*sharedWatch, error) {
	var matcher *ignoreMatcher
	if key.scope == workspace.WatchRepository {
		matcher = loadIgnoreMatcher(key.root)
	}
	w, err := startOSWatcher(key.root, key.scope, matcher, wm.srv.opts.MaxWatchDirs)
	if err != nil {
		return nil, err
	}
	return &sharedWatch{
		wm:      wm,
		key:     key,
		watcher: w,
		matcher: matcher,
		subs:    make(map[uint64]struct{}),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}, nil
}

func (sw *sharedWatch) addSub(id uint64) {
	sw.mu.Lock()
	sw.subs[id] = struct{}{}
	sw.mu.Unlock()
}

func (sw *sharedWatch) removeSub(id uint64) int {
	sw.mu.Lock()
	delete(sw.subs, id)
	n := len(sw.subs)
	sw.mu.Unlock()
	return n
}

func (sw *sharedWatch) subscriberIDs() []uint64 {
	sw.mu.Lock()
	ids := make([]uint64, 0, len(sw.subs))
	for id := range sw.subs {
		ids = append(ids, id)
	}
	sw.mu.Unlock()
	slices.Sort(ids)
	return ids
}

func (sw *sharedWatch) start() {
	sw.mu.Lock()
	if sw.started {
		sw.mu.Unlock()
		return
	}
	sw.started = true
	sw.mu.Unlock()
	go sw.coalesceLoop()
}

func (sw *sharedWatch) stop() {
	sw.once.Do(func() {
		sw.mu.Lock()
		started := sw.started
		sw.mu.Unlock()
		close(sw.stopCh)
		_ = sw.watcher.Close()
		if started {
			<-sw.doneCh
		}
	})
}

func (sw *sharedWatch) coalesceLoop() {
	defer close(sw.doneCh)

	debounce := sw.wm.srv.opts.WatchDebounce
	maxPaths := sw.wm.srv.opts.MaxCoalescedPaths

	var (
		timer      *time.Timer
		timerC     <-chan time.Time
		dirty      bool
		full       bool
		gitChanged bool
		paths      []string
		pathSet    = make(map[string]struct{})
	)

	flush := func() {
		if !dirty {
			return
		}
		if full {
			if sw.key.scope == workspace.WatchRepository && sw.boundedRescanDetectGit() {
				gitChanged = true
			}
			paths = nil
		} else {
			slices.Sort(paths)
		}
		ids := sw.subscriberIDs()
		for _, id := range ids {
			_ = sw.wm.srv.mux.Notify(context.Background(), runnerv1.MethodWatchEvent, runnerv1.WatchEventParams{
				WatchID:    id,
				Paths:      paths,
				Full:       full,
				GitChanged: gitChanged,
			})
		}
		dirty = false
		full = false
		gitChanged = false
		paths = nil
		clear(pathSet)
	}

	schedule := func() {
		if timer == nil {
			timer = time.NewTimer(debounce)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(debounce)
		timerC = timer.C
	}

	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		select {
		case <-sw.stopCh:
			return
		case <-timerC:
			timerC = nil
			flush()
		case ev, ok := <-sw.watcher.Events():
			if !ok {
				flush()
				return
			}
			if ev.err != nil {
				for _, id := range sw.subscriberIDs() {
					_ = sw.wm.srv.mux.Notify(context.Background(), runnerv1.MethodWatchEvent, runnerv1.WatchEventParams{
						WatchID: id,
						Error:   ev.err.Error(),
					})
				}
				return
			}
			if ev.overflow {
				dirty = true
				full = true
				paths = nil
				clear(pathSet)
				schedule()
				continue
			}

			rel := normalizeWatchRel(ev.relPath)
			if rel == "" {
				continue
			}
			if sw.key.scope == workspace.WatchDirectory && strings.Contains(rel, "/") {
				continue
			}
			if sw.key.scope == workspace.WatchRepository {
				if isGitMetaPath(rel) {
					if isRelevantGitMeta(rel) {
						dirty = true
						gitChanged = true
						schedule()
					}
					continue
				}
				if rel == ".gitignore" {
					sw.matcher = loadIgnoreMatcher(sw.key.root)
				}
				if sw.matcher.Match(rel, false) {
					continue
				}
			}

			dirty = true
			if !full {
				if _, exists := pathSet[rel]; !exists {
					if len(pathSet) >= maxPaths {
						full = true
						paths = nil
						clear(pathSet)
					} else {
						pathSet[rel] = struct{}{}
						paths = append(paths, rel)
					}
				}
			}
			schedule()
		}
	}
}

// boundedRescanDetectGit performs a strictly bounded directory walk on overflow
// (capped at MaxRescanEntries) to confirm repository/git metadata presence.
func (sw *sharedWatch) boundedRescanDetectGit() bool {
	maxEntries := sw.wm.srv.opts.MaxRescanEntries
	visited := 0
	gitFound := false
	_ = filepath.WalkDir(sw.key.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > maxEntries {
			return fs.SkipAll
		}
		rel, relErr := filepath.Rel(sw.key.root, p)
		if relErr != nil || rel == "." {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if slash == ".git" {
			gitFound = true
			return filepath.SkipDir
		}
		if d.IsDir() && sw.matcher.Match(slash, true) {
			return filepath.SkipDir
		}
		return nil
	})
	return gitFound
}

func normalizeWatchRel(rel string) string {
	slash := filepath.ToSlash(rel)
	slash = strings.TrimPrefix(slash, "./")
	slash = strings.TrimPrefix(slash, "/")
	if slash == "" || slash == "." {
		return ""
	}
	return slash
}

func formatWatchError(prefix string, err error) error {
	return fmt.Errorf("%s: %w", prefix, err)
}
