package extensions

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	// TargetNodeVersion is the pinned Node.js LTS target version (ADE §5.1).
	TargetNodeVersion = "26.15.0"

	// MinCompatibleNodeVersion is the minimum local Node.js version accepted.
	MinCompatibleNodeVersion = "26.13.0"

	maxRuntimeArchiveExtractBytes = 512 << 20 // 512 MiB safety bound
	runtimeMetaFileName           = "runtime-meta.json"
)

// NodeVersion represents a parsed semantic version (major.minor.patch).
type NodeVersion struct {
	Major int
	Minor int
	Patch int
	Raw   string
}

// ParseNodeVersion parses a Node version string such as "v26.13.0" or "26.15.0".
func ParseNodeVersion(raw string) (NodeVersion, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return NodeVersion{}, fmt.Errorf("%w: malformed version %q", ErrRuntimeIncompatible, raw)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return NodeVersion{}, fmt.Errorf("%w: invalid major in %q", ErrRuntimeIncompatible, raw)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return NodeVersion{}, fmt.Errorf("%w: invalid minor in %q", ErrRuntimeIncompatible, raw)
	}
	patch, err := strconv.Atoi(parts[2])
	if err != nil || patch < 0 {
		return NodeVersion{}, fmt.Errorf("%w: invalid patch in %q", ErrRuntimeIncompatible, raw)
	}
	return NodeVersion{
		Major: major,
		Minor: minor,
		Patch: patch,
		Raw:   strings.TrimSpace(raw),
	}, nil
}

