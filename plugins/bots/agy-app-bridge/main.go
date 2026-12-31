package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type statusOutput struct {
	State   string         `json:"state"`
	Message string         `json:"message,omitempty"`
	Error   string         `json:"error,omitempty"`
	Items   []targetStatus `json:"items,omitempty"`
}

type applyOutput struct {
	OK      bool           `json:"ok"`
	Enabled bool           `json:"enabled"`
	State   string         `json:"state"`
	Message string         `json:"message,omitempty"`
	Error   string         `json:"error,omitempty"`
	Items   []targetStatus `json:"items,omitempty"`
}

func main() {
	applyDefaultRuntimeLimits(2, 30, 64<<20)
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: neowarp-plugin-agy-bridge <status|apply|sidecar|mcp> [flags]")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "status":
		return runStatusCLI(ctx, args[1:], stdout, stderr, nil)
	case "apply":
		return runApplyCLI(ctx, args[1:], stdout, stderr, nil)
	case "sidecar":
		fs := flag.NewFlagSet("sidecar", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var cfgPath string
		fs.StringVar(&cfgPath, "config", "", "path to bridge_config.json")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if strings.TrimSpace(cfgPath) == "" {
			_, _ = fmt.Fprintln(stderr, "sidecar: --config is required")
			return 2
		}
		if err := runSidecar(ctx, cfgPath); err != nil {
			_, _ = fmt.Fprintf(stderr, "sidecar: %v\n", err)
			return 1
		}
		return 0
	case "mcp":
		srv := newMCPServerFromEnv()
		if err := srv.serveStdio(ctx, stdin, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "mcp: %v\n", err)
			return 1
		}
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		return 2
	}
}

func parsePluginCLIFlags(
	name string,
	args []string,
	stderr io.Writer,
	withReinstall bool,
) (dataDir string, enabled, reinstall bool, st pluginSettings, ok bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var settingsRaw string
	fs.StringVar(&dataDir, "data-dir", "", "NeoWarp data directory")
	fs.BoolVar(&enabled, "enabled", false, "plugin enabled flag")
	if withReinstall {
		fs.BoolVar(&reinstall, "reinstall", false, "force reinstall")
	}
	fs.StringVar(&settingsRaw, "settings", "{}", "plugin settings JSON")
	if err := fs.Parse(args); err != nil {
		return "", false, false, pluginSettings{}, false
	}
	_ = json.Unmarshal([]byte(settingsRaw), &st)
	return dataDir, enabled, reinstall, st, true
}

func runStatusCLI(ctx context.Context, args []string, stdout, stderr io.Writer, override *discoverOptions) int {
	dataDir, enabled, _, st, ok := parsePluginCLIFlags("status", args, stderr, false)
	if !ok {
		return 2
	}
	_ = json.NewEncoder(stdout).Encode(evaluateStatus(ctx, dataDir, enabled, st, override))
	return 0
}

func runApplyCLI(ctx context.Context, args []string, stdout, stderr io.Writer, override *discoverOptions) int {
	dataDir, enabled, reinstall, st, ok := parsePluginCLIFlags("apply", args, stderr, true)
	if !ok {
		return 2
	}
	_ = json.NewEncoder(stdout).Encode(executeApply(ctx, dataDir, enabled, reinstall, st, override))
	return 0
}

func evaluateStatus(
	ctx context.Context,
	dataDir string,
	enabled bool,
	st pluginSettings,
	override *discoverOptions,
) statusOutput {
	persisted := loadPersistedState(dataDir)
	targets := discoverTargets(ctx, buildDiscoverOptions(dataDir, st.TargetMode, persisted.InstalledTargets, override))
	now := time.Now().UTC()
	items := make([]targetStatus, 0, len(targets))
	for _, t := range targets {
		items = append(items, inspectTarget(dataDir, t, now))
	}
	overall, msg := summarizeTargetStates(enabled, items)
	return statusOutput{State: overall, Message: msg, Items: items}
}

