package sxs

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

const (
	PointerSchemaVersion = 1
	PointerFileName      = "current.json"
	UpdatePokeFileName   = "current.poke"
	VersionsDirName      = "versions"
	ChecksumsFileName    = "SHA256SUMS.txt"
	VerifiedStampName    = "verified_launch.json"

	DefaultTargetExe    = "neowarp.exe"
	DefaultGhosttyVTDLL = "ghostty-vt.dll"
	DefaultConPTYDLL    = "conpty.dll"

	maxVersionLength     = 64
	maxFilenameLength    = 128
	atomicRenameAttempts = 6
)

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {},
	"COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {},
	"LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// CurrentPointer represents {app}/current.json.
type CurrentPointer struct {
	SchemaVersion        int    `json:"schema_version"`
	Version              string `json:"version"`
	TargetExe            string `json:"target_exe"`
	TargetExeSHA256      string `json:"target_exe_sha256"`
	GhosttyVTDLL         string `json:"ghostty_vt_dll"`
	GhosttyVTSHA256      string `json:"ghostty_vt_sha256"`
	ConPTYDLL            string `json:"conpty_dll,omitempty"`
	ConPTYDLLSHA256      string `json:"conpty_dll_sha256,omitempty"`
	PreviousVersion      string `json:"previous_version,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
	PTYProtocolVersion   int    `json:"pty_protocol_version,omitempty"`
	AgentProtocolVersion int    `json:"agent_protocol_version,omitempty"`
}

// ResolvedTarget holds verified absolute paths strictly inside versions/<ver>/.
type ResolvedTarget struct {
	AppRoot       string
	Version       string
	VersionDir    string
	TargetExe     string
	GhosttyVTPath string
	ConPTYPath    string
	Pointer       CurrentPointer
}

// SwitchOptions configures SwitchVersion verification and timestamp generation.
type SwitchOptions struct {
	TargetExe            string
	GhosttyVTDLL         string
	ConPTYDLL            string
	TargetExeSHA256      string
	GhosttyVTSHA256      string
	ConPTYDLLSHA256      string
	PTYProtocolVersion   int
	AgentProtocolVersion int
	Now                  func() time.Time
}

// ValidateVersion checks that v is a safe, explicit SxS version directory name.
func ValidateVersion(v string) error {
	if v == "" || len(v) > maxVersionLength {
		return fmt.Errorf("invalid version %q: must be 1..%d chars", v, maxVersionLength)
	}
	if strings.EqualFold(v, "latest") || strings.EqualFold(v, "@latest") {
		return fmt.Errorf("invalid version %q: floating latest tag is forbidden", v)
	}
	if v == "." || v == ".." || strings.Contains(v, "..") {
		return fmt.Errorf("invalid version %q: path traversal sequence forbidden", v)
	}
	if strings.ContainsAny(v, `/\:`+"\x00") {
		return fmt.Errorf("invalid version %q: path separator forbidden", v)
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isPunct := c == '.' || c == '_' || c == '-' || c == '+'
		if i == 0 && !isAlphaNum {
			return fmt.Errorf("invalid version %q: must start with ASCII alphanumeric", v)
		}
		if !isAlphaNum && !isPunct {
			return fmt.Errorf("invalid version %q: unsupported character %q", v, c)
		}
	}
	if strings.HasSuffix(v, ".") {
		return fmt.Errorf("invalid version %q: trailing dot forbidden", v)
	}
	if isWindowsReserved(v) {
		return fmt.Errorf("invalid version %q: Windows reserved device name", v)
	}
	return nil
}

// ValidateSafeFilename checks that name is a bare, traversal-free filename.
func ValidateSafeFilename(name string) error {
	if name == "" || len(name) > maxFilenameLength {
		return fmt.Errorf("invalid filename %q: must be 1..%d chars", name, maxFilenameLength)
	}
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("invalid filename %q: traversal sequence forbidden", name)
	}
	if strings.ContainsAny(name, `/\:`+"\x00") {
		return fmt.Errorf("invalid filename %q: path separator forbidden", name)
	}
	if filepath.Base(name) != name {
		return fmt.Errorf("invalid filename %q: must be a bare filename", name)
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return fmt.Errorf("invalid filename %q: leading/trailing dot or space forbidden", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || strings.ContainsRune(`<>|"?*`, rune(c)) {
			return fmt.Errorf("invalid filename %q: forbidden control or wildcard char", name)
		}
	}
	if isWindowsReserved(name) {
		return fmt.Errorf("invalid filename %q: Windows reserved device name", name)
	}
	return nil
}