// String formats v as "major.minor.patch".
func (v NodeVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// Compare returns -1 if v < other, 0 if equal, or +1 if v > other.
func (v NodeVersion) Compare(other NodeVersion) int {
	if v.Major != other.Major {
		if v.Major < other.Major {
			return -1
		}
		return 1
	}
	if v.Minor != other.Minor {
		if v.Minor < other.Minor {
			return -1
		}
		return 1
	}
	if v.Patch != other.Patch {
		if v.Patch < other.Patch {
			return -1
		}
		return 1
	}
	return 0
}

// AtLeast reports whether v >= minVersion.
func (v NodeVersion) AtLeast(minVersion NodeVersion) bool {
	return v.Compare(minVersion) >= 0
}

// RuntimeSource describes where a resolved Node binary originated.
type RuntimeSource string

const (
	RuntimeSourceManaged RuntimeSource = "managed"
	RuntimeSourceSystem  RuntimeSource = "system"
)

// ResolvedRuntime identifies a verified local Node.js executable ready to spawn.
type ResolvedRuntime struct {
	BinaryPath string
	Version    NodeVersion
	Source     RuntimeSource
	SHA256     string
}

// RuntimeDownloadSpec describes an explicit out-of-band mirror download request.
// Mirror downloads are NEVER invoked during plugin activation.
type RuntimeDownloadSpec struct {
	Version        string
	ArchiveRelPath string
	ExpectedSHA256 string
}

// RuntimeManagerOptions configures RuntimeManager.
type RuntimeManagerOptions struct {
	// InstallDir holds managed Node.js installations verified by SHA-256.
	InstallDir string
	// TargetVersion defaults to TargetNodeVersion ("26.15.0").
	TargetVersion string
	// MinVersion defaults to MinCompatibleNodeVersion ("26.13.0").
	MinVersion string
	// Mirrors holds base URLs used ONLY by explicit InstallFromMirror calls.
	Mirrors []string
	// AllowSystemNode permits falling back to a compatible local `node` binary
	// (e.g., v26.13.0 on PATH) when no managed runtime is installed.
	AllowSystemNode bool
	// SystemNodePath overrides PATH lookup when AllowSystemNode is true.
	SystemNodePath string
	// HTTPClient is used only by InstallFromMirror; defaults to a bounded client.
	HTTPClient *http.Client
	// ProbeTimeout bounds `node --version` checks.
	ProbeTimeout time.Duration
}

// RuntimeManager manages Node.js runtime discovery, SHA-256 verification,
// offline/mirror installation, and strict environment scrubbing.
type RuntimeManager struct {
	mu              sync.RWMutex
	installDir      string
	targetVersion   NodeVersion
	minVersion      NodeVersion
	mirrors         []string
	allowSystemNode bool
	systemNodePath  string
	httpClient      *http.Client
	probeTimeout    time.Duration
}

type managedRuntimeMeta struct {
	Version       string `json:"version"`
	BinaryRelPath string `json:"binaryRelPath"`
	BinarySHA256  string `json:"binarySha256"`
	ArchiveSHA256 string `json:"archiveSha256"`
}

// NewRuntimeManager constructs a RuntimeManager with safe defaults.
func NewRuntimeManager(opts RuntimeManagerOptions) (*RuntimeManager, error) {
	targetStr := opts.TargetVersion
	if strings.TrimSpace(targetStr) == "" {
		targetStr = TargetNodeVersion
	}
	targetVer, err := ParseNodeVersion(targetStr)
	if err != nil {
		return nil, err
	}

	minStr := opts.MinVersion
	if strings.TrimSpace(minStr) == "" {
		minStr = MinCompatibleNodeVersion
	}
	minVer, err := ParseNodeVersion(minStr)
	if err != nil {
		return nil, err
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	probeTimeout := opts.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = 5 * time.Second
	}

	return &RuntimeManager{
		installDir:      opts.InstallDir,
		targetVersion:   targetVer,
		minVersion:      minVer,
		mirrors:         append([]string(nil), opts.Mirrors...),
		allowSystemNode: opts.AllowSystemNode,
		systemNodePath:  strings.TrimSpace(opts.SystemNodePath),
		httpClient:      client,
		probeTimeout:    probeTimeout,
	}, nil
}

// TargetVersion returns the configured target LTS version.
func (m *RuntimeManager) TargetVersion() NodeVersion {
	return m.targetVersion
}

// MinVersion returns the minimum compatible Node version.
func (m *RuntimeManager) MinVersion() NodeVersion {
	return m.minVersion
}

// ResolveForActivation locates a compatible installed Node.js binary.
// It STRICTLY FORBIDS network downloads during plugin activation and returns
// ErrRuntimeNotInstalled if no local runtime is available.
func (m *RuntimeManager) ResolveForActivation(ctx context.Context) (ResolvedRuntime, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ResolvedRuntime{}, err
	}

	m.mu.RLock()
	installDir := m.installDir
	allowSystem := m.allowSystemNode
	systemPath := m.systemNodePath
	targetVer := m.targetVersion
	minVer := m.minVersion
	m.mu.RUnlock()

	if installDir != "" {
		rt, found, err := m.findManagedRuntime(installDir, targetVer, minVer)
		if err != nil {
			return ResolvedRuntime{}, err
		}
		if found {
			return rt, nil
		}
	}

	if !allowSystem {
		return ResolvedRuntime{}, fmt.Errorf("%w: no managed node >= %s in %q",
			ErrRuntimeNotInstalled, minVer.String(), installDir)
	}

	binPath := systemPath
	if binPath == "" {
		lookedUp, err := exec.LookPath("node")
		if err != nil {
			return ResolvedRuntime{}, fmt.Errorf("%w: node not found on PATH: %v",
				ErrRuntimeNotInstalled, err)
		}
		binPath = lookedUp
	} else {
		if _, err := os.Stat(binPath); err != nil {
			return ResolvedRuntime{}, fmt.Errorf("%w: configured node %q missing: %v",
				ErrRuntimeNotInstalled, binPath, err)
		}
	}

	ver, err := m.probeNodeVersion(ctx, binPath)
	if err != nil {
		return ResolvedRuntime{}, err
	}
	if !ver.AtLeast(minVer) {
		return ResolvedRuntime{}, fmt.Errorf("%w: found node %s, require >= %s (target %s)",
			ErrRuntimeIncompatible, ver.String(), minVer.String(), targetVer.String())
	}
	return ResolvedRuntime{
		BinaryPath: binPath,
		Version:    ver,
		Source:     RuntimeSourceSystem,
	}, nil
}

