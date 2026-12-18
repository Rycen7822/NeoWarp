package textindex

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	cacheMagic     = "NWTIDX01"
	cacheVersion   = uint32(2)
	headerBytes    = 8 + 4 + 4 + 4
	maxCacheBytes  = 256 << 20
	maxPostingList = 1_000_000
)

var (
	errCacheOptionsChanged = errors.New("textindex: cache options changed")
	cacheLocksMu           sync.Mutex
	cacheLocks             = make(map[string]*sync.Mutex)
)

func cacheLockFor(cachePath string) *sync.Mutex {
	key := filepath.Clean(cachePath)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	cacheLocksMu.Lock()
	mu := cacheLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		cacheLocks[key] = mu
	}
	cacheLocksMu.Unlock()
	return mu
}

// Default indexing and search bounds.
const (
	DefaultMaxFileBytes      int64 = 1 << 20   // 1 MiB per file
	DefaultMaxTotalBytes     int64 = 128 << 20 // 128 MiB per workspace scan
	DefaultMaxIndexedFiles         = 50_000
	DefaultMaxMatches              = 200
	DefaultMaxMatchesPerFile       = 25
)

// Sentinel errors returned by textindex operations.
var (
	ErrInvalidWorkspace = errors.New("textindex: invalid workspace root")
	ErrCorruptCache     = errors.New("textindex: corrupt cache file")
	ErrEmptyQuery       = errors.New("textindex: query is required")
)

// Options configures per-workspace on-demand indexing and cache persistence.
type Options struct {
	// CacheDir stores per-workspace cache files. When empty, defaults to
	// <workspaceRoot>/.neowarp/cache.
	CacheDir string
	// MaxFileBytes skips any file larger than this threshold (default 1 MiB).
	MaxFileBytes int64
	// MaxTotalBytes bounds total bytes read during one build (default 128 MiB).
	MaxTotalBytes int64
	// MaxIndexedFiles bounds indexed file count (default 50,000).
	MaxIndexedFiles int
	// RespectGitIgnore skips files matching .gitignore rules (default true).
	RespectGitIgnore *bool
}

func (o Options) normalize(root string) normalizedOptions {
	maxFile := o.MaxFileBytes
	if maxFile <= 0 {
		maxFile = DefaultMaxFileBytes
	}
	maxTotal := o.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = DefaultMaxTotalBytes
	}
	maxFiles := o.MaxIndexedFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxIndexedFiles
	}
	cacheDir := strings.TrimSpace(o.CacheDir)
	if cacheDir == "" {
		cacheDir = filepath.Join(root, ".neowarp", "cache")
	}
	respectGitIgnore := true
	if o.RespectGitIgnore != nil {
		respectGitIgnore = *o.RespectGitIgnore
	}
	return normalizedOptions{
		cacheDir:         filepath.Clean(cacheDir),
		maxFileBytes:     maxFile,
		maxTotalBytes:    maxTotal,
		maxIndexedFiles:  maxFiles,
		respectGitIgnore: respectGitIgnore,
	}
}

type normalizedOptions struct {
	cacheDir         string
	maxFileBytes     int64
	maxTotalBytes    int64
	maxIndexedFiles  int
	respectGitIgnore bool
}

// IndexedFile records metadata for one indexed text file.
type IndexedFile struct {
	RelPath     string
	Size        int64
	ModTimeNano int64
}

// BuildStats summarizes an on-demand load, build, or corruption recovery.
type BuildStats struct {
	CachePath        string
	IndexedFiles     int
	SkippedBinary    int
	SkippedTooLarge  int
	SkippedIgnored   int
	UniqueTrigrams   int
	LoadedFromCache  bool
	Rebuilt          bool
	RecoveredCorrupt bool
}

// SearchOptions configures one text query against the index.
type SearchOptions struct {
	CaseSensitive     bool
	MaxMatches        int
	MaxMatchesPerFile int
	// VerifyFresh checks workspace file metadata and rebuilds on demand when
	// files changed since the last build.
	VerifyFresh bool
}

