package arch_test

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
				modulePrefix + "/internal/redact",
				modulePrefix + "/internal/scheduler",
				modulePrefix + "/internal/store",
				modulePrefix + "/internal/workspace",
				modulePrefix + "/internal/chat",
				modulePrefix + "/internal/bots",
				modulePrefix + "/internal/bots/service",
				modulePrefix + "/internal/projects",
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
				modulePrefix + "/internal/runner/novt",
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
		{
			Name: "terminal-session-no-mygo-or-desktop",
			TargetPrefixes: []string{
				modulePrefix + "/internal/terminal/session",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					mygoPrefix,
					modulePrefix + "/internal/desktop",
				},
			},
		},
		{
			Name: "config-and-i18n-no-db-daemon-ipc-or-ui",
			TargetPrefixes: []string{
				modulePrefix + "/internal/config",
				modulePrefix + "/internal/i18n",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					"database/sql",
					"modernc.org/sqlite",
					modulePrefix + "/internal/store",
					modulePrefix + "/cmd/neowarpd",
					modulePrefix + "/internal/ipc",
					modulePrefix + "/internal/desktop",
					mygoPrefix,
				},
			},
		},
		{
			Name: "ipc-no-domain",
			TargetPrefixes: []string{
				modulePrefix + "/internal/ipc",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					modulePrefix + "/internal/domain",
				},
			},
		},
		{
			Name: "runner-no-scheduler",
			TargetPrefixes: []string{
				modulePrefix + "/internal/runner",
			},
			Forbid: forbiddenSpec{
				Prefix: []string{
					modulePrefix + "/internal/scheduler",
				},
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

func TestWriterDBNeverClosedOutsideStoreAST(t *testing.T) {
	repoRoot := findRepoRoot(t)
	scanned, violations, err := scanWriterDBCloseRepo(repoRoot)
	if err != nil {
		t.Fatalf("scan WriterDB close guards: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
	if scanned == 0 {
		t.Fatal("AST WriterDB close guard scanned zero files")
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
			name:     "bots service imports desktop",
			pkg:      modulePrefix + "/internal/bots/service",
			dep:      modulePrefix + "/internal/desktop",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "projects imports terminal",
			pkg:      modulePrefix + "/internal/projects",
			dep:      modulePrefix + "/internal/terminal/ssh",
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
			name:     "runner novt imports headless terminal core",
			pkg:      modulePrefix + "/internal/runner/novt",
			dep:      mygoPrefix + "/plugins/terminal/core",
			wantRule: "daemon-and-novt-runner-no-ui-terminal-vt-or-webview",
		},
		{
			name:     "runner novt imports libghostty-vt",
			pkg:      modulePrefix + "/internal/runner/novt",
			dep:      "example.com/libghostty-vt",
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
		{
			name:     "terminal session imports mygo root",
			pkg:      modulePrefix + "/internal/terminal/session",
			dep:      mygoPrefix,
			wantRule: "terminal-session-no-mygo-or-desktop",
		},
		{
			name:     "terminal session imports mygo ui",
			pkg:      modulePrefix + "/internal/terminal/session",
			dep:      mygoPrefix + "/ui",
			wantRule: "terminal-session-no-mygo-or-desktop",
		},
		{
			name:     "terminal session imports desktop",
			pkg:      modulePrefix + "/internal/terminal/session",
			dep:      modulePrefix + "/internal/desktop",
			wantRule: "terminal-session-no-mygo-or-desktop",
		},
		{
			name:     "config imports database/sql",
			pkg:      modulePrefix + "/internal/config",
			dep:      "database/sql",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "config imports modernc sqlite",
			pkg:      modulePrefix + "/internal/config",
			dep:      "modernc.org/sqlite",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "config imports store",
			pkg:      modulePrefix + "/internal/config",
			dep:      modulePrefix + "/internal/store",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "config imports neowarpd",
			pkg:      modulePrefix + "/internal/config",
			dep:      modulePrefix + "/cmd/neowarpd",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "config imports ipc",
			pkg:      modulePrefix + "/internal/config",
			dep:      modulePrefix + "/internal/ipc",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "i18n imports desktop",
			pkg:      modulePrefix + "/internal/i18n",
			dep:      modulePrefix + "/internal/desktop",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "i18n imports mygo ui",
			pkg:      modulePrefix + "/internal/i18n",
			dep:      mygoPrefix + "/ui",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "i18n imports database/sql",
			pkg:      modulePrefix + "/internal/i18n",
			dep:      "database/sql",
			wantRule: "config-and-i18n-no-db-daemon-ipc-or-ui",
		},
		{
			name:     "redact imports desktop",
			pkg:      modulePrefix + "/internal/redact",
			dep:      modulePrefix + "/internal/desktop",
			wantRule: "headless-core-no-ui-terminal-or-webview",
		},
		{
			name:     "ipc imports domain",
			pkg:      modulePrefix + "/internal/ipc",
			dep:      modulePrefix + "/internal/domain",
			wantRule: "ipc-no-domain",
		},
		{
			name:     "runner imports scheduler",
			pkg:      modulePrefix + "/internal/runner",
			dep:      modulePrefix + "/internal/scheduler",
			wantRule: "runner-no-scheduler",
		},
		{
			name:     "runner subpackage imports scheduler broker",
			pkg:      modulePrefix + "/internal/runner/journal",
			dep:      modulePrefix + "/internal/scheduler/broker",
			wantRule: "runner-no-scheduler",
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
			{
				ImportPath: modulePrefix + "/internal/terminal/session",
				Deps: []string{
					modulePrefix + "/internal/terminal",
					modulePrefix + "/internal/config",
					modulePrefix + "/internal/procutil",
				},
			},
			{
				ImportPath: modulePrefix + "/internal/config",
				Deps: []string{
					modulePrefix + "/internal/pathguard",
				},
			},
			{
				ImportPath: modulePrefix + "/internal/i18n",
				Deps: []string{
					modulePrefix + "/internal/config",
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

func TestWriterDBCloseASTNegativeDiscrimination(t *testing.T) {
	validSrc := []byte(`package daemon
import "database/sql"
type Store interface {
	WriterDB() (*sql.DB, error)
	Close() error
}
type Daemon struct {
	store  Store
	lazyDB *sql.DB
}
func (d *Daemon) init() (*sql.DB, error) {
	db, err := d.store.WriterDB()
	if err != nil {
		return nil, err
	}
	d.lazyDB = db
	return db, nil
}
func (d *Daemon) shutdown() {
	d.lazyDB = nil
	_ = d.store.Close()
}
func closeOwned(other *sql.DB) {
	_ = other.Close()
}
`)
	if vs := checkWriterDBCloseFiles(map[string][]byte{"ok.go": validSrc}); len(vs) != 0 {
		t.Fatalf("expected zero violations for valid WriterDB usage, got: %v", vs)
	}

	cases := []struct {
		name  string
		files map[string][]byte
	}{
		{
			name: "direct chained close",
			files: map[string][]byte{
				"bad.go": []byte(`package p
func bad(s any) {
	s.WriterDB().Close()
}
`),
			},
		},
		{
			name: "local single assign close",
			files: map[string][]byte{
				"bad.go": []byte(`package p
func bad(s any) {
	db := s.WriterDB()
	db.Close()
}
`),
			},
		},
		{
			name: "local multi assign defer close",
			files: map[string][]byte{
				"bad.go": []byte(`package p
func bad(s any) {
	db, err := s.WriterDB()
	if err != nil {
		return
	}
	defer db.Close()
}
`),
			},
		},
		{
			name: "local alias closure close",
			files: map[string][]byte{
				"bad.go": []byte(`package p
func bad(s any) {
	db, _ := s.WriterDB()
	alias := db
	defer func() { _ = alias.Close() }()
}
`),
			},
		},
		{
			name: "struct field closed in another method and file",
			files: map[string][]byte{
				"init.go": []byte(`package p
type Daemon struct{ lazyDB any }
func (d *Daemon) init(s any) {
	db, _ := s.WriterDB()
	d.lazyDB = db
}
`),
				"stop.go": []byte(`package p
func (d *Daemon) stop() {
	_ = d.lazyDB.Close()
}
`),
			},
		},
		{
			name: "helper returning WriterDB closed by caller in sibling file",
			files: map[string][]byte{
				"db.go": []byte(`package p
type Daemon struct{ lazyDB any }
func (d *Daemon) getDB(s any) (any, error) {
	db, err := s.WriterDB()
	d.lazyDB = db
	return db, err
}
`),
				"caller.go": []byte(`package p
func (d *Daemon) use(s any) {
	db, _ := d.getDB(s)
	_ = db.Close()
}
`),
			},
		},
		{
			name: "composite literal struct field close",
			files: map[string][]byte{
				"bad.go": []byte(`package p
type holder struct{ db any }
func bad(s any) {
	db, _ := s.WriterDB()
	h := &holder{db: db}
	h.db.Close()
}
`),
			},
		},
		{
			name: "package var assigned from WriterDB and closed elsewhere",
			files: map[string][]byte{
				"bad.go": []byte(`package p
var sharedDB any
func initDB(s any) {
	sharedDB, _ = s.WriterDB()
}
func stopDB() {
	sharedDB.Close()
}
`),
			},
		},
	}

	for _, tc := range cases {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			vs := checkWriterDBCloseFiles(tc.files)
			if len(vs) == 0 {
				t.Fatalf("expected violation for %s, got none", tc.name)
			}
		})
	}

	t.Run("skips internal/store and test files during repo walk", func(t *testing.T) {
		tmp := t.TempDir()
		storeDir := filepath.Join(tmp, "internal", "store")
		cmdDir := filepath.Join(tmp, "cmd", "app")
		if err := os.MkdirAll(storeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(cmdDir, 0o755); err != nil {
			t.Fatal(err)
		}
		badSrc := []byte("package p\nfunc f(s any) { db := s.WriterDB(); db.Close() }\n")
		if err := os.WriteFile(filepath.Join(storeDir, "db.go"), badSrc, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cmdDir, "app_test.go"), badSrc, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cmdDir, "app.go"), badSrc, 0o600); err != nil {
			t.Fatal(err)
		}
		scanned, vs, err := scanWriterDBCloseRepo(tmp)
		if err != nil {
			t.Fatalf("scanWriterDBCloseRepo: %v", err)
		}
		if scanned != 1 || len(vs) != 1 {
			t.Fatalf("repo walk = (scanned=%d, violations=%v), want (1, 1)", scanned, vs)
		}
	})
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

type structFieldKey struct {
	typeName string
	field    string
}

type pkgFuncKey struct {
	recvType string
	name     string
}

type writerDBPkgState struct {
	structFieldTypes map[structFieldKey]string
	pkgVarNames      map[string]bool
	pkgVarTypes      map[string]string
	taintedPkgVars   map[string]bool
	taintedFields    map[structFieldKey]bool
	taintedFuncs     map[pkgFuncKey]bool
}

type writerDBFuncState struct {
	recvType        string
	localTypes      map[string]string
	localVars       map[string]bool
	localTainted    map[string]bool
	localSelTainted map[string]bool
}

func scanWriterDBCloseRepo(repoRoot string) (int, []string, error) {
	byDir := make(map[string][]string)
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if relSlash == "." {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") ||
				name == "third_party" ||
				name == "references" ||
				name == "node_modules" ||
				relSlash == "internal/store" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		byDir[dir] = append(byDir[dir], path)
		return nil
	})
	if err != nil {
		return 0, nil, fmt.Errorf("walk %s: %w", repoRoot, err)
	}

	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)

	var scanned int
	var violations []string
	for _, dir := range dirs {
		paths := byDir[dir]
		slices.Sort(paths)
		pkgFiles := make(map[string][]byte, len(paths))
		hasWriterDB := false
		for _, path := range paths {
			src, err := os.ReadFile(path)
			if err != nil {
				return scanned, violations, err
			}
			scanned++
			pkgFiles[path] = src
			if bytes.Contains(src, []byte("WriterDB")) {
				hasWriterDB = true
			}
		}
		if !hasWriterDB {
			continue
		}
		violations = append(violations, checkWriterDBCloseFiles(pkgFiles)...)
	}
	return scanned, violations, nil
}

func checkWriterDBCloseFiles(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	fset := token.NewFileSet()
	parsed := make([]*ast.File, 0, len(names))
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			return []string{fmt.Sprintf("parse %s: %v", name, err)}
		}
		parsed = append(parsed, f)
	}

	st := &writerDBPkgState{
		structFieldTypes: make(map[structFieldKey]string),
		pkgVarNames:      make(map[string]bool),
		pkgVarTypes:      make(map[string]string),
		taintedPkgVars:   make(map[string]bool),
		taintedFields:    make(map[structFieldKey]bool),
		taintedFuncs:     make(map[pkgFuncKey]bool),
	}

	for _, f := range parsed {
		collectWriterDBPackageDecls(f, st)
	}

	fnStates := make(map[*ast.FuncDecl]*writerDBFuncState)
	for _, f := range parsed {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			fnStates[fn] = newWriterDBFuncState(fn)
		}
	}

	for range 8 {
		changed := false
		for _, f := range parsed {
			if propagatePkgVarTaint(f, st) {
				changed = true
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				if propagateFuncTaint(fn, fnStates[fn], st) {
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	var violations []string
	for _, f := range parsed {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			fs := fnStates[fn]
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapParen(call.Fun).(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Close" {
					return true
				}
				if st.isTaintedExpr(sel.X, fs) {
					pos := fset.Position(call.Pos())
					violations = append(violations, fmt.Sprintf(
						"%s:%d: callers outside internal/store must not call Close() on WriterDB() pool",
						pos.Filename, pos.Line,
					))
				}
				return true
			})
		}
	}
	return violations
}

func collectWriterDBPackageDecls(f *ast.File, st *writerDBPkgState) {
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				stType, ok := s.Type.(*ast.StructType)
				if !ok || stType.Fields == nil {
					continue
				}
				for _, field := range stType.Fields.List {
					ft := exprTypeName(field.Type)
					if ft == "" {
						continue
					}
					for _, name := range field.Names {
						st.structFieldTypes[structFieldKey{typeName: s.Name.Name, field: name.Name}] = ft
					}
				}
			case *ast.ValueSpec:
				if gd.Tok != token.VAR {
					continue
				}
				vt := exprTypeName(s.Type)
				for i, name := range s.Names {
					if name.Name == "_" {
						continue
					}
					st.pkgVarNames[name.Name] = true
					if vt != "" {
						st.pkgVarTypes[name.Name] = vt
					} else if i < len(s.Values) {
						if it := inferLiteralType(s.Values[i]); it != "" {
							st.pkgVarTypes[name.Name] = it
						}
					}
				}
			}
		}
	}
}

