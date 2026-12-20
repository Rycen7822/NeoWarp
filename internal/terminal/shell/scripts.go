package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/assets/bootstrap"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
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
	cachedScriptsOnce sync.Once
	cachedScripts     map[string][]byte
)

func normalizedEmbeddedScripts() map[string][]byte {
	cachedScriptsOnce.Do(func() {
		m := make(map[string][]byte, len(allScriptNames))
		for _, name := range allScriptNames {
			data, err := fs.ReadFile(bootstrap.Scripts, name)
			if err != nil {
				continue
			}
			if bytes.IndexByte(data, '\r') >= 0 {
				data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
			}
			m[name] = data
		}
		cachedScripts = m
	})
	return cachedScripts
}

// StagedScripts holds on-disk paths for bootstrap scripts deployed beside a
// binary or inside a staging directory for direct shell sourcing.
type StagedScripts struct {
	Dir        string
	Pwsh       string
	Bash       string
	Zsh        string
	Fish       string
	WSLZshInit string
}

// PathForShell returns the staged script path for kind, or empty string if
// kind does not have a dedicated shell integration script.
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

// ScriptBytes returns the raw UTF-8 LF bytes of a named embedded script.
func ScriptBytes(name string) ([]byte, error) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return nil, fmt.Errorf("shell: invalid script name %q", name)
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

// FlattenShellScript strips UTF-8 BOM, blank lines, and full-line comments,
// then joins remaining lines with semicolons for single-line canonical TTY input.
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
		// Keep a single leading space when present so HIST_IGNORE_SPACE hides
		// init commands from shell history.
		if strings.HasPrefix(line, " ") {
			parts = append(parts, " "+trimmed)
		} else {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, ";")
}

// ResolveStagedScripts computes expected paths for pre-deployed bootstrap
// scripts located in dir without writing to disk.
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

// StageBootstrapScripts writes all embedded shell integration scripts with pure
// LF line endings into dir so local and WSL shells can source them directly.
func StageBootstrapScripts(dir string) (StagedScripts, error) {
	if strings.TrimSpace(dir) == "" {
		return StagedScripts{}, errors.New("shell: staging directory must not be empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return StagedScripts{}, fmt.Errorf("shell: create staging dir %q: %w", dir, err)
	}
	cached := normalizedEmbeddedScripts()
	var scratch []byte
	for _, name := range allScriptNames {
		data, ok := cached[name]
		if !ok {
			var err error
			data, err = ScriptBytes(name)
			if err != nil {
				return StagedScripts{}, err
			}
		}
		target := filepath.Join(dir, name)
		if fileMatchesBytes(target, data, &scratch) {
			continue
		}
		if err := pathguard.WriteFileAtomic(target, data, 0o644); err != nil {
			return StagedScripts{}, fmt.Errorf("shell: stage %q: %w", name, err)
		}
	}
	return ResolveStagedScripts(dir), nil
}