// Match represents one exact verified text match inside an indexed file.
type Match struct {
	Path     string
	Line     int
	Column   int
	LineText string
}

// SearchResult returns matches and diagnostics for one query.
type SearchResult struct {
	Matches        []Match
	CandidateFiles int
	Truncated      bool
	Stats          BuildStats
}

// CachePath returns the deterministic per-workspace cache file path under cacheDir.
func CachePath(cacheDir, workspaceRoot string) string {
	cleanRoot := filepath.Clean(workspaceRoot)
	sum := sha256.Sum256([]byte(cleanRoot))
	name := "textindex-" + hex.EncodeToString(sum[:8]) + ".nwtidx"
	return filepath.Join(filepath.Clean(cacheDir), name)
}

type trigram [3]byte

// Index is an on-demand per-workspace inverted trigram text index.
// It runs zero background goroutines and performs all work synchronously
// during LoadOrBuild, Rebuild, or Search calls.
type Index struct {
	mu        sync.RWMutex
	root      string
	opts      normalizedOptions
	cachePath string
	files     []IndexedFile
	postings  map[trigram][]uint32
	loaded    bool
}

// Open binds an Index handle to workspaceRoot without launching any background
// work or touching disk until LoadOrBuild, Rebuild, or Search is invoked.
func Open(workspaceRoot string, opts Options) (*Index, error) {
	trimmed := strings.TrimSpace(workspaceRoot)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty path", ErrInvalidWorkspace)
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrInvalidWorkspace, absRoot)
	}
	norm := opts.normalize(absRoot)
	return &Index{
		root:      absRoot,
		opts:      norm,
		cachePath: CachePath(norm.cacheDir, absRoot),
	}, nil
}

// Root returns the cleaned absolute workspace root path.
func (idx *Index) Root() string { return idx.root }

// CacheFilePath returns the persisted cache file path for this workspace.
func (idx *Index) CacheFilePath() string { return idx.cachePath }

// LoadOrBuild loads the persisted cache if valid and fresh, or rebuilds on
// demand. If the cache file is corrupt, it is safely deleted and rebuilt.
func (idx *Index) LoadOrBuild(ctx context.Context) (BuildStats, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.loadOrBuildLocked(ctx, true)
}

// Rebuild unconditionally rescans the workspace and atomically persists a
// fresh cache file.
func (idx *Index) Rebuild(ctx context.Context) (BuildStats, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return idx.rebuildLocked(ctx, false)
}

// Search queries the on-demand index, automatically loading/recovering the
// cache as needed and verifying exact line/column matches from candidate files.
func (idx *Index) Search(
	ctx context.Context,
	query string,
	opts SearchOptions,
) (SearchResult, error) {
	if query == "" {
		return SearchResult{}, ErrEmptyQuery
	}
	if err := ctx.Err(); err != nil {
		return SearchResult{}, err
	}

	idx.mu.Lock()
	var stats BuildStats
	var err error
	if !idx.loaded || opts.VerifyFresh {
		stats, err = idx.loadOrBuildLocked(ctx, opts.VerifyFresh)
		if err != nil {
			idx.mu.Unlock()
			return SearchResult{}, err
		}
	} else {
		stats = BuildStats{
			CachePath:       idx.cachePath,
			IndexedFiles:    len(idx.files),
			UniqueTrigrams:  len(idx.postings),
			LoadedFromCache: true,
		}
	}

	candidates := idx.candidateFilePathsLocked(query)
	idx.mu.Unlock()

	maxMatches := opts.MaxMatches
	if maxMatches <= 0 {
		maxMatches = DefaultMaxMatches
	}
	maxPerFile := opts.MaxMatchesPerFile
	if maxPerFile <= 0 {
		maxPerFile = DefaultMaxMatchesPerFile
	}

	needle := query
	if !opts.CaseSensitive {
		needle = strings.ToLower(query)
	}

	var matches []Match
	truncated := false

	for _, relPath := range candidates {
		if err := ctx.Err(); err != nil {
			return SearchResult{}, err
		}
		absPath := filepath.Join(idx.root, filepath.FromSlash(relPath))
		fileMatches, err := scanFileMatches(
			absPath,
			relPath,
			needle,
			opts.CaseSensitive,
			idx.opts.maxFileBytes,
			maxPerFile,
		)
		if err != nil {
			continue
		}
		for _, m := range fileMatches {
			if len(matches) >= maxMatches {
				truncated = true
				break
			}
			matches = append(matches, m)
		}
		if truncated {
			break
		}
	}

	return SearchResult{
		Matches:        matches,
		CandidateFiles: len(candidates),
		Truncated:      truncated,
		Stats:          stats,
	}, nil
}