func newWriterDBFuncState(fn *ast.FuncDecl) *writerDBFuncState {
	fs := &writerDBFuncState{
		localTypes:      make(map[string]string),
		localVars:       make(map[string]bool),
		localTainted:    make(map[string]bool),
		localSelTainted: make(map[string]bool),
	}
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		recv := fn.Recv.List[0]
		fs.recvType = exprTypeName(recv.Type)
		for _, name := range recv.Names {
			fs.localVars[name.Name] = true
			if fs.recvType != "" {
				fs.localTypes[name.Name] = fs.recvType
			}
		}
	}
	addFieldListTypes(fn.Type.Params, fs)
	addFieldListTypes(fn.Type.Results, fs)
	return fs
}

func addFieldListTypes(fl *ast.FieldList, fs *writerDBFuncState) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		ft := exprTypeName(field.Type)
		for _, name := range field.Names {
			fs.localVars[name.Name] = true
			if ft != "" {
				fs.localTypes[name.Name] = ft
			}
		}
	}
}

func propagatePkgVarTaint(f *ast.File, st *writerDBPkgState) bool {
	changed := false
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, rhs := range valueSpecBindings(vs) {
				if rhs == nil || vs.Names[i].Name == "_" {
					continue
				}
				if st.isTaintedExpr(rhs, nil) && !st.taintedPkgVars[vs.Names[i].Name] {
					st.taintedPkgVars[vs.Names[i].Name] = true
					changed = true
				}
			}
		}
	}
	return changed
}

