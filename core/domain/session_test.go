package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestSamePathHostRules(t *testing.T) {
	cases := []struct {
		a, b    string
		windows bool
		want    bool
	}{
		{`C:\Src\App\`, `c:/src/app`, true, true},
		{`C:\src\app`, `C:\src\app2`, true, false},
		{`/home/me/app/`, `/home/me/app`, false, true},
		{`/home/me/App`, `/home/me/app`, false, false},
		{`/home/me/app`, `\home\me\app`, false, false},
		{`/`, ``, false, false},
		{`\`, ``, true, false},
		{`/`, `///`, false, true},
		{`C:\dev\repo`, `\\?\C:\dev\repo`, true, true},
		{`\\Server\Share\Dir\`, `\\?\UNC\server\share\dir`, true, true},
	}
	for _, tc := range cases {
		if got := samePath(tc.a, tc.b, tc.windows); got != tc.want {
			t.Errorf("samePath(%q, %q, windows=%v) = %v, want %v", tc.a, tc.b, tc.windows, got, tc.want)
		}
	}
	wsl := Host{Distro: "Ubuntu"}
	if wsl.SamePath("/home/A", "/home/a") {
		t.Error("WSL host folded case")
	}
	if wsl.SamePath("/", "") {
		t.Error("WSL host matched root with empty string")
	}
	if !wsl.SamePath("/home/me/repo", `\\wsl.localhost\Ubuntu\home\me\repo`) {
		t.Error("WSL host did not match UNC equivalent")
	}
	if !wsl.SamePath("/home/me/repo", `\\?\UNC\wsl$\ubuntu\home\me\repo\`) {
		t.Error("WSL host did not match extended UNC equivalent")
	}
	if wsl.SamePath("/home/me/repo", `\\wsl.localhost\Debian\home\me\repo`) {
		t.Error("WSL host matched different distro")
	}
}

func TestSameSession(t *testing.T) {
	wsl := Host{Distro: "Ubuntu"}
	a := Identity{ID: "abc", Transcript: "/home/me/.pi/agent/sessions/x.jsonl"}
	sameTranscript := Identity{ID: "other", Transcript: "/home/me/.pi/agent/sessions/x.jsonl/"}
	cases := []struct {
		name string
		x, y Identity
		p    Provider
		want bool
	}{
		{"equal id", a, Identity{ID: "abc"}, ProviderCodex, true},
		{"pi transcript", a, sameTranscript, ProviderPi, true},
		{"transcript ignored for non-pi", a, sameTranscript, ProviderClaude, false},
		{"empty ids never match", Identity{}, Identity{}, ProviderCodex, false},
		{"empty transcripts never match", Identity{ID: "1"}, Identity{ID: "2"}, ProviderPi, false},
	}
	for _, tc := range cases {
		if got := tc.x.SameSession(tc.y, tc.p, wsl); got != tc.want {
			t.Errorf("%s: SameSession = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResolveIdentityNeverFallsBackToLatest(t *testing.T) {
	h := Host{Distro: "Ubuntu"}
	latest := Identity{ID: "zzz-latest", Transcript: "/s/latest.jsonl"}
	exact := Identity{ID: "abc-123", Transcript: "/s/abc.jsonl"}
	got, err := ResolveIdentity(Identity{ID: "abc-123"}, []Identity{exact, latest}, ProviderCodex, h)
	if err != nil || got != exact {
		t.Fatalf("exact: %+v %v", got, err)
	}
	if _, err := ResolveIdentity(Identity{ID: "missing"}, []Identity{latest}, ProviderCodex, h); !errors.Is(err, ErrIdentityMissing) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := ResolveIdentity(Identity{}, []Identity{latest}, ProviderCodex, h); !errors.Is(err, ErrIdentityMissing) {
		t.Fatalf("empty want: %v", err)
	}
	if _, err := ResolveIdentity(Identity{ID: "abc"}, []Identity{exact}, ProviderCodex, h); !errors.Is(err, ErrIdentityMissing) {
		t.Fatalf("prefix outside pi: %v", err)
	}
	if _, err := ResolveIdentity(Identity{ID: "abc"}, []Identity{exact}, ProviderPi, h); !errors.Is(err, ErrIdentityMissing) {
		t.Fatalf("pi short id must not prefix-match: %v", err)
	}
	got, err = ResolveIdentity(Identity{Transcript: "/s/abc.jsonl/"}, []Identity{latest, exact}, ProviderPi, h)
	if err != nil || got != exact {
		t.Fatalf("pi transcript: %+v %v", got, err)
	}
	dup := Identity{ID: "abc-123", Transcript: "/s/elsewhere.jsonl"}
	if _, err := ResolveIdentity(Identity{ID: "abc-123"}, []Identity{exact, dup}, ProviderCodex, h); !errors.Is(err, ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous exact: %v", err)
	}
	if _, err := ResolveIdentity(Identity{ID: "abc-123"}, []Identity{exact, exact}, ProviderCodex, h); err != nil {
		t.Fatalf("duplicate candidate: %v", err)
	}
}

func TestActivationFromEnv(t *testing.T) {
	both := map[string]string{"CONDA_PREFIX": "/opt/conda/envs/x", "CONDA_EXE": "/opt/conda/bin/conda", "VIRTUAL_ENV": "/v"}
	if got := ActivationFromEnv(both); got != (Activation{Kind: ActivationConda, Env: "/opt/conda/envs/x", Executable: "/opt/conda/bin/conda"}) {
		t.Errorf("conda precedence: %+v", got)
	}
	if got := ActivationFromEnv(map[string]string{"VIRTUAL_ENV": "/v"}); got != (Activation{Kind: ActivationVenv, Venv: "/v"}) {
		t.Errorf("venv: %+v", got)
	}
	if got := ActivationFromEnv(nil); got != (Activation{}) {
		t.Errorf("none: %+v", got)
	}
}

func TestToolChangeLimits(t *testing.T) {
	if MaxDiffBytes != 64<<10 || MaxPending != 128 || MaxNestedEdits != 1024 {
		t.Fatal("tool change limits changed")
	}
	if _, ok := NewToolChange("", "+x\n"); ok {
		t.Error("empty path accepted")
	}
	if _, ok := NewToolChange("a.go", " context\n"); ok {
		t.Error("diff without changes accepted")
	}
	line := "+" + strings.Repeat("x", 99) + "\n"
	big := strings.Repeat(line, MaxDiffBytes/len(line)+10) + "-gone\n"
	c, ok := NewToolChange("a.go", big)
	if !ok || !c.Truncated || len(c.Diff) > MaxDiffBytes || !strings.HasSuffix(c.Diff, "\n") {
		t.Fatalf("truncation: ok=%v truncated=%v len=%d", ok, c.Truncated, len(c.Diff))
	}
	if c.Additions != MaxDiffBytes/len(line)+10 || c.Deletions != 1 {
		t.Fatalf("counts cover whole diff: +%d -%d", c.Additions, c.Deletions)
	}
	small, ok := NewToolChange("a.go", "+a\n-b\n")
	if !ok || small.Truncated || small.Additions != 1 || small.Deletions != 1 {
		t.Fatalf("small: %+v", small)
	}
}