func isWindowsReserved(name string) bool {
	stem := name
	if idx := strings.IndexByte(stem, '.'); idx >= 0 {
		stem = stem[:idx]
	}
	_, ok := windowsReservedNames[strings.ToUpper(stem)]
	return ok
}

// ValidateSHA256Hex validates a 64-character hex SHA-256 digest and returns lowercase.
func ValidateSHA256Hex(digest string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(digest))
	if len(trimmed) != 64 {
		return "", fmt.Errorf("invalid sha256 digest %q: want 64 hex chars", digest)
	}
	if _, err := hex.DecodeString(trimmed); err != nil {
		return "", fmt.Errorf("invalid sha256 digest %q: %w", digest, err)
	}
	return trimmed, nil
}

// Validate checks CurrentPointer fields and fills missing default filenames.
func (p *CurrentPointer) Validate() error {
	if p.SchemaVersion != PointerSchemaVersion {
		return fmt.Errorf(
			"unsupported current.json schema_version %d (want %d)",
			p.SchemaVersion, PointerSchemaVersion,
		)
	}
	if err := ValidateVersion(p.Version); err != nil {
		return fmt.Errorf("current.json version: %w", err)
	}
	if p.PreviousVersion != "" {
		if err := ValidateVersion(p.PreviousVersion); err != nil {
			return fmt.Errorf("current.json previous_version: %w", err)
		}
	}
	if p.TargetExe == "" {
		p.TargetExe = DefaultTargetExe
	}
	if err := ValidateSafeFilename(p.TargetExe); err != nil {
		return fmt.Errorf("current.json target_exe: %w", err)
	}
	exeHash, err := ValidateSHA256Hex(p.TargetExeSHA256)
	if err != nil {
		return fmt.Errorf("current.json target_exe_sha256: %w", err)
	}
	p.TargetExeSHA256 = exeHash

	if p.GhosttyVTDLL == "" {
		p.GhosttyVTDLL = DefaultGhosttyVTDLL
	}
	if err := ValidateSafeFilename(p.GhosttyVTDLL); err != nil {
		return fmt.Errorf("current.json ghostty_vt_dll: %w", err)
	}
	vtHash, err := ValidateSHA256Hex(p.GhosttyVTSHA256)
	if err != nil {
		return fmt.Errorf("current.json ghostty_vt_sha256: %w", err)
	}
	p.GhosttyVTSHA256 = vtHash

	if p.ConPTYDLL != "" {
		if err := ValidateSafeFilename(p.ConPTYDLL); err != nil {
			return fmt.Errorf("current.json conpty_dll: %w", err)
		}
	}
	if p.ConPTYDLLSHA256 != "" {
		if p.ConPTYDLL == "" {
			p.ConPTYDLL = DefaultConPTYDLL
		}
		conptyHash, err := ValidateSHA256Hex(p.ConPTYDLLSHA256)
		if err != nil {
			return fmt.Errorf("current.json conpty_dll_sha256: %w", err)
		}
		p.ConPTYDLLSHA256 = conptyHash
	}
	if p.PTYProtocolVersion < 0 {
		return fmt.Errorf("current.json pty_protocol_version: must be >= 0 (got %d)", p.PTYProtocolVersion)
	}
	if p.AgentProtocolVersion < 0 {
		return fmt.Errorf("current.json agent_protocol_version: must be >= 0 (got %d)", p.AgentProtocolVersion)
	}
	return nil
}

// ReadCurrentPointer reads and validates {appRoot}/current.json.
func ReadCurrentPointer(appRoot string) (CurrentPointer, error) {
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("resolve app root: %w", err)
	}
	ptrPath := filepath.Join(absRoot, PointerFileName)
	raw, err := os.ReadFile(ptrPath)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("read %s: %w", ptrPath, err)
	}
	var ptr CurrentPointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return CurrentPointer{}, fmt.Errorf("parse %s: %w", ptrPath, err)
	}
	if err := ptr.Validate(); err != nil {
		return CurrentPointer{}, err
	}
	return ptr, nil
}

