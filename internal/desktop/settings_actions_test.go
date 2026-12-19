package desktop

import "testing"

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
			spec, err := buildExternalURLOpenSpec("linux", tc.rawURL)
			if err != nil {
				t.Fatalf("buildExternalURLOpenSpec(%q) unexpected err: %v", tc.rawURL, err)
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
			spec, err := buildExternalURLOpenSpec("linux", tc.rawURL)
			if err == nil {
				t.Fatalf("buildExternalURLOpenSpec(%q) succeeded (%+v), want error", tc.rawURL, spec)
			}
		})
	}
}
