package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	modulePrefix = "github.com/Rycen7822/NeoWarp"
	mygoPrefix   = "github.com/egoist/mygo"
)

type goListPackage struct {
	ImportPath string   `json:"ImportPath"`
	Imports    []string `json:"Imports"`
	Deps       []string `json:"Deps"`
	GoFiles    []string `json:"GoFiles"`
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

type packageFileRule struct {
	Package       string
	RequireFiles  []string
	ForbidFiles   []string
	RequireNotice string
}

type platformPolicy struct {
	GOOS              string
	GOARCH            string
	ForbidDepPrefixes []string
	FileRules         []packageFileRule
}

func headlessGUIForbidSpec() forbiddenSpec {
	return forbiddenSpec{
		Exact: []string{
			mygoPrefix,
			mygoPrefix + "/plugins/terminal",
		},
		Prefix: []string{
			mygoPrefix + "/ui",
			mygoPrefix + "/internal/windows",
			mygoPrefix + "/internal/darwin",
			mygoPrefix + "/internal/linux",
			mygoPrefix + "/internal/gpu",
			mygoPrefix + "/internal/surface",
			mygoPrefix + "/internal/viewhost",
			mygoPrefix + "/internal/appbackend",
			mygoPrefix + "/internal/mobile",
			mygoPrefix + "/internal/web",
			mygoPrefix + "/plugins/automation",
			mygoPrefix + "/internal/automationcli",
			modulePrefix + "/internal/desktop",
		},
		Contains: []string{"webview", "webkit", "d3d11", "gtk4", "appkit", "cocoa"},
	}
}

func architectureRules() []boundaryRule {
	return []boundaryRule{
		{
			Name: "headless-core-no-ui-terminal-or-webview",
			TargetPrefixes: []string{
				modulePrefix + "/internal/domain",
				modulePrefix + "/internal/scheduler",
				modulePrefix + "/internal/store",
				modulePrefix + "/internal/workspace",
				modulePrefix + "/internal/chat",
				modulePrefix + "/internal/bots",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					mygoPrefix,
					modulePrefix + "/internal/desktop",
					modulePrefix + "/internal/terminal",
				},
				Contains: []string{"webview", "webkit", "ghostty", "libghostty", "d3d11", "gtk4", "appkit"},
			},
		},
		{
			Name: "runner-no-ui-gui-terminal-or-webview",
			TargetPrefixes: []string{
				modulePrefix + "/internal/runner",
			},
			Forbid: headlessGUIForbidSpec(),
		},
		{
			Name: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarpd",
				modulePrefix + "/cmd/neowarp-runner",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					mygoPrefix,
					modulePrefix + "/internal/desktop",
					modulePrefix + "/internal/terminal",
				},
				Contains: []string{"webview", "webkit", "ghostty", "libghostty"},
			},
		},
		{
			Name: "pty-runner-headless-core-only",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarp-pty-runner",
			},
			Forbid: headlessGUIForbidSpec(),
		},
		{
			Name: "desktop-production-zero-webview-and-no-automation",
			TargetPrefixes: []string{
				modulePrefix + "/cmd/neowarp",
				modulePrefix + "/internal/desktop",
				modulePrefix + "/internal/terminal",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					mygoPrefix + "/internal/webview2",
					mygoPrefix + "/internal/web",
					mygoPrefix + "/plugins/automation",
					mygoPrefix + "/internal/automationcli",
				},
				Contains: []string{"webview2", "webkit"},
			},
		},
	}
}