// ResolveAndVerify enforces symlink-free versions/<ver>/ containment and verifies payload SHA-256 digests.
func ResolveAndVerify(appRoot string, ptr CurrentPointer) (ResolvedTarget, error) {
	if err := ptr.Validate(); err != nil {
		return ResolvedTarget{}, err
	}
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("resolve app root: %w", err)
	}
	realRoot, err := EvalExistingPath(absRoot)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("resolve app root %s: %w", absRoot, err)
	}

	versionsRoot := filepath.Join(realRoot, VersionsDirName)
	realVersionsRoot, err := EvalExistingPath(versionsRoot)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("versions dir %s: %w", versionsRoot, err)
	}
	if !IsSubpathStrict(realRoot, realVersionsRoot) {
		return ResolvedTarget{}, fmt.Errorf("versions dir escapes app root: %s", realVersionsRoot)
	}

	versionDir := filepath.Join(realVersionsRoot, ptr.Version)
	realVersionDir, err := EvalExistingDir(versionDir)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("version dir %s: %w", versionDir, err)
	}
	if !IsSubpathStrict(realVersionsRoot, realVersionDir) {
		return ResolvedTarget{}, fmt.Errorf("version dir escapes versions root: %s", realVersionDir)
	}

	targetExe, err := resolveContainedFile(realVersionDir, ptr.TargetExe)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("target executable: %w", err)
	}
	if err := VerifySHA256File(targetExe, ptr.TargetExeSHA256); err != nil {
		return ResolvedTarget{}, fmt.Errorf("target executable integrity check failed: %w", err)
	}

	ghosttyPath, err := resolveContainedFile(realVersionDir, ptr.GhosttyVTDLL)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("ghostty-vt library: %w", err)
	}
	if err := VerifySHA256File(ghosttyPath, ptr.GhosttyVTSHA256); err != nil {
		return ResolvedTarget{}, fmt.Errorf("ghostty-vt integrity check failed: %w", err)
	}

	var conptyPath string
	if ptr.ConPTYDLL != "" || ptr.ConPTYDLLSHA256 != "" {
		conptyName := ptr.ConPTYDLL
		if conptyName == "" {
			conptyName = DefaultConPTYDLL
		}
		candidate, cErr := resolveContainedFile(realVersionDir, conptyName)
		if cErr != nil {
			if ptr.ConPTYDLLSHA256 != "" || !errors.Is(cErr, os.ErrNotExist) {
				return ResolvedTarget{}, fmt.Errorf("conpty library: %w", cErr)
			}
		} else {
			if ptr.ConPTYDLLSHA256 != "" {
				if err := VerifySHA256File(candidate, ptr.ConPTYDLLSHA256); err != nil {
					return ResolvedTarget{}, fmt.Errorf("conpty.dll integrity check failed: %w", err)
				}
			}
			conptyPath = candidate
		}
	} else {
		candidate, cErr := resolveContainedFile(realVersionDir, DefaultConPTYDLL)
		if cErr == nil {
			conptyPath = candidate
		}
	}

	return ResolvedTarget{
		AppRoot:       realRoot,
		Version:       ptr.Version,
		VersionDir:    realVersionDir,
		TargetExe:     targetExe,
		GhosttyVTPath: ghosttyPath,
		ConPTYPath:    conptyPath,
		Pointer:       ptr,
	}, nil
}

type verifiedLaunchStamp struct {
	Version         string `json:"version"`
	TargetExe       string `json:"target_exe"`
	GhosttyVTDLL    string `json:"ghostty_vt_dll"`
	ConPTYDLL       string `json:"conpty_dll,omitempty"`
	TargetExeSHA256 string `json:"target_exe_sha256"`
	GhosttyVTSHA256 string `json:"ghostty_vt_sha256"`
	ConPTYDLLSHA256 string `json:"conpty_dll_sha256,omitempty"`
	TargetExeSize   int64  `json:"target_exe_size"`
	TargetExeMtime  int64  `json:"target_exe_mtime_ns"`
	GhosttyVTSize   int64  `json:"ghostty_vt_size"`
	GhosttyVTMtime  int64  `json:"ghostty_vt_mtime_ns"`
	ConPTYDLLSize   int64  `json:"conpty_dll_size,omitempty"`
	ConPTYDLLMtime  int64  `json:"conpty_dll_mtime_ns,omitempty"`
}

