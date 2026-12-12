//go:build !linux && !windows

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

type fileStamp struct {
	modUnix int64
	size    int64
}

type fallbackWatcher struct {
	root    string
	scope   workspace.WatchScope
	matcher *ignoreMatcher
	maxDirs int

	events chan rawWatchEvent
	stopCh chan struct{}
	done   chan struct{}
	once   sync.Once
}

func startOSWatcher(
	root string,
	scope workspace.WatchScope,
	matcher *ignoreMatcher,
	maxDirs int,
) (osWatcher, error) {
	w := &fallbackWatcher{
		root:    root,
		scope:   scope,
		matcher: matcher,
		maxDirs: maxDirs,
		events:  make(chan rawWatchEvent, 128),
		stopCh:  make(chan struct{}),
		done:    make(chan struct{}),
	}
	go w.loop()
	return w, nil
}

func (w *fallbackWatcher) Events() <-chan rawWatchEvent { return w.events }

func (w *fallbackWatcher) Close() error {
	w.once.Do(func() {
		close(w.stopCh)
		<-w.done
	})
	return nil
}

func (w *fallbackWatcher) loop() {
	defer close(w.done)
	defer close(w.events)

	prev, _ := w.snapshot()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			cur, overflow := w.snapshot()
			if overflow {
				w.emit(rawWatchEvent{overflow: true})
				prev = cur
				continue
			}
			for p, st := range cur {
				if old, ok := prev[p]; !ok || old != st {
					w.emit(rawWatchEvent{relPath: p})
				}
			}
			for p := range prev {
				if _, ok := cur[p]; !ok {
					w.emit(rawWatchEvent{relPath: p})
				}
			}
			prev = cur
		}
	}
}

func (w *fallbackWatcher) snapshot() (map[string]fileStamp, bool) {
	out := make(map[string]fileStamp)
	if w.scope == workspace.WatchDirectory {
		entries, err := os.ReadDir(w.root)
		if err != nil {
			return out, false
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			out[e.Name()] = fileStamp{modUnix: info.ModTime().UnixNano(), size: info.Size()}
		}
		return out, false
	}

	limit := w.maxDirs * 4
	if limit <= 0 {
		limit = 10_000
	}
	count := 0
	overflow := false
	_ = filepath.WalkDir(w.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(w.root, p)
		if relErr != nil || rel == "." {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if d.IsDir() {
			if isGitMetaPath(slash) {
				if slash != ".git" && slash != ".git/refs" {
					return filepath.SkipDir
				}
				return nil
			}
			if w.matcher.Match(slash, true) {
				return filepath.SkipDir
			}
			return nil
		}
		count++
		if count > limit {
			overflow = true
			return fs.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out[slash] = fileStamp{modUnix: info.ModTime().UnixNano(), size: info.Size()}
		return nil
	})
	return out, overflow
}

func (w *fallbackWatcher) emit(ev rawWatchEvent) {
	select {
	case w.events <- ev:
	default:
	}
}
