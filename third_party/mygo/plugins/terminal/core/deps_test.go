package core_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
)

type listPkg struct {
	ImportPath string   `json:"ImportPath"`
	Imports    []string `json:"Imports"`
	Deps       []string `json:"Deps"`
}

func findForbiddenHeadlessDeps(deps []string) []string {
	exactForbidden := []string{
		"github.com/egoist/mygo",
		"github.com/egoist/mygo/plugins/terminal",
	}
	prefixForbidden := []string{
		"github.com/egoist/mygo/ui",
		"github.com/egoist/mygo/style",
		"github.com/egoist/mygo/internal/windows",
		"github.com/egoist/mygo/internal/darwin",
		"github.com/egoist/mygo/internal/linux",
		"github.com/egoist/mygo/internal/gpu",
		"github.com/egoist/mygo/internal/platform",
		"github.com/egoist/mygo/internal/webview2",
		"github.com/egoist/mygo/plugins/automation",
	}
	substrForbidden := []string{
		"webview", "webkit", "d3d11", "gtk", "appkit", "metal", "vulkan",
	}

	var violations []string
	for _, dep := range deps {
		for _, exact := range exactForbidden {
			if dep == exact {
				violations = append(violations, "exact:"+dep)
			}
		}
		for _, pref := range prefixForbidden {
			if dep == pref || strings.HasPrefix(dep, pref+"/") {
				violations = append(violations, "prefix:"+dep)
			}
		}
		low := strings.ToLower(dep)
		for _, sub := range substrForbidden {
			if strings.Contains(low, sub) {
				violations = append(violations, "substr("+sub+"):"+dep)
			}
		}
	}
	return violations
}

func TestCoreZeroGUIDependencies(t *testing.T) {
	// Negative discrimination: verify the matcher rejects GUI/window/WebView deps.
	badSamples := []string{
		"github.com/egoist/mygo",
		"github.com/egoist/mygo/ui",
		"github.com/egoist/mygo/internal/gpu/d3d11",
		"github.com/egoist/mygo/internal/linux",
		"github.com/egoist/mygo/internal/darwin",
		"github.com/egoist/mygo/internal/webview2",
		"github.com/egoist/mygo/plugins/terminal",
	}
	if got := findForbiddenHeadlessDeps(badSamples); len(got) < len(badSamples) {
		t.Fatalf("negative discrimination failed: got %v for %v", got, badSamples)
	}

	cmd := exec.Command("go", "list", "-tags", "mygo_nowebview", "-deps", "-json", ".")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list -deps failed: %v\nstderr:\n%s", err, stderr.String())
	}

	dec := json.NewDecoder(&stdout)
	foundCore := false
	for {
		var pkg listPkg
		err := dec.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode go list json: %v", err)
		}
		if pkg.ImportPath == "github.com/egoist/mygo/plugins/terminal/core" {
			foundCore = true
			all := append(append([]string(nil), pkg.Imports...), pkg.Deps...)
			if v := findForbiddenHeadlessDeps(all); len(v) > 0 {
				t.Fatalf("plugins/terminal/core has forbidden GUI/platform deps: %v", v)
			}
		}
	}
	if !foundCore {
		t.Fatal("go list did not return github.com/egoist/mygo/plugins/terminal/core")
	}
}