// ResolveFastOrVerify skips rehashing when payload size, mtime, and expected SHA-256 match
// the cached verification stamp, falling back to full ResolveAndVerify on any mismatch.
func ResolveFastOrVerify(appRoot string, ptr CurrentPointer) (ResolvedTarget, error) {
	if resolved, ok := TryResolveFast(appRoot, ptr); ok {
		return resolved, nil
	}
	resolved, err := ResolveAndVerify(appRoot, ptr)
	if err != nil {
		return ResolvedTarget{}, err
	}
	_ = writeVerifiedLaunchStamp(resolved)
	return resolved, nil
}

// TryResolveFast attempts to resolve ptr using the cached verified_launch.json stat stamp.
func TryResolveFast(appRoot string, ptr CurrentPointer) (ResolvedTarget, bool) {
	if err := ptr.Validate(); err != nil {
		return ResolvedTarget{}, false
	}
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return ResolvedTarget{}, false
	}
	realRoot, err := EvalExistingPath(absRoot)
	if err != nil {
		return ResolvedTarget{}, false
	}
	versionsDir := filepath.Join(realRoot, VersionsDirName)
	vInfo, err := os.Lstat(versionsDir)
	if err != nil || vInfo.Mode()&os.ModeSymlink != 0 || !vInfo.IsDir() {
		return ResolvedTarget{}, false
	}
	realVersionDir, err := EvalExistingDir(filepath.Join(versionsDir, ptr.Version))
	if err != nil || !IsSubpathStrict(versionsDir, realVersionDir) {
		return ResolvedTarget{}, false
	}

	stampPath, _, ok := resolveRegularFileFast(realVersionDir, VerifiedStampName)
	if !ok {
		return ResolvedTarget{}, false
	}
	raw, err := os.ReadFile(stampPath)
	if err != nil {
		return ResolvedTarget{}, false
	}
	var st verifiedLaunchStamp
	if err := json.Unmarshal(raw, &st); err != nil {
		return ResolvedTarget{}, false
	}
	if st.Version != ptr.Version ||
		st.TargetExe != ptr.TargetExe ||
		st.GhosttyVTDLL != ptr.GhosttyVTDLL ||
		st.ConPTYDLL != ptr.ConPTYDLL ||
		!strings.EqualFold(st.TargetExeSHA256, ptr.TargetExeSHA256) ||
		!strings.EqualFold(st.GhosttyVTSHA256, ptr.GhosttyVTSHA256) ||
		!strings.EqualFold(st.ConPTYDLLSHA256, ptr.ConPTYDLLSHA256) {
		return ResolvedTarget{}, false
	}

	targetExe, ok := resolveAndMatchStatFast(realVersionDir, ptr.TargetExe, st.TargetExeSize, st.TargetExeMtime)
	if !ok {
		return ResolvedTarget{}, false
	}
	ghosttyPath, ok := resolveAndMatchStatFast(realVersionDir, ptr.GhosttyVTDLL, st.GhosttyVTSize, st.GhosttyVTMtime)
	if !ok {
		return ResolvedTarget{}, false
	}
	var conptyPath string
	if ptr.ConPTYDLL != "" || ptr.ConPTYDLLSHA256 != "" {
		conptyName := ptr.ConPTYDLL
		if conptyName == "" {
			conptyName = DefaultConPTYDLL
		}
		if ptr.ConPTYDLLSHA256 != "" {
			p, matched := resolveAndMatchStatFast(realVersionDir, conptyName, st.ConPTYDLLSize, st.ConPTYDLLMtime)
			if !matched {
				return ResolvedTarget{}, false
			}
			conptyPath = p
		} else {
			p, _, exists := resolveRegularFileFast(realVersionDir, conptyName)
			if !exists {
				if _, lerr := os.Lstat(filepath.Join(realVersionDir, conptyName)); !errors.Is(lerr, os.ErrNotExist) {
					return ResolvedTarget{}, false
				}
			} else {
				conptyPath = p
			}
		}
	} else if p, _, exists := resolveRegularFileFast(realVersionDir, DefaultConPTYDLL); exists {
		conptyPath = p
	}

	return ResolvedTarget{
		AppRoot:       realRoot,
		Version:       ptr.Version,
		VersionDir:    realVersionDir,
		TargetExe:     targetExe,
		GhosttyVTPath: ghosttyPath,
		ConPTYPath:    conptyPath,
		Pointer:       ptr,
	}, true
}

