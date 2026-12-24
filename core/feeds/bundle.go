package feeds

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	bundlesDirName       = "feed-bundles"
	maxBundleSingleFile  = 1 << 20
	maxBundleTotalBytes  = 16 << 20
	maxBundleFileEntries = 256
)

var (
	ErrBundleSourceMissing = errors.New("feeds: bundle source directory or file does not exist")
	ErrBundleTooLarge      = errors.New("feeds: bundle exceeds size or file count limit")
)

type BundleStore struct {
	mu      sync.Mutex
	rootDir string
}

func NewBundleStore(dataDir string) *BundleStore {
	return &BundleStore{rootDir: filepath.Join(strings.TrimSpace(dataDir), bundlesDirName)}
}

func (s *BundleStore) RootDir() string {
	if s == nil {
		return ""
	}
	return s.rootDir
}

func (s *BundleStore) BundlePath(hash string) string {
	clean := strings.TrimSpace(hash)
	if s == nil || clean == "" || strings.ContainsAny(clean, `/\..`) {
		return ""
	}
	return filepath.Join(s.rootDir, clean)
}

func (s *BundleStore) SnapshotPath(srcPath string) (hash, bundleDir string, reused bool, err error) {
	clean := strings.TrimSpace(srcPath)
	if clean == "" {
		return "", "", false, ErrBundleSourceMissing
	}
	info, statErr := os.Stat(clean)
	if statErr != nil {
		return "", "", false, fmt.Errorf("%w: %v", ErrBundleSourceMissing, statErr)
	}
	if !info.IsDir() {
		return s.snapshotSingleFile(clean)
	}
	return s.snapshotDir(clean)
}

type bundleFile struct {
	rel  string
	data []byte
}

func (s *BundleStore) snapshotSingleFile(filePath string) (string, string, bool, error) {
	data, err := readBoundedFile(filePath, maxBundleSingleFile)
	if err != nil {
		return "", "", false, err
	}
	return s.commitFiles([]bundleFile{{rel: filepath.Base(filePath), data: data}})
}

func (s *BundleStore) snapshotDir(srcDir string) (string, string, bool, error) {
	var files []bundleFile
	var totalBytes int64
	err := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == "__pycache__" || name == "tmp" || name == ".git" || name == "node_modules" || name == ".venv" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if len(files) >= maxBundleFileEntries {
			return fmt.Errorf("%w: more than %d files", ErrBundleTooLarge, maxBundleFileEntries)
		}
		rel, rerr := filepath.Rel(srcDir, p)
		if rerr != nil {
			return rerr
		}
		data, rerr := readBoundedFile(p, maxBundleSingleFile)
		if rerr != nil {
			return rerr
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleTotalBytes {
			return fmt.Errorf("%w: total bytes exceed %d", ErrBundleTooLarge, maxBundleTotalBytes)
		}
		files = append(files, bundleFile{rel: filepath.ToSlash(rel), data: data})
		return nil
	})
	if err != nil {
		return "", "", false, err
	}
	if len(files) == 0 {
		return "", "", false, ErrBundleSourceMissing
	}
	return s.commitFiles(files)
}

func readBoundedFile(filePath string, limit int64) ([]byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: file %q exceeds %d bytes", ErrBundleTooLarge, filepath.Base(filePath), limit)
	}
	return data, nil
}

