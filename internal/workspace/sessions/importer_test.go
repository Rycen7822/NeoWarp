package sessions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

const sample020JSON = `{
  "manual_order": true,
  "projects": [
    {
      "id": "11111111-1111-4111-8111-111111111111",
      "host": "Local",
      "directory": "D:\\dev\\alpha",
      "pinned": true,
      "last_used": 1760000000000,
      "manual_order": false,
      "sessions": [
        {
          "id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1",
          "title": "Codex Main",
          "provider": "Codex",
          "shell": { "program": "pwsh.exe", "kind": "PowerShell" },
          "environment": { "CODEX_HOME": "D:\\dev\\codex-home" },
          "activation": { "Venv": "D:\\dev\\alpha\\.venv" },
          "command": "codex -m o3",
          "identity": { "id": "codex-sess-1", "transcript": "D:/dev/codex-home/sessions/2026/12/12/a.jsonl" },
          "resume_command": null,
          "pinned": true,
          "last_used": 1760000000000
        },
        {
          "id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2",
          "title": "Hermes Local",
          "provider": "Hermes",
          "shell": { "program": "pwsh.exe", "kind": "PowerShell" },
          "environment": {},
          "activation": "None",
          "command": "hermes",
          "identity": { "id": "hermes-42", "transcript": null },
          "resume_command": null,
          "pinned": false,
          "last_used": 1759000000000
        },
        {
          "id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3",
          "title": "Custom Agent",
          "provider": "Custom",
          "shell": { "program": "bash", "kind": "Bash" },
          "environment": { "FOO": "bar" },
          "activation": { "Conda": { "environment": "D:\\conda\\envs\\ml", "executable": "D:\\conda\\Scripts\\conda.exe" } },
          "command": "my-cli --start",
          "identity": null,
          "resume_command": "my-cli --attach 99",
          "pinned": false,
          "last_used": 1759990000000
        }
      ]
    },
    {
      "id": "22222222-2222-4222-8222-222222222222",
      "host": { "Wsl": "Ubuntu-24.04" },
      "directory": "/home/me/beta",
      "pinned": false,
      "last_used": 1759999000000,
      "manual_order": true,
      "sessions": [
        {
          "id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1",
          "title": "Claude WSL",
          "provider": "Claude",
          "shell": { "program": "/usr/bin/zsh", "kind": "Zsh" },
          "environment": { "CLAUDE_CONFIG_DIR": "~/.claude-work" },
          "activation": { "Conda": { "environment": "/opt/conda/envs/research", "executable": null } },
          "command": "claude --model sonnet",
          "identity": { "id": "claude-uuid-7", "transcript": "/home/me/.claude-work/projects/-home-me-beta/c.jsonl" },
          "resume_command": null,
          "pinned": false,
          "last_used": 1759999000000
        },
        {
          "id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2",
          "title": "Pi Legacy Short ID",
          "provider": "Pi",
          "shell": { "program": "/usr/bin/fish", "kind": "Fish" },
          "environment": {},
          "activation": "None",
          "command": "pi --session short12",
          "identity": { "id": "short12", "transcript": "/home/me/beta/short12" },
          "resume_command": null,
          "pinned": false,
          "last_used": 1759998000000
        }
      ]
    }
  ]
}`

