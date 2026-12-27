package packaging_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func TestWindowsInstallerCoexistenceAndHandoffISS(t *testing.T) {
	root := repoRoot(t)
	issPath := filepath.Join(root, "packaging", "windows", "neowarp-ade.iss")
	raw, err := os.ReadFile(issPath)
	if err != nil {
		t.Fatalf("read %s: %v", issPath, err)
	}
	src := string(raw)
	if vs := validateWindowsInstallerISS(src); len(vs) != 0 {
		t.Fatalf("packaging/windows/neowarp-ade.iss failed contract checks: %v", vs)
	}

	mustReplace := func(old, repl string) string {
		t.Helper()
		if !strings.Contains(src, old) {
			t.Fatalf("fixture anchor %q not found in %s", old, issPath)
		}
		return strings.Replace(src, old, repl, 1)
	}

	drainBlock := "Filename: \"{app}\\{#MyAppExeName}\"; \\\r\n" +
		"  Parameters: \"--drain-handoff --target-version={#MyAppVersion}\"; \\\r\n" +
		"  Flags: runhidden waituntilterminated; \\\r\n" +
		"  StatusMsg: \"Preparing NeoWarp ADE upgrade handoff...\""
	switchBlock := "Filename: \"{app}\\{#MyAppExeName}\"; \\\r\n" +
		"  Parameters: \"--shim-switch-version={#MyAppVersion} -pty-protocol-version 1 -agent-protocol-version 1 --gc\"; \\\r\n" +
		"  Flags: runhidden waituntilterminated; \\\r\n" +
		"  StatusMsg: \"Activating NeoWarp ADE {#MyAppVersion}...\""
	normSrc := strings.ReplaceAll(src, "\r\n", "\n")
	drainNorm := strings.ReplaceAll(drainBlock, "\r\n", "\n")
	switchNorm := strings.ReplaceAll(switchBlock, "\r\n", "\n")
	if !strings.Contains(normSrc, drainNorm+"\n"+switchNorm) {
		t.Fatalf("expected adjacent --drain-handoff and --shim-switch-version entries in %s", issPath)
	}

	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "legacy AppId overwrites Rust install",
			src:  mustReplace("AppId=neowarp-ade-{#ReleaseChannel}", "AppId=neowarp-{#ReleaseChannel}"),
			want: "AppId",
		},
		{
			name: "legacy DefaultDirName overwrites Rust install",
			src:  mustReplace(`DefaultDirName={autopf}\NeoWarp ADE`, `DefaultDirName={autopf}\NeoWarp`),
			want: "DefaultDirName",
		},
		{
			name: "legacy localappdata cleanup touches Rust data dir",
			src:  mustReplace(`{localappdata}\neowarp-ade`, `{localappdata}\neowarp`),
			want: "neowarp-ade",
		},
		{
			name: "legacy registry subkey touches Rust hive",
			src:  mustReplace(`SOFTWARE\NeoWarpADE\{#MyAppName}`, `SOFTWARE\NeoWarp\{#MyAppName}`),
			want: "legacy Rust registry",
		},
		{
			name: "legacy App Paths touches Rust exe",
			src:  mustReplace(`App Paths\neowarp-ade.exe`, `App Paths\neowarp.exe`),
			want: "legacy Rust App Paths",
		},
		{
			name: "CloseApplications enabled breaks live upgrade",
			src:  mustReplace("CloseApplications=no", "CloseApplications=yes"),
			want: "CloseApplications=no",
		},
		{
			name: "shim-switch-version runs before drain-handoff",
			src:  strings.Replace(normSrc, drainNorm+"\n"+switchNorm, switchNorm+"\n"+drainNorm, 1),
			want: "must precede --shim-switch-version",
		},
		{
			name: "missing drain-handoff in Run",
			src:  strings.Replace(normSrc, drainNorm+"\n", "", 1),
			want: "missing --drain-handoff",
		},
		{
			name: "drain-handoff missing waituntilterminated",
			src: strings.Replace(
				normSrc,
				drainNorm,
				strings.Replace(drainNorm, "waituntilterminated", "nowait", 1),
				1,
			),
			want: "waituntilterminated",
		},
	}

	for _, tc := range cases {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			vs := validateWindowsInstallerISS(tc.src)
			if len(vs) == 0 {
				t.Fatalf("expected violation containing %q, got none", tc.want)
			}
			matched := false
			for _, v := range vs {
				if strings.Contains(v, tc.want) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected violation containing %q, got: %v", tc.want, vs)
			}
		})
	}
}

