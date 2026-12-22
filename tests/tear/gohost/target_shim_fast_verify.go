package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

func init() {
	registerTarget("shim_fast_verify", openShimFastVerifyTarget)
}

var (
	shimBinsOnce  sync.Once
	shimBinCached string
	shimChildBin  string
	shimBinsErr   error
)

const shimChildSource = `package main

import (
	"encoding/json"
	"os"
)

func main() {
	out := map[string]string{
		"version": os.Getenv("NEOWARP_ADE_ACTIVE_VERSION"),
		"vt":      os.Getenv("MYGO_GHOSTTY_VT"),
		"conpty":  os.Getenv("NEOWARP_CONPTY_DLL"),
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
`

func ensureShimTestBinaries() (string, string, error) {
	shimBinsOnce.Do(func() {
		ext := ""
		if runtime.GOOS == "windows" {
			ext = ".exe"
		}
		cacheDir := filepath.Join(".work", "tmp", "tear-shim-bins")
		if abs, err := filepath.Abs(cacheDir); err == nil {
			cacheDir = abs
		}
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			shimBinsErr = fmt.Errorf("create shim cache dir: %w", err)
			return
		}

		pid := os.Getpid()
		if explicit := strings.TrimSpace(os.Getenv("TEAR_SHIM_BIN")); explicit != "" {
			if _, err := os.Stat(explicit); err == nil {
				shimBinCached = explicit
			}
		}
		if shimBinCached == "" {
			dst := filepath.Join(cacheDir, fmt.Sprintf("neowarp-shim-%d%s", pid, ext))
			cmd := exec.Command("go", "build", "-tags", "mygo_nowebview", "-o", dst, "./cmd/neowarp-shim")
			procutil.HideWindow(cmd)
			if out, err := cmd.CombinedOutput(); err != nil {
				shimBinsErr = fmt.Errorf("build neowarp-shim: %w: %s", err, strings.TrimSpace(string(out)))
				return
			}
			shimBinCached = dst
		}

		srcPath := filepath.Join(cacheDir, fmt.Sprintf("shim_child_%d.go", pid))
		if err := os.WriteFile(srcPath, []byte(shimChildSource), 0o644); err != nil {
			shimBinsErr = fmt.Errorf("write shim child source: %w", err)
			return
		}
		defer func() { _ = os.Remove(srcPath) }()
		childDst := filepath.Join(cacheDir, fmt.Sprintf("shim-child-%d%s", pid, ext))
		cmd := exec.Command("go", "build", "-o", childDst, srcPath)
		procutil.HideWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			shimBinsErr = fmt.Errorf("build shim child: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		shimChildBin = childDst
	})
	return shimBinCached, shimChildBin, shimBinsErr
}

type shimFastPointerJSON struct {
	SchemaVersion   int    `json:"schema_version"`
	Version         string `json:"version"`
	TargetExe       string `json:"target_exe"`
	TargetExeSHA256 string `json:"target_exe_sha256"`
	GhosttyVTDLL    string `json:"ghostty_vt_dll"`
	GhosttyVTSHA256 string `json:"ghostty_vt_sha256"`
	ConPTYDLL       string `json:"conpty_dll,omitempty"`
	ConPTYDLLSHA256 string `json:"conpty_dll_sha256,omitempty"`
}

type shimFastVerifyTarget struct {
	bug           string
	dir           string
	ownDir        bool
	shimExePath   string
	childTemplate string
	mu            sync.Mutex
	activeVer     string
	conptyMode    string
	tampered      bool
	conptyIsDir   bool
	filenameSwap  bool
	stampCorrupt  bool
	launchCount   int
	fastHitCount  int
}

type shimFastVerifyAct struct {
	Op         string `json:"op"`
	Ver        string `json:"ver,omitempty"`
	File       string `json:"file,omitempty"`
	Kind       string `json:"kind,omitempty"`
	ConptyMode string `json:"conptyMode,omitempty"`
}

type shimFastVerifyReply struct {
	OK                 bool   `json:"ok"`
	FastExitCode       int    `json:"fastExitCode"`
	FullExitCode       int    `json:"fullExitCode"`
	FastStderr         string `json:"fastStderr,omitempty"`
	FullStderr         string `json:"fullStderr,omitempty"`
	FastStdoutVer      string `json:"fastStdoutVer,omitempty"`
	StampExistedBefore bool   `json:"stampExistedBefore"`
	StampExistsAfter   bool   `json:"stampExistsAfter"`
	StampValidJSON     bool   `json:"stampValidJson"`
	StampRewritten     bool   `json:"stampRewritten"`
	WasTampered        bool   `json:"wasTampered"`
	WasConptyDir       bool   `json:"wasConptyDir"`
	WasFilenameSwap    bool   `json:"wasFilenameSwap"`
	WasStampCorrupt    bool   `json:"wasStampCorrupt"`
}

