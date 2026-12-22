package livestream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const (
	initialLookbackBytes     = 2 * 1024 * 1024
	maxReadPerTickBytes      = 512 * 1024
	maxUnterminatedLineBytes = 64 * 1024
	wslExecTimeout           = 2 * time.Second
)

var (
	// ErrWSLUNCRejected is returned when a Windows WSL UNC path is passed to file tailing.
	ErrWSLUNCRejected = errors.New("livestream: wsl unc paths are forbidden; use distro with linux path")
	// ErrWSLDistroStopped is returned when a target WSL distro is not already running.
	ErrWSLDistroStopped = errors.New("livestream: wsl distro is not running")
)

const wslReadScript = `set -eu
p=$1; off=$2; cap=$3; lb=$4; init=$5; pdev=$6; pino=$7
[ -f "$p" ] || { printf 'ERR:not_file\n'; exit 0; }
meta=$(stat -L -c '%s %d %i' -- "$p")
set -- $meta
sz=$1; dev=$2; ino=$3
rst=0
if [ "$init" = "0" ]; then
  if [ "$sz" -gt "$lb" ]; then off=$((sz - lb)); else off=0; fi
elif [ "$sz" -lt "$off" ] || [ "$dev" != "$pdev" ] || [ "$ino" != "$pino" ]; then
  rst=1
  if [ "$sz" -gt "$lb" ]; then off=$((sz - lb)); else off=0; fi
fi
printf 'META %s %s %s %s %s\n' "$sz" "$dev" "$ino" "$off" "$rst"
if [ "$sz" -gt "$off" ]; then
  tail -c "+$((off + 1))" -- "$p" | head -c "$cap"
fi`

type wslExecFunc func(ctx context.Context, distro string, args ...string) ([]byte, error)

type fileChunk struct {
	data      []byte
	bytesRead int64
	reset     bool
}

type fileTailer struct {
	path        string
	distro      string
	offset      int64
	id          fileIdentity
	initialized bool
	isRunning   func(ctx context.Context, distro string) bool
	wslExec     wslExecFunc
}

func newFileTailer(
	targetPath, distro string,
	isRunning func(ctx context.Context, distro string) bool,
	wslExec wslExecFunc,
) (*fileTailer, error) {
	if err := validateFileTarget(targetPath, distro); err != nil {
		return nil, err
	}
	if wslExec == nil {
		wslExec = defaultWSLExec
	}
	return &fileTailer{
		path:      targetPath,
		distro:    strings.TrimSpace(distro),
		isRunning: isRunning,
		wslExec:   wslExec,
	}, nil
}

func validateFileTarget(targetPath, distro string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("livestream: file path is required")
	}
	if strings.ContainsAny(targetPath, "\x00\r\n") {
		return errors.New("livestream: file path contains control characters")
	}
	if wspath.IsWSLUNC(strings.TrimSpace(targetPath)) {
		return ErrWSLUNCRejected
	}
	trimmedDistro := strings.TrimSpace(distro)
	if trimmedDistro == "" {
		return nil
	}
	if !isValidWSLDistroName(trimmedDistro) {
		return fmt.Errorf("livestream: invalid wsl distro name %q", trimmedDistro)
	}
	if !strings.HasPrefix(targetPath, "/") {
		return fmt.Errorf("livestream: wsl path must be an absolute linux path: %q", targetPath)
	}
	if strings.Contains(targetPath, "\\") || hasDotDotSegment(targetPath) {
		return fmt.Errorf("livestream: invalid wsl path traversal: %q", targetPath)
	}
	return nil
}

