package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const defaultFallbackPollInterval = 200 * time.Millisecond

type fileStamp struct {
	modUnix int64
	size    int64
	mode    fs.FileMode
	isDir   bool
}

type fallbackWatcher struct {
	root         string
	scope        workspace.WatchScope
	matcher      *ignoreMatcher
	maxDirs      int
	pollInterval time.Duration

	events chan rawWatchEvent
	stopCh chan struct{}
	done   chan struct{}
	once   sync.Once
}

func startFallbackWatcher(
	root string,
	scope workspace.WatchScope,
	matcher *ignoreMatcher,
	maxDirs int,
	pollInterval time.Duration,
) (*fallbackWatcher, error) {
	if pollInterval <= 0 {
		pollInterval = defaultFallbackPollInterval
	}
	resolvedRoot := root
	if evalRoot, err := filepath.EvalSymlinks(root); err == nil && evalRoot != "" {
		resolvedRoot = evalRoot
	}
	w := &fallbackWatcher{
		root:         resolvedRoot,
		scope:        scope,
		matcher:      matcher,
		maxDirs:      maxDirs,
		pollInterval: pollInterval,
		events:       make(chan rawWatchEvent, 128),
		stopCh:       make(chan struct{}),
		done:         make(chan struct{}),
	}
	// Take the baseline snapshot synchronously before returning so immediate
	// filesystem mutations after watch.start cannot race ahead of polling.
	prev, overflow := w.snapshot()
	if overflow {
		w.emit(rawWatchEvent{overflow: true})
	}
	go w.loop(prev, overflow)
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

func (w *fallbackWatcher) loop(prev map[string]fileStamp, prevOverflow bool) {
	defer close(w.done)
	defer close(w.events)

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			cur, overflow := w.snapshot()
			if overflow {
				if !prevOverflow || !maps.Equal(prev, cur) {
					if !w.emit(rawWatchEvent{overflow: true}) {
						return
					}
				}
				prev = cur
				prevOverflow = true
				continue
			}
			prevOverflow = false

			var changed []string
			for p, st := range cur {
				if old, ok := prev[p]; !ok || old != st {
					changed = append(changed, p)
				}
			}
			for p := range prev {
				if _, ok := cur[p]; !ok {
					changed = append(changed, p)
				}
			}
			prev = cur
			if len(changed) == 0 {
				continue
			}
			if len(changed) > cap(w.events) {
				if !w.emit(rawWatchEvent{overflow: true}) {
					return
				}
				continue
			}
			slices.Sort(changed)
			for _, p := range changed {
				if !w.emit(rawWatchEvent{relPath: p}) {
					return
				}
			}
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
			if info.IsDir() {
				// Record direct subdirectory presence, type, and mode without
				// mtime/size so nested descendant writes do not trigger
				// spurious directory-scope events.
				out[e.Name()] = fileStamp{
					mode:  info.Mode(),
					isDir: true,
				}
				continue
			}
			out[e.Name()] = fileStamp{
				modUnix: info.ModTime().UnixNano(),
				size:    info.Size(),
				mode:    info.Mode(),
			}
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
				if !shouldWatchGitDir(slash) {
					return filepath.SkipDir
				}
				return nil
			}
			if w.matcher.Match(slash, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if isGitMetaPath(slash) && !isRelevantGitMeta(slash) {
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
		out[slash] = fileStamp{
			modUnix: info.ModTime().UnixNano(),
			size:    info.Size(),
			mode:    info.Mode(),
		}
		return nil
	})
	return out, overflow
}

func shouldWatchGitDir(relSlash string) bool {
	return relSlash == ".git" ||
		relSlash == ".git/refs" ||
		strings.HasPrefix(relSlash, ".git/refs/")
}

func (w *fallbackWatcher) emit(ev rawWatchEvent) bool {
	select {
	case <-w.stopCh:
		return false
	default:
	}
	select {
	case w.events <- ev:
		return true
	case <-w.stopCh:
		return false
	}
}