func propagateFuncTaint(fn *ast.FuncDecl, fs *writerDBFuncState, st *writerDBPkgState) bool {
	changed := false
	recordCompLit := func(expr ast.Expr, lhsIdent string) {
		lit := unwrapCompositeLit(expr)
		if lit == nil {
			return
		}
		litType := exprTypeName(lit.Type)
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || !st.isTaintedExpr(kv.Value, fs) {
				continue
			}
			if litType != "" {
				fk := structFieldKey{typeName: litType, field: key.Name}
				if !st.taintedFields[fk] {
					st.taintedFields[fk] = true
					changed = true
				}
			}
			if lhsIdent != "" && lhsIdent != "_" {
				selKey := lhsIdent + "." + key.Name
				if !fs.localSelTainted[selKey] {
					fs.localSelTainted[selKey] = true
					changed = true
				}
			}
		}
	}

	var walk func(n ast.Node, inClosure bool)
	walk = func(n ast.Node, inClosure bool) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *ast.FuncLit:
			walk(node.Body, true)
			return
		case *ast.ValueSpec:
			vt := exprTypeName(node.Type)
			for _, name := range node.Names {
				if name.Name != "_" {
					fs.localVars[name.Name] = true
					if vt != "" {
						fs.localTypes[name.Name] = vt
					}
				}
			}
			for i, rhs := range valueSpecBindings(node) {
				if rhs == nil {
					continue
				}
				name := node.Names[i].Name
				if it := inferLiteralType(rhs); it != "" && fs.localTypes[name] == "" {
					fs.localTypes[name] = it
				}
				recordCompLit(rhs, name)
				if name != "_" && st.isTaintedExpr(rhs, fs) && !fs.localTainted[name] {
					fs.localTainted[name] = true
					changed = true
				}
			}
		case *ast.AssignStmt:
			pairs := assignBindings(node)
			for _, pair := range pairs {
				lhsID, isID := pair.lhs.(*ast.Ident)
				lhsName := ""
				if isID {
					lhsName = lhsID.Name
					if node.Tok == token.DEFINE && lhsName != "_" {
						fs.localVars[lhsName] = true
					}
					if it := inferLiteralType(pair.rhs); it != "" && lhsName != "_" {
						fs.localTypes[lhsName] = it
					}
				}
				recordCompLit(pair.rhs, lhsName)
				if !st.isTaintedExpr(pair.rhs, fs) {
					continue
				}
				switch target := pair.lhs.(type) {
				case *ast.Ident:
					if target.Name == "_" {
						continue
					}
					if node.Tok != token.DEFINE && !fs.localVars[target.Name] && st.pkgVarNames[target.Name] {
						if !st.taintedPkgVars[target.Name] {
							st.taintedPkgVars[target.Name] = true
							changed = true
						}
					} else if !fs.localTainted[target.Name] {
						fs.localTainted[target.Name] = true
						changed = true
					}
				case *ast.SelectorExpr:
					if p := selectorPath(target); p != "" && !fs.localSelTainted[p] {
						fs.localSelTainted[p] = true
						changed = true
					}
					if recvT := st.inferExprType(target.X, fs); recvT != "" {
						fk := structFieldKey{typeName: recvT, field: target.Sel.Name}
						if !st.taintedFields[fk] {
							st.taintedFields[fk] = true
							changed = true
						}
					}
				}
			}
		case *ast.CompositeLit:
			recordCompLit(node, "")
		case *ast.ReturnStmt:
			if !inClosure && len(node.Results) >= 1 && st.isTaintedExpr(node.Results[0], fs) {
				fk := pkgFuncKey{recvType: fs.recvType, name: fn.Name.Name}
				if !st.taintedFuncs[fk] {
					st.taintedFuncs[fk] = true
					changed = true
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			walk(child, inClosure)
			return false
		})
	}
	walk(fn.Body, false)
	return changed
}