func TestImport020AllProvidersHostsActivationsAndIdempotency(t *testing.T) {
	baseDir := t.TempDir()
	srcDir := filepath.Join(baseDir, "neowarp-020")
	destDir := filepath.Join(baseDir, "neowarp-ade")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(srcDir, "project_sessions.json")
	srcBytes := []byte(sample020JSON)
	if err := os.WriteFile(srcPath, srcBytes, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(srcPath, 0o644) })

	wantSum := sha256.Sum256(srcBytes)
	wantSHA := hex.EncodeToString(wantSum[:])
	fixedNow := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	res, err := Import020(srcPath, destDir, ImportOptions{
		ShowHistory: true,
		Now:         func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("Import020 failed: %v", err)
	}
	if res.Skipped {
		t.Fatal("first import reported Skipped=true")
	}
	if res.State.SourceSHA256 != wantSHA {
		t.Fatalf("source_sha256 = %q, want %q", res.State.SourceSHA256, wantSHA)
	}
	if res.State.ProjectCount != 2 || res.State.SessionCount != 5 {
		t.Fatalf("counts = %d/%d, want 2/5", res.State.ProjectCount, res.State.SessionCount)
	}
	if !res.File.ShowHistory {
		t.Fatal("ShowHistory flag not preserved")
	}
	if !res.Catalog.ManualOrder || len(res.Catalog.Projects) != 2 {
		t.Fatalf("unexpected catalog header: %+v", res.Catalog)
	}

	p0 := res.Catalog.Projects[0]
	if !p0.Host.IsLocal() || !p0.Pinned || p0.Directory != `D:\dev\alpha` {
		t.Fatalf("project[0] = %+v", p0)
	}
	s0 := p0.Sessions[0]
	if s0.Provider != domain.ProviderCodex || s0.Shell.Kind != domain.ShellPowerShell ||
		s0.Activation.Kind != domain.ActivationVenv || s0.Activation.Venv != `D:\dev\alpha\.venv` ||
		!s0.Pinned || s0.Identity == nil || s0.Identity.ID != "codex-sess-1" {
		t.Fatalf("codex session = %+v", s0)
	}
	s1 := p0.Sessions[1]
	if s1.Provider != domain.ProviderHermes || s1.Activation.Kind != domain.ActivationNone ||
		s1.Identity == nil || s1.Identity.ID != "hermes-42" || s1.Identity.Transcript != "" {
		t.Fatalf("hermes session = %+v", s1)
	}
	s2 := p0.Sessions[2]
	if s2.Provider != domain.ProviderCustom || s2.Activation.Kind != domain.ActivationConda ||
		s2.Activation.Env != `D:\conda\envs\ml` || s2.Activation.Executable != `D:\conda\Scripts\conda.exe` ||
		s2.ResumeCommand != "my-cli --attach 99" {
		t.Fatalf("custom session = %+v", s2)
	}

	p1 := res.Catalog.Projects[1]
	if p1.Host.Distro != "Ubuntu-24.04" || !p1.ManualOrder {
		t.Fatalf("project[1] = %+v", p1)
	}
	s3 := p1.Sessions[0]
	if s3.Provider != domain.ProviderClaude || s3.Shell.Kind != domain.ShellZsh ||
		s3.Activation.Kind != domain.ActivationConda || s3.Activation.Executable != "" {
		t.Fatalf("claude session = %+v", s3)
	}
	// Verify legacy Pi repo-relative transcript cleanup (0.2.0 mod.rs:1001-1016).
	s4 := p1.Sessions[1]
	if s4.Provider != domain.ProviderPi || s4.Shell.Kind != domain.ShellFish ||
		s4.Identity == nil || s4.Identity.ID != "short12" || s4.Identity.Transcript != "" {
		t.Fatalf("pi legacy cleanup failed: %+v", s4)
	}

	// Verify source directory and source file are completely untouched.
	srcEntries, err := os.ReadDir(srcDir)
	if err != nil || len(srcEntries) != 1 || srcEntries[0].Name() != "project_sessions.json" {
		t.Fatalf("source dir modified: entries=%v err=%v", srcEntries, err)
	}
	afterSrc, err := os.ReadFile(srcPath)
	if err != nil || !bytes.Equal(afterSrc, srcBytes) {
		t.Fatalf("source file changed after import")
	}

	// Verify ADE isolated data dir has catalog.json, import_state.json, and raw snapshot.
	snapBytes, err := os.ReadFile(filepath.Join(destDir, SourceCopyFileName))
	if err != nil || !bytes.Equal(snapBytes, srcBytes) {
		t.Fatalf("source copy mismatch: err=%v", err)
	}
	store := NewStore(destDir)
	st, err := store.ImportState()
	if err != nil || st.SourceSHA256 != wantSHA {
		t.Fatalf("ImportState() = %+v, %v", st, err)
	}

	// Idempotent re-import: must skip and preserve ADE-side edits (e.g. pin toggle).
	if _, err := store.ToggleSessionPin(p0.ID, s1.ID); err != nil {
		t.Fatalf("ToggleSessionPin: %v", err)
	}
	second, err := Import020(srcPath, destDir, ImportOptions{
		Now: func() time.Time { return fixedNow.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("second Import020: %v", err)
	}
	if !second.Skipped {
		t.Fatal("second import with same sha256 must set Skipped=true")
	}
	if !second.State.ImportedAt.Equal(fixedNow) {
		t.Fatalf("idempotent re-import mutated ImportedAt: %v", second.State.ImportedAt)
	}
	if got := second.Catalog.Session(s1.ID); got == nil || !got.Pinned {
		t.Fatalf("idempotent re-import lost ADE-side pin toggle: %+v", got)
	}

	// Verify Store persistence of project pin and ShowHistory toggle.
	if _, err := store.ToggleProjectPin(p1.ID); err != nil {
		t.Fatalf("ToggleProjectPin: %v", err)
	}
	if _, err := store.SetShowHistory(false); err != nil {
		t.Fatalf("SetShowHistory: %v", err)
	}
	reloaded, err := store.Load()
	if err != nil {
		t.Fatalf("Store.Load: %v", err)
	}
	if reloaded.ShowHistory || !reloaded.Catalog.Projects[1].Pinned {
		t.Fatalf("reloaded store state mismatch: showHistory=%v p1.Pinned=%v",
			reloaded.ShowHistory, reloaded.Catalog.Projects[1].Pinned)
	}
}

func TestImport020CorruptRejectionAndIsolation(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"invalid json", "{broken"},
		{"trailing garbage", `{"manual_order":false,"projects":[]} {"extra":1}`},
		{"missing projects", `{"manual_order":false}`},
		{
			"unknown provider",
			`{"manual_order":false,"projects":[{"id":"p1","host":"Local","directory":"/a",` +
				`"pinned":false,"last_used":1,"manual_order":false,"sessions":[` +
				`{"id":"s1","title":"x","provider":"Cursor","shell":{"program":"bash","kind":"Bash"},` +
				`"environment":{},"activation":"None","command":"x","pinned":false,"last_used":1}]}]}`,
		},
		{
			"empty wsl distro",
			`{"manual_order":false,"projects":[{"id":"p1","host":{"Wsl":""},"directory":"/a",` +
				`"pinned":false,"last_used":1,"manual_order":false,"sessions":[]}]}`,
		},
		{
			"unknown activation",
			`{"manual_order":false,"projects":[{"id":"p1","host":"Local","directory":"/a",` +
				`"pinned":false,"last_used":1,"manual_order":false,"sessions":[` +
				`{"id":"s1","title":"x","provider":"Codex","shell":{"program":"bash","kind":"Bash"},` +
				`"environment":{},"activation":"Poetry","command":"codex","pinned":false,"last_used":1}]}]}`,
		},
		{
			"duplicate session id",
			`{"manual_order":false,"projects":[{"id":"p1","host":"Local","directory":"/a",` +
				`"pinned":false,"last_used":1,"manual_order":false,"sessions":[` +
				`{"id":"dup","title":"a","provider":"Codex","shell":{"program":"bash","kind":"Bash"},` +
				`"environment":{},"activation":"None","command":"codex","pinned":false,"last_used":1},` +
				`{"id":"dup","title":"b","provider":"Claude","shell":{"program":"bash","kind":"Bash"},` +
				`"environment":{},"activation":"None","command":"claude","pinned":false,"last_used":2}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src := filepath.Join(root, "src", "project_sessions.json")
			dest := filepath.Join(root, "dest")
			if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Import020(src, dest, ImportOptions{})
			if !errors.Is(err, ErrCorruptCatalog) {
				t.Fatalf("got err=%v, want ErrCorruptCatalog", err)
			}
			if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("corrupt import must not create dest dir, statErr=%v", statErr)
			}
		})
	}

	// Destination dir must never overlap source dir.
	shared := t.TempDir()
	src := filepath.Join(shared, "project_sessions.json")
	if err := os.WriteFile(src, []byte(`{"manual_order":false,"projects":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Import020(src, shared, ImportOptions{}); !errors.Is(err, ErrSourceInDestDir) {
		t.Fatalf("shared dir err=%v, want ErrSourceInDestDir", err)
	}
}

func TestFilterCatalog72hPinsActiveAndHistoryToggle(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Hour)
	exactly72h := now.Add(-domain.HideAfter)
	stale := now.Add(-domain.HideAfter - time.Minute)

	cat := domain.Catalog{
		Projects: []domain.Project{
			{
				ID:        "p-stale-unpinned",
				Host:      domain.Host{},
				Directory: "/stale",
				LastUsed:  stale,
				Sessions: []domain.Session{
					{ID: "s-old-unpinned", Title: "Old", Provider: domain.ProviderCodex, LastUsed: stale},
				},
			},
			{
				ID:        "p-mixed",
				Host:      domain.Host{Distro: "Ubuntu"},
				Directory: "/mixed",
				LastUsed:  recent,
				Sessions: []domain.Session{
					{ID: "s-old-pinned", Title: "Pinned Old", Provider: domain.ProviderPi, Pinned: true, LastUsed: stale},
					{ID: "s-old-active", Title: "Active Old", Provider: domain.ProviderClaude, LastUsed: stale},
					{ID: "s-boundary", Title: "Exact 72h", Provider: domain.ProviderCodex, LastUsed: exactly72h},
					{ID: "s-hidden", Title: "Hidden", Provider: domain.ProviderHermes, LastUsed: stale},
				},
			},
			{
				ID:        "p-pinned-empty",
				Host:      domain.Host{},
				Directory: "/pinned-only",
				Pinned:    true,
				LastUsed:  stale,
				Sessions: []domain.Session{
					{ID: "s-very-old", Title: "Very Old", Provider: domain.ProviderCodex, LastUsed: stale},
				},
			},
		},
	}

	active := map[string]bool{"s-old-active": true}
	vis := FilterCatalog(cat, FilterOptions{Now: now, ShowHistory: false, ActiveSessions: active})
	if len(vis) != 2 {
		t.Fatalf("visible projects = %d, want 2 (%+v)", len(vis), vis)
	}
	// Pinned project comes first even with stale timestamp.
	if vis[0].Project.ID != "p-pinned-empty" || len(vis[0].Sessions) != 0 {
		t.Fatalf("vis[0] = %+v", vis[0])
	}
	if vis[1].Project.ID != "p-mixed" || len(vis[1].Sessions) != 3 {
		t.Fatalf("vis[1] = %+v", vis[1])
	}
	// Pinned session first, then recent/active/boundary.
	if vis[1].Sessions[0].ID != "s-old-pinned" || vis[1].Sessions[1].ID != "s-boundary" || vis[1].Sessions[2].ID != "s-old-active" {
		t.Fatalf("session order = %+v", vis[1].Sessions)
	}
	if hidden := HiddenSessionCount(cat, now, active); hidden != 3 {
		t.Fatalf("HiddenSessionCount = %d, want 3", hidden)
	}

	// ShowHistory reveals all projects and stale sessions.
	all := FilterCatalog(cat, FilterOptions{Now: now, ShowHistory: true, ActiveSessions: active})
	if len(all) != 3 || len(all[1].Sessions) != 4 || len(all[2].Sessions) != 1 {
		t.Fatalf("ShowHistory=true visible = %+v", all)
	}
}

func TestParseCommandAndExactResumeCommand(t *testing.T) {
	// ParseCommand recognizes all 4 CLI providers + wrappers + PowerShell env assignments.
	p1, ok := ParseCommand(`$env:CODEX_HOME='D:\codex'; & codex -m o3`, domain.ShellPowerShell)
	if !ok || p1.Provider != domain.ProviderCodex || p1.Environment["CODEX_HOME"] != `D:\codex` || p1.Resuming {
		t.Fatalf("powershell parse = %+v ok=%v", p1, ok)
	}
	p2, ok := ParseCommand(`env CLAUDE_CONFIG_DIR=/tmp/c uv run --project /repo claude --resume abc-123`, domain.ShellBash)
	if !ok || p2.Provider != domain.ProviderClaude || !p2.Resuming || p2.Identity == nil || p2.Identity.ID != "abc-123" {
		t.Fatalf("uv wrapper parse = %+v ok=%v", p2, ok)
	}
	if _, ok := ParseCommand("codex --help", domain.ShellBash); ok {
		t.Fatal("--help must not be treated as a CLI agent session")
	}
	if _, ok := ParseCommand("pi install foo", domain.ShellBash); ok {
		t.Fatal("pi install must not be treated as a CLI agent session")
	}

	// BuildResumeCommand requires confirmed identity or explicit override.
	unbound := domain.Session{
		Provider: domain.ProviderCodex,
		Shell:    domain.SavedShell{Program: "bash", Kind: domain.ShellBash},
		Command:  "codex -m o3",
	}
	if _, err := BuildResumeCommand(unbound); !errors.Is(err, ErrUnconfirmedIdentity) {
		t.Fatalf("unbound resume err=%v, want ErrUnconfirmedIdentity", err)
	}

	// Confirmed Codex resume preserves supported flags and strips initial prompt.
	codexSess := unbound
	codexSess.Identity = &domain.Identity{ID: "sess-xyz"}
	codexSess.Command = `codex -m o3 --search "fix bug"`
	gotCmd, err := BuildResumeCommand(codexSess)
	if err != nil {
		t.Fatalf("codex resume err: %v", err)
	}
	if gotCmd != "'codex' 'resume' 'sess-xyz' '-m' 'o3' '--search'" {
		t.Fatalf("codex resume = %q", gotCmd)
	}

	// Pi resume uses transcript path when available.
	piSess := domain.Session{
		Provider: domain.ProviderPi,
		Shell:    domain.SavedShell{Program: "zsh", Kind: domain.ShellZsh},
		Command:  "pi --model gpt-5",
		Identity: &domain.Identity{ID: "pi-1", Transcript: "/home/me/.pi/agent/sessions/pi-1.jsonl"},
	}
	gotPi, err := BuildResumeCommand(piSess)
	if err != nil || !strings.Contains(gotPi, "'--session' '/home/me/.pi/agent/sessions/pi-1.jsonl'") {
		t.Fatalf("pi resume = %q err=%v", gotPi, err)
	}

	// Launch script includes Venv / Conda activation cleanly.
	proj := domain.Project{Host: domain.Host{Distro: "Ubuntu"}, Directory: "/home/me/app"}
	piSess.Activation = domain.Activation{Kind: domain.ActivationVenv, Venv: "/home/me/app/.venv"}
	script, err := BuildLaunchScript(proj, piSess, LaunchResume)
	if err != nil {
		t.Fatalf("BuildLaunchScript: %v", err)
	}
	if !strings.Contains(script, "source '/home/me/app/.venv/bin/activate'") ||
		!strings.Contains(script, "'--session' '/home/me/.pi/agent/sessions/pi-1.jsonl'") {
		t.Fatalf("unexpected launch script:\n%s", script)
	}
}
