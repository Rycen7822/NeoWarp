package feeds

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	bundlesDirName       = "feed-bundles"
	maxBundleSingleFile  = 1 << 20
	maxBundleTotalBytes  = 16 << 20
	maxBundleFileEntries = 256
	orphanTmpMaxAge      = time.Minute
)

var (
	ErrBundleSourceMissing = errors.New("feeds: bundle source directory or file does not exist")
	ErrBundleTooLarge      = errors.New("feeds: bundle exceeds size or file count limit")
	ErrBundleSymlink       = errors.New("feeds: bundle source cannot be a symlink")
)

type BundleStore struct {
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

func isValidBundleHash(hash string) bool {
	if len(hash) != 16 {
		return false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (s *BundleStore) BundlePath(hash string) string {
	clean := strings.TrimSpace(hash)
	if s == nil || strings.TrimSpace(s.rootDir) == "" || !isValidBundleHash(clean) {
		return ""
	}
	return filepath.Join(s.rootDir, clean)
}

func (s *BundleStore) SnapshotPath(srcPath string) (hash, bundleDir string, reused bool, err error) {
	if s == nil || strings.TrimSpace(s.rootDir) == "" {
		return "", "", false, ErrBundleSourceMissing
	}
	clean := strings.TrimSpace(srcPath)
	if clean == "" {
		return "", "", false, ErrBundleSourceMissing
	}
	info, statErr := os.Lstat(clean)
	if statErr != nil {
		return "", "", false, fmt.Errorf("%w: %v", ErrBundleSourceMissing, statErr)
	}
	if pathguard.IsSymlinkOrReparsePoint(info) {
		return "", "", false, fmt.Errorf("%w: %s", ErrBundleSymlink, filepath.Base(clean))
	}
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return "", "", false, ErrBundleSourceMissing
		}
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
		if p != srcDir && d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil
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

func bundleMatchesFiles(bundleDir string, files []bundleFile) bool {
	seen := 0
	expected := make(map[string][]byte, len(files))
	for _, f := range files {
		expected[f.rel] = f.data
	}
	err := filepath.WalkDir(bundleDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("non-regular entry")
		}
		rel, rerr := filepath.Rel(bundleDir, p)
		if rerr != nil {
			return rerr
		}
		want, ok := expected[filepath.ToSlash(rel)]
		if !ok {
			return errors.New("unexpected entry")
		}
		got, rerr := os.ReadFile(p)
		if rerr != nil || !bytes.Equal(got, want) {
			return errors.New("content mismatch")
		}
		seen++
		return nil
	})
	return err == nil && seen == len(files)
}

func quarantineAndRemove(rootDir, target string) error {
	trash := filepath.Join(rootDir, ".gc-"+filepath.Base(target)+"-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.Rename(target, trash); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	clearReadOnlyTree(trash)
	return os.RemoveAll(trash)
}

func (s *BundleStore) commitFiles(files []bundleFile) (string, string, bool, error) {
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	h := sha256.New()
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(files)))
	_, _ = h.Write(lenBuf[:])
	for _, f := range files {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(f.rel)))
		_, _ = h.Write(lenBuf[:])
		_, _ = io.WriteString(h, f.rel)
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(f.data)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(f.data)
	}
	hash := hex.EncodeToString(h.Sum(nil))[:16]
	bundleDir := filepath.Join(s.rootDir, hash)

	unlock := pathguard.LockPath(s.rootDir)
	defer unlock()
	if info, err := os.Stat(bundleDir); err == nil {
		if info.IsDir() && bundleMatchesFiles(bundleDir, files) {
			return hash, bundleDir, true, nil
		}
		if rerr := quarantineAndRemove(s.rootDir, bundleDir); rerr != nil {
			return "", "", false, rerr
		}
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
		if info, statErr := os.Stat(bundleDir); statErr == nil && info.IsDir() && bundleMatchesFiles(bundleDir, files) {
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
	unlock := pathguard.LockPath(s.rootDir)
	defer unlock()
	entries, err := os.ReadDir(s.rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	var errs []error
	now := time.Now()
	for _, e := range entries {
		name := e.Name()
		target := filepath.Join(s.rootDir, name)
		if strings.HasPrefix(name, ".gc-") {
			clearReadOnlyTree(target)
			_ = os.RemoveAll(target)
			continue
		}
		if strings.HasPrefix(name, ".tmp-") {
			if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) >= orphanTmpMaxAge {
				clearReadOnlyTree(target)
				_ = os.RemoveAll(target)
			}
			continue
		}
		if !e.IsDir() {
			continue
		}
		if _, kept := referencedHashes[name]; kept {
			continue
		}
		if rerr := quarantineAndRemove(s.rootDir, target); rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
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
		if cleanSrc == "/" {
			prefix = "/"
		}
		if strings.HasPrefix(cleanArg, prefix) {
			return path.Join(cleanDst, strings.TrimPrefix(cleanArg, prefix))
		}
		return arg
	}
	if strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(cleanSrc, "-") {
		return arg
	}
	cleanArg := filepath.Clean(trimmed)
	if !filepath.IsAbs(cleanSrc) {
		if cleanSrc == "." {
			if trimmed == "." {
				return cleanDst
			}
			if strings.HasPrefix(trimmed, "./") || strings.HasPrefix(trimmed, `.\`) {
				rel := strings.TrimPrefix(strings.TrimPrefix(trimmed, "./"), `.\`)
				if rel != "" && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
					!strings.HasPrefix(rel, "../") {
					return filepath.Join(cleanDst, filepath.Clean(rel))
				}
			}
			return arg
		}
	}
	caseInsensitive := runtime.GOOS == "windows"
	if sameHostPath(cleanArg, cleanSrc, caseInsensitive) {
		return cleanDst
	}
	sep := string(filepath.Separator)
	prefix := cleanSrc
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	if hasHostPathPrefix(cleanArg, prefix, caseInsensitive) {
		rel := cleanArg[len(prefix):]
		if rel != "" && rel != "." {
			return filepath.Join(cleanDst, rel)
		}
	}
	return arg
}

func sameHostPath(a, b string, caseInsensitive bool) bool {
	if caseInsensitive {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func hasHostPathPrefix(s, prefix string, caseInsensitive bool) bool {
	if len(s) < len(prefix) {
		return false
	}
	if caseInsensitive {
		return strings.EqualFold(s[:len(prefix)], prefix)
	}
	return strings.HasPrefix(s, prefix)
}

func RewriteOpenUIFeedID(src, oldID, newID string) string {
	oldClean := strings.TrimSpace(oldID)
	newClean := strings.TrimSpace(newID)
	if src == "" || oldClean == "" || newClean == "" || oldClean == newClean {
		return src
	}
	oldQ := fmt.Sprintf("%q", oldClean)
	newQ := fmt.Sprintf("%q", newClean)
	out := src
	for _, prefix := range []string{
		"id: ",
		"id:",
		`"id": `,
		`"id":`,
		"feed_id: ",
		"feed_id:",
		`"feed_id": `,
		`"feed_id":`,
	} {
		out = strings.ReplaceAll(out, prefix+oldQ, prefix+newQ)
	}
	return out
}