func (idx *Index) loadOrBuildLocked(ctx context.Context, checkFresh bool) (BuildStats, error) {
	if err := ctx.Err(); err != nil {
		return BuildStats{}, err
	}

	if !idx.loaded {
		files, postings, err := readCacheFile(idx.cachePath, idx.root, idx.opts)
		switch {
		case err == nil:
			idx.files = files
			idx.postings = postings
			idx.loaded = true
			if !checkFresh {
				return BuildStats{
					CachePath:       idx.cachePath,
					IndexedFiles:    len(idx.files),
					UniqueTrigrams:  len(idx.postings),
					LoadedFromCache: true,
				}, nil
			}
			fresh, freshErr := idx.isManifestFreshLocked(ctx)
			if freshErr != nil {
				return BuildStats{}, freshErr
			}
			if fresh {
				return BuildStats{
					CachePath:       idx.cachePath,
					IndexedFiles:    len(idx.files),
					UniqueTrigrams:  len(idx.postings),
					LoadedFromCache: true,
				}, nil
			}
			return idx.rebuildLocked(ctx, false)

		case errors.Is(err, os.ErrNotExist), errors.Is(err, errCacheOptionsChanged):
			return idx.rebuildLocked(ctx, false)

		case errors.Is(err, ErrCorruptCache):
			cacheMu := cacheLockFor(idx.cachePath)
			cacheMu.Lock()
			_ = os.Remove(idx.cachePath)
			cacheMu.Unlock()
			return idx.rebuildLocked(ctx, true)

		default:
			cacheMu := cacheLockFor(idx.cachePath)
			cacheMu.Lock()
			_ = os.Remove(idx.cachePath)
			cacheMu.Unlock()
			return idx.rebuildLocked(ctx, true)
		}
	}

	if _, statErr := os.Stat(idx.cachePath); errors.Is(statErr, os.ErrNotExist) {
		return idx.rebuildLocked(ctx, false)
	}
	if checkFresh {
		fresh, err := idx.isManifestFreshLocked(ctx)
		if err != nil {
			return BuildStats{}, err
		}
		if !fresh {
			return idx.rebuildLocked(ctx, false)
		}
	}
	return BuildStats{
		CachePath:       idx.cachePath,
		IndexedFiles:    len(idx.files),
		UniqueTrigrams:  len(idx.postings),
		LoadedFromCache: true,
	}, nil
}

func (idx *Index) isManifestFreshLocked(ctx context.Context) (bool, error) {
	walked, _, _, err := idx.collectCandidateEntries(ctx)
	if err != nil {
		return false, err
	}
	selected := 0
	var totalBytes int64
	for _, cand := range walked {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if selected >= idx.opts.maxIndexedFiles {
			break
		}
		if totalBytes+cand.Size > idx.opts.maxTotalBytes {
			continue
		}
		if selected < len(idx.files) && idx.files[selected].RelPath == cand.RelPath {
			if idx.files[selected].Size != cand.Size || idx.files[selected].ModTimeNano != cand.ModTimeNano {
				return false, nil
			}
			totalBytes += cand.Size
			selected++
			continue
		}
		absPath := filepath.Join(idx.root, filepath.FromSlash(cand.RelPath))
		data, readErr := readSniffBytes(absPath, binarySniffBytes)
		if readErr != nil || isBinaryData(data) {
			continue
		}
		return false, nil
	}
	return selected == len(idx.files), nil
}

