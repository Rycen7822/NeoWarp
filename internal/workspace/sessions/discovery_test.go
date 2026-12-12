package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

func boolPtr(b bool) *bool { return &b }

func TestStoreRootResolutionAllProvidersAndFallbacks(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Default store roots.
	codexQ := Query{Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderCodex}
	if got := codexQ.StoreRoot(); !strings.HasSuffix(got, "/.codex/sessions") {
		t.Fatalf("codex default root = %q", got)
	}
	codexEnv := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderCodex,
		Environment: map[string]string{"CODEX_HOME": "~/custom-codex"},
	}
	if got := codexEnv.StoreRoot(); !strings.HasSuffix(got, "/custom-codex/sessions") {
		t.Fatalf("codex CODEX_HOME tilde root = %q", got)
	}

	claudeQ := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderClaude,
		Environment: map[string]string{"CLAUDE_CONFIG_DIR": ".claude-local"},
	}
	if got := filepath.ToSlash(claudeQ.StoreRoot()); !strings.HasSuffix(got, "/repo/.claude-local/projects") {
		t.Fatalf("claude relative CLAUDE_CONFIG_DIR root = %q", got)
	}

	piDirectSessions := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderPi,
		Environment: map[string]string{"PI_CODING_AGENT_DIR": filepath.Join(home, "pi-data", "sessions")},
	}
	if got := piDirectSessions.StoreRoot(); strings.HasSuffix(got, "/sessions/sessions") {
		t.Fatalf("pi root duplicated sessions suffix: %q", got)
	}

	// Hermes local AppData fallback on Windows local host when AppData/Local/hermes exists.
	appDataHermes := filepath.Join(home, "AppData", "Local", "hermes")
	if err := os.MkdirAll(appDataHermes, 0o755); err != nil {
		t.Fatal(err)
	}
	hermesWin := Query{
		Host: domain.Host{}, Home: home, Directory: workDir,
		Provider: domain.ProviderHermes, WindowsLocal: boolPtr(true),
	}
	if got := hermesWin.StoreRoot(); !strings.HasSuffix(got, "/AppData/Local/hermes/terminal-sessions") {
		t.Fatalf("hermes windows local AppData fallback = %q", got)
	}
	// Explicit HERMES_HOME overrides AppData fallback.
	hermesOverride := hermesWin
	hermesOverride.Environment = map[string]string{"HERMES_HOME": filepath.Join(home, "my-hermes")}
	if got := filepath.ToSlash(hermesOverride.StoreRoot()); !strings.HasSuffix(got, "/my-hermes/terminal-sessions") {
		t.Fatalf("hermes override = %q", got)
	}
}