// InstallFromOfflineArchive verifies archivePath against expectedSHA256 and
// installs the extracted Node.js runtime into InstallDir/<version>.
func (m *RuntimeManager) InstallFromOfflineArchive(
	ctx context.Context,
	archivePath string,
	expectedSHA256 string,
	version string,
) (ResolvedRuntime, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ResolvedRuntime{}, err
	}
	if strings.TrimSpace(m.installDir) == "" {
		return ResolvedRuntime{}, fmt.Errorf("%w: installDir is not configured", ErrInvalidRuntimeArchive)
	}
	if strings.TrimSpace(expectedSHA256) == "" {
		return ResolvedRuntime{}, fmt.Errorf("%w: expected SHA-256 is required", ErrChecksumMismatch)
	}
	ver, err := ParseNodeVersion(version)
	if err != nil {
		return ResolvedRuntime{}, err
	}
	if !ver.AtLeast(m.minVersion) {
		return ResolvedRuntime{}, fmt.Errorf("%w: archive version %s < minimum %s",
			ErrRuntimeIncompatible, ver.String(), m.minVersion.String())
	}

	if err := VerifySHA256(archivePath, expectedSHA256); err != nil {
		return ResolvedRuntime{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.installDir, 0o755); err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: mkdir runtime dir: %w", err)
	}

	stageDir, err := os.MkdirTemp(m.installDir, ".stage-node-*")
	if err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	if err := extractRuntimeArchive(archivePath, stageDir); err != nil {
		return ResolvedRuntime{}, err
	}

	binAbs, binRel, err := locateNodeBinary(stageDir)
	if err != nil {
		return ResolvedRuntime{}, err
	}
	binHash, err := ComputeSHA256(binAbs)
	if err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: hash node binary: %w", err)
	}

	meta := managedRuntimeMeta{
		Version:       ver.String(),
		BinaryRelPath: filepath.ToSlash(binRel),
		BinarySHA256:  binHash,
		ArchiveSHA256: strings.ToLower(strings.TrimSpace(expectedSHA256)),
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return ResolvedRuntime{}, err
	}
	if err := os.WriteFile(filepath.Join(stageDir, runtimeMetaFileName), metaBytes, 0o644); err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: write runtime metadata: %w", err)
	}

	finalDir := filepath.Join(m.installDir, ver.String())
	_ = os.RemoveAll(finalDir)
	if err := os.Rename(stageDir, finalDir); err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: finalize runtime install: %w", err)
	}

	finalBin := filepath.Join(finalDir, filepath.FromSlash(meta.BinaryRelPath))
	return ResolvedRuntime{
		BinaryPath: finalBin,
		Version:    ver,
		Source:     RuntimeSourceManaged,
		SHA256:     binHash,
	}, nil
}

// InstallFromMirror downloads a runtime archive from the configured mirrors,
// verifies its SHA-256 digest, and installs it into InstallDir. This method is
// strictly an explicit out-of-band operation and is NEVER invoked during
// plugin activation.
func (m *RuntimeManager) InstallFromMirror(
	ctx context.Context,
	spec RuntimeDownloadSpec,
) (ResolvedRuntime, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ResolvedRuntime{}, err
	}
	if strings.TrimSpace(spec.ExpectedSHA256) == "" {
		return ResolvedRuntime{}, fmt.Errorf("%w: expected SHA-256 is required for mirror install",
			ErrChecksumMismatch)
	}
	if strings.TrimSpace(spec.ArchiveRelPath) == "" {
		return ResolvedRuntime{}, fmt.Errorf("%w: archive relative path is required", ErrInvalidRuntimeArchive)
	}

	m.mu.RLock()
	mirrors := append([]string(nil), m.mirrors...)
	installDir := m.installDir
	client := m.httpClient
	m.mu.RUnlock()

	if len(mirrors) == 0 {
		return ResolvedRuntime{}, fmt.Errorf("%w: no mirrors configured", ErrRuntimeNotInstalled)
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return ResolvedRuntime{}, fmt.Errorf("extensions: mkdir runtime dir: %w", err)
	}

	var lastErr error
	for _, base := range mirrors {
		downloadURL, err := buildMirrorURL(base, spec.ArchiveRelPath)
		if err != nil {
			lastErr = err
			continue
		}
		tmpPath, err := downloadToTempFile(ctx, client, downloadURL, installDir, spec.ArchiveRelPath)
		if err != nil {
			lastErr = err
			continue
		}
		rt, installErr := m.InstallFromOfflineArchive(ctx, tmpPath, spec.ExpectedSHA256, spec.Version)
		_ = os.Remove(tmpPath)
		if installErr == nil {
			return rt, nil
		}
		lastErr = installErr
	}
	if lastErr == nil {
		lastErr = ErrRuntimeNotInstalled
	}
	return ResolvedRuntime{}, lastErr
}

// ComputeSHA256 returns the lowercase hex SHA-256 digest of filePath.
func ComputeSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifySHA256 computes filePath's SHA-256 digest and compares it in constant
// time against expectedHex.
func VerifySHA256(filePath, expectedHex string) error {
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if len(want) != sha256.Size*2 {
		return fmt.Errorf("%w: invalid expected sha256 length %d", ErrChecksumMismatch, len(want))
	}
	if _, err := hex.DecodeString(want); err != nil {
		return fmt.Errorf("%w: invalid expected sha256 hex", ErrChecksumMismatch)
	}
	got, err := ComputeSHA256(filePath)
	if err != nil {
		return fmt.Errorf("extensions: read %s for sha256: %w", filePath, err)
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksumMismatch, got, want)
	}
	return nil
}