func (idx *Index) rebuildLocked(ctx context.Context, recoveredCorrupt bool) (BuildStats, error) {
	candidates, skippedTooLarge, skippedIgnored, err := idx.collectCandidateEntries(ctx)
	if err != nil {
		return BuildStats{}, err
	}

	files := make([]IndexedFile, 0, len(candidates))
	postings := make(map[trigram][]uint32)
	skippedBinary := 0
	var totalBytes int64

	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return BuildStats{}, err
		}
		if len(files) >= idx.opts.maxIndexedFiles {
			break
		}
		if totalBytes+cand.Size > idx.opts.maxTotalBytes {
			skippedTooLarge++
			continue
		}
		absPath := filepath.Join(idx.root, filepath.FromSlash(cand.RelPath))
		data, readErr := readBoundedFile(absPath, idx.opts.maxFileBytes)
		if readErr != nil {
			continue
		}
		if isBinaryData(data) {
			skippedBinary++
			continue
		}
		totalBytes += int64(len(data))
		fileID := uint32(len(files))
		files = append(files, cand)
		addTrigrams(postings, fileID, data)
	}

	if err := writeCacheFileAtomic(idx.cachePath, idx.root, idx.opts, files, postings); err != nil {
		return BuildStats{}, err
	}

	idx.files = files
	idx.postings = postings
	idx.loaded = true

	return BuildStats{
		CachePath:        idx.cachePath,
		IndexedFiles:     len(files),
		SkippedBinary:    skippedBinary,
		SkippedTooLarge:  skippedTooLarge,
		SkippedIgnored:   skippedIgnored,
		UniqueTrigrams:   len(postings),
		LoadedFromCache:  false,
		Rebuilt:          true,
		RecoveredCorrupt: recoveredCorrupt,
	}, nil
}