func resolveRegularFileFast(versionDir, filename string) (string, os.FileInfo, bool) {
	if err := ValidateSafeFilename(filename); err != nil {
		return "", nil, false
	}
	joined := filepath.Join(versionDir, filename)
	info, err := os.Lstat(joined)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, false
	}
	if !IsSubpathStrict(versionDir, joined) {
		return "", nil, false
	}
	return joined, info, true
}

func resolveAndMatchStatFast(versionDir, filename string, wantSize, wantMtime int64) (string, bool) {
	if wantSize <= 0 || wantMtime == 0 {
		return "", false
	}
	p, info, ok := resolveRegularFileFast(versionDir, filename)
	if !ok {
		return "", false
	}
	if info.Size() != wantSize || info.ModTime().UnixNano() != wantMtime {
		return "", false
	}
	return p, true
}

func writeVerifiedLaunchStamp(resolved ResolvedTarget) error {
	exeInfo, err := os.Stat(resolved.TargetExe)
	if err != nil {
		return err
	}
	vtInfo, err := os.Stat(resolved.GhosttyVTPath)
	if err != nil {
		return err
	}
	st := verifiedLaunchStamp{
		Version:         resolved.Pointer.Version,
		TargetExe:       resolved.Pointer.TargetExe,
		GhosttyVTDLL:    resolved.Pointer.GhosttyVTDLL,
		ConPTYDLL:       resolved.Pointer.ConPTYDLL,
		TargetExeSHA256: resolved.Pointer.TargetExeSHA256,
		GhosttyVTSHA256: resolved.Pointer.GhosttyVTSHA256,
		ConPTYDLLSHA256: resolved.Pointer.ConPTYDLLSHA256,
		TargetExeSize:   exeInfo.Size(),
		TargetExeMtime:  exeInfo.ModTime().UnixNano(),
		GhosttyVTSize:   vtInfo.Size(),
		GhosttyVTMtime:  vtInfo.ModTime().UnixNano(),
	}
	if resolved.ConPTYPath != "" && resolved.Pointer.ConPTYDLLSHA256 != "" {
		if cInfo, cErr := os.Stat(resolved.ConPTYPath); cErr == nil {
			st.ConPTYDLLSize = cInfo.Size()
			st.ConPTYDLLMtime = cInfo.ModTime().UnixNano()
		}
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(resolved.VersionDir, ".verified_launch.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameWithRetry(tmpPath, filepath.Join(resolved.VersionDir, VerifiedStampName)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func resolveContainedFile(versionDir, filename string) (string, error) {
	if err := ValidateSafeFilename(filename); err != nil {
		return "", err
	}
	joined := filepath.Join(versionDir, filename)
	info, err := os.Lstat(joined)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("symlink not permitted inside version payload: %s", joined)
	}
	if info.IsDir() {
		return "", fmt.Errorf("expected file, got directory: %s", joined)
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if !IsSubpathStrict(versionDir, resolved) {
		return "", fmt.Errorf("file %s escapes version dir %s", resolved, versionDir)
	}
	return resolved, nil
}

// EvalExistingPath resolves symlinks and returns the cleaned absolute path.
func EvalExistingPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

// EvalExistingDir verifies path is a non-symlink directory and returns its real absolute path.
func EvalExistingDir(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("symlink directory not permitted: %s", path)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", path)
	}
	return EvalExistingPath(path)
}

// IsSubpathStrict reports whether child lies strictly beneath parent.
func IsSubpathStrict(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	return true
}

// FileSHA256 computes the lowercase hex SHA-256 digest of the file at path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifySHA256File checks that the file at path matches wantHex.
func VerifySHA256File(path, wantHex string) error {
	want, err := ValidateSHA256Hex(wantHex)
	if err != nil {
		return err
	}
	got, err := FileSHA256(path)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filepath.Base(path), got, want)
	}
	return nil
}