func productionPlatformPolicies() []platformPolicy {
	desktopAutomationRule := packageFileRule{
		Package:       modulePrefix + "/internal/desktop",
		RequireFiles:  []string{"automation_prod.go"},
		ForbidFiles:   []string{"automation_dev.go"},
		RequireNotice: "production desktop build must compile automation_prod.go only",
	}
	return []platformPolicy{
		{
			GOOS:   "windows",
			GOARCH: "amd64",
			ForbidDepPrefixes: []string{
				mygoPrefix + "/internal/webview2",
				mygoPrefix + "/internal/web",
				mygoPrefix + "/plugins/automation",
				mygoPrefix + "/internal/automationcli",
			},
			FileRules: []packageFileRule{
				desktopAutomationRule,
				{
					Package:       mygoPrefix + "/internal/windows",
					RequireFiles:  []string{"webview2_env_off.go"},
					ForbidFiles:   []string{"webview2_env.go"},
					RequireNotice: "windows production build must disable WebView2 loader",
				},
			},
		},
		{
			GOOS:   "darwin",
			GOARCH: "arm64",
			ForbidDepPrefixes: []string{
				mygoPrefix + "/internal/web",
				mygoPrefix + "/plugins/automation",
				mygoPrefix + "/internal/automationcli",
			},
			FileRules: []packageFileRule{
				desktopAutomationRule,
				{
					Package:       mygoPrefix + "/internal/darwin",
					RequireFiles:  []string{"webkit_off.go"},
					ForbidFiles:   []string{"webkit_on.go"},
					RequireNotice: "darwin production build must exclude WebKit eager loader",
				},
			},
		},
		{
			GOOS:   "linux",
			GOARCH: "amd64",
			ForbidDepPrefixes: []string{
				mygoPrefix + "/internal/web",
				mygoPrefix + "/plugins/automation",
				mygoPrefix + "/internal/automationcli",
			},
			FileRules: []packageFileRule{
				desktopAutomationRule,
				{
					Package:       mygoPrefix + "/internal/linux",
					RequireFiles:  []string{"webkit_off.go"},
					ForbidFiles:   []string{"webkit_on.go"},
					RequireNotice: "linux production build must exclude WebKitGTK loader",
				},
			},
		},
	}
}