func (idx *Index) collectCandidateEntries(
	ctx context.Context,
) (entries []IndexedFile, skippedTooLarge int, skippedIgnored int, err error) {
	matcher := &IgnoreMatcher{}
	if idx.opts.respectGitIgnore {
		matcher.LoadFile("", filepath.Join(idx.root, ".gitignore"))
	}
	cleanCacheDir := filepath.Clean(idx.opts.cacheDir)

	walkErr := filepath.WalkDir(idx.root, func(p string, d fs.DirEntry, wErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if wErr != nil {
			return nil
		}
		if p == idx.root {
			return nil
		}
		cleanP := filepath.Clean(p)
		if cleanP == cleanCacheDir || cleanP == idx.cachePath {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		rel, relErr := filepath.Rel(idx.root, p)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		if d.IsDir() {
			if isDefaultSkippedDir(d.Name()) {
				skippedIgnored++
				return filepath.SkipDir
			}
			if idx.opts.respectGitIgnore && matcher.Match(relSlash, true) {
				skippedIgnored++
				return filepath.SkipDir
			}
			if idx.opts.respectGitIgnore {
				nestedIgnore := filepath.Join(p, ".gitignore")
				if _, stErr := os.Stat(nestedIgnore); stErr == nil {
					matcher.LoadFile(relSlash, nestedIgnore)
				}
			}
			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if idx.opts.respectGitIgnore && matcher.Match(relSlash, false) {
			skippedIgnored++
			return nil
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if info.Size() > idx.opts.maxFileBytes {
			skippedTooLarge++
			return nil
		}
		entries = append(entries, IndexedFile{
			RelPath:     relSlash,
			Size:        info.Size(),
			ModTimeNano: info.ModTime().UnixNano(),
		})
		return nil
	})
	if walkErr != nil {
		return nil, 0, 0, walkErr
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, skippedTooLarge, skippedIgnored, nil
}

func (idx *Index) candidateFilePathsLocked(query string) []string {
	lower := strings.ToLower(query)
	qBytes := []byte(lower)

	if len(qBytes) < 3 {
		out := make([]string, len(idx.files))
		for i, f := range idx.files {
			out[i] = f.RelPath
		}
		return out
	}

	seenTri := make(map[trigram]struct{}, len(qBytes)-2)
	lists := make([][]uint32, 0, len(qBytes)-2)
	for i := 0; i <= len(qBytes)-3; i++ {
		t := trigram{qBytes[i], qBytes[i+1], qBytes[i+2]}
		if _, dup := seenTri[t]; dup {
			continue
		}
		seenTri[t] = struct{}{}
		posting, ok := idx.postings[t]
		if !ok || len(posting) == 0 {
			return nil
		}
		lists = append(lists, posting)
	}
	if len(lists) == 0 {
		return nil
	}

	sort.Slice(lists, func(i, j int) bool {
		return len(lists[i]) < len(lists[j])
	})

	acc := append([]uint32(nil), lists[0]...)
	for _, next := range lists[1:] {
		acc = intersectSortedUint32(acc, next)
		if len(acc) == 0 {
			return nil
		}
	}

	out := make([]string, 0, len(acc))
	for _, id := range acc {
		if int(id) < len(idx.files) {
			out = append(out, idx.files[id].RelPath)
		}
	}
	return out
}

func addTrigrams(postings map[trigram][]uint32, fileID uint32, raw []byte) {
	lower := bytes.ToLower(raw)
	if len(lower) < 3 {
		return
	}
	local := make(map[trigram]struct{}, min(len(lower), 4096))
	for i := 0; i <= len(lower)-3; i++ {
		t := trigram{lower[i], lower[i+1], lower[i+2]}
		if _, ok := local[t]; ok {
			continue
		}
		local[t] = struct{}{}
		postings[t] = append(postings[t], fileID)
	}
}

func intersectSortedUint32(a, b []uint32) []uint32 {
	out := make([]uint32, 0, min(len(a), len(b)))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, a[i])
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return out
}

func readSniffBytes(absPath string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func readBoundedFile(absPath string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds max bytes %d", maxBytes)
	}
	return data, nil
}

func scanFileMatches(
	absPath, relPath, needle string,
	caseSensitive bool,
	maxFileBytes int64,
	maxPerFile int,
) ([]Match, error) {
	data, err := readBoundedFile(absPath, maxFileBytes)
	if err != nil {
		return nil, err
	}
	if isBinaryData(data) {
		return nil, nil
	}

	var matches []Match
	scanner := bufio.NewScanner(bytes.NewReader(data))
	bufSize := min(int(maxFileBytes)+1, 64*1024)
	scanner.Buffer(make([]byte, bufSize), int(maxFileBytes)+1)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimRight(scanner.Text(), "\r")
		haystack := line
		if !caseSensitive {
			haystack = strings.ToLower(line)
		}
		searchStart := 0
		for len(matches) < maxPerFile {
			pos := strings.Index(haystack[searchStart:], needle)
			if pos < 0 {
				break
			}
			col := searchStart + pos + 1
			matches = append(matches, Match{
				Path:     relPath,
				Line:     lineNo,
				Column:   col,
				LineText: line,
			})
			searchStart += pos + max(len(needle), 1)
			if searchStart >= len(haystack) {
				break
			}
		}
		if len(matches) >= maxPerFile {
			break
		}
	}
	return matches, scanner.Err()
}

func writeCacheFileAtomic(
	cachePath, workspaceRoot string,
	opts normalizedOptions,
	files []IndexedFile,
	postings map[trigram][]uint32,
) error {
	payload, err := encodePayload(workspaceRoot, opts, files, postings)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return fmt.Errorf("textindex: create cache dir: %w", err)
	}

	var frame bytes.Buffer
	frame.Grow(headerBytes + len(payload))
	frame.WriteString(cacheMagic)
	_ = binary.Write(&frame, binary.LittleEndian, cacheVersion)
	_ = binary.Write(&frame, binary.LittleEndian, uint32(len(payload)))
	_ = binary.Write(&frame, binary.LittleEndian, crc32.ChecksumIEEE(payload))
	frame.Write(payload)

	cacheMu := cacheLockFor(cachePath)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if err := pathguard.WriteFileAtomic(cachePath, frame.Bytes(), 0o644); err != nil {
		return fmt.Errorf("textindex: commit cache file: %w", err)
	}
	return nil
}

func encodePayload(
	workspaceRoot string,
	opts normalizedOptions,
	files []IndexedFile,
	postings map[trigram][]uint32,
) ([]byte, error) {
	var buf bytes.Buffer
	writeString(&buf, workspaceRoot)
	_ = binary.Write(&buf, binary.LittleEndian, opts.maxFileBytes)
	_ = binary.Write(&buf, binary.LittleEndian, opts.maxTotalBytes)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(opts.maxIndexedFiles))
	var respectByte uint8
	if opts.respectGitIgnore {
		respectByte = 1
	}
	_ = binary.Write(&buf, binary.LittleEndian, respectByte)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(files)))
	for _, f := range files {
		writeString(&buf, f.RelPath)
		_ = binary.Write(&buf, binary.LittleEndian, f.Size)
		_ = binary.Write(&buf, binary.LittleEndian, f.ModTimeNano)
	}

	keys := make([]trigram, 0, len(postings))
	for k := range postings {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return bytes.Compare(keys[i][:], keys[j][:]) < 0
	})

	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(keys)))
	for _, k := range keys {
		buf.Write(k[:])
		ids := postings[k]
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(ids)))
		for _, id := range ids {
			_ = binary.Write(&buf, binary.LittleEndian, id)
		}
	}
	return buf.Bytes(), nil
}

