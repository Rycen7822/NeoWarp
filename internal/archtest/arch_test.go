package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const modulePrefix = "github.com/Rycen7822/NeoWarp"

type goListPackage struct {
	ImportPath string   `json:"ImportPath"`
	Imports    []string `json:"Imports"`
	Deps       []string `json:"Deps"`
}

type forbiddenSpec struct {
	Exact    []string
	Prefix   []string
	Contains []string
}

type boundaryRule struct {
	Name           string
	TargetPrefixes []string
	Forbid         forbiddenSpec
}

func architectureRules() []boundaryRule {
	return []boundaryRule{
		{
			Name: "headless-core-no-ui-or-terminal",
			TargetPrefixes: []string{
				modulePrefix + "/internal/domain",
				modulePrefix + "/internal/scheduler",
				modulePrefix + "/internal/store",
				modulePrefix + "/internal/workspace",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					"github.com/egoist/mygo",
					modulePrefix + "/internal/desktop",
					modulePrefix + "/internal/terminal",
				},
				Contains: []string{"webview", "webkit", "ghostty"},
			},
		},
		{
			Name: "runner-no-ui-or-gui-terminal",
			TargetPrefixes: []string{
				modulePrefix + "/internal/runner",
			},
			Forbid: forbiddenSpec{
				Exact: []string{
					"github.com/egoist/mygo",
					"github.com/egoist/mygo/plugins/terminal",
				},
				Prefix: []string{
					"github.com/egoist/mygo/ui",
					modulePrefix + "/internal/desktop",
				},
				Contains: []string{"webview", "webkit"},
			},
		},
		{
			Name: "daemon-and-novt-runner-no-ui-or-vt",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarpd",
				modulePrefix + "/cmd/neowarp-runner",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					"github.com/egoist/mygo",
					modulePrefix + "/internal/desktop",
					modulePrefix + "/internal/terminal",
				},
				Contains: []string{"webview", "webkit", "ghostty"},
			},
		},
		{
			Name: "pty-runner-headless-terminal-core-only",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarp-pty-runner",
			},
			Forbid: forbiddenSpec{
				Exact: []string{
					"github.com/egoist/mygo",
					"github.com/egoist/mygo/plugins/terminal",
				},
				Prefix: []string{
					"github.com/egoist/mygo/ui",
					modulePrefix + "/internal/desktop",
				},
				Contains: []string{"webview", "webkit"},
			},
		},
		{
			Name: "desktop-zero-webview",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarp",
				modulePrefix + "/internal/desktop",
				modulePrefix + "/internal/terminal",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					"github.com/egoist/mygo/internal/webview2",
				},
				Contains: []string{"webview2", "webkit"},
			},
		},
	}
}

func TestImportGraphBoundaries(t *testing.T) {
	repoRoot := findRepoRoot(t)
	pkgs := listPackagesWithDeps(t, repoRoot, "./cmd/...", "./internal/...")

	rules := architectureRules()
	matched, violations := evaluateImportRules(pkgs, rules)

	for _, rule := range rules {
		for _, targetPrefix := range rule.TargetPrefixes {
			if matched[targetPrefix] == 0 {
				t.Errorf("rule %q matched zero packages for target %q", rule.Name, targetPrefix)
			}
		}
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func TestEvaluateImportRules(t *testing.T) {
	rules := architectureRules()

	t.Run("detects forbidden UI, VT, and WebView dependencies", func(t *testing.T) {
		synthetic := []goListPackage{
			{
				ImportPath: modulePrefix + "/internal/domain",
				Deps:       []string{"github.com/egoist/mygo/ui"},
			},
			{
				ImportPath: modulePrefix + "/cmd/neowarp-runner",
				Deps:       []string{"github.com/egoist/mygo/plugins/terminal/core"},
			},
			{
				ImportPath: modulePrefix + "/cmd/neowarp-pty-runner",
				Deps:       []string{"github.com/egoist/mygo/plugins/terminal"},
			},
			{
				ImportPath: modulePrefix + "/cmd/neowarp",
				Deps:       []string{"github.com/egoist/mygo/internal/webview2"},
			},
		}

		_, violations := evaluateImportRules(synthetic, rules)
		if len(violations) != 4 {
			t.Fatalf("got %d violations (%v), want 4", len(violations), violations)
		}
	})

	t.Run("permits headless terminal core in pty runner and mygo ui in desktop", func(t *testing.T) {
		synthetic := []goListPackage{
			{
				ImportPath: modulePrefix + "/cmd/neowarp-pty-runner",
				Deps:       []string{"github.com/egoist/mygo/plugins/terminal/core"},
			},
			{
				ImportPath: modulePrefix + "/internal/desktop",
				Deps:       []string{"github.com/egoist/mygo/ui"},
			},
		}

		_, violations := evaluateImportRules(synthetic, rules)
		if len(violations) != 0 {
			t.Fatalf("expected zero violations, got: %v", violations)
		}
	})
}

func evaluateImportRules(pkgs []goListPackage, rules []boundaryRule) (map[string]int, []string) {
	matched := make(map[string]int)
	var violations []string

	for _, pkg := range pkgs {
		for _, rule := range rules {
			if !matchesAnyPrefix(pkg.ImportPath, rule.TargetPrefixes, matched) {
				continue
			}
			seen := make(map[string]struct{}, len(pkg.Imports)+len(pkg.Deps))
			for _, dep := range append(append([]string(nil), pkg.Imports...), pkg.Deps...) {
				if _, ok := seen[dep]; ok {
					continue
				}
				seen[dep] = struct{}{}
				if reason, bad := matchForbidden(dep, rule.Forbid); bad {
					violations = append(violations, fmt.Sprintf(
						"rule %q violated: %s depends on %s (%s)",
						rule.Name, pkg.ImportPath, dep, reason,
					))
				}
			}
		}
	}
	return matched, violations
}

func matchesAnyPrefix(importPath string, prefixes []string, counts map[string]int) bool {
	hit := false
	for _, prefix := range prefixes {
		if matchesPackagePrefix(importPath, prefix) {
			counts[prefix]++
			hit = true
		}
	}
	return hit
}

func matchesPackagePrefix(pkgPath, prefix string) bool {
	return pkgPath == prefix || strings.HasPrefix(pkgPath, prefix+"/")
}

func matchForbidden(dep string, spec forbiddenSpec) (string, bool) {
	for _, exact := range spec.Exact {
		if dep == exact {
			return "forbidden exact package " + exact, true
		}
	}
	for _, prefix := range spec.Prefix {
		if matchesPackagePrefix(dep, prefix) {
			return "forbidden prefix " + prefix, true
		}
	}
	lower := strings.ToLower(dep)
	for _, sub := range spec.Contains {
		if strings.Contains(lower, sub) {
			return "forbidden substring " + sub, true
		}
	}
	return "", false
}

func listPackagesWithDeps(t *testing.T, repoRoot string, patterns ...string) []goListPackage {
	t.Helper()
	args := append([]string{"list", "-tags", "mygo_nowebview", "-deps", "-json"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go %s failed: %v\nstderr:\n%s", strings.Join(args, " "), err, stderr.String())
	}

	dec := json.NewDecoder(&stdout)
	var pkgs []goListPackage
	for {
		var pkg goListPackage
		err := dec.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode go list json: %v", err)
		}
		if matchesPackagePrefix(pkg.ImportPath, modulePrefix) {
			pkgs = append(pkgs, pkg)
		}
	}
	if len(pkgs) == 0 {
		t.Fatal("go list returned zero module packages")
	}
	return pkgs
}

func findRepoRoot(t *testing.T) string {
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