func (s *BundleStore) commitFiles(files []bundleFile) (string, string, bool, error) {
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	h := sha256.New()
	for _, f := range files {
		_, _ = io.WriteString(h, f.rel)
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(f.data)
		_, _ = h.Write([]byte{0})
	}
	hash := hex.EncodeToString(h.Sum(nil))[:16]
	bundleDir := filepath.Join(s.rootDir, hash)

	s.mu.Lock()
	defer s.mu.Unlock()
	if info, err := os.Stat(bundleDir); err == nil && info.IsDir() {
		return hash, bundleDir, true, nil
	}
	if err := os.MkdirAll(s.rootDir, 0o755); err != nil {
		return "", "", false, err
	}
	tmpDir, err := os.MkdirTemp(s.rootDir, ".tmp-"+hash+"-")
	if err != nil {
		return "", "", false, err
	}
	cleanupTmp := func() {
		clearReadOnlyTree(tmpDir)
		_ = os.RemoveAll(tmpDir)
	}
	for _, f := range files {
		dst := filepath.Join(tmpDir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			cleanupTmp()
			return "", "", false, err
		}
		if err := os.WriteFile(dst, f.data, 0o444); err != nil {
			cleanupTmp()
			return "", "", false, err
		}
	}
	if err := os.Rename(tmpDir, bundleDir); err != nil {
		cleanupTmp()
		if info, statErr := os.Stat(bundleDir); statErr == nil && info.IsDir() {
			return hash, bundleDir, true, nil
		}
		return "", "", false, err
	}
	return hash, bundleDir, false, nil
}

func (s *BundleStore) GC(referencedHashes map[string]struct{}) (int, error) {
	if s == nil || strings.TrimSpace(s.rootDir) == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		if _, kept := referencedHashes[e.Name()]; kept {
			continue
		}
		target := filepath.Join(s.rootDir, e.Name())
		clearReadOnlyTree(target)
		if err := os.RemoveAll(target); err == nil {
			removed++
		}
	}
	return removed, nil
}

func clearReadOnlyTree(root string) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o755)
		} else {
			_ = os.Chmod(p, 0o644)
		}
		return nil
	})
}

func RewriteCommandForBundle(cmd []string, srcRoot, bundleRoot string, posix bool) []string {
	if len(cmd) == 0 || strings.TrimSpace(srcRoot) == "" || strings.TrimSpace(bundleRoot) == "" {
		return append([]string(nil), cmd...)
	}
	out := make([]string, len(cmd))
	cleanSrc := filepath.Clean(srcRoot)
	cleanDst := filepath.Clean(bundleRoot)
	if posix {
		cleanSrc = path.Clean(strings.TrimSpace(srcRoot))
		cleanDst = path.Clean(strings.TrimSpace(bundleRoot))
	}
	for i, arg := range cmd {
		out[i] = rewritePathArg(arg, cleanSrc, cleanDst, posix)
	}
	return out
}

func rewritePathArg(arg, cleanSrc, cleanDst string, posix bool) string {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return arg
	}
	if posix {
		cleanArg := path.Clean(trimmed)
		if cleanArg == cleanSrc {
			return cleanDst
		}
		prefix := cleanSrc + "/"
		if strings.HasPrefix(cleanArg, prefix) {
			return path.Join(cleanDst, strings.TrimPrefix(cleanArg, prefix))
		}
		return arg
	}
	cleanArg := filepath.Clean(trimmed)
	if strings.EqualFold(cleanArg, cleanSrc) {
		return cleanDst
	}
	rel, err := filepath.Rel(cleanSrc, cleanArg)
	if err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.Join(cleanDst, rel)
	}
	return arg
}

func RewriteOpenUIFeedID(src, oldID, newID string) string {
	oldClean := strings.TrimSpace(oldID)
	newClean := strings.TrimSpace(newID)
	if src == "" || oldClean == "" || newClean == "" || oldClean == newClean {
		return src
	}
	out := src
	for _, pat := range []string{
		fmt.Sprintf(`id: %q`, oldClean),
		fmt.Sprintf(`id:%q`, oldClean),
		fmt.Sprintf(`"id": %q`, oldClean),
		fmt.Sprintf(`"id":%q`, oldClean),
	} {
		repl := strings.Replace(pat, fmt.Sprintf("%q", oldClean), fmt.Sprintf("%q", newClean), 1)
		out = strings.ReplaceAll(out, pat, repl)
	}
	return out
}