func readCacheFile(
	cachePath, expectedRoot string,
	expectedOpts normalizedOptions,
) ([]IndexedFile, map[trigram][]uint32, error) {
	cacheMu := cacheLockFor(cachePath)
	cacheMu.Lock()
	data, err := os.ReadFile(cachePath)
	cacheMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	if len(data) < headerBytes || len(data) > maxCacheBytes {
		return nil, nil, fmt.Errorf("%w: invalid cache size %d", ErrCorruptCache, len(data))
	}
	if string(data[:8]) != cacheMagic {
		return nil, nil, fmt.Errorf("%w: bad magic header", ErrCorruptCache)
	}
	ver := binary.LittleEndian.Uint32(data[8:12])
	if ver != cacheVersion {
		return nil, nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptCache, ver)
	}
	payloadLen := binary.LittleEndian.Uint32(data[12:16])
	wantCRC := binary.LittleEndian.Uint32(data[16:20])
	if int(payloadLen) != len(data)-headerBytes {
		return nil, nil, fmt.Errorf("%w: payload length mismatch", ErrCorruptCache)
	}
	payload := data[headerBytes:]
	if crc32.ChecksumIEEE(payload) != wantCRC {
		return nil, nil, fmt.Errorf("%w: crc32 checksum mismatch", ErrCorruptCache)
	}
	return decodePayload(payload, expectedRoot, expectedOpts)
}