func TestBoundedHeaderDiscoveryLimits128KiBAnd64Lines(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "project")
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	codexDay := filepath.Join(home, ".codex", "sessions", "2026", "12", "12")
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}

	writeMeta := func(name, id string, paddingLines int) string {
		p := filepath.Join(codexDay, name)
		var b strings.Builder
		for i := 0; i < paddingLines; i++ {
			b.WriteString(`{"type":"noise","seq":1}` + "\n")
		}
		meta, _ := json.Marshal(map[string]any{
			"type": "session_meta",
			"payload": map[string]any{
				"id":        id,
				"cwd":       repo,
				"timestamp": now.Format(time.RFC3339),
			},
		})
		b.Write(meta)
		b.WriteByte('\n')
		// Append a huge trailing payload (> 256 KiB) to verify bounded reads never fail on large transcripts.
		b.WriteString(`{"type":"event_msg","blob":"` + strings.Repeat("A", 200<<10) + "\"}\n")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Header on line 64 (63 noise lines before it) MUST be discovered.
	writeMeta("line64.jsonl", "sess-line64", MaxHeaderLines-1)
	// Header on line 65 (64 noise lines before it) MUST NOT be discovered (strict <=64 lines cap).
	writeMeta("line65.jsonl", "sess-line65", MaxHeaderLines)

	q := Query{
		Host:      domain.Host{},
		Home:      home,
		Directory: repo,
		Provider:  domain.ProviderCodex,
		StartedAt: now.Add(-time.Minute),
		Now:       func() time.Time { return now },
	}
	cands, err := DiscoverCandidates(q)
	if err != nil {
		t.Fatalf("DiscoverCandidates: %v", err)
	}
	if len(cands) != 1 || cands[0].ID != "sess-line64" {
		t.Fatalf("candidates = %+v, want only sess-line64", cands)
	}

	// Oversized (>128 KiB) header line MUST return ErrHeaderUnresolved instead of silently skipping.
	oversizePath := filepath.Join(codexDay, "oversize.jsonl")
	oversizeLine := fmt.Sprintf(`{"type":"noise","pad":"%s"}`+"\n", strings.Repeat("Z", MaxHeaderBytes+1024))
	if err := os.WriteFile(oversizePath, []byte(oversizeLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oversizePath, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverCandidates(q); !errors.Is(err, ErrHeaderUnresolved) {
		t.Fatalf("oversize header err = %v, want ErrHeaderUnresolved", err)
	}
}

func TestResolveIdentityAndUnboundNeverFallBackToLatest(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "app")
	now := time.Now().UTC().Truncate(time.Second)

	// Populate Hermes terminal-sessions with two distinct sessions for the same repo.
	storeDir := filepath.Join(home, ".hermes", "terminal-sessions")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHermes := func(name, id string, ts time.Time) {
		rec, _ := json.Marshal(map[string]any{
			"session_id": id,
			"cwd":        repo,
			"ts":         float64(ts.UnixMilli()) / 1000.0,
		})
		if err := os.WriteFile(filepath.Join(storeDir, name), rec, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeHermes("older.json", "hermes-1", now)
	writeHermes("latest.json", "hermes-latest", now.Add(time.Second))

	q := Query{
		Host:         domain.Host{},
		Home:         home,
		Directory:    repo,
		Provider:     domain.ProviderHermes,
		StartedAt:    now.Add(-time.Second),
		WindowsLocal: boolPtr(false),
	}

	// Exact identity resolves even though a newer session exists.
	got, err := ResolveDiscoveredIdentity(domain.Identity{ID: "hermes-1"}, q)
	if err != nil || got.ID != "hermes-1" {
		t.Fatalf("exact resolve = %+v err=%v", got, err)
	}

	// Missing identity MUST return ErrIdentityMissing, NEVER hermes-latest.
	if _, err := ResolveDiscoveredIdentity(domain.Identity{ID: "nonexistent"}, q); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("missing identity err = %v, want ErrIdentityMissing", err)
	}

	// Multiple unbound sessions MUST return ErrAmbiguousIdentity, NEVER hermes-latest.
	if _, err := DiscoverSingleUnbound(q, nil); !errors.Is(err, domain.ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous unbound err = %v, want ErrAmbiguousIdentity", err)
	}

	// Binding hermes-1 leaves hermes-latest as the sole unbound match.
	single, err := DiscoverSingleUnbound(q, []domain.Identity{{ID: "hermes-1"}})
	if err != nil || single.ID != "hermes-latest" {
		t.Fatalf("single unbound after excluding hermes-1 = %+v err=%v", single, err)
	}
}

func TestLocateTranscriptLegacyPiShortIDAndAmbiguity(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	store := filepath.Join(home, ".pi", "agent", "sessions")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	writePi := func(id string) string {
		p := filepath.Join(store, id+".jsonl")
		rec, _ := json.Marshal(map[string]any{
			"type":      "session",
			"id":        id,
			"cwd":       repo,
			"timestamp": "2026-12-12T01:00:00Z",
		})
		if err := os.WriteFile(p, append(rec, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	first := writePi("a12")
	q := Query{
		Host:      domain.Host{},
		Home:      home,
		Directory: repo,
		Provider:  domain.ProviderPi,
	}

	// Unique short-ID prefix "a1" resolves to a12.jsonl.
	got, err := LocateTranscript(q, domain.Identity{ID: "a1"})
	if err != nil {
		t.Fatalf("unique Pi short ID failed: %v", err)
	}
	if !q.Host.SamePath(got, first) {
		t.Fatalf("got transcript %q, want %q", got, first)
	}

	// Adding "a123" makes short prefix "a1" ambiguous -> strict ErrAmbiguousIdentity.
	writePi("a123")
	if _, err := LocateTranscript(q, domain.Identity{ID: "a1"}); !errors.Is(err, domain.ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous Pi short ID err = %v, want ErrAmbiguousIdentity", err)
	}

	// Exact ID "a12" still resolves cleanly even though "a123" shares its prefix.
	exact, err := LocateTranscript(q, domain.Identity{ID: "a12"})
	if err != nil || !q.Host.SamePath(exact, first) {
		t.Fatalf("exact Pi ID with longer prefix sibling: got=%q err=%v", exact, err)
	}

	// Missing ID returns ErrIdentityMissing (never latest).
	if _, err := LocateTranscript(q, domain.Identity{ID: "zzz"}); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("missing Pi ID err = %v, want ErrIdentityMissing", err)
	}

	// Non-Pi providers NEVER prefix-match short IDs.
	claudeDir := filepath.Join(home, ".claude", "projects")
	encoded := discoveryScopes(Query{Host: domain.Host{}, Home: home, Directory: repo, Provider: domain.ProviderClaude}, claudeDir)[0]
	if err := os.MkdirAll(encoded, 0o755); err != nil {
		t.Fatal(err)
	}
	cRec, _ := json.Marshal(map[string]any{
		"sessionId": "claude-full-id",
		"cwd":       repo,
		"timestamp": "2026-12-12T01:00:00Z",
	})
	if err := os.WriteFile(filepath.Join(encoded, "s.jsonl"), append(cRec, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeQ := Query{Host: domain.Host{}, Home: home, Directory: repo, Provider: domain.ProviderClaude}
	if _, err := LocateTranscript(claudeQ, domain.Identity{ID: "claude-full"}); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("claude prefix match err = %v, want ErrIdentityMissing", err)
	}
}

type fakeWSLMapper struct {
	rootDir string
}

func (m fakeWSLMapper) ToNative(p string) (string, error) {
	return filepath.Join(m.rootDir, filepath.FromSlash(strings.TrimPrefix(p, "/"))), nil
}

func (m fakeWSLMapper) ToLinux(p string) (string, error) { return p, nil }
func (m fakeWSLMapper) ClipboardForm(p string) string    { return p }

func TestWSLDiscoveryWithInjectedPathMapper(t *testing.T) {
	wslFS := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	store := filepath.Join(wslFS, "home", "me", ".pi", "agent", "sessions", "--home-me-repo--")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{
		"type":      "session",
		"id":        "wsl-pi-99",
		"cwd":       "/home/me/repo",
		"timestamp": now.Format(time.RFC3339),
	})
	file := filepath.Join(store, "wsl-pi-99.jsonl")
	if err := os.WriteFile(file, append(rec, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	q := Query{
		Host:       domain.Host{Distro: "Ubuntu-24.04"},
		Home:       "/home/me",
		Directory:  "/home/me/repo",
		Provider:   domain.ProviderPi,
		StartedAt:  now.Add(-time.Second),
		PathMapper: fakeWSLMapper{rootDir: wslFS},
	}
	got, err := ResolveDiscoveredIdentity(domain.Identity{ID: "wsl-pi-99"}, q)
	if err != nil {
		t.Fatalf("WSL discovery failed: %v", err)
	}
	wantTranscript := "/home/me/.pi/agent/sessions/--home-me-repo--/wsl-pi-99.jsonl"
	if got.ID != "wsl-pi-99" || got.Transcript != wantTranscript {
		t.Fatalf("WSL identity = %+v, want transcript %q", got, wantTranscript)
	}
}