type shimFastVerifySnap struct {
	ActiveVer    string `json:"activeVer"`
	ConptyMode   string `json:"conptyMode"`
	Tampered     bool   `json:"tampered"`
	StampExists  bool   `json:"stampExists"`
	LaunchCount  int    `json:"launchCount"`
	FastHitCount int    `json:"fastHitCount"`
}

func shimSHA256Hex(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func shimLinkOrCopy(src, dst string) error {
	_ = os.Remove(dst)
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o755)
}

func openShimFastVerifyTarget(_ context.Context, req openRequest) (targetInstance, error) {
	shimSrc, childSrc, err := ensureShimTestBinaries()
	if err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	dstShim := filepath.Join(dir, "neowarp-shim"+ext)
	if err := shimLinkOrCopy(shimSrc, dstShim); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t := &shimFastVerifyTarget{
		bug:           req.Bug,
		dir:           dir,
		ownDir:        ownDir,
		shimExePath:   dstShim,
		childTemplate: childSrc,
		activeVer:     "1.0.0",
		conptyMode:    "hashed",
	}
	if err := t.stageCleanVersion("1.0.0", "hashed"); err != nil {
		_ = t.Close()
		return nil, err
	}
	if err := t.stageCleanVersion("1.0.1", "hashed"); err != nil {
		_ = t.Close()
		return nil, err
	}
	if err := t.writePointer("1.0.0", "hashed", "neowarp.exe", "ghostty-vt.dll"); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

func (t *shimFastVerifyTarget) verDir(ver string) string {
	return filepath.Join(t.dir, "versions", ver)
}

func (t *shimFastVerifyTarget) stageCleanVersion(ver, conptyMode string) error {
	vdir := t.verDir(ver)
	_ = os.RemoveAll(vdir)
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		return err
	}
	exePath := filepath.Join(vdir, "neowarp.exe")
	if err := shimLinkOrCopy(t.childTemplate, exePath); err != nil {
		return err
	}
	vtPath := filepath.Join(vdir, "ghostty-vt.dll")
	if err := os.WriteFile(vtPath, []byte("CLEAN-VT-PAYLOAD-"+ver+"-0123456789"), 0o644); err != nil {
		return err
	}
	if conptyMode != "omitted" {
		cpPath := filepath.Join(vdir, "conpty.dll")
		if err := os.WriteFile(cpPath, []byte("CLEAN-CONPTY-PAYLOAD-"+ver+"-ABCDEF"), 0o644); err != nil {
			return err
		}
	}
	baseTime := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(exePath, baseTime, baseTime)
	_ = os.Chtimes(vtPath, baseTime, baseTime)
	if conptyMode != "omitted" {
		_ = os.Chtimes(filepath.Join(vdir, "conpty.dll"), baseTime, baseTime)
	}
	return nil
}

func (t *shimFastVerifyTarget) writePointer(ver, conptyMode, targetExe, vtDLL string) error {
	vdir := t.verDir(ver)
	exeHash, err := shimSHA256Hex(filepath.Join(vdir, "neowarp.exe"))
	if err != nil {
		return err
	}
	vtHash, err := shimSHA256Hex(filepath.Join(vdir, "ghostty-vt.dll"))
	if err != nil {
		return err
	}
	ptr := shimFastPointerJSON{
		SchemaVersion:   1,
		Version:         ver,
		TargetExe:       targetExe,
		TargetExeSHA256: exeHash,
		GhosttyVTDLL:    vtDLL,
		GhosttyVTSHA256: vtHash,
	}
	switch conptyMode {
	case "hashed":
		cpHash, err := shimSHA256Hex(filepath.Join(vdir, "conpty.dll"))
		if err != nil {
			return err
		}
		ptr.ConPTYDLL = "conpty.dll"
		ptr.ConPTYDLLSHA256 = cpHash
	case "unhashed":
		ptr.ConPTYDLL = "conpty.dll"
	}
	data, err := json.MarshalIndent(ptr, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(t.dir, "current.json"), data, 0o644)
}

