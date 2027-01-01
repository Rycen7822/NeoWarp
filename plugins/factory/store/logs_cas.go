package store

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// CASThresholdBytes is the 64 KiB payload threshold above which blobs are stored in CAS.
const CASThresholdBytes = 64 * 1024

// LogArchive summarizes a finalized gzip-compressed run NDJSON log.
type LogArchive struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	RawBytes int64  `json:"raw_bytes"`
}

// LogStore manages Tier 2 append-only NDJSON stage logs and stdlib gzip archival.
type LogStore struct {
	root      string
	knownDirs sync.Map
}

const maxPooledLogBufCap = 64 * 1024

var logLineBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 1024)
		return &b
	},
}

func acquireLogLineBuf(line []byte) (*[]byte, []byte) {
	bp := logLineBufPool.Get().(*[]byte)
	buf := append((*bp)[:0], bytes.TrimRight(line, "\r\n")...)
	return bp, append(buf, '\n')
}

func releaseLogLineBuf(bp *[]byte, buf []byte) {
	if cap(buf) <= maxPooledLogBufCap {
		*bp = buf
		logLineBufPool.Put(bp)
	}
}

// LogAppender keeps one O_APPEND file handle open for high-throughput stage log streaming.
type LogAppender struct {
	mu   sync.Mutex
	file *os.File
	size int64
}

// OpenAppender opens an O_APPEND handle for streaming NDJSON records without per-line open/close.
func (l *LogStore) OpenAppender(factoryID, runID string) (*LogAppender, error) {
	p, err := l.LogPath(factoryID, runID)
	if err != nil {
		return nil, err
	}
	if err := l.ensureDir(filepath.Dir(p)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open append log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat append log: %w", err)
	}
	return &LogAppender{file: f, size: info.Size()}, nil
}

// Append writes a single NDJSON line to the open file handle and returns the new byte offset.
func (a *LogAppender) Append(line []byte) (int64, error) {
	if a == nil {
		return 0, ErrClosed
	}
	bp, buf := acquireLogLineBuf(line)
	defer releaseLogLineBuf(bp, buf)

	a.mu.Lock()
	if a.file == nil {
		a.mu.Unlock()
		return 0, ErrClosed
	}
	n, err := a.file.Write(buf)
	a.size += int64(n)
	size := a.size
	a.mu.Unlock()

	if err != nil {
		return 0, fmt.Errorf("append log: %w", err)
	}
	return size, nil
}

// Close closes the underlying NDJSON file handle.
func (a *LogAppender) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	f := a.file
	a.file = nil
	a.mu.Unlock()
	if f == nil {
		return nil
	}
	return f.Close()
}

func (l *LogStore) ensureDir(dir string) error {
	if _, ok := l.knownDirs.Load(dir); ok {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create log dir: %w", err)
	}
	l.knownDirs.Store(dir, struct{}{})
	return nil
}

// NewLogStore returns a LogStore rooted at <dataDir>/logs.
func NewLogStore(dataDir string) *LogStore {
	return &LogStore{root: filepath.Join(dataDir, "logs")}
}

// LogPath returns the active uncompressed NDJSON log path for factoryID and runID.
func (l *LogStore) LogPath(factoryID, runID string) (string, error) {
	if err := validatePathSegment(factoryID); err != nil {
		return "", fmt.Errorf("factory_id: %w", err)
	}
	if err := validatePathSegment(runID); err != nil {
		return "", fmt.Errorf("run_id: %w", err)
	}
	return filepath.Join(l.root, factoryID, runID+".ndjson"), nil
}

// GzipPath returns the finalized gzip-compressed NDJSON path for factoryID and runID.
func (l *LogStore) GzipPath(factoryID, runID string) (string, error) {
	base, err := l.LogPath(factoryID, runID)
	if err != nil {
		return "", err
	}
	return base + ".gz", nil
}

// Append writes a single NDJSON record using O_APPEND and returns the new byte offset.
func (l *LogStore) Append(factoryID, runID string, line []byte) (int64, error) {
	p, err := l.LogPath(factoryID, runID)
	if err != nil {
		return 0, err
	}
	if err := l.ensureDir(filepath.Dir(p)); err != nil {
		return 0, err
	}

	bp, buf := acquireLogLineBuf(line)
	defer releaseLogLineBuf(bp, buf)

	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open append log: %w", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return 0, fmt.Errorf("append log: %w", err)
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return 0, fmt.Errorf("stat append log: %w", statErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close append log: %w", closeErr)
	}
	return info.Size(), nil
}

