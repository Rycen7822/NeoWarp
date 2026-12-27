package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/assets/bootstrap"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const (
	ScriptNamePwsh       = "pwsh.ps1"
	ScriptNameBash       = "bash.sh"
	ScriptNameZsh        = "zsh.sh"
	ScriptNameFish       = "fish.fish"
	ScriptNameWSLZshInit = "wsl_zsh_init.sh"
)

var allScriptNames = []string{
	ScriptNamePwsh,
	ScriptNameBash,
	ScriptNameZsh,
	ScriptNameFish,
	ScriptNameWSLZshInit,
}

var (
	cachedScriptsOnce    sync.Once
	cachedScripts        map[string][]byte
	cachedScriptVersions map[string]string

	bootstrapOverlayMu      sync.RWMutex
	bootstrapOverlayDir     string
	effectiveScriptVersions map[string]string
)

const scriptVerPlaceholder = "__NEOWARP_SCRIPT_VER__"

func normalizeAndVersionScript(raw []byte) ([]byte, string) {
	data := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if bytes.IndexByte(data, '\r') >= 0 {
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	}
	sum := sha256.Sum256(data)
	ver := hex.EncodeToString(sum[:4])
	if bytes.Contains(data, []byte(scriptVerPlaceholder)) {
		data = bytes.ReplaceAll(data, []byte(scriptVerPlaceholder), []byte(ver))
	} else {
		data = bytes.Clone(data)
	}
	return data, ver
}

func normalizedEmbeddedScripts() map[string][]byte {
	cachedScriptsOnce.Do(func() {
		m := make(map[string][]byte, len(allScriptNames))
		vers := make(map[string]string, len(allScriptNames))
		for _, name := range allScriptNames {
			data, err := fs.ReadFile(bootstrap.Scripts, name)
			if err != nil {
				continue
			}
			norm, ver := normalizeAndVersionScript(data)
			vers[name] = ver
			m[name] = norm
		}
		cachedScripts = m
		cachedScriptVersions = vers
	})
	return cachedScripts
}

// SetBootstrapOverlayDir configures <dataDir>/plugins/bootstrap as the shell script overlay directory
// and refreshes effective script versions so idle shells live-reload via NW_RELOAD.
func SetBootstrapOverlayDir(dataDir string) {
	_ = normalizedEmbeddedScripts()
	trimmed := strings.TrimSpace(dataDir)
	overlayDir := ""
	if trimmed != "" {
		overlayDir = filepath.Join(trimmed, "plugins", "bootstrap")
	}
	vers := make(map[string]string, len(allScriptNames))
	for _, name := range allScriptNames {
		if overlayDir != "" {
			if _, ver, ok := readOverlayScript(overlayDir, name); ok {
				vers[name] = ver
				continue
			}
		}
		if ver := cachedScriptVersions[name]; ver != "" {
			vers[name] = ver
		}
	}
	bootstrapOverlayMu.Lock()
	bootstrapOverlayDir = overlayDir
	if overlayDir == "" {
		effectiveScriptVersions = nil
	} else {
		effectiveScriptVersions = vers
	}
	bootstrapOverlayMu.Unlock()
}