func (st *writerDBPkgState) isTaintedExpr(expr ast.Expr, fs *writerDBFuncState) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.CallExpr:
		if isWriterDBCall(e) {
			return true
		}
		switch fun := unwrapParen(e.Fun).(type) {
		case *ast.SelectorExpr:
			if recvT := st.inferExprType(fun.X, fs); recvT != "" {
				return st.taintedFuncs[pkgFuncKey{recvType: recvT, name: fun.Sel.Name}]
			}
		case *ast.Ident:
			return st.taintedFuncs[pkgFuncKey{name: fun.Name}]
		}
		return false
	case *ast.Ident:
		if fs != nil && fs.localTainted[e.Name] {
			return true
		}
		if fs != nil && fs.localVars[e.Name] {
			return false
		}
		return st.taintedPkgVars[e.Name]
	case *ast.SelectorExpr:
		if fs != nil {
			if p := selectorPath(e); p != "" && fs.localSelTainted[p] {
				return true
			}
		}
		if recvT := st.inferExprType(e.X, fs); recvT != "" {
			return st.taintedFields[structFieldKey{typeName: recvT, field: e.Sel.Name}]
		}
		return false
	default:
		return false
	}
}

func (st *writerDBPkgState) inferExprType(expr ast.Expr, fs *writerDBFuncState) string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		if fs != nil {
			if t := fs.localTypes[e.Name]; t != "" {
				return t
			}
			if fs.localVars[e.Name] {
				return ""
			}
		}
		return st.pkgVarTypes[e.Name]
	case *ast.SelectorExpr:
		recvT := st.inferExprType(e.X, fs)
		if recvT == "" {
			return ""
		}
		return st.structFieldTypes[structFieldKey{typeName: recvT, field: e.Sel.Name}]
	default:
		return inferLiteralType(e)
	}
}

