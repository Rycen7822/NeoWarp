package icons

import "testing"

func TestResolveFileAndFolderIconIDs(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"main.go", "go"},
		{`D:\dev\NeoWarp\desktop\icons\File_Icons.GO`, "go"},
		{"src/app.spec.ts", "ts-test"},
		{"Dockerfile", "docker"},
		{"go.mod", "go-mod"},
		{"unknown.xyz123", "document"},
		{"", "document"},
	}
	for _, tc := range cases {
		if got := ResolveFileIconID(tc.path); got != tc.want {
			t.Fatalf("ResolveFileIconID(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	if got := ResolveFolderIconID(`D:\dev\NeoWarp\src\`, false); got == "" {
		t.Fatal("expected non-empty folder icon id")
	}
	if svg, ok := FileIconSVG("main.go"); !ok || svg == nil {
		t.Fatal("expected valid Go symbol SVG")
	}
	if svg, ok := FolderIconSVG("src", true); !ok || svg == nil {
		t.Fatal("expected valid folder symbol SVG")
	}
	if svg, ok := Lookup(Search); !ok || svg == nil {
		t.Fatal("expected valid linear search icon")
	}
	if svg, ok := Lookup("  GIT_BRANCH "); !ok || svg == nil {
		t.Fatal("expected valid alias lookup")
	}
}

func TestSymbolSVGCacheBounded(t *testing.T) {
	ids := SymbolIconIDs()
	if len(ids) <= maxSymbolSVGCache {
		t.Fatalf("expected > %d symbol IDs, got %d", maxSymbolSVGCache, len(ids))
	}
	for _, id := range ids {
		if svg, ok := LookupSymbolSVG(id); !ok || svg == nil {
			t.Fatalf("LookupSymbolSVG(%q) failed", id)
		}
	}
	symbolSVGMu.RLock()
	cached := len(symbolSVGs)
	symbolSVGMu.RUnlock()
	if cached > maxSymbolSVGCache {
		t.Fatalf("symbolSVGs len = %d, exceeds bound %d", cached, maxSymbolSVGCache)
	}
	TrimSymbolSVGCache()
	symbolSVGMu.RLock()
	trimmed := len(symbolSVGs)
	symbolSVGMu.RUnlock()
	if trimmed > idleSymbolSVGCache {
		t.Fatalf("symbolSVGs len after TrimSymbolSVGCache = %d, want <= %d", trimmed, idleSymbolSVGCache)
	}
	if svg, ok := LookupSymbolSVG("go"); !ok || svg == nil {
		t.Fatal("expected re-lookup after eviction to succeed")
	}
}
