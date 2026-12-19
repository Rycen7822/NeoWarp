package settings

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestBuildExternalURLOpenSpecValidation(t *testing.T) {
	validCases := []struct {
		name       string
		rawURL     string
		wantTarget string
	}{
		{
			name:       "standard https repo",
			rawURL:     "https://github.com/Rycen7822/NeoWarp",
			wantTarget: "https://github.com/Rycen7822/NeoWarp",
		},
		{
			name:       "trimmed spaces with query and fragment",
			rawURL:     "  https://example.com/docs?v=1#top  ",
			wantTarget: "https://example.com/docs?v=1#top",
		},
		{
			name:       "uppercase scheme normalized",
			rawURL:     "HTTPS://example.com/path",
			wantTarget: "https://example.com/path",
		},
		{
			name:       "ipv6 host with port",
			rawURL:     "https://[::1]:8443/status",
			wantTarget: "https://[::1]:8443/status",
		},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			spec, err := BuildExternalURLOpenSpec("linux", tc.rawURL)
			if err != nil {
				t.Fatalf("BuildExternalURLOpenSpec(%q) unexpected err: %v", tc.rawURL, err)
			}
			if spec.Command != "xdg-open" || spec.Target != tc.wantTarget {
				t.Fatalf("unexpected spec: %+v, want target %q", spec, tc.wantTarget)
			}
		})
	}

	invalidCases := []struct {
		name   string
		rawURL string
	}{
		{name: "empty", rawURL: ""},
		{name: "spaces", rawURL: "   "},
		{name: "http scheme", rawURL: "http://example.com"},
		{name: "javascript scheme", rawURL: "javascript:alert(1)"},
		{name: "file scheme", rawURL: "file:///etc/passwd"},
		{name: "missing host", rawURL: "https://"},
		{name: "empty host with path", rawURL: "https:///path"},
		{name: "port without hostname", rawURL: "https://:443/path"},
		{name: "trailing newline", rawURL: "https://example.com\n"},
		{name: "embedded crlf", rawURL: "https://example.com/\r\nx"},
		{name: "nul byte", rawURL: "https://example.com/\x00"},
		{name: "del byte", rawURL: "https://example.com/\x7f"},
		{name: "tab control", rawURL: "https://example.com/a\tb"},
		{name: "flag injection", rawURL: "-flag"},
		{name: "invalid host space", rawURL: "https://bad host/path"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			spec, err := BuildExternalURLOpenSpec("linux", tc.rawURL)
			if err == nil {
				t.Fatalf("BuildExternalURLOpenSpec(%q) succeeded (%+v), want error", tc.rawURL, spec)
			}
		})
	}
}

func TestNoHardcodedRGBHexInSettings(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/desktop/settings dir: %v", err)
	}
	scanned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if m := hexRe.Find(data); m != nil {
			t.Fatalf("%s contains hardcoded RGB hex literal %q; must derive via internal/desktop/theme", name, m)
		}
	}
	if scanned == 0 {
		t.Fatal("expected at least one non-test .go file in internal/desktop/settings")
	}
}