func isValidWSLDistroName(name string) bool {
	if len(name) == 0 || len(name) > 128 || name[0] == '-' || name[0] == '.' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (t *fileTailer) SourceLabel() string {
	if t.distro != "" {
		return t.distro + ":" + path.Base(t.path)
	}
	return filepath.Base(t.path)
}

func (t *fileTailer) Reset() {
	t.offset = 0
	t.id = fileIdentity{}
	t.initialized = false
}

func (t *fileTailer) ReadNext(ctx context.Context) (fileChunk, error) {
	if t.distro != "" {
		return t.readNextWSL(ctx)
	}
	return t.readNextLocal()
}

func (t *fileTailer) readNextLocal() (fileChunk, error) {
	f, err := os.Open(t.path)
	if err != nil {
		return fileChunk{}, fmt.Errorf("livestream: open %q: %w", t.path, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return fileChunk{}, fmt.Errorf("livestream: stat %q: %w", t.path, err)
	}
	if fi.IsDir() {
		return fileChunk{}, fmt.Errorf("livestream: %q is a directory", t.path)
	}
	if !fi.Mode().IsRegular() {
		return fileChunk{}, fmt.Errorf("livestream: %q is not a regular file", t.path)
	}

	size := fi.Size()
	id := fileIdentityFromFile(f)
	nextOffset := t.offset
	reset := false
	skipFirst := false

	if !t.initialized {
		if size > initialLookbackBytes {
			nextOffset = size - initialLookbackBytes
			skipFirst = true
		} else {
			nextOffset = 0
		}
	} else if (t.id.valid && id.valid && t.id != id) || size < t.offset {
		reset = true
		if size > initialLookbackBytes {
			nextOffset = size - initialLookbackBytes
			skipFirst = true
		} else {
			nextOffset = 0
		}
	}

	if size <= nextOffset {
		t.initialized = true
		t.id = id
		t.offset = nextOffset
		return fileChunk{reset: reset}, nil
	}

	remaining := size - nextOffset
	toRead := remaining
	capped := false
	if toRead > maxReadPerTickBytes {
		toRead = maxReadPerTickBytes
		capped = true
	}

	if _, err := f.Seek(nextOffset, io.SeekStart); err != nil {
		return fileChunk{}, fmt.Errorf("livestream: seek %q: %w", t.path, err)
	}
	buf := make([]byte, toRead)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fileChunk{}, fmt.Errorf("livestream: read %q: %w", t.path, err)
	}
	buf = trimCompleteLines(buf[:n], capped)
	readLen := int64(len(buf))
	t.initialized = true
	t.id = id
	t.offset = nextOffset + readLen

	if skipFirst && len(buf) > 0 {
		if nl := bytes.IndexAny(buf, "\n\r"); nl >= 0 {
			buf = buf[nl+1:]
		} else {
			buf = nil
		}
	}
	return fileChunk{
		data:      buf,
		bytesRead: readLen,
		reset:     reset,
	}, nil
}

func (t *fileTailer) readNextWSL(ctx context.Context) (fileChunk, error) {
	if t.isRunning == nil || !t.isRunning(ctx, t.distro) {
		return fileChunk{}, fmt.Errorf("%w: %q", ErrWSLDistroStopped, t.distro)
	}
	initFlag := "0"
	if t.initialized {
		initFlag = "1"
	}
	raw, err := t.wslExec(
		ctx,
		t.distro,
		"sh", "-c", wslReadScript, "_",
		t.path,
		strconv.FormatInt(t.offset, 10),
		strconv.Itoa(maxReadPerTickBytes),
		strconv.Itoa(initialLookbackBytes),
		initFlag,
		strconv.FormatUint(t.id.dev, 10),
		strconv.FormatUint(t.id.ino, 10),
	)
	if err != nil {
		return fileChunk{}, err
	}
	nl := bytes.IndexByte(raw, '\n')
	if nl < 0 {
		return fileChunk{}, errors.New("livestream: malformed wsl reader header")
	}
	header := strings.TrimSpace(string(raw[:nl]))
	payload := raw[nl+1:]
	if strings.HasPrefix(header, "ERR:") {
		return fileChunk{}, fmt.Errorf("livestream: wsl file error: %s", strings.TrimPrefix(header, "ERR:"))
	}
	fields := strings.Fields(header)
	if len(fields) != 6 || fields[0] != "META" {
		return fileChunk{}, fmt.Errorf("livestream: unexpected wsl header %q", header)
	}
	size, err1 := strconv.ParseInt(fields[1], 10, 64)
	dev, err2 := strconv.ParseUint(fields[2], 10, 64)
	ino, err3 := strconv.ParseUint(fields[3], 10, 64)
	effOff, err4 := strconv.ParseInt(fields[4], 10, 64)
	rstVal, err5 := strconv.Atoi(fields[5])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || size < 0 || effOff < 0 {
		return fileChunk{}, fmt.Errorf("livestream: invalid wsl metadata %q", header)
	}

	wasInit := t.initialized
	reset := rstVal != 0
	skipFirst := (!wasInit || reset) && effOff > 0

	if len(payload) > maxReadPerTickBytes {
		payload = payload[:maxReadPerTickBytes]
	}
	capped := effOff+int64(len(payload)) < size || len(payload) >= maxReadPerTickBytes
	payload = trimCompleteLines(payload, capped)

	readLen := int64(len(payload))
	t.initialized = true
	t.id = fileIdentity{dev: dev, ino: ino, valid: true}
	t.offset = effOff + readLen

	if skipFirst && len(payload) > 0 {
		if firstNL := bytes.IndexAny(payload, "\n\r"); firstNL >= 0 {
			payload = payload[firstNL+1:]
		} else {
			payload = nil
		}
	}
	return fileChunk{
		data:      payload,
		bytesRead: readLen,
		reset:     reset,
	}, nil
}

func trimCompleteLines(buf []byte, capped bool) []byte {
	if len(buf) == 0 {
		return nil
	}
	if cut := bytes.LastIndexAny(buf, "\n\r"); cut >= 0 {
		return buf[:cut+1]
	}
	if capped || len(buf) >= maxUnterminatedLineBytes {
		return buf
	}
	return nil
}

func defaultWSLExec(ctx context.Context, distro string, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, wslExecTimeout)
	defer cancel()

	argv := make([]string, 0, len(args)+3)
	argv = append(argv, "-d", distro, "--")
	argv = append(argv, args...)

	cmd := exec.CommandContext(runCtx, "wsl.exe", argv...)
	procutil.HideWindow(cmd)

	stdout := &limitedBuffer{max: maxReadPerTickBytes + 512}
	stderr := &limitedBuffer{max: 4096}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		msg := sanitizeStderr(stderr.buf.Bytes())
		if msg != "" {
			return nil, fmt.Errorf("livestream: wsl reader (%s): %w (%s)", distro, err, msg)
		}
		return nil, fmt.Errorf("livestream: wsl reader (%s): %w", distro, err)
	}
	return stdout.buf.Bytes(), nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func sanitizeStderr(raw []byte) string {
	out := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b == 0 {
			continue
		}
		out = append(out, b)
	}
	return strings.TrimSpace(string(out))
}