func decodePayload(
	payload []byte,
	expectedRoot string,
	expectedOpts normalizedOptions,
) ([]IndexedFile, map[trigram][]uint32, error) {
	r := bytes.NewReader(payload)
	storedRoot, err := readString(r)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: root: %v", ErrCorruptCache, err)
	}
	if filepath.Clean(storedRoot) != filepath.Clean(expectedRoot) {
		return nil, nil, fmt.Errorf("%w: workspace root mismatch", ErrCorruptCache)
	}

	var storedMaxFile, storedMaxTotal int64
	var storedMaxFiles uint32
	var storedRespect uint8
	if err := binary.Read(r, binary.LittleEndian, &storedMaxFile); err != nil {
		return nil, nil, fmt.Errorf("%w: maxFileBytes: %v", ErrCorruptCache, err)
	}
	if err := binary.Read(r, binary.LittleEndian, &storedMaxTotal); err != nil {
		return nil, nil, fmt.Errorf("%w: maxTotalBytes: %v", ErrCorruptCache, err)
	}
	if err := binary.Read(r, binary.LittleEndian, &storedMaxFiles); err != nil {
		return nil, nil, fmt.Errorf("%w: maxIndexedFiles: %v", ErrCorruptCache, err)
	}
	if err := binary.Read(r, binary.LittleEndian, &storedRespect); err != nil {
		return nil, nil, fmt.Errorf("%w: respectGitIgnore: %v", ErrCorruptCache, err)
	}
	if storedMaxFile != expectedOpts.maxFileBytes ||
		storedMaxTotal != expectedOpts.maxTotalBytes ||
		int(storedMaxFiles) != expectedOpts.maxIndexedFiles ||
		(storedRespect != 0) != expectedOpts.respectGitIgnore {
		return nil, nil, errCacheOptionsChanged
	}

	var fileCount uint32
	if err := binary.Read(r, binary.LittleEndian, &fileCount); err != nil {
		return nil, nil, fmt.Errorf("%w: file count: %v", ErrCorruptCache, err)
	}
	if int(fileCount) > maxPostingList {
		return nil, nil, fmt.Errorf("%w: absurd file count %d", ErrCorruptCache, fileCount)
	}

	files := make([]IndexedFile, fileCount)
	for i := uint32(0); i < fileCount; i++ {
		rel, err := readString(r)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: file path: %v", ErrCorruptCache, err)
		}
		var size, modTime int64
		if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
			return nil, nil, fmt.Errorf("%w: file size: %v", ErrCorruptCache, err)
		}
		if err := binary.Read(r, binary.LittleEndian, &modTime); err != nil {
			return nil, nil, fmt.Errorf("%w: file mtime: %v", ErrCorruptCache, err)
		}
		files[i] = IndexedFile{RelPath: rel, Size: size, ModTimeNano: modTime}
	}

	var triCount uint32
	if err := binary.Read(r, binary.LittleEndian, &triCount); err != nil {
		return nil, nil, fmt.Errorf("%w: trigram count: %v", ErrCorruptCache, err)
	}
	postings := make(map[trigram][]uint32, min(int(triCount), 65536))
	for i := uint32(0); i < triCount; i++ {
		var k trigram
		if _, err := io.ReadFull(r, k[:]); err != nil {
			return nil, nil, fmt.Errorf("%w: trigram key: %v", ErrCorruptCache, err)
		}
		var n uint32
		if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
			return nil, nil, fmt.Errorf("%w: posting length: %v", ErrCorruptCache, err)
		}
		if n > fileCount {
			return nil, nil, fmt.Errorf("%w: posting length %d exceeds file count %d", ErrCorruptCache, n, fileCount)
		}
		ids := make([]uint32, n)
		for j := uint32(0); j < n; j++ {
			var id uint32
			if err := binary.Read(r, binary.LittleEndian, &id); err != nil {
				return nil, nil, fmt.Errorf("%w: posting id: %v", ErrCorruptCache, err)
			}
			if id >= fileCount {
				return nil, nil, fmt.Errorf("%w: posting id %d out of bounds", ErrCorruptCache, id)
			}
			ids[j] = id
		}
		if !slices.IsSorted(ids) {
			sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
		}
		postings[k] = ids
	}

	if r.Len() != 0 {
		return nil, nil, fmt.Errorf("%w: %d trailing bytes", ErrCorruptCache, r.Len())
	}
	return files, postings, nil
}

func writeString(buf *bytes.Buffer, s string) {
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(s)))
	buf.WriteString(s)
}

func readString(r *bytes.Reader) (string, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if int(n) > r.Len() {
		return "", io.ErrUnexpectedEOF
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return string(b), nil
}