var updatePokeSeq atomic.Uint64

// UpdatePokePath returns the absolute path to {appRoot}/current.poke.
func UpdatePokePath(appRoot string) string {
	trimmed := strings.TrimSpace(appRoot)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	return filepath.Join(trimmed, UpdatePokeFileName)
}

// PokeUpdateSignal atomically writes a fresh timestamp and nonce to current.poke, ignoring errors cleanly.
func PokeUpdateSignal(appRoot string) {
	pokePath := UpdatePokePath(appRoot)
	if pokePath == "" {
		return
	}
	_ = writeUpdatePokeAtomic(pokePath)
}

func writeUpdatePokeAtomic(pokePath string) error {
	dir := filepath.Dir(pokePath)
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	seq := updatePokeSeq.Add(1)
	payload := fmt.Sprintf("%d-%d-%s\n", time.Now().UTC().UnixNano(), seq, hex.EncodeToString(rnd[:]))

	tmp, err := os.CreateTemp(dir, "current.poke.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.WriteString(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameWithRetry(tmpPath, pokePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// WriteCurrentPointerAtomic validates ptr and atomically replaces {appRoot}/current.json.
func WriteCurrentPointerAtomic(appRoot string, ptr CurrentPointer) error {
	if err := ptr.Validate(); err != nil {
		return err
	}
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return fmt.Errorf("resolve app root: %w", err)
	}
	data, err := json.MarshalIndent(ptr, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal current.json: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(absRoot, "current.json.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp pointer: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp pointer: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp pointer: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp pointer: %w", err)
	}

	destPath := filepath.Join(absRoot, PointerFileName)
	if err := renameWithRetry(tmpPath, destPath); err != nil {
		return fmt.Errorf("atomic replace %s: %w", destPath, err)
	}
	cleanup = false
	return nil
}

func renameWithRetry(src, dst string) error {
	var lastErr error
	for attempt := 0; attempt < atomicRenameAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*15) * time.Millisecond)
		}
		err := os.Rename(src, dst)
		if err == nil {
			return nil
		}
		lastErr = err
		if runtime.GOOS != "windows" {
			break
		}
	}
	return lastErr
}