func (t *shimFastVerifyTarget) runShimCmd(args ...string) (int, string, string) {
	cmd := exec.Command(t.shimExePath, args...)
	cmd.Dir = t.dir
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 99
			stderr.WriteString(err.Error())
		}
	}
	return code, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
}

func (t *shimFastVerifyTarget) resolveTargetFile(vdir, f string) string {
	switch f {
	case "exe":
		return filepath.Join(vdir, "neowarp.exe")
	case "vt":
		return filepath.Join(vdir, "ghostty-vt.dll")
	case "conpty":
		if t.conptyMode == "omitted" {
			return ""
		}
		return filepath.Join(vdir, "conpty.dll")
	default:
		return ""
	}
}

func (t *shimFastVerifyTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a shimFastVerifyAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	vdir := t.verDir(t.activeVer)
	stampPath := filepath.Join(vdir, "verified_launch.json")

	switch a.Op {
	case "launch_fast_or_verify":
		var stampBeforeBytes []byte
		stampExistedBefore := false
		if rawBefore, err := os.ReadFile(stampPath); err == nil {
			stampExistedBefore = true
			stampBeforeBytes = rawBefore
			oldT := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			_ = os.Chtimes(stampPath, oldT, oldT)
		}
		var mtimeBefore int64
		if info, err := os.Stat(stampPath); err == nil {
			mtimeBefore = info.ModTime().UnixNano()
		}

		fastCode, fastOut, fastErr := t.runShimCmd()
		if t.bug == "shim_accept_tampered" && t.tampered {
			fastCode = 0
			fastErr = ""
		}

		stampExistsAfter := false
		stampValidJSON := false
		stampRewritten := false
		if rawAfter, err := os.ReadFile(stampPath); err == nil {
			stampExistsAfter = true
			var tmp map[string]any
			if json.Unmarshal(rawAfter, &tmp) == nil && tmp["version"] == t.activeVer {
				stampValidJSON = true
			}
			if info, serr := os.Stat(stampPath); serr == nil {
				if !stampExistedBefore || info.ModTime().UnixNano() != mtimeBefore || !bytes.Equal(rawAfter, stampBeforeBytes) {
					stampRewritten = true
				}
			}
		}

		fullCode, _, fullErr := t.runShimCmd("--shim-info", "--app-root", t.dir)
		var childOut struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal([]byte(fastOut), &childOut)

		t.launchCount++
		if fastCode == 0 && stampExistedBefore && !stampRewritten {
			t.fastHitCount++
		}
		rep := shimFastVerifyReply{
			OK:                 true,
			FastExitCode:       fastCode,
			FullExitCode:       fullCode,
			FastStderr:         sanitizeTrialError(t.dir, fastErr),
			FullStderr:         sanitizeTrialError(t.dir, fullErr),
			FastStdoutVer:      childOut.Version,
			StampExistedBefore: stampExistedBefore,
			StampExistsAfter:   stampExistsAfter,
			StampValidJSON:     stampValidJSON,
			StampRewritten:     stampRewritten,
			WasTampered:        t.tampered,
			WasConptyDir:       t.conptyIsDir,
			WasFilenameSwap:    t.filenameSwap,
			WasStampCorrupt:    t.stampCorrupt,
		}
		if fastCode == 0 && stampValidJSON {
			t.stampCorrupt = false
		}
		return rep, nil

	case "tamper_size":
		target := t.resolveTargetFile(vdir, a.File)
		if target == "" {
			return shimFastVerifyReply{OK: true}, nil
		}
		if info, err := os.Stat(target); err != nil || info.IsDir() {
			return shimFastVerifyReply{OK: true}, nil
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return shimFastVerifyReply{OK: true}, nil
		}
		_ = os.Remove(target)
		if err := os.WriteFile(target, append(data, []byte("-EXTRA")...), 0o755); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		if a.File != "conpty" || t.conptyMode == "hashed" {
			t.tampered = true
		}
		return shimFastVerifyReply{OK: true}, nil

	case "tamper_mtime_only":
		target := t.resolveTargetFile(vdir, a.File)
		if target == "" {
			return shimFastVerifyReply{OK: true}, nil
		}
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			nextT := info.ModTime().Add(5 * time.Second)
			_ = os.Chtimes(target, nextT, nextT)
		}
		return shimFastVerifyReply{OK: true}, nil

	case "tamper_content_new_mtime":
		target := t.resolveTargetFile(vdir, a.File)
		if target == "" || a.File == "exe" {
			return shimFastVerifyReply{OK: true}, nil
		}
		info, err := os.Stat(target)
		if err != nil || info.IsDir() {
			return shimFastVerifyReply{OK: true}, nil
		}
		data, err := os.ReadFile(target)
		if err != nil || len(data) == 0 {
			return shimFastVerifyReply{OK: true}, nil
		}
		if data[0] == '!' {
			data[0] = '?'
		} else {
			data[0] = '!'
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		nextT := info.ModTime().Add(3 * time.Second)
		_ = os.Chtimes(target, nextT, nextT)
		if a.File != "conpty" || t.conptyMode == "hashed" {
			t.tampered = true
		}
		return shimFastVerifyReply{OK: true}, nil

	case "replace_conpty_with_dir":
		if t.conptyMode == "omitted" {
			return shimFastVerifyReply{OK: true}, nil
		}
		cpPath := filepath.Join(vdir, "conpty.dll")
		_ = os.RemoveAll(cpPath)
		if err := os.MkdirAll(cpPath, 0o755); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		t.conptyIsDir = true
		return shimFastVerifyReply{OK: true}, nil

	case "swap_filename_same_stat":
		vtPath := filepath.Join(vdir, "ghostty-vt.dll")
		info, err := os.Stat(vtPath)
		if err != nil || info.IsDir() {
			return shimFastVerifyReply{OK: true}, nil
		}
		data, err := os.ReadFile(vtPath)
		if err != nil || len(data) == 0 {
			return shimFastVerifyReply{OK: true}, nil
		}
		alt := append([]byte(nil), data...)
		alt[0] ^= 0x7F
		altPath := filepath.Join(vdir, "alt-vt.dll")
		if err := os.WriteFile(altPath, alt, 0o644); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		_ = os.Chtimes(altPath, info.ModTime(), info.ModTime())
		rawPtr, err := os.ReadFile(filepath.Join(t.dir, "current.json"))
		if err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		var ptr shimFastPointerJSON
		if err := json.Unmarshal(rawPtr, &ptr); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		ptr.GhosttyVTDLL = "alt-vt.dll"
		outPtr, err := json.MarshalIndent(ptr, "", "  ")
		if err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		if err := os.WriteFile(filepath.Join(t.dir, "current.json"), outPtr, 0o644); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		t.tampered = true
		t.filenameSwap = true
		return shimFastVerifyReply{OK: true}, nil

	case "corrupt_stamp":
		_ = os.RemoveAll(stampPath)
		switch a.Kind {
		case "truncated":
			_ = os.WriteFile(stampPath, []byte(`{"version":"1.0.0","target_exe_size":`), 0o644)
		case "garbage":
			_ = os.WriteFile(stampPath, []byte(`NOT_JSON_AT_ALL!!!`), 0o644)
		case "wrong_ver":
			_ = os.WriteFile(stampPath, []byte(`{"version":"9.9.9","target_exe_sha256":"dead"}`), 0o644)
		case "zero_mtime":
			_ = os.WriteFile(stampPath, []byte(`{"version":"`+t.activeVer+`","target_exe_size":0,"target_exe_mtime_ns":0}`), 0o644)
		default:
			_ = os.WriteFile(stampPath, []byte(`{}`), 0o644)
		}
		t.stampCorrupt = true
		return shimFastVerifyReply{OK: true}, nil

	case "restore_valid":
		ver := a.Ver
		if ver == "" {
			ver = t.activeVer
		}
		mode := a.ConptyMode
		if mode == "" {
			mode = t.conptyMode
		}
		if err := t.stageCleanVersion(ver, mode); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		if err := t.writePointer(ver, mode, "neowarp.exe", "ghostty-vt.dll"); err != nil {
			return shimFastVerifyReply{OK: false, FastStderr: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		t.activeVer = ver
		t.conptyMode = mode
		t.tampered = false
		t.conptyIsDir = false
		t.filenameSwap = false
		t.stampCorrupt = false
		return shimFastVerifyReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown shim_fast_verify op %q", a.Op)
	}
}

func (t *shimFastVerifyTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	stampPath := filepath.Join(t.verDir(t.activeVer), "verified_launch.json")
	_, err := os.Stat(stampPath)
	return shimFastVerifySnap{
		ActiveVer:    t.activeVer,
		ConptyMode:   t.conptyMode,
		Tampered:     t.tampered,
		StampExists:  err == nil,
		LaunchCount:  t.launchCount,
		FastHitCount: t.fastHitCount,
	}, nil
}

func (t *shimFastVerifyTarget) Close() error {
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
