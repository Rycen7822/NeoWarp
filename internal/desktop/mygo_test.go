package desktop

import "testing"

func TestMyGoVendoredBaseline(t *testing.T) {
	const wantVersion = "1.0.0-beta.11"
	if got := MyGoVersion(); got != wantVersion {
		t.Fatalf("MyGoVersion() = %q, want %q", got, wantVersion)
	}
	if content := NewWindowContent(func() {}); content == nil {
		t.Fatal("NewWindowContent returned nil")
	}
}