type assignPair struct {
	lhs ast.Expr
	rhs ast.Expr
}

func assignBindings(stmt *ast.AssignStmt) []assignPair {
	if len(stmt.Rhs) == 1 && len(stmt.Lhs) >= 1 {
		return []assignPair{{lhs: stmt.Lhs[0], rhs: stmt.Rhs[0]}}
	}
	if len(stmt.Rhs) == len(stmt.Lhs) {
		out := make([]assignPair, len(stmt.Lhs))
		for i := range stmt.Lhs {
			out[i] = assignPair{lhs: stmt.Lhs[i], rhs: stmt.Rhs[i]}
		}
		return out
	}
	return nil
}

func valueSpecBindings(vs *ast.ValueSpec) []ast.Expr {
	if len(vs.Values) == 1 && len(vs.Names) >= 1 {
		out := make([]ast.Expr, len(vs.Names))
		out[0] = vs.Values[0]
		return out
	}
	if len(vs.Values) == len(vs.Names) {
		return vs.Values
	}
	return nil
}

func isWriterDBCall(call *ast.CallExpr) bool {
	switch fun := unwrapParen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name == "WriterDB"
	case *ast.Ident:
		return fun.Name == "WriterDB"
	default:
		return false
	}
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func unwrapCompositeLit(expr ast.Expr) *ast.CompositeLit {
	e := unwrapParen(expr)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = unwrapParen(u.X)
	}
	lit, _ := e.(*ast.CompositeLit)
	return lit
}