var (
	reISSQuotedName   = regexp.MustCompile(`(?i)\bName:\s*"([^"]+)"`)
	reISSQuotedSubkey = regexp.MustCompile(`(?i)\bSubkey:\s*"([^"]+)"`)
	reISSQuotedParams = regexp.MustCompile(`(?i)\bParameters:\s*"([^"]+)"`)
)

func parseISSSections(src string) map[string][]string {
	sections := make(map[string][]string)
	section := ""
	pending := ""
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if pending == "" {
			if line == "" || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
				continue
			}
		}
		if strings.HasSuffix(line, `\`) {
			part := strings.TrimSpace(strings.TrimSuffix(line, `\`))
			if pending == "" {
				pending = part
			} else {
				pending += " " + part
			}
			continue
		}
		if pending != "" {
			line = pending + " " + line
			pending = ""
		}
		sections[section] = append(sections[section], line)
	}
	if pending != "" {
		sections[section] = append(sections[section], pending)
	}
	return sections
}

func validateWindowsInstallerISS(src string) []string {
	sections := parseISSSections(src)
	var violations []string

	setup := make(map[string]string)
	for _, line := range sections["setup"] {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		setup[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}

	if appID := setup["appid"]; !strings.HasPrefix(strings.ToLower(appID), "neowarp-ade") {
		violations = append(violations, "[Setup] AppId must stay isolated under neowarp-ade*, got "+appID)
	}
	if dirName := setup["defaultdirname"]; !strings.Contains(strings.ToLower(dirName), "neowarp ade") {
		violations = append(violations, "[Setup] DefaultDirName must stay isolated under NeoWarp ADE, got "+dirName)
	}
	if closeApps := setup["closeapplications"]; !strings.EqualFold(closeApps, "no") {
		violations = append(violations, "[Setup] must keep CloseApplications=no, got "+closeApps)
	}

	hasUserAppDataADE := false
	hasLocalAppDataADE := false
	for _, entry := range sections["uninstalldelete"] {
		m := reISSQuotedName.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		lowerName := strings.ToLower(strings.TrimSpace(m[1]))
		for _, prefix := range []string{`{userappdata}\`, `{localappdata}\`} {
			if !strings.HasPrefix(lowerName, prefix) {
				continue
			}
			sub := strings.TrimPrefix(lowerName, prefix)
			if sub != "neowarp-ade" && !strings.HasPrefix(sub, `neowarp-ade\`) {
				violations = append(violations, "[UninstallDelete] must isolate data dir under neowarp-ade, got "+m[1])
			} else if sub == "neowarp-ade" {
				if prefix == `{userappdata}\` {
					hasUserAppDataADE = true
				} else {
					hasLocalAppDataADE = true
				}
			}
		}
	}
	if !hasUserAppDataADE || !hasLocalAppDataADE {
		violations = append(violations, "[UninstallDelete] must declare both {userappdata}\\neowarp-ade and {localappdata}\\neowarp-ade")
	}

	for _, entry := range sections["registry"] {
		lowerEntry := strings.ToLower(entry)
		if strings.Contains(lowerEntry, "neowarp://") {
			violations = append(violations, "[Registry] must not register legacy Rust neowarp:// URI scheme")
		}
		m := reISSQuotedSubkey.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		lowerKey := strings.ToLower(strings.TrimSpace(m[1]))
		if lowerKey == `software\neowarp` || strings.HasPrefix(lowerKey, `software\neowarp\`) {
			violations = append(violations, "[Registry] must not write legacy Rust registry key "+m[1])
		}
		if strings.HasSuffix(lowerKey, `\app paths\neowarp.exe`) {
			violations = append(violations, "[Registry] must not overwrite legacy Rust App Paths "+m[1])
		}
	}

	drainIdx := -1
	switchIdx := -1
	drainEntry := ""
	for i, entry := range sections["run"] {
		m := reISSQuotedParams.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		params := strings.ToLower(m[1])
		if strings.Contains(params, "--drain-handoff") && drainIdx < 0 {
			drainIdx = i
			drainEntry = entry
		}
		if strings.Contains(params, "--shim-switch-version") && switchIdx < 0 {
			switchIdx = i
		}
	}
	if drainIdx < 0 {
		violations = append(violations, "[Run] missing --drain-handoff entry")
	}
	if switchIdx < 0 {
		violations = append(violations, "[Run] missing --shim-switch-version entry")
	}
	if drainIdx >= 0 && switchIdx >= 0 && drainIdx >= switchIdx {
		violations = append(violations, "[Run] --drain-handoff must precede --shim-switch-version")
	}
	if drainIdx >= 0 && !strings.Contains(strings.ToLower(drainEntry), "waituntilterminated") {
		violations = append(violations, "[Run] --drain-handoff entry must include waituntilterminated")
	}

	return violations
}
