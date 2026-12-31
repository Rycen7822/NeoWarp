package blueprint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Watcher implements Symphony-style Last-Known-Good hot reloading for a Factory tree.
type Watcher struct {
	rootDir  string
	compiler *Compiler

	mu          sync.RWMutex
	stamp       string
	current     *FrozenBlueprint
	diagnostics []Diagnostic
}

// NewWatcher creates an LKG blueprint watcher for rootDir using compiler.
func NewWatcher(rootDir string, compiler *Compiler) *Watcher {
	if compiler == nil {
		compiler = NewCompiler(CompileOptions{})
	}
	return &Watcher{
		rootDir:  rootDir,
		compiler: compiler,
	}
}

// Load performs the initial compilation and stores the frozen blueprint as Last-Known-Good.
func (w *Watcher) Load(ctx context.Context) (*CompileResult, error) {
	stamp, err := computeFactoryTreeStamp(w.rootDir)
	if err != nil {
		return nil, err
	}
	res, err := w.compiler.CompileDir(ctx, w.rootDir)
	w.mu.Lock()
	if res != nil {
		w.diagnostics = append([]Diagnostic(nil), res.Diagnostics...)
	}
	if err == nil && res != nil && res.Blueprint != nil {
		w.current = res.Blueprint
		w.stamp = stamp
	}
	w.mu.Unlock()
	return res, err
}

// Reload recompiles only when files changed, atomically swapping LKG only on valid compile.
func (w *Watcher) Reload(ctx context.Context) (bool, *CompileResult, error) {
	stamp, err := computeFactoryTreeStamp(w.rootDir)
	if err != nil {
		return false, nil, err
	}

	w.mu.RLock()
	same := w.current != nil && stamp == w.stamp
	cur := w.current
	prevDiags := append([]Diagnostic(nil), w.diagnostics...)
	w.mu.RUnlock()
	if same {
		return false, &CompileResult{Blueprint: cur, Diagnostics: prevDiags}, nil
	}

	res, err := w.compiler.CompileDir(ctx, w.rootDir)
	w.mu.Lock()
	defer w.mu.Unlock()
	if res != nil {
		w.diagnostics = append([]Diagnostic(nil), res.Diagnostics...)
	}
	if err != nil || res == nil || res.Blueprint == nil {
		return false, res, err
	}
	w.current = res.Blueprint
	w.stamp = stamp
	return true, res, nil
}

// Current returns the immutable Last-Known-Good FrozenBlueprint pointer.
func (w *Watcher) Current() *FrozenBlueprint {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.current
}

// LastDiagnostics returns a copy of diagnostics from the most recent compile attempt.
func (w *Watcher) LastDiagnostics() []Diagnostic {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]Diagnostic(nil), w.diagnostics...)
}

func computeFactoryTreeStamp(rootDir string) (string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", err
	}
	if err := rejectSymlink(absRoot); err != nil {
		return "", err
	}

	type fileMeta struct {
		rel  string
		path string
		size int64
		mod  int64
	}
	var files []fileMeta
	err = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if isSymlinkOrReparse(d.Type()) {
			return fmt.Errorf("%w: %s", ErrSymlinkRejected, p)
		}
		if d.IsDir() {
			if p != absRoot && (d.Name() == ".git" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return err
		}
		files = append(files, fileMeta{
			rel:  filepath.ToSlash(rel),
			path: p,
			size: info.Size(),
			mod:  info.ModTime().UnixNano(),
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })

	h := sha256.New()
	for _, fm := range files {
		raw, err := os.ReadFile(fm.path)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(raw)
		fmt.Fprintf(h, "%s:%d:%d:%x\n", fm.rel, fm.size, fm.mod, sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