func (m *RuntimeManager) findManagedRuntime(
	installDir string,
	targetVer NodeVersion,
	minVer NodeVersion,
) (ResolvedRuntime, bool, error) {
	entries, err := os.ReadDir(installDir)
	if os.IsNotExist(err) {
		return ResolvedRuntime{}, false, nil
	}
	if err != nil {
		return ResolvedRuntime{}, false, fmt.Errorf("extensions: read install dir: %w", err)
	}

	type candidate struct {
		ver  NodeVersion
		dir  string
		meta managedRuntimeMeta
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(installDir, entry.Name())
		metaBytes, err := os.ReadFile(filepath.Join(dir, runtimeMetaFileName))
		if err != nil {
			continue
		}
		var meta managedRuntimeMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			continue
		}
		ver, err := ParseNodeVersion(meta.Version)
		if err != nil || !ver.AtLeast(minVer) {
			continue
		}
		candidates = append(candidates, candidate{ver: ver, dir: dir, meta: meta})
	}
	if len(candidates) == 0 {
		return ResolvedRuntime{}, false, nil
	}

	// Prefer exact TargetVersion, otherwise highest compatible managed version.
	sort.Slice(candidates, func(i, j int) bool {
		iTarget := candidates[i].ver.Compare(targetVer) == 0
		jTarget := candidates[j].ver.Compare(targetVer) == 0
		if iTarget != jTarget {
			return iTarget
		}
		return candidates[i].ver.Compare(candidates[j].ver) > 0
	})

	chosen := candidates[0]
	binPath := filepath.Join(chosen.dir, filepath.FromSlash(chosen.meta.BinaryRelPath))
	if chosen.meta.BinarySHA256 != "" {
		if err := VerifySHA256(binPath, chosen.meta.BinarySHA256); err != nil {
			return ResolvedRuntime{}, false, err
		}
	} else if _, err := os.Stat(binPath); err != nil {
		return ResolvedRuntime{}, false, fmt.Errorf("%w: managed binary missing: %v",
			ErrRuntimeNotInstalled, err)
	}

	return ResolvedRuntime{
		BinaryPath: binPath,
		Version:    chosen.ver,
		Source:     RuntimeSourceManaged,
		SHA256:     chosen.meta.BinarySHA256,
	}, true, nil
}

func (m *RuntimeManager) probeNodeVersion(ctx context.Context, binPath string) (NodeVersion, error) {
	probeCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	procutil.HideWindow(cmd)
	cmd.Env = BuildCleanNodeEnv(os.Environ(), nil)
	out, err := cmd.Output()
	if err != nil {
		return NodeVersion{}, fmt.Errorf("%w: probe %s --version: %v",
			ErrRuntimeIncompatible, binPath, err)
	}
	return ParseNodeVersion(string(out))
}

func buildMirrorURL(base, rel string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return "", fmt.Errorf("extensions: invalid mirror url %q: %w", base, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("extensions: unsupported mirror scheme %q", u.Scheme)
	}
	trimmedBase := strings.TrimRight(u.String(), "/")
	trimmedRel := strings.TrimLeft(rel, "/")
	return trimmedBase + "/" + trimmedRel, nil
}

func downloadToTempFile(
	ctx context.Context,
	client *http.Client,
	rawURL string,
	dir string,
	relPath string,
) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("extensions: mirror %s returned HTTP %d", rawURL, resp.StatusCode)
	}

	suffix := archiveExtSuffix(relPath)
	tmpFile, err := os.CreateTemp(dir, ".download-*"+suffix)
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	limited := io.LimitReader(resp.Body, maxRuntimeArchiveExtractBytes+1)
	n, copyErr := io.Copy(tmpFile, limited)
	closeErr := tmpFile.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", closeErr
	}
	if n > maxRuntimeArchiveExtractBytes {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("%w: downloaded archive exceeds size limit", ErrInvalidRuntimeArchive)
	}
	return tmpPath, nil
}

func archiveExtSuffix(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return ".tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return ".tgz"
	case strings.HasSuffix(lower, ".zip"):
		return ".zip"
	default:
		return filepath.Ext(name)
	}
}