// Tail reads up to maxBytes starting at byte offset from active or finalized run logs.
func (l *LogStore) Tail(factoryID, runID string, offset int64, maxBytes int) ([]byte, int64, bool, error) {
	if offset < 0 {
		return nil, 0, false, fmt.Errorf("%w: negative offset %d", ErrInvalidArgument, offset)
	}
	if maxBytes <= 0 {
		maxBytes = 64 * 1024
	}
	p, err := l.LogPath(factoryID, runID)
	if err != nil {
		return nil, 0, false, err
	}
	if f, err := os.Open(p); err == nil {
		defer f.Close()
		return readFileSlice(f, offset, maxBytes)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, 0, false, fmt.Errorf("open log: %w", err)
	}

	gzPath := p + ".gz"
	f, err := os.Open(gzPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, offset, true, ErrNotFound
		}
		return nil, 0, false, fmt.Errorf("open gzip log: %w", err)
	}
	defer f.Close()
	return readGzipSlice(f, offset, maxBytes)
}

// TailLast reads up to the final maxBytes from active or finalized run logs with UTF-8 alignment.
func (l *LogStore) TailLast(factoryID, runID string, maxBytes int) ([]byte, int64, bool, error) {
	if maxBytes <= 0 {
		maxBytes = 8 * 1024
	}
	p, err := l.LogPath(factoryID, runID)
	if err != nil {
		return nil, 0, false, err
	}
	if f, err := os.Open(p); err == nil {
		defer f.Close()
		return readFileTail(f, maxBytes)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, 0, false, fmt.Errorf("open log: %w", err)
	}

	gzPath := p + ".gz"
	f, err := os.Open(gzPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, true, ErrNotFound
		}
		return nil, 0, false, fmt.Errorf("open gzip log: %w", err)
	}
	defer f.Close()
	return readGzipTail(f, maxBytes)
}

