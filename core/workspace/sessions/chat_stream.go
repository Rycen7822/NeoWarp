package sessions

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	MaxTranscriptRecordBytes = 2 << 20
	DefaultAppendBatchLimit  = 40
	// BoundaryFingerprintBytes is the trailing 64-byte slice compared to detect in-place rewrites.
	BoundaryFingerprintBytes = 64
	tailReadChunkBytes       = 64 << 10
)

type FileVersion struct {
	Identity        string
	Size            int64
	ModTimeUnixNano int64
}

// ReadFileVersion stats path and extracts its platform FileID, size, and mtime.
func ReadFileVersion(filePath string) (FileVersion, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return FileVersion{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return FileVersion{}, err
	}
	return FileVersion{
		Identity:        fileIdentityFromHandle(f, info),
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UTC().UnixNano(),
	}, nil
}

func FileVersionChanged(cur, prev FileVersion) bool {
	return cur.Identity != prev.Identity ||
		cur.Size != prev.Size ||
		cur.ModTimeUnixNano != prev.ModTimeUnixNano
}

// ExtendBoundary updates the rolling 64-byte trailing boundary slice with newly read chunk bytes.
func ExtendBoundary(previous, chunk []byte) []byte {
	chunkBytes := len(chunk)
	if chunkBytes > BoundaryFingerprintBytes {
		chunkBytes = BoundaryFingerprintBytes
	}
	prevBytes := len(previous)
	if maxPrev := BoundaryFingerprintBytes - chunkBytes; prevBytes > maxPrev {
		prevBytes = maxPrev
	}
	out := make([]byte, prevBytes+chunkBytes)
	if prevBytes > 0 {
		copy(out[:prevBytes], previous[len(previous)-prevBytes:])
	}
	if chunkBytes > 0 {
		copy(out[prevBytes:], chunk[len(chunk)-chunkBytes:])
	}
	return out
}