func extractRuntimeArchive(archivePath, destDir string) error {
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return extractZipArchive(archivePath, destDir)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return extractTarGzArchive(archivePath, destDir)
	default:
		return fmt.Errorf("%w: unsupported archive format %q", ErrInvalidRuntimeArchive, archivePath)
	}
}

func extractZipArchive(archivePath, destDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("%w: open zip: %v", ErrInvalidRuntimeArchive, err)
	}
	defer func() { _ = zr.Close() }()

	var total int64
	for _, f := range zr.File {
		targetPath, err := safeArchiveTarget(destDir, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink entries are forbidden (%q)", ErrInvalidRuntimeArchive, f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		n, writeErr := writeExtractedFile(targetPath, rc, mode, maxRuntimeArchiveExtractBytes-total)
		_ = rc.Close()
		if writeErr != nil {
			return writeErr
		}
		total += n
	}
	return nil
}

func extractTarGzArchive(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("%w: open tar.gz: %v", ErrInvalidRuntimeArchive, err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%w: gzip reader: %v", ErrInvalidRuntimeArchive, err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: tar next: %v", ErrInvalidRuntimeArchive, err)
		}
		targetPath, err := safeArchiveTarget(destDir, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			n, writeErr := writeExtractedFile(targetPath, tr, mode, maxRuntimeArchiveExtractBytes-total)
			if writeErr != nil {
				return writeErr
			}
			total += n
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("%w: link entry %q is forbidden", ErrInvalidRuntimeArchive, hdr.Name)
		}
	}
	return nil
}

