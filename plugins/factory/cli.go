package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/engine"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

func runCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: neowarp-plugin-factory cli <compile|run|status|logs|benchmark> [flags]")
		return 2
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	switch sub {
	case "compile":
		return cliCompile(rest)
	case "run":
		return cliRun(rest)
	case "status":
		return cliStatus(rest)
	case "logs":
		return cliLogs(rest)
	case "benchmark":
		return cliBenchmark(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown cli command %q (want compile|run|status|logs|benchmark)\n", sub)
		return 2
	}
}

func cliCompile(args []string) int {
	fs := flag.NewFlagSet("compile", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", ".", "factory blueprint directory")
	dataDir := fs.String("data-dir", "", "optional NeoWarp data dir to persist compiled definition")
	factoryID := fs.String("factory-id", "default", "factory identifier when persisting")
	safety := fs.String("safety", "balanced", "global safety preset (strict|balanced|permissive)")
	strictImports := fs.Bool("strict-imports", false, "require 40-char SHA pinned imports")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	preset := model.TightenSafetyPreset(model.SafetyPreset(*safety))
	comp := blueprint.NewCompiler(blueprint.CompileOptions{
		GlobalSafetyPreset: preset,
		StrictImports:      *strictImports || preset == model.SafetyStrict,
		SkillScanner:       policy.NewSkillScanner(),
	})
	ctx := context.Background()

	var (
		res   *blueprint.CompileResult
		defID string
		err   error
	)
	if strings.TrimSpace(*dataDir) != "" {
		st, oErr := openCLIStore(ctx, *dataDir)
		if oErr != nil {
			return failCLI(oErr)
		}
		defer func() { _ = st.Close() }()
		fid := firstString(*factoryID, "default")
		if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			return ensureFactoryTx(wctx, tx, fid, model.NowMS())
		}); err != nil {
			return failCLI(err)
		}
		res, defID, err = comp.CompileAndPersist(ctx, st, fid, *dir)
	} else {
		res, err = comp.CompileDir(ctx, *dir)
	}
	if err != nil {
		if res != nil && len(res.Diagnostics) > 0 {
			_ = writeCLIJSON(map[string]any{"ok": false, "error": err.Error(), "diagnostics": res.Diagnostics})
		} else {
			fmt.Fprintln(os.Stderr, err.Error())
		}
		return 1
	}
	return writeCLIJSON(formatCompileResponse(res, defID, true))
}

func cliRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dataDir := fs.String("data-dir", "", "NeoWarp data directory")
	factoryID := fs.String("factory-id", "default", "factory identifier")
	dir := fs.String("dir", ".", "factory blueprint directory")
	workDir := fs.String("work-dir", "", "git repository or working directory")
	baseRef := fs.String("base-ref", "", "optional git base ref")
	dedup := fs.String("dedup", "", "optional origin dedup key")
	safety := fs.String("safety", "balanced", "global safety preset (strict|balanced|permissive)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		return failCLI(fmt.Errorf("-data-dir is required"))
	}

	ctx := context.Background()
	st, err := openCLIStore(ctx, *dataDir)
	if err != nil {
		return failCLI(err)
	}
	defer func() { _ = st.Close() }()

	fid := firstString(*factoryID, "default")
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return ensureFactoryTx(wctx, tx, fid, model.NowMS())
	}); err != nil {
		return failCLI(err)
	}

	svc, runners := newCLIEngine(st, *safety)
	defer func() { _ = runners.Close(ctx) }()

	res, err := svc.StartRun(ctx, engine.StartRunRequest{
		FactoryID:      fid,
		RootDir:        *dir,
		WorkDir:        *workDir,
		BaseRef:        *baseRef,
		OriginDedupKey: *dedup,
		ExecuteSync:    true,
	})
	if err != nil {
		return failCLI(err)
	}
	return writeCLIJSON(res)
}

func cliStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dataDir := fs.String("data-dir", "", "NeoWarp data directory")
	factoryID := fs.String("factory-id", "default", "factory identifier")
	runID := fs.String("run-id", "", "optional blueprint run identifier")
	status := fs.String("status", "", "optional status filter")
	limit := fs.Int("limit", 20, "max runs to list")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		return failCLI(fmt.Errorf("-data-dir is required"))
	}

	ctx := context.Background()
	st, err := openCLIStore(ctx, *dataDir)
	if err != nil {
		return failCLI(err)
	}
	defer func() { _ = st.Close() }()

	svc, runners := newCLIEngine(st, "balanced")
	defer func() { _ = runners.Close(ctx) }()

	if strings.TrimSpace(*runID) != "" {
		detail, err := svc.GetRun(ctx, strings.TrimSpace(*runID))
		if err != nil {
			return failCLI(err)
		}
		return writeCLIJSON(detail)
	}
	runs, err := svc.ListRuns(ctx, strings.TrimSpace(*factoryID), model.BlueprintRunStatus(*status), *limit)
	if err != nil {
		return failCLI(err)
	}
	return writeCLIJSON(map[string]any{"runs": runs})
}

