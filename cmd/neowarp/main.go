package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"

	"github.com/Rycen7822/NeoWarp/desktop"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/config"
)

var version = buildinfo.Version

func main() {
	applyDefaultDesktopMemLimit()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, desktop.Run))
}

func applyDefaultDesktopMemLimit() {
	if _, set := os.LookupEnv("GOMAXPROCS"); !set {
		runtime.GOMAXPROCS(min(runtime.NumCPU(), 4))
	}
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(50)
	}
	if _, set := os.LookupEnv("GOMEMLIMIT"); !set {
		debug.SetMemoryLimit(256 << 20)
	}
}

func run(args []string, stdout, stderr io.Writer, launch func(desktop.ShellConfig) error) int {
	fs := flag.NewFlagSet("neowarp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print NeoWarp version and exit")
	checkOnly := fs.Bool("check", false, "verify zero-WebView native shell configuration and exit")
	dataDir := fs.String("data-dir", "", "override isolated NeoWarp ADE local data directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "neowarp %s\n", version)
		return 0
	}
	if err := desktop.EnsureZeroWebView(); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp: %v\n", err)
		return 1
	}
	if *checkOnly {
		settings := config.DefaultSettings()
		resolved, _, _ := desktop.ResolveTheme(settings.Theme)
		adeHost, err := desktop.NewADEHost(desktop.ADEHostConfig{DataDir: *dataDir})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "neowarp: init ade host: %v\n", err)
			return 1
		}
		adeDiag := adeHost.Diagnostics()
		_ = adeHost.Close(context.Background())
		if !adeDiag.BasicModeClean || adeDiag.OptionalProcesses != 0 {
			_, _ = fmt.Fprintf(
				stderr,
				"neowarp: basic terminal mode violated (clean=%v optional_procs=%d)\n",
				adeDiag.BasicModeClean, adeDiag.OptionalProcesses,
			)
			return 1
		}
		_, _ = fmt.Fprintf(
			stdout,
			"neowarp %s mygo=%s webview=false automation=%s titlebar=%d "+
				"scrollback=%d imagelimit=%d theme=%s locale=%s workbench=3pane "+
				"ade_optional_procs=%d\n",
			version,
			desktop.MyGoVersion(),
			desktop.AutomationMode(),
			desktop.TitleBarHeight,
			desktop.DefaultTerminalScrollback,
			desktop.DefaultTerminalImageLimit,
			resolved.ID(),
			settings.Locale,
			adeDiag.OptionalProcesses,
		)
		return 0
	}
	cfg := desktop.ShellConfig{
		AppVersion: version,
		DataDir:    *dataDir,
	}
	if err := launch(cfg); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp: %v\n", err)
		return 1
	}
	return 0
}