func safeArchiveTarget(destDir, entryName string) (string, error) {
	if strings.IndexByte(entryName, 0) >= 0 {
		return "", fmt.Errorf("%w: archive entry contains NUL byte", ErrInvalidRuntimeArchive)
	}
	normalized := strings.ReplaceAll(entryName, `\`, "/")
	if strings.Contains(normalized, ":") {
		return "", fmt.Errorf("%w: archive entry %q contains drive/colon", ErrInvalidRuntimeArchive, entryName)
	}
	cleaned := filepath.Clean(filepath.FromSlash(normalized))
	if filepath.IsAbs(cleaned) || filepath.VolumeName(cleaned) != "" ||
		cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: archive entry %q escapes destination", ErrInvalidRuntimeArchive, entryName)
	}
	target := filepath.Join(destDir, cleaned)
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: archive entry %q escapes destination", ErrInvalidRuntimeArchive, entryName)
	}
	return target, nil
}

func writeExtractedFile(targetPath string, r io.Reader, mode os.FileMode, remaining int64) (int64, error) {
	if remaining < 0 {
		return 0, fmt.Errorf("%w: extracted archive exceeds size limit", ErrInvalidRuntimeArchive)
	}
	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, remaining+1))
	closeErr := out.Close()
	if copyErr != nil {
		return 0, copyErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if n > remaining {
		return 0, fmt.Errorf("%w: extracted archive exceeds size limit", ErrInvalidRuntimeArchive)
	}
	return n, nil
}

func locateNodeBinary(rootDir string) (string, string, error) {
	wantName := "node"
	if runtime.GOOS == "windows" {
		wantName = "node.exe"
	}

	var foundAbs string
	var foundRel string
	err := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if strings.EqualFold(d.Name(), wantName) {
			rel, err := filepath.Rel(rootDir, path)
			if err != nil {
				return err
			}
			foundAbs = path
			foundRel = rel
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if foundAbs == "" {
		return "", "", fmt.Errorf("%w: %s binary not found in archive", ErrInvalidRuntimeArchive, wantName)
	}
	return foundAbs, foundRel, nil
}

// allowedBaseEnvKeys defines the minimal OS variables passed through to Node
// child processes. Everything outside this allowlist is dropped by default,
// and forbiddenEnvKeys/Prefixes additionally block unsafe vars even if passed
// in extra overrides.
var allowedBaseEnvKeys = map[string]struct{}{
	"PATH":                   {},
	"SYSTEMROOT":             {},
	"WINDIR":                 {},
	"COMSPEC":                {},
	"PATHEXT":                {},
	"OS":                     {},
	"PROCESSOR_ARCHITECTURE": {},
	"NUMBER_OF_PROCESSORS":   {},
	"SYSTEMDRIVE":            {},
	"TEMP":                   {},
	"TMP":                    {},
	"TMPDIR":                 {},
	"HOME":                   {},
	"USER":                   {},
	"USERPROFILE":            {},
	"LOCALAPPDATA":           {},
	"APPDATA":                {},
	"LANG":                   {},
	"LC_ALL":                 {},
	"TZ":                     {},
}

var forbiddenExactEnvKeys = map[string]struct{}{
	"NODE_OPTIONS":                 {},
	"NODE_PATH":                    {},
	"NODE_EXTRA_CA_CERTS":          {},
	"NODE_REDIRECT_WARNINGS":       {},
	"NODE_PENDING_DEPRECATION":     {},
	"NODE_TLS_REJECT_UNAUTHORIZED": {},
	"NODE_REPL_EXTERNAL_MODULE":    {},
	"NODE_ICU_DATA":                {},
	"NODE_V8_COVERAGE":             {},
	"NODE_DEBUG":                   {},
	"NODE_DEBUG_NATIVE":            {},
	"TS_NODE_OPTIONS":              {},
	"TS_NODE_PROJECT":              {},
	"TS_NODE_COMPILER_OPTIONS":     {},
	"TSX_TSCONFIG_PATH":            {},
	"LD_PRELOAD":                   {},
	"LD_LIBRARY_PATH":              {},
	"LD_AUDIT":                     {},
	"DYLD_INSERT_LIBRARIES":        {},
	"DYLD_LIBRARY_PATH":            {},
	"DYLD_FRAMEWORK_PATH":          {},
	"HTTP_PROXY":                   {},
	"HTTPS_PROXY":                  {},
	"ALL_PROXY":                    {},
	"NO_PROXY":                     {},
	"FTP_PROXY":                    {},
	"SSL_CERT_FILE":                {},
	"SSL_CERT_DIR":                 {},
	"CURL_CA_BUNDLE":               {},
	"REQUESTS_CA_BUNDLE":           {},
}

var forbiddenEnvPrefixes = []string{
	"TS_NODE_",
	"TSX_",
	"NPM_CONFIG_",
	"YARN_",
	"PNPM_",
	"DYLD_",
	"LD_",
}

// IsForbiddenNodeEnvKey reports whether key must never be passed to a Node
// plugin host child process (case-insensitive).
func IsForbiddenNodeEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return true
	}
	if _, bad := forbiddenExactEnvKeys[upper]; bad {
		return true
	}
	if strings.HasPrefix(upper, "NODE_") && upper != "NODE_ENV" {
		return true
	}
	if strings.HasSuffix(upper, "_PROXY") {
		return true
	}
	for _, prefix := range forbiddenEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// BuildCleanNodeEnv builds a strictly scrubbed environment for spawning Node.js
// plugin processes (ADE §5.1). Only minimal OS variables from baseEnv survive;
// NODE_OPTIONS, NODE_PATH, NODE_EXTRA_CA_CERTS, TS_NODE_OPTIONS, preload, and
// untrusted proxy variables are unconditionally stripped from both baseEnv and
// extra.
func BuildCleanNodeEnv(baseEnv []string, extra map[string]string) []string {
	clean := make(map[string]string, len(allowedBaseEnvKeys)+len(extra)+4)
	canonicalKey := make(map[string]string, len(allowedBaseEnvKeys)+len(extra)+4)

	for _, kv := range baseEnv {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := kv[:eq]
		v := kv[eq+1:]
		upper := strings.ToUpper(k)
		if IsForbiddenNodeEnvKey(upper) {
			continue
		}
		if _, allowed := allowedBaseEnvKeys[upper]; !allowed {
			continue
		}
		clean[upper] = v
		canonicalKey[upper] = k
	}

	// Default controlled host markers.
	defaults := map[string]string{
		"NODE_ENV":            "production",
		"NEOWARP_PLUGIN_HOST": "1",
	}
	for k, v := range defaults {
		upper := strings.ToUpper(k)
		clean[upper] = v
		canonicalKey[upper] = k
	}

	// Apply explicit host-controlled variables, still filtered by denylist.
	for k, v := range extra {
		upper := strings.ToUpper(strings.TrimSpace(k))
		if IsForbiddenNodeEnvKey(upper) {
			continue
		}
		clean[upper] = v
		canonicalKey[upper] = strings.TrimSpace(k)
	}

	keys := make([]string, 0, len(clean))
	for upper := range clean {
		keys = append(keys, upper)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, upper := range keys {
		out = append(out, canonicalKey[upper]+"="+clean[upper])
	}
	return out
}