func inferLiteralType(expr ast.Expr) string {
	if lit := unwrapCompositeLit(expr); lit != nil {
		return exprTypeName(lit.Type)
	}
	return ""
}

func exprTypeName(expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	e := unwrapParen(expr)
	for {
		star, ok := e.(*ast.StarExpr)
		if !ok {
			break
		}
		e = unwrapParen(star.X)
	}
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok {
			return pkg.Name + "." + t.Sel.Name
		}
		return t.Sel.Name
	default:
		return ""
	}
}

func selectorPath(sel *ast.SelectorExpr) string {
	var parts []string
	cur := ast.Expr(sel)
	for {
		switch e := unwrapParen(cur).(type) {
		case *ast.SelectorExpr:
			parts = append(parts, e.Sel.Name)
			cur = e.X
		case *ast.Ident:
			parts = append(parts, e.Name)
			slices.Reverse(parts)
			return strings.Join(parts, ".")
		default:
			return ""
		}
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

func TestNoInlineBilingualSwitchesInDesktop(t *testing.T) {
	root := filepath.Join(findRepoRoot(t), "internal", "desktop")
	forbiddenMethods := map[string]bool{
		"IsZH":   true,
		"isZhCN": true,
		"L":      true,
		"Lf":     true,
		"st":     true,
		"stf":    true,
	}
	checked := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		checked++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if forbiddenMethods[node.Name.Name] {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d defines forbidden inline bilingual helper %q (use internal/i18n keys)",
						path, pos.Line, node.Name.Name)
				}
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok && forbiddenMethods[sel.Sel.Name] {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d calls forbidden inline bilingual helper .%s() (use internal/i18n keys)",
						path, pos.Line, sel.Sel.Name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/desktop: %v", err)
	}
	if checked == 0 {
		t.Fatal("checked zero files under internal/desktop")
	}
}