func cliLogs(args []string) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dataDir := fs.String("data-dir", "", "NeoWarp data directory")
	factoryID := fs.String("factory-id", "default", "factory identifier")
	stageRunID := fs.String("stage-run-id", "", "stage run identifier")
	offset := fs.Int64("offset", 0, "byte offset into Tier 2 stage log")
	maxBytes := fs.Int("max-bytes", 64*1024, "max bytes to read")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" || strings.TrimSpace(*stageRunID) == "" {
		return failCLI(fmt.Errorf("-data-dir and -stage-run-id are required"))
	}
	if store.IsNetworkPathSyntax(*dataDir) {
		return failCLI(store.ErrNetworkFilesystem)
	}
	logs := store.NewLogStore(filepath.Join(strings.TrimSpace(*dataDir), "factory"))
	data, nextOff, eof, err := logs.Tail(strings.TrimSpace(*factoryID), strings.TrimSpace(*stageRunID), *offset, *maxBytes)
	if err != nil {
		return failCLI(err)
	}
	return writeCLIJSON(engine.StageLogChunk{Data: string(data), NextOffset: nextOff, EOF: eof})
}

func cliBenchmark(args []string) int {
	fs := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dataDir := fs.String("data-dir", "", "NeoWarp data directory")
	factoryID := fs.String("factory-id", "default", "factory identifier")
	dir := fs.String("dir", ".", "factory blueprint directory")
	suite := fs.String("suite", "", "benchmark suite slug")
	workDir := fs.String("work-dir", "", "optional working directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" || strings.TrimSpace(*suite) == "" {
		return failCLI(fmt.Errorf("-data-dir and -suite are required"))
	}

	ctx := context.Background()
	st, err := openCLIStore(ctx, *dataDir)
	if err != nil {
		return failCLI(err)
	}
	defer func() { _ = st.Close() }()

	fid := firstString(*factoryID, "default")
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return ensureFactoryTx(wctx, tx, fid, model.NowMS())
	}); err != nil {
		return failCLI(err)
	}

	svc, runners := newCLIEngine(st, "balanced")
	defer func() { _ = runners.Close(ctx) }()

	rep, err := svc.RunBenchmark(ctx, engine.BenchmarkRunRequest{
		FactoryID: fid,
		RootDir:   *dir,
		SuiteSlug: *suite,
		WorkDir:   *workDir,
	})
	if err != nil {
		return failCLI(err)
	}
	return writeCLIJSON(rep)
}

func openCLIStore(ctx context.Context, rawDataDir string) (*store.Store, error) {
	trimmed := strings.TrimSpace(rawDataDir)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: data-dir is required", store.ErrInvalidArgument)
	}
	if store.IsNetworkPathSyntax(trimmed) {
		return nil, fmt.Errorf("%w: remote data-dir %q rejected", store.ErrNetworkFilesystem, trimmed)
	}
	return store.Open(ctx, store.OpenOptions{DataDir: filepath.Join(trimmed, "factory")})
}

func newCLIEngine(st *store.Store, rawSafety string) (*engine.Service, *runnerhost.Manager) {
	logs := store.NewLogStore(st.DataDir())
	cas := store.NewCASStore(st.DataDir())
	runners := runnerhost.NewManager(runnerhost.ManagerOptions{Store: st, Logs: logs})
	preset := model.TightenSafetyPreset(model.SafetyPreset(rawSafety))
	comp := blueprint.NewCompiler(blueprint.CompileOptions{
		GlobalSafetyPreset: preset,
		StrictImports:      preset == model.SafetyStrict,
		ImportCacheDir:     filepath.Join(st.DataDir(), "imports-cache"),
		SkillScanner:       policy.NewSkillScanner(),
	})
	svc := engine.NewService(engine.ServiceConfig{
		Store:              st,
		Logs:               logs,
		CAS:                cas,
		Runners:            runners,
		Compiler:           comp,
		GlobalSafetyPreset: preset,
		Handoff:            pluginHandoffBuilder{},
	})
	return svc, runners
}

func writeCLIJSON(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return failCLI(err)
	}
	return 0
}

func failCLI(err error) int {
	fmt.Fprintln(os.Stderr, err.Error())
	return 1
}