// BoundaryFingerprint reads up to BoundaryFingerprintBytes immediately preceding offset
// and encodes them as base64.
func BoundaryFingerprint(filePath string, offset int64) (string, error) {
	if offset <= 0 {
		return "", nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	buf, err := readBoundaryBytes(f, offset)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

func readBoundaryBytes(f *os.File, offset int64) ([]byte, error) {
	if offset <= 0 {
		return nil, nil
	}
	start := max(offset-BoundaryFingerprintBytes, 0)
	buf := make([]byte, offset-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

// DetectFileReplacement checks FileID change, size rollback, same-size rewrite, and
// 64-byte boundary fingerprint mismatch to classify transcript file replacement.
func DetectFileReplacement(
	cur FileVersion,
	prev *FileVersion,
	offset int64,
	storedBoundary []byte,
	currentBoundary string,
) (identityChanged, contentReplaced bool) {
	identityChanged = prev != nil && cur.Identity != prev.Identity
	sameSizeChanged := prev != nil &&
		cur.Identity == prev.Identity &&
		cur.Size == prev.Size &&
		FileVersionChanged(cur, *prev)
	boundaryMismatch := offset > 0 && base64.StdEncoding.EncodeToString(storedBoundary) != currentBoundary
	contentReplaced = identityChanged || sameSizeChanged || cur.Size < offset || boundaryMismatch
	return identityChanged, contentReplaced
}

// TailResult holds the decoded messages and boundary metadata from a reverse tail read.
type TailResult struct {
	Messages          []ChatMessage
	ConsumedTo        int64
	Boundary          []byte
	HasMore           bool
	BeforeOffset      int64
	LatestTimestampMs int64
	OversizedDropped  int
	MalformedDropped  int
}

// ReadTranscriptTail reads up to limit decoded messages from the end of filePath in reverse
// bounded chunks, dropping any single line exceeding MaxTranscriptRecordBytes (2 MiB).
func ReadTranscriptTail(
	filePath string,
	limit int,
	decode LineDecoder,
	includeTrailingLine bool,
	endOffset int64,
) (TailResult, error) {
	if decode == nil {
		return TailResult{}, errors.New("sessions: nil transcript decoder")
	}
	f, err := os.Open(filePath)
	if err != nil {
		return TailResult{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return TailResult{}, err
	}
	end := info.Size()
	if endOffset > 0 && endOffset < end {
		end = endOffset
	}
	if end <= 0 {
		return TailResult{}, nil
	}

	consumedTo := end
	if !includeTrailingLine {
		consumedTo, err = findLastNewlineEnd(f, end)
		if err != nil {
			return TailResult{}, err
		}
	}
	if consumedTo <= 0 {
		return TailResult{}, nil
	}

	boundary, err := readBoundaryBytes(f, consumedTo)
	if err != nil {
		return TailResult{}, err
	}

	var finalByte [1]byte
	if _, err := f.ReadAt(finalByte[:], consumedTo-1); err != nil {
		return TailResult{}, err
	}
	cursor := consumedTo
	if finalByte[0] == '\n' {
		cursor--
	}

	type locatedMsg struct {
		msg    ChatMessage
		offset int64
	}
	baseName := filepath.Base(filePath)
	var newestFirst []locatedMsg
	var lineParts [][]byte
	lineBytes := 0
	lineOversized := false
	oversizedDropped := 0
	malformedDropped := 0

	retain := func(part []byte) {
		if lineOversized {
			return
		}
		lineBytes += len(part)
		if lineBytes > MaxTranscriptRecordBytes {
			lineParts = nil
			lineOversized = true
			oversizedDropped++
			return
		}
		cp := make([]byte, len(part))
		copy(cp, part)
		lineParts = append(lineParts, cp)
	}
	resetLine := func() {
		lineParts = nil
		lineBytes = 0
		lineOversized = false
	}
	decodeAccum := func(lineOffset int64) {
		if len(lineParts) == 0 {
			return
		}
		var raw []byte
		if len(lineParts) == 1 {
			raw = lineParts[0]
		} else {
			total := 0
			for _, p := range lineParts {
				total += len(p)
			}
			raw = make([]byte, 0, total)
			for i := len(lineParts) - 1; i >= 0; i-- {
				raw = append(raw, lineParts[i]...)
			}
		}
		raw = bytes.TrimSuffix(raw, []byte{'\r'})
		if len(raw) == 0 {
			return
		}
		if !json.Valid(raw) {
			malformedDropped++
			return
		}
		if m := decodeLocatedMessage(decode, baseName, raw, lineOffset); m != nil {
			newestFirst = append(newestFirst, locatedMsg{msg: *m, offset: lineOffset})
		}
	}

	maxCollect := limit
	if maxCollect <= 0 {
		maxCollect = 1 << 30
	}
	chunkBuf := make([]byte, tailReadChunkBytes)
	for cursor > 0 && len(newestFirst) <= maxCollect {
		start := max(cursor-tailReadChunkBytes, 0)
		buf := chunkBuf[:cursor-start]
		n, rerr := f.ReadAt(buf, start)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return TailResult{}, rerr
		}
		if n < len(buf) {
			break
		}
		segEnd := n
		for i := n - 1; i >= 0 && len(newestFirst) <= maxCollect; i-- {
			if buf[i] != '\n' {
				continue
			}
			retain(buf[i+1 : segEnd])
			if !lineOversized {
				decodeAccum(start + int64(i+1))
			}
			resetLine()
			segEnd = i
		}
		if segEnd > 0 {
			retain(buf[:segEnd])
		}
		cursor = start
	}
	if cursor == 0 && len(lineParts) > 0 && !lineOversized && len(newestFirst) <= maxCollect {
		decodeAccum(0)
	}

	slices.Reverse(newestFirst)
	hasMore := limit > 0 && len(newestFirst) > limit
	if hasMore {
		newestFirst = newestFirst[len(newestFirst)-limit:]
	}
	msgs := make([]ChatMessage, 0, len(newestFirst))
	var latestTS int64
	var beforeOffset int64 = end
	for i, entry := range newestFirst {
		if i == 0 {
			beforeOffset = entry.offset
		}
		if entry.msg.HasTimestamp && entry.msg.TimestampMs > latestTS {
			latestTS = entry.msg.TimestampMs
		}
		msgs = append(msgs, entry.msg)
	}
	return TailResult{
		Messages:          msgs,
		ConsumedTo:        consumedTo,
		Boundary:          boundary,
		HasMore:           hasMore,
		BeforeOffset:      beforeOffset,
		LatestTimestampMs: latestTS,
		OversizedDropped:  oversizedDropped,
		MalformedDropped:  malformedDropped,
	}, nil
}

// IncrementalChatReader incrementally streams complete JSONL lines from a transcript file
// while tracking its offset, 64-byte boundary fingerprint, 2 MiB line cap, and 40-message batching.
type IncrementalChatReader struct {
	filePath         string
	decode           LineDecoder
	maxLineBytes     int
	batchSize        int
	offset           int64
	pendingStart     int64
	pendingBuf       []byte
	droppingOversize bool
	boundary         []byte
	oversizedDropped int
}

func NewIncrementalChatReader(filePath string, decode LineDecoder, maxLineBytes, batchSize int) *IncrementalChatReader {
	if maxLineBytes <= 0 {
		maxLineBytes = MaxTranscriptRecordBytes
	}
	if batchSize <= 0 {
		batchSize = DefaultAppendBatchLimit
	}
	return &IncrementalChatReader{
		filePath:     filePath,
		decode:       decode,
		maxLineBytes: maxLineBytes,
		batchSize:    batchSize,
	}
}

func (r *IncrementalChatReader) Offset() int64 { return r.offset }

// Boundary returns a copy of the current 64-byte trailing boundary fingerprint bytes.
func (r *IncrementalChatReader) Boundary() []byte {
	return append([]byte(nil), r.boundary...)
}

func (r *IncrementalChatReader) OversizedDropped() int { return r.oversizedDropped }

// SeekTo positions the reader at an already-consumed tail offset and boundary.
func (r *IncrementalChatReader) SeekTo(offset int64, boundary []byte) {
	r.offset = offset
	r.pendingStart = offset
	r.pendingBuf = r.pendingBuf[:0]
	r.droppingOversize = false
	r.boundary = append(r.boundary[:0], boundary...)
}

// Reset clears the reader offset and buffered partial line state.
func (r *IncrementalChatReader) Reset() {
	r.SeekTo(0, nil)
}

// ReadAppends reads newly appended bytes from filePath, invoking onBatch whenever batchSize
// messages accumulate, and returns any trailing batch smaller than batchSize.
func (r *IncrementalChatReader) ReadAppends(onBatch func([]ChatMessage)) ([]ChatMessage, error) {
	if r.decode == nil {
		return nil, errors.New("sessions: nil transcript decoder")
	}
	f, err := os.Open(r.filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	end := info.Size()
	if end <= r.offset {
		return nil, nil
	}
	if _, err := f.Seek(r.offset, io.SeekStart); err != nil {
		return nil, err
	}

	baseName := filepath.Base(r.filePath)
	var batch []ChatMessage
	buf := make([]byte, 32<<10)
	remaining := end - r.offset
	absOffset := r.offset
	for remaining > 0 {
		toRead := min(remaining, int64(len(buf)))
		n, rerr := f.Read(buf[:toRead])
		if n > 0 {
			chunk := buf[:n]
			segStart := 0
			for {
				nl := bytes.IndexByte(chunk[segStart:], '\n')
				if nl < 0 {
					break
				}
				nlAbs := segStart + nl
				r.appendPart(chunk[segStart:nlAbs])
				if !r.droppingOversize {
					line := bytes.TrimSuffix(r.pendingBuf, []byte{'\r'})
					if len(line) > 0 {
						if msg := decodeLocatedMessage(r.decode, baseName, line, r.pendingStart); msg != nil {
							batch = append(batch, *msg)
							if onBatch != nil && len(batch) >= r.batchSize {
								out := make([]ChatMessage, len(batch))
								copy(out, batch)
								batch = batch[:0]
								onBatch(out)
							}
						}
					}
				}
				r.pendingBuf = r.pendingBuf[:0]
				r.droppingOversize = false
				r.pendingStart = absOffset + int64(nlAbs) + 1
				segStart = nlAbs + 1
			}
			if segStart < n {
				r.appendPart(chunk[segStart:n])
			}
			absOffset += int64(n)
			r.offset = absOffset
			r.boundary = ExtendBoundary(r.boundary, chunk)
			remaining -= int64(n)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return batch, rerr
		}
	}
	return batch, nil
}

func (r *IncrementalChatReader) appendPart(part []byte) {
	if r.droppingOversize {
		return
	}
	if len(r.pendingBuf)+len(part) > r.maxLineBytes {
		r.pendingBuf = r.pendingBuf[:0]
		r.droppingOversize = true
		r.oversizedDropped++
		return
	}
	r.pendingBuf = append(r.pendingBuf, part...)
}

func DiscoverAntigravityTranscript(rootDir, sessionID string) (string, bool) {
	if hasControlChars(sessionID) {
		return "", false
	}
	rootDir = strings.TrimSpace(rootDir)
	sessionID = strings.TrimSpace(sessionID)
	if rootDir == "" || !isValidAntigravitySessionID(sessionID) {
		return "", false
	}
	brainRoot := filepath.Clean(filepath.Join(rootDir, "brain"))
	sessionDir := filepath.Clean(filepath.Join(brainRoot, sessionID))
	if !pathguard.IsStrictlyWithinRoot(brainRoot, sessionDir) {
		return "", false
	}
	logsDir := filepath.Join(sessionDir, antigravitySystemDir, antigravityLogsDir)
	for _, name := range []string{antigravityFileFull, antigravityFileShort} {
		cand := filepath.Join(logsDir, name)
		if !pathguard.IsStrictlyWithinRoot(brainRoot, cand) {
			continue
		}
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	for _, kind := range []string{"transcript_full", "transcript"} {
		chunksDir := filepath.Join(logsDir, antigravityChunksDir, kind)
		entries, err := os.ReadDir(chunksDir)
		if err != nil {
			continue
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && isJSONLChunkName(e.Name()) {
				names = append(names, e.Name())
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Slice(names, func(i, j int) bool { return compareNatural(names[i], names[j]) < 0 })
		cand := filepath.Join(chunksDir, names[len(names)-1])
		if pathguard.IsStrictlyWithinRoot(brainRoot, cand) {
			return cand, true
		}
	}
	return "", false
}

// DiscoverCopilotTranscript locates a Copilot CLI session events.jsonl under rootDir.
func DiscoverCopilotTranscript(rootDir, sessionID string) (string, bool) {
	if hasControlChars(sessionID) {
		return "", false
	}
	root := filepath.Clean(strings.TrimSpace(rootDir))
	sid := strings.TrimSpace(sessionID)
	if root == "" || root == "." || !isValidAntigravitySessionID(sid) {
		return "", false
	}
	for _, sub := range []string{"session-state", "sessions"} {
		base := filepath.Clean(filepath.Join(root, sub))
		for _, cand := range []string{
			filepath.Join(base, sid, "events.jsonl"),
			filepath.Join(base, sid+".jsonl"),
		} {
			if !pathguard.IsStrictlyWithinRoot(base, cand) {
				continue
			}
			if info, err := os.Lstat(cand); err == nil && info.Mode().IsRegular() {
				return cand, true
			}
		}
	}
	return "", false
}

// DiscoverGrokTranscript locates a Grok CLI chat_history.jsonl under rootDir/sessions.
func DiscoverGrokTranscript(rootDir, sessionID string) (string, bool) {
	if hasControlChars(sessionID) {
		return "", false
	}
	root := filepath.Clean(strings.TrimSpace(rootDir))
	sid := strings.TrimSpace(sessionID)
	if root == "" || root == "." || !isValidAntigravitySessionID(sid) {
		return "", false
	}
	sessionsRoot := filepath.Clean(filepath.Join(root, "sessions"))
	direct := filepath.Join(sessionsRoot, sid, "chat_history.jsonl")
	if pathguard.IsStrictlyWithinRoot(sessionsRoot, direct) {
		if info, err := os.Lstat(direct); err == nil && info.Mode().IsRegular() {
			return direct, true
		}
	}
	groups, err := os.ReadDir(sessionsRoot)
	if err != nil {
		return "", false
	}
	const maxGroups = 512
	scanned := 0
	for _, g := range groups {
		if !g.IsDir() || g.Type()&os.ModeSymlink != 0 {
			continue
		}
		scanned++
		if scanned > maxGroups {
			break
		}
		cand := filepath.Join(sessionsRoot, g.Name(), sid, "chat_history.jsonl")
		if !pathguard.IsStrictlyWithinRoot(sessionsRoot, cand) {
			continue
		}
		if info, serr := os.Lstat(cand); serr == nil && info.Mode().IsRegular() {
			return cand, true
		}
	}
	return "", false
}

// DiscoverOpenCodeTranscript locates an OpenCode JSONL transcript under rootDir when present.
func DiscoverOpenCodeTranscript(rootDir, sessionID string) (string, bool) {
	if hasControlChars(sessionID) {
		return "", false
	}
	root := filepath.Clean(strings.TrimSpace(rootDir))
	sid := strings.TrimSpace(sessionID)
	if root == "" || root == "." || !isValidAntigravitySessionID(sid) {
		return "", false
	}
	for _, cand := range []string{
		filepath.Join(root, "sessions", sid+".jsonl"),
		filepath.Join(root, "storage", "transcript", sid+".jsonl"),
		filepath.Join(root, "transcripts", sid+".jsonl"),
	} {
		if !pathguard.IsStrictlyWithinRoot(root, cand) {
			continue
		}
		if info, err := os.Lstat(cand); err == nil && info.Mode().IsRegular() {
			return cand, true
		}
	}
	return "", false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isValidAntigravitySessionID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return false
		}
	}
	return strings.TrimRight(id, ". ") == id
}

func decodeLocatedMessage(decode LineDecoder, baseName string, raw []byte, offset int64) *ChatMessage {
	fallbackID := fmt.Sprintf("%s:%d", baseName, offset)
	msg := decode(string(raw), fallbackID)
	if msg == nil {
		return nil
	}
	msg.TranscriptOrder = offset
	msg.HasOrder = true
	return msg
}

func findLastNewlineEnd(f *os.File, end int64) (int64, error) {
	chunkBuf := make([]byte, tailReadChunkBytes)
	cursor := end
	for cursor > 0 {
		start := max(cursor-tailReadChunkBytes, 0)
		buf := chunkBuf[:cursor-start]
		n, err := f.ReadAt(buf, start)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if idx := bytes.LastIndexByte(buf[:n], '\n'); idx >= 0 {
			return start + int64(idx) + 1, nil
		}
		cursor = start
	}
	return 0, nil
}

func compareNatural(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ja := ia
			for ja < len(a) && a[ja] >= '0' && a[ja] <= '9' {
				ja++
			}
			jb := ib
			for jb < len(b) && b[jb] >= '0' && b[jb] <= '9' {
				jb++
			}
			na, _ := strconv.Atoi(a[ia:ja])
			nb, _ := strconv.Atoi(b[ib:jb])
			if c := cmp.Compare(na, nb); c != 0 {
				return c
			}
			ia, ib = ja, jb
			continue
		}
		if c := cmp.Compare(a[ia], b[ib]); c != 0 {
			return c
		}
		ia++
		ib++
	}
	return cmp.Compare(len(a), len(b))
}
