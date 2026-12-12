//go:build linux

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const inotifyMask = syscall.IN_MODIFY |
	syscall.IN_ATTRIB |
	syscall.IN_CLOSE_WRITE |
	syscall.IN_MOVED_FROM |
	syscall.IN_MOVED_TO |
	syscall.IN_CREATE |
	syscall.IN_DELETE |
	syscall.IN_DELETE_SELF |
	syscall.IN_MOVE_SELF

type linuxInotifyWatcher struct {
	root    string
	scope   workspace.WatchScope
	matcher *ignoreMatcher
	maxDirs int

	file   *os.File
	events chan rawWatchEvent

	mu     sync.Mutex
	wdPath map[int]string
	pathWD map[string]int
	closed bool
	done   chan struct{}
}

func startOSWatcher(
	root string,
	scope workspace.WatchScope,
	matcher *ignoreMatcher,
	maxDirs int,
) (osWatcher, error) {
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		return nil, formatWatchError("inotify_init1", err)
	}
	w := &linuxInotifyWatcher{
		root:    root,
		scope:   scope,
		matcher: matcher,
		maxDirs: maxDirs,
		file:    os.NewFile(uintptr(fd), "inotify"),
		events:  make(chan rawWatchEvent, 128),
		wdPath:  make(map[int]string),
		pathWD:  make(map[string]int),
		done:    make(chan struct{}),
	}
	overflow, err := w.registerInitialWatches()
	if err != nil {
		_ = w.file.Close()
		return nil, err
	}
	if overflow {
		w.emit(rawWatchEvent{overflow: true})
	}
	go w.readLoop()
	return w, nil
}

func (w *linuxInotifyWatcher) Events() <-chan rawWatchEvent { return w.events }

func (w *linuxInotifyWatcher) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()
	err := w.file.Close()
	<-w.done
	return err
}

func (w *linuxInotifyWatcher) registerInitialWatches() (bool, error) {
	if w.scope == workspace.WatchDirectory {
		if err := w.addWatchDir(w.root, ""); err != nil {
			return false, err
		}
		return false, nil
	}

	overflow := false
	err := filepath.WalkDir(w.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(w.root, p)
		if err != nil {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if slash == "." {
			slash = ""
		}
		if slash != "" && isGitMetaPath(slash) {
			if !shouldWatchGitDir(slash) {
				return filepath.SkipDir
			}
		} else if slash != "" && w.matcher.Match(slash, true) {
			return filepath.SkipDir
		}
		if w.watchCount() >= w.maxDirs {
			overflow = true
			return filepath.SkipDir
		}
		if err := w.addWatchDir(p, slash); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				overflow = true
				return fs.SkipAll
			}
			return nil
		}
		return nil
	})
	return overflow, err
}

func shouldWatchGitDir(relSlash string) bool {
	return relSlash == ".git" ||
		relSlash == ".git/refs" ||
		strings.HasPrefix(relSlash, ".git/refs/")
}

func (w *linuxInotifyWatcher) watchCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.wdPath)
}

func (w *linuxInotifyWatcher) addWatchDir(absDir, relSlash string) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return os.ErrClosed
	}
	if _, exists := w.pathWD[relSlash]; exists {
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()

	// Use SyscallConn instead of w.file.Fd() so the inotify fd stays in
	// non-blocking runtime-netpoller mode and Close() reliably wakes Read().
	rc, err := w.file.SyscallConn()
	if err != nil {
		return err
	}
	var (
		wd     int
		addErr error
	)
	if ctrlErr := rc.Control(func(fd uintptr) {
		wd, addErr = syscall.InotifyAddWatch(int(fd), absDir, inotifyMask)
	}); ctrlErr != nil {
		return ctrlErr
	}
	if addErr != nil {
		return addErr
	}
	w.mu.Lock()
	w.wdPath[wd] = relSlash
	w.pathWD[relSlash] = wd
	w.mu.Unlock()
	return nil
}

func (w *linuxInotifyWatcher) readLoop() {
	defer close(w.done)
	defer close(w.events)

	buf := make([]byte, 32*1024)
	for {
		n, err := w.file.Read(buf)
		if err != nil {
			if errors.Is(err, os.ErrClosed) {
				return
			}
			w.mu.Lock()
			closed := w.closed
			w.mu.Unlock()
			if closed {
				return
			}
			w.emit(rawWatchEvent{err: err})
			return
		}
		offset := 0
		for offset+syscall.SizeofInotifyEvent <= n {
			raw := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[offset]))
			offset += syscall.SizeofInotifyEvent
			nameLen := int(raw.Len)
			if offset+nameLen > n {
				break
			}
			name := ""
			if nameLen > 0 {
				name = string(bytes.TrimRight(buf[offset:offset+nameLen], "\x00"))
			}
			offset += nameLen

			if raw.Mask&syscall.IN_Q_OVERFLOW != 0 {
				w.emit(rawWatchEvent{overflow: true})
				continue
			}

			w.mu.Lock()
			dirRel, ok := w.wdPath[int(raw.Wd)]
			if raw.Mask&syscall.IN_IGNORED != 0 && ok {
				delete(w.wdPath, int(raw.Wd))
				delete(w.pathWD, dirRel)
			}
			w.mu.Unlock()
			if !ok {
				continue
			}

			rel := name
			if dirRel != "" && name != "" {
				rel = dirRel + "/" + name
			} else if dirRel != "" {
				rel = dirRel
			}

			if w.scope == workspace.WatchRepository &&
				raw.Mask&syscall.IN_ISDIR != 0 &&
				raw.Mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0 &&
				rel != "" {
				w.watchNewSubtree(rel)
			}
			if rel != "" {
				w.emit(rawWatchEvent{relPath: rel})
			}
		}
	}
}

func (w *linuxInotifyWatcher) watchNewSubtree(relSlash string) {
	if isGitMetaPath(relSlash) && !shouldWatchGitDir(relSlash) {
		return
	}
	if !isGitMetaPath(relSlash) && w.matcher.Match(relSlash, true) {
		return
	}
	absStart := filepath.Join(w.root, filepath.FromSlash(relSlash))
	_ = filepath.WalkDir(absStart, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(w.root, p)
		if relErr != nil {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if !isGitMetaPath(slash) && w.matcher.Match(slash, true) {
			return filepath.SkipDir
		}
		if w.watchCount() >= w.maxDirs {
			w.emit(rawWatchEvent{overflow: true})
			return fs.SkipAll
		}
		if addErr := w.addWatchDir(p, slash); errors.Is(addErr, syscall.ENOSPC) {
			w.emit(rawWatchEvent{overflow: true})
			return fs.SkipAll
		}
		return nil
	})
}

func (w *linuxInotifyWatcher) emit(ev rawWatchEvent) {
	select {
	case w.events <- ev:
	default:
		// Channel full -> collapse to overflow so no changes are silently lost.
		select {
		case w.events <- rawWatchEvent{overflow: true}:
		default:
		}
	}
}