// SwitchVersion verifies versions/<newVer> against optional SHA256SUMS.txt and SwitchOptions,
// preserves previous_version, and atomically updates current.json.
func SwitchVersion(appRoot, newVer string, opts SwitchOptions) (CurrentPointer, error) {
	if err := ValidateVersion(newVer); err != nil {
		return CurrentPointer{}, err
	}
	absRoot, err := filepath.Abs(appRoot)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("resolve app root: %w", err)
	}

	targetExe := opts.TargetExe
	if targetExe == "" {
		targetExe = DefaultTargetExe
	}
	ghosttyDLL := opts.GhosttyVTDLL
	if ghosttyDLL == "" {
		ghosttyDLL = DefaultGhosttyVTDLL
	}
	conptyDLL := opts.ConPTYDLL
	if conptyDLL == "" {
		conptyDLL = DefaultConPTYDLL
	}

	versionDir := filepath.Join(absRoot, VersionsDirName, newVer)
	realVersionDir, err := EvalExistingDir(versionDir)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("version %s dir: %w", newVer, err)
	}

	sums, err := loadOptionalChecksums(filepath.Join(realVersionDir, ChecksumsFileName))
	if err != nil {
		return CurrentPointer{}, err
	}

	exePath, err := resolveContainedFile(realVersionDir, targetExe)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("version %s target exe: %w", newVer, err)
	}
	exeHash, err := hashAndCheck(exePath, targetExe, opts.TargetExeSHA256, sums)
	if err != nil {
		return CurrentPointer{}, err
	}

	vtPath, err := resolveContainedFile(realVersionDir, ghosttyDLL)
	if err != nil {
		return CurrentPointer{}, fmt.Errorf("version %s ghostty-vt dll: %w", newVer, err)
	}
	vtHash, err := hashAndCheck(vtPath, ghosttyDLL, opts.GhosttyVTSHA256, sums)
	if err != nil {
		return CurrentPointer{}, err
	}

	var conptyHash string
	var stagedConPTY string
	conptyPath, cErr := resolveContainedFile(realVersionDir, conptyDLL)
	if cErr == nil {
		stagedConPTY = conptyDLL
		conptyHash, err = hashAndCheck(conptyPath, conptyDLL, opts.ConPTYDLLSHA256, sums)
		if err != nil {
			return CurrentPointer{}, err
		}
	} else if opts.ConPTYDLLSHA256 != "" || !errors.Is(cErr, os.ErrNotExist) {
		return CurrentPointer{}, fmt.Errorf("version %s conpty dll: %w", newVer, cErr)
	}

	var prevVer string
	if existing, rErr := ReadCurrentPointer(absRoot); rErr == nil {
		if existing.Version != newVer {
			prevVer = existing.Version
		} else {
			prevVer = existing.PreviousVersion
		}
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ptr := CurrentPointer{
		SchemaVersion:        PointerSchemaVersion,
		Version:              newVer,
		TargetExe:            targetExe,
		TargetExeSHA256:      exeHash,
		GhosttyVTDLL:         ghosttyDLL,
		GhosttyVTSHA256:      vtHash,
		ConPTYDLL:            stagedConPTY,
		ConPTYDLLSHA256:      conptyHash,
		PreviousVersion:      prevVer,
		UpdatedAt:            nowFn().UTC().Format(time.RFC3339),
		PTYProtocolVersion:   opts.PTYProtocolVersion,
		AgentProtocolVersion: opts.AgentProtocolVersion,
	}

	if _, err := ResolveAndVerify(absRoot, ptr); err != nil {
		return CurrentPointer{}, err
	}
	if err := WriteCurrentPointerAtomic(absRoot, ptr); err != nil {
		return CurrentPointer{}, err
	}
	PokeUpdateSignal(absRoot)
	return ptr, nil
}

// RollbackVersion switches current.json back to previous_version after verification.
func RollbackVersion(appRoot string, nowFn func() time.Time) (CurrentPointer, error) {
	cur, err := ReadCurrentPointer(appRoot)
	if err != nil {
		return CurrentPointer{}, err
	}
	if cur.PreviousVersion == "" {
		return CurrentPointer{}, errors.New("cannot rollback: previous_version is empty")
	}
	return SwitchVersion(appRoot, cur.PreviousVersion, SwitchOptions{
		TargetExe:    cur.TargetExe,
		GhosttyVTDLL: cur.GhosttyVTDLL,
		ConPTYDLL:    cur.ConPTYDLL,
		Now:          nowFn,
	})
}

func hashAndCheck(path, relName, explicitHash string, sums map[string]string) (string, error) {
	got, err := FileSHA256(path)
	if err != nil {
		return "", err
	}
	if explicitHash != "" {
		want, err := ValidateSHA256Hex(explicitHash)
		if err != nil {
			return "", err
		}
		if got != want {
			return "", fmt.Errorf(
				"sha256 mismatch for %s: got %s, want %s",
				relName, got, want,
			)
		}
	}
	if sums != nil {
		if want, ok := sums[strings.ToLower(relName)]; ok {
			if got != want {
				return "", fmt.Errorf(
					"SHA256SUMS.txt mismatch for %s: got %s, want %s",
					relName, got, want,
				)
			}
		}
	}
	return got, nil
}

// ParseSHA256Sums parses a sha256sum-formatted manifest (<hex>  <path>).
func ParseSHA256Sums(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sums := make(map[string]string)
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("%s:%d: malformed checksum line", path, lineNo)
		}
		digest, err := ValidateSHA256Hex(fields[0])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		relPath := strings.TrimPrefix(strings.Join(fields[1:], " "), "*")
		relPath = strings.TrimPrefix(filepath.ToSlash(relPath), "./")
		sums[strings.ToLower(relPath)] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return sums, nil
}

func loadOptionalChecksums(path string) (map[string]string, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return ParseSHA256Sums(path)
}