func executeApply(
	ctx context.Context,
	dataDir string,
	enabled, _ bool,
	st pluginSettings,
	override *discoverOptions,
) applyOutput {
	persisted := loadPersistedState(dataDir)
	now := time.Now().UTC()
	var opErrs []string

	if enabled {
		desired := discoverTargets(ctx, buildDiscoverOptions(dataDir, st.TargetMode, persisted.InstalledTargets, override))
		desiredMap := make(map[string]targetEnv, len(desired))
		for _, t := range desired {
			desiredMap[strings.ToLower(t.ID)] = t
		}
		var staleIDs []string
		staleSet := make(map[string]struct{})
		for _, prevID := range persisted.InstalledTargets {
			low := strings.ToLower(prevID)
			if _, keep := desiredMap[low]; !keep {
				staleIDs = append(staleIDs, prevID)
				staleSet[low] = struct{}{}
			}
		}
		var installed []string
		if len(staleIDs) > 0 {
			staleOpts := buildDiscoverOptions(dataDir, targetModeAuto, staleIDs, override)
			for _, pt := range discoverTargets(ctx, staleOpts) {
				if _, isStale := staleSet[strings.ToLower(pt.ID)]; !isStale {
					continue
				}
				if uerr := uninstallTarget(ctx, dataDir, pt); uerr != nil {
					opErrs = append(opErrs, fmt.Sprintf("%s: %v", pt.ID, uerr))
					installed = append(installed, pt.ID)
				}
			}
		}
		if len(desired) == 0 {
			opErrs = append(opErrs, "no Antigravity App environment found (check ~/.gemini/config or running WSL distros)")
		}
		for _, t := range desired {
			if _, ierr := installTarget(dataDir, t, now); ierr != nil {
				opErrs = append(opErrs, fmt.Sprintf("%s: %v", t.ID, ierr))
				continue
			}
			installed = append(installed, t.ID)
		}
		persisted.InstalledTargets = installed
	} else {
		allOpts := buildDiscoverOptions(dataDir, targetModeAuto, persisted.InstalledTargets, override)
		var remaining []string
		for _, t := range discoverTargets(ctx, allOpts) {
			if uerr := uninstallTarget(ctx, dataDir, t); uerr != nil {
				opErrs = append(opErrs, fmt.Sprintf("%s: %v", t.ID, uerr))
				remaining = append(remaining, t.ID)
			}
		}
		persisted.InstalledTargets = remaining
	}

	_ = savePersistedState(dataDir, persisted)
	status := evaluateStatus(ctx, dataDir, enabled, st, override)
	errStr := strings.Join(opErrs, "; ")
	if errStr != "" {
		status.State = stateError
	}
	return applyOutput{
		OK:      len(opErrs) == 0,
		Enabled: enabled,
		State:   status.State,
		Message: status.Message,
		Error:   errStr,
		Items:   status.Items,
	}
}

func summarizeTargetStates(enabled bool, items []targetStatus) (string, string) {
	if !enabled {
		for _, it := range items {
			if it.State == stateError {
				return stateError, ""
			}
		}
		return stateNotInstalled, ""
	}
	if len(items) == 0 {
		return stateError, "No Antigravity App environment detected (~/.gemini/config)."
	}
	hasOnline := false
	hasWaiting := false
	hasDrifted := false
	hasError := false
	for _, it := range items {
		switch it.State {
		case stateOnline:
			hasOnline = true
		case stateWaiting:
			hasWaiting = true
		case stateDrifted:
			hasDrifted = true
		case stateError:
			hasError = true
		}
	}
	switch {
	case hasError && !hasOnline && !hasWaiting:
		return stateError, ""
	case hasDrifted:
		return stateDrifted, "Installed files differ from the current plugin version. Click Sync / Reinstall to update."
	case hasOnline && !hasWaiting:
		return stateOnline, ""
	case hasWaiting:
		msg := "Plugin files are installed, waiting for Sidecar heartbeat. " +
			"Confirm neowarp-agy-bridge is enabled in Antigravity App Plugins or restart Antigravity App once."
		if hasOnline {
			return stateOnline, msg
		}
		return stateWaiting, msg
	default:
		return stateNotInstalled, ""
	}
}