// Finalize compresses the active NDJSON log with stdlib gzip and removes the raw file.
func (l *LogStore) Finalize(factoryID, runID string) (LogArchive, error) {
	srcPath, err := l.LogPath(factoryID, runID)
	if err != nil {
		return LogArchive{}, err
	}
	dstPath := srcPath + ".gz"

	src, err := os.Open(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LogArchive{}, ErrNotFound
		}
		return LogArchive{}, fmt.Errorf("open source log: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".log-finalize-*.gz.tmp")
	if err != nil {
		_ = src.Close()
		return LogArchive{}, fmt.Errorf("create temp gzip log: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	gz := gzip.NewWriter(tmp)
	rawBytes, copyErr := io.Copy(io.MultiWriter(gz, hasher), src)
	srcCloseErr := src.Close()
	gzCloseErr := gz.Close()
	syncErr := tmp.Sync()
	tmpCloseErr := tmp.Close()
	if err := errors.Join(copyErr, srcCloseErr, gzCloseErr, syncErr, tmpCloseErr); err != nil {
		return LogArchive{}, fmt.Errorf("compress log: %w", err)
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return LogArchive{}, fmt.Errorf("rename finalized log: %w", err)
	}
	cleanupTmp = false
	if err := os.Remove(srcPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return LogArchive{}, fmt.Errorf("remove raw log after finalize: %w", err)
	}

	return LogArchive{
		Path:     dstPath,
		SHA256:   hex.EncodeToString(hasher.Sum(nil)),
		RawBytes: rawBytes,
	}, nil
}

// CASStore manages Tier 2 SHA-256 content-addressed blobs for payloads above 64 KiB.
type CASStore struct {
	root string
}

// NewCASStore returns a CASStore rooted at <dataDir>/blobs.
func NewCASStore(dataDir string) *CASStore {
	return &CASStore{root: filepath.Join(dataDir, "blobs")}
}

// ShouldExternalize reports whether payload exceeds the 64 KiB inline threshold.
func ShouldExternalize(payload []byte) bool {
	return len(payload) > CASThresholdBytes
}

// Put stores payload by its SHA-256 digest atomically and returns the hex digest.
func (c *CASStore) Put(payload []byte) (string, error) {
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	dst, err := c.blobPath(digest)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dst); err == nil {
		return digest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", fmt.Errorf("create cas shard dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".cas-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp cas blob: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	_, writeErr := tmp.Write(payload)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return "", fmt.Errorf("write cas blob: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		if _, statErr := os.Stat(dst); statErr == nil {
			return digest, nil
		}
		return "", fmt.Errorf("commit cas blob: %w", err)
	}
	cleanupTmp = false
	return digest, nil
}

// Get reads a content-addressed blob and verifies its SHA-256 digest fail-closed.
func (c *CASStore) Get(digest string) ([]byte, error) {
	p, err := c.blobPath(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read cas blob: %w", err)
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if actual != strings.ToLower(digest) {
		return nil, fmt.Errorf("store: cas digest mismatch want=%s got=%s", digest, actual)
	}
	return data, nil
}

// Stat returns the byte size and existence of a CAS blob without reading its contents.
func (c *CASStore) Stat(digest string) (int64, bool, error) {
	p, err := c.blobPath(digest)
	if err != nil {
		return 0, false, err
	}
	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return info.Size(), true, nil
}

func (c *CASStore) blobPath(digest string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(digest))
	if len(norm) != 64 {
		return "", fmt.Errorf("%w: invalid sha256 digest length %d", ErrInvalidArgument, len(norm))
	}
	if _, err := hex.DecodeString(norm); err != nil {
		return "", fmt.Errorf("%w: invalid sha256 hex digest", ErrInvalidArgument)
	}
	return filepath.Join(c.root, norm[:2], norm), nil
}

func readFileSlice(f *os.File, offset int64, maxBytes int) ([]byte, int64, bool, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	size := info.Size()
	if offset >= size {
		return nil, size, true, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, false, err
	}
	buf := make([]byte, maxBytes)
	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, offset, false, err
	}
	nextOffset := offset + int64(n)
	eof := nextOffset >= size || errors.Is(err, io.EOF)
	return buf[:n], nextOffset, eof, nil
}

func readGzipSlice(f *os.File, offset int64, maxBytes int) ([]byte, int64, bool, error) {
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, 0, false, fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	if offset > 0 {
		skipped, err := io.CopyN(io.Discard, gz, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, false, err
		}
		if skipped < offset {
			return nil, skipped, true, nil
		}
	}

	buf := make([]byte, maxBytes+1)
	n, err := io.ReadFull(gz, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, offset, false, err
	}
	eof := n <= maxBytes
	if n > maxBytes {
		n = maxBytes
	}
	return buf[:n], offset + int64(n), eof, nil
}

func trimLeadingPartialUTF8(data []byte) []byte {
	start := 0
	for start < len(data) && !utf8.RuneStart(data[start]) {
		start++
	}
	return data[start:]
}

func readFileTail(f *os.File, maxBytes int) ([]byte, int64, bool, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	size := info.Size()
	if size == 0 {
		return nil, 0, true, nil
	}
	start := max(int64(0), size-int64(maxBytes))
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, 0, false, err
	}
	buf := make([]byte, int(size-start))
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, 0, false, err
	}
	out := buf[:n]
	if start > 0 {
		out = trimLeadingPartialUTF8(out)
	}
	return out, size, true, nil
}

func readGzipTail(f *os.File, maxBytes int) ([]byte, int64, bool, error) {
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, 0, false, fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	ring := make([]byte, maxBytes)
	var (
		total int64
		pos   int
		full  bool
		chunk [4096]byte
	)
	for {
		n, rErr := gz.Read(chunk[:])
		if n > 0 {
			total += int64(n)
			src := chunk[:n]
			if len(src) >= maxBytes {
				copy(ring, src[len(src)-maxBytes:])
				pos = 0
				full = true
			} else {
				first := min(len(src), maxBytes-pos)
				copy(ring[pos:], src[:first])
				if rem := len(src) - first; rem > 0 {
					copy(ring, src[first:])
				}
				if pos+len(src) >= maxBytes {
					full = true
				}
				pos = (pos + len(src)) % maxBytes
			}
		}
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			return nil, 0, false, rErr
		}
	}
	if !full {
		return append([]byte(nil), ring[:pos]...), total, true, nil
	}
	out := make([]byte, maxBytes)
	copy(out, ring[pos:])
	copy(out[maxBytes-pos:], ring[:pos])
	return trimLeadingPartialUTF8(out), total, true, nil
}

func validatePathSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: invalid path segment %q", ErrInvalidArgument, seg)
	}
	if strings.ContainsAny(seg, `/\:`+"\x00") || strings.Contains(seg, "..") {
		return fmt.Errorf("%w: unsafe path segment %q", ErrInvalidArgument, seg)
	}
	return nil
}