func readOverlayScript(overlayDir, name string) ([]byte, string, bool) {
	if overlayDir == "" || name == "" || strings.ContainsAny(name, `/\`) {
		return nil, "", false
	}
	p := filepath.Join(overlayDir, name)
	info, err := os.Lstat(p)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, "", false
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))) == 0 {
		return nil, "", false
	}
	data, ver := normalizeAndVersionScript(raw)
	return data, ver, true
}

func resolveOverlayDirForStaging(stagingDir string) string {
	bootstrapOverlayMu.RLock()
	configured := bootstrapOverlayDir
	bootstrapOverlayMu.RUnlock()
	if configured != "" {
		return configured
	}
	cleaned := filepath.Clean(stagingDir)
	if strings.EqualFold(filepath.Base(cleaned), "bootstrap") {
		return filepath.Join(filepath.Dir(cleaned), "plugins", "bootstrap")
	}
	return ""
}

// ScriptVersion returns the 8-hex-char content version for kind's effective bootstrap script.
func ScriptVersion(kind terminal.ShellKind) string {
	name, ok := ScriptNameForShell(kind)
	if !ok {
		return ""
	}
	_ = normalizedEmbeddedScripts()
	bootstrapOverlayMu.RLock()
	if ver := effectiveScriptVersions[name]; ver != "" {
		bootstrapOverlayMu.RUnlock()
		return ver
	}
	bootstrapOverlayMu.RUnlock()
	return cachedScriptVersions[name]
}

type StagedScripts struct {
	Dir        string
	Pwsh       string
	Bash       string
	Zsh        string
	Fish       string
	WSLZshInit string
}

func (s StagedScripts) PathForShell(kind terminal.ShellKind) string {
	switch kind {
	case terminal.ShellPwsh:
		return s.Pwsh
	case terminal.ShellBash:
		return s.Bash
	case terminal.ShellZsh:
		return s.Zsh
	case terminal.ShellFish:
		return s.Fish
	default:
		return ""
	}
}

// ScriptBytes returns the effective UTF-8 LF bytes of a named bootstrap script (overlay or embedded).
func ScriptBytes(name string) ([]byte, error) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return nil, fmt.Errorf("shell: invalid script name %q", name)
	}
	bootstrapOverlayMu.RLock()
	overlayDir := bootstrapOverlayDir
	bootstrapOverlayMu.RUnlock()
	if overlayDir != "" {
		if data, _, ok := readOverlayScript(overlayDir, name); ok {
			return data, nil
		}
	}
	if data, ok := normalizedEmbeddedScripts()[name]; ok {
		return bytes.Clone(data), nil
	}
	data, err := fs.ReadFile(bootstrap.Scripts, name)
	if err != nil {
		return nil, fmt.Errorf("shell: read embedded script %q: %w", name, err)
	}
	if bytes.IndexByte(data, '\r') >= 0 {
		return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), nil
	}
	return data, nil
}

func ScriptNameForShell(kind terminal.ShellKind) (string, bool) {
	switch kind {
	case terminal.ShellPwsh:
		return ScriptNamePwsh, true
	case terminal.ShellBash:
		return ScriptNameBash, true
	case terminal.ShellZsh:
		return ScriptNameZsh, true
	case terminal.ShellFish:
		return ScriptNameFish, true
	default:
		return "", false
	}
}

func WSLZshInitScript() ([]byte, error) {
	return ScriptBytes(ScriptNameWSLZshInit)
}

// FlattenShellScript strips BOM, blank lines, and # comments, joining lines with ';' for single-line TTY input.
func FlattenShellScript(raw string) string {
	raw = strings.TrimPrefix(raw, "\uFEFF")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(line, " ") {
			parts = append(parts, " "+trimmed)
		} else {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, ";")
}

// ResolveStagedScripts computes expected staged script paths in dir without writing to disk.
func ResolveStagedScripts(dir string) StagedScripts {
	if dir == "" {
		return StagedScripts{}
	}
	return StagedScripts{
		Dir:        dir,
		Pwsh:       filepath.Join(dir, ScriptNamePwsh),
		Bash:       filepath.Join(dir, ScriptNameBash),
		Zsh:        filepath.Join(dir, ScriptNameZsh),
		Fish:       filepath.Join(dir, ScriptNameFish),
		WSLZshInit: filepath.Join(dir, ScriptNameWSLZshInit),
	}
}

func fileMatchesBytes(path string, want []byte, scratch *[]byte) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() || info.Size() != int64(len(want)) {
		return false
	}
	if cap(*scratch) < len(want) {
		*scratch = make([]byte, len(want))
	}
	buf := (*scratch)[:len(want)]
	if _, err := io.ReadFull(f, buf); err != nil {
		return false
	}
	return bytes.Equal(buf, want)
}

// StageBootstrapScripts atomically writes effective bootstrap scripts (disk overlay or embedded)
// with LF endings into dir and updates effective versions for ScriptVersion.
func StageBootstrapScripts(dir string) (StagedScripts, error) {
	if strings.TrimSpace(dir) == "" {
		return StagedScripts{}, errors.New("shell: staging directory must not be empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return StagedScripts{}, fmt.Errorf("shell: create staging dir %q: %w", dir, err)
	}
	cached := normalizedEmbeddedScripts()
	overlayDir := resolveOverlayDirForStaging(dir)
	stagedVers := make(map[string]string, len(allScriptNames))
	var scratch []byte
	for _, name := range allScriptNames {
		var data []byte
		var ver string
		if ovData, ovVer, ok := readOverlayScript(overlayDir, name); ok {
			data = ovData
			ver = ovVer
		} else if emb, ok := cached[name]; ok {
			data = emb
			ver = cachedScriptVersions[name]
		} else {
			var err error
			data, err = ScriptBytes(name)
			if err != nil {
				return StagedScripts{}, err
			}
			_, ver = normalizeAndVersionScript(data)
		}
		target := filepath.Join(dir, name)
		if !fileMatchesBytes(target, data, &scratch) {
			if err := pathguard.WriteFileAtomic(target, data, 0o644); err != nil {
				return StagedScripts{}, fmt.Errorf("shell: stage %q: %w", name, err)
			}
		}
		if ver != "" {
			stagedVers[name] = ver
		}
	}
	bootstrapOverlayMu.Lock()
	effectiveScriptVersions = stagedVers
	bootstrapOverlayMu.Unlock()
	return ResolveStagedScripts(dir), nil
}