func TestImportGraphBoundaries(t *testing.T) {
	repoRoot := findRepoRoot(t)
	pkgs := listPackages(t, repoRoot, []string{"mygo_nowebview"}, "", "", true, "./cmd/...", "./internal/...")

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

func TestProductionDesktopPlatformBoundaries(t *testing.T) {
	repoRoot := findRepoRoot(t)
	for _, policy := range productionPlatformPolicies() {
		name := policy.GOOS + "/" + policy.GOARCH
		t.Run(name, func(t *testing.T) {
			pkgs := listPackages(
				t, repoRoot, []string{"mygo_nowebview"},
				policy.GOOS, policy.GOARCH, false, "./cmd/neowarp",
			)
			violations := evaluatePlatformPolicy(pkgs, policy)
			for _, v := range violations {
				t.Error(v)
			}
		})
	}
}

func TestDesktopNativeViewOnlyAST(t *testing.T) {
	repoRoot := findRepoRoot(t)
	scanned, violations, err := scanNativeDesktopDirs(
		filepath.Join(repoRoot, "cmd", "neowarp"),
		filepath.Join(repoRoot, "internal", "desktop"),
	)
	if err != nil {
		t.Fatalf("scan native desktop dirs: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
	if scanned == 0 {
		t.Fatal("AST native-view guard scanned zero desktop files")
	}
}

func TestEvaluateImportRulesNegativeDiscrimination(t *testing.T) {
	rules := architectureRules()

	forbiddenCases := []struct {
		name     string
		pkg      string
		dep      string
		wantRule string
	}{
		{
			name:     "domain imports mygo ui",
			pkg:      modulePrefix + "/internal/domain",
			dep:      mygoPrefix + "/ui",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "scheduler imports plugins terminal",
			pkg:      modulePrefix + "/internal/scheduler",
			dep:      mygoPrefix + "/plugins/terminal",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "store imports webview",
			pkg:      modulePrefix + "/internal/store",
			dep:      "example.com/thirdparty/webview",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "workspace imports desktop",
			pkg:      modulePrefix + "/internal/workspace",
			dep:      modulePrefix + "/internal/desktop",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "chat imports mygo ui",
			pkg:      modulePrefix + "/internal/chat/journal",
			dep:      mygoPrefix + "/ui",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "chat imports desktop",
			pkg:      modulePrefix + "/internal/chat",
			dep:      modulePrefix + "/internal/desktop/chat",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "bots imports terminal",
			pkg:      modulePrefix + "/internal/bots/control",
			dep:      modulePrefix + "/internal/terminal",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "bots imports webview",
			pkg:      modulePrefix + "/internal/bots",
			dep:      "example.com/webview",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "runner imports mygo ui",
			pkg:      modulePrefix + "/internal/runner",
			dep:      mygoPrefix + "/ui",
			wantRule: "runner-no-ui-gui-terminal-or-webview",
		},
		{
			name:     "runner imports GUI plugins terminal",
			pkg:      modulePrefix + "/internal/runner",
			dep:      mygoPrefix + "/plugins/terminal",
			wantRule: "runner-no-ui-gui-terminal-or-webview",
		},
		{
			name:     "runner imports D3D11 GPU backend",
			pkg:      modulePrefix + "/internal/runner",
			dep:      mygoPrefix + "/internal/gpu/d3d11",
			wantRule: "runner-no-ui-gui-terminal-or-webview",
		},
		{
			name:     "runner imports webview",
			pkg:      modulePrefix + "/internal/runner",
			dep:      "example.com/webview",
			wantRule: "runner-no-ui-gui-terminal-or-webview",
		},
		{
			name:     "neowarpd imports mygo ui",
			pkg:      modulePrefix + "/cmd/neowarpd",
			dep:      mygoPrefix + "/ui",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "neowarpd imports plugins terminal",
			pkg:      modulePrefix + "/cmd/neowarpd",
			dep:      mygoPrefix + "/plugins/terminal",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "neowarp-runner imports headless terminal core",
			pkg:      modulePrefix + "/cmd/neowarp-runner",
			dep:      mygoPrefix + "/plugins/terminal/core",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "neowarp-runner imports libghostty-vt",
			pkg:      modulePrefix + "/cmd/neowarp-runner",
			dep:      "example.com/libghostty-vt",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "neowarp-runner imports webview",
			pkg:      modulePrefix + "/cmd/neowarp-runner",
			dep:      "example.com/webkit",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "neowarp-pty-runner imports mygo ui",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/ui",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports GUI plugins terminal",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/plugins/terminal",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports Windows windowing",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/internal/windows",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports D3D11",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/internal/gpu/d3d11",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports GTK4 linux backend",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/internal/linux",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports AppKit darwin backend",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/internal/darwin",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "neowarp-pty-runner imports webview",
			pkg:      modulePrefix + "/cmd/neowarp-pty-runner",
			dep:      mygoPrefix + "/internal/webview2",
			wantRule: "pty-runner-headless-core-only",
		},
		{
			name:     "production neowarp imports internal webview2",
			pkg:      modulePrefix + "/cmd/neowarp",
			dep:      mygoPrefix + "/internal/webview2",
			wantRule: "desktop-production-zero-webview-and-no-automation",
		},
		{
			name:     "production neowarp imports plugins automation",
			pkg:      modulePrefix + "/cmd/neowarp",
			dep:      mygoPrefix + "/plugins/automation",
			wantRule: "desktop-production-zero-webview-and-no-automation",
		},
		{
			name:     "production neowarp imports webkit loader",
			pkg:      modulePrefix + "/cmd/neowarp",
			dep:      "example.com/webkit2gtk",
			wantRule: "desktop-production-zero-webview-and-no-automation",
		},
		{
			name:     "production desktop imports plugins automation",
			pkg:      modulePrefix + "/internal/desktop",
			dep:      mygoPrefix + "/plugins/automation",
			wantRule: "desktop-production-zero-webview-and-no-automation",
		},
	}

	for _, tc := range forbiddenCases {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			synthetic := []goListPackage{{
				ImportPath: tc.pkg,
				Deps:       []string{tc.dep},
			}}
			_, violations := evaluateImportRules(synthetic, rules)
			if len(violations) == 0 {
				t.Fatalf("expected violation for %s -> %s, got none", tc.pkg, tc.dep)
			}
			if !strings.Contains(violations[0], tc.wantRule) {
				t.Fatalf("violation %q does not reference rule %q", violations[0], tc.wantRule)
			}
		})
	}

	t.Run("permits headless terminal core in pty runner and runner", func(t *testing.T) {
		synthetic := []goListPackage{
			{
				ImportPath: modulePrefix + "/cmd/neowarp-pty-runner",
				Deps: []string{
					mygoPrefix + "/plugins/terminal/core",
					mygoPrefix + "/plugins/terminal/internal/vt",
					mygoPrefix + "/plugins/terminal/internal/pty",
					mygoPrefix + "/plugins/terminal/internal/library",
				},
			},
			{
				ImportPath: modulePrefix + "/internal/runner",
				Deps:       []string{mygoPrefix + "/plugins/terminal/core"},
			},
			{
				ImportPath: modulePrefix + "/internal/desktop",
				Deps: []string{
					mygoPrefix,
					mygoPrefix + "/ui",
					mygoPrefix + "/ui/editor",
					mygoPrefix + "/plugins/terminal",
				},
			},
			{
				ImportPath: modulePrefix + "/internal/bots",
				Deps: []string{
					modulePrefix + "/internal/chat",
					modulePrefix + "/internal/store",
				},
			},
		}
		_, violations := evaluateImportRules(synthetic, rules)
		if len(violations) != 0 {
			t.Fatalf("expected zero violations for allowed edges, got: %v", violations)
		}
	})
}

func TestProductionGuardsNegativeDiscriminationLive(t *testing.T) {
	repoRoot := findRepoRoot(t)

	t.Run("omitting mygo_nowebview triggers violation on all 3 platforms", func(t *testing.T) {
		for _, policy := range productionPlatformPolicies() {
			t.Run(policy.GOOS+"/"+policy.GOARCH, func(t *testing.T) {
				pkgs := listPackages(t, repoRoot, nil, policy.GOOS, policy.GOARCH, false, "./cmd/neowarp")
				violations := evaluatePlatformPolicy(pkgs, policy)
				if len(violations) == 0 {
					t.Fatalf("expected violation when mygo_nowebview tag is omitted on %s/%s",
						policy.GOOS, policy.GOARCH)
				}
			})
		}
	})

	t.Run("enabling dev_automation triggers production violation", func(t *testing.T) {
		pkgs := listPackages(
			t, repoRoot, []string{"mygo_nowebview", "dev_automation"},
			"", "", true, "./cmd/neowarp", "./internal/desktop",
		)
		_, violations := evaluateImportRules(pkgs, architectureRules())
		if len(violations) == 0 {
			t.Fatal("expected production rule violation when dev_automation tag is enabled")
		}
		foundAutomation := false
		for _, v := range violations {
			if strings.Contains(v, "plugins/automation") {
				foundAutomation = true
				break
			}
		}
		if !foundAutomation {
			t.Fatalf("expected plugins/automation violation, got: %v", violations)
		}
	})
}

func TestNativeDesktopASTNegativeDiscrimination(t *testing.T) {
	validSrc := []byte(`package desktop
import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)
func ok() mygo.WindowOptions {
	return mygo.WindowOptions{
		TitleBarStyle: mygo.TitleBarHidden,
		TitleBarHeight: 34,
		Content: ui.View(func() {}),
	}
}
`)
	if vs := checkNativeDesktopSource("ok.go", validSrc); len(vs) != 0 {
		t.Fatalf("expected zero AST violations for valid native code, got: %v", vs)
	}

	badURLSrc := []byte(`package desktop
import "github.com/egoist/mygo"
func bad() mygo.WindowOptions {
	return mygo.WindowOptions{URL: "https://example.com"}
}
`)
	if vs := checkNativeDesktopSource("bad_url.go", badURLSrc); len(vs) == 0 {
		t.Fatal("expected AST violation for WindowOptions{URL: ...}")
	}

	badWebViewSrc := []byte(`package desktop
import "github.com/egoist/mygo/ui"
func bad() {
	_ = ui.WebView("https://example.com")
}
`)
	if vs := checkNativeDesktopSource("bad_wv.go", badWebViewSrc); len(vs) == 0 {
		t.Fatal("expected AST violation for ui.WebView(...)")
	}

	tmpDir := t.TempDir()
	nestedChatDir := filepath.Join(tmpDir, "chat")
	if err := os.MkdirAll(nestedChatDir, 0o755); err != nil {
		t.Fatalf("mkdir nested chat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedChatDir, "bad_nested.go"), badWebViewSrc, 0o600); err != nil {
		t.Fatalf("write nested violation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedChatDir, "ignored_test.go"), badURLSrc, 0o600); err != nil {
		t.Fatalf("write nested test file: %v", err)
	}
	scanned, vs, err := scanNativeDesktopDirs(tmpDir)
	if err != nil {
		t.Fatalf("scanNativeDesktopDirs: %v", err)
	}
	if scanned != 1 || len(vs) != 1 {
		t.Fatalf("nested scan = (scanned=%d, violations=%v), want (1, 1)", scanned, vs)
	}
}

func scanNativeDesktopDirs(dirs ...string) (int, []string, error) {
	var scanned int
	var violations []string
	for _, root := range dirs {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") ||
				strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scanned++
			violations = append(violations, checkNativeDesktopSource(path, src)...)
			return nil
		})
		if err != nil {
			return scanned, violations, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return scanned, violations, nil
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

func evaluatePlatformPolicy(pkgs []goListPackage, policy platformPolicy) []string {
	byPath := make(map[string]goListPackage, len(pkgs))
	for _, pkg := range pkgs {
		byPath[pkg.ImportPath] = pkg
	}

	var violations []string
	for _, pkg := range pkgs {
		for _, prefix := range policy.ForbidDepPrefixes {
			if matchesPackagePrefix(pkg.ImportPath, prefix) {
				violations = append(violations, fmt.Sprintf(
					"%s/%s: forbidden package in dependency closure: %s",
					policy.GOOS, policy.GOARCH, pkg.ImportPath,
				))
			}
		}
	}

	for _, fr := range policy.FileRules {
		pkg, ok := byPath[fr.Package]
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"%s/%s: expected package %s not found in dependency closure (%s)",
				policy.GOOS, policy.GOARCH, fr.Package, fr.RequireNotice,
			))
			continue
		}
		for _, req := range fr.RequireFiles {
			if !slices.Contains(pkg.GoFiles, req) {
				violations = append(violations, fmt.Sprintf(
					"%s/%s: package %s missing required file %s (%s)",
					policy.GOOS, policy.GOARCH, fr.Package, req, fr.RequireNotice,
				))
			}
		}
		for _, forbid := range fr.ForbidFiles {
			if slices.Contains(pkg.GoFiles, forbid) {
				violations = append(violations, fmt.Sprintf(
					"%s/%s: package %s compiled forbidden loader file %s (%s)",
					policy.GOOS, policy.GOARCH, fr.Package, forbid, fr.RequireNotice,
				))
			}
		}
	}
	return violations
}

func checkNativeDesktopSource(filename string, src []byte) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return []string{fmt.Sprintf("parse %s: %v", filename, err)}
	}
	var violations []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if isWindowOptionsType(node.Type) {
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "URL" {
						pos := fset.Position(kv.Pos())
						violations = append(violations, fmt.Sprintf(
							"%s:%d: WindowOptions must not set URL; use Content: ui.View(...) only",
							pos.Filename, pos.Line,
						))
					}
				}
			}
		case *ast.SelectorExpr:
			if node.Sel.Name == "WebView" || node.Sel.Name == "NewWebView" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf(
					"%s:%d: forbidden WebView reference .%s in native desktop code",
					pos.Filename, pos.Line, node.Sel.Name,
				))
			}
		}
		return true
	})
	return violations
}

func isWindowOptionsType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "WindowOptions"
	case *ast.Ident:
		return t.Name == "WindowOptions"
	default:
		return false
	}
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

func listPackages(
	t *testing.T,
	repoRoot string,
	tags []string,
	goos, goarch string,
	moduleOnly bool,
	patterns ...string,
) []goListPackage {
	t.Helper()
	args := []string{"list"}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	args = append(args, "-deps", "-json")
	args = append(args, patterns...)

	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot
	if goos != "" || goarch != "" {
		env := append([]string(nil), os.Environ()...)
		env = setEnvVar(env, "CGO_ENABLED", "0")
		if goos != "" {
			env = setEnvVar(env, "GOOS", goos)
		}
		if goarch != "" {
			env = setEnvVar(env, "GOARCH", goarch)
		}
		cmd.Env = env
	}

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
		if !moduleOnly || matchesPackagePrefix(pkg.ImportPath, modulePrefix) {
			pkgs = append(pkgs, pkg)
		}
	}
	if len(pkgs) == 0 {
		t.Fatal("go list returned zero packages")
	}
	return pkgs
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	for i, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), strings.ToUpper(prefix)) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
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
