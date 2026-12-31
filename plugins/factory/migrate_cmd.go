package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/migrate/postgres"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

func runMigrateToPostgres(args []string) int {
	fs := flag.NewFlagSet("migrate-to-postgres", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dataDir := fs.String("data-dir", "", "NeoWarp data directory containing factory/control.db")
	sourceDB := fs.String("source-db", "", "optional direct path to control.db")
	outPath := fs.String("out", "", "destination PostgreSQL 17 SQL file path")
	manifestPath := fs.String("manifest", "", "optional JSON manifest output path (defaults to <out>.manifest.json)")
	format := fs.String("format", string(postgres.FormatCopy), "export format (copy|insert)")
	tempDir := fs.String("temp-dir", "", "optional local temporary directory for VACUUM INTO snapshot")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	out := strings.TrimSpace(*outPath)
	if out == "" {
		return failCLI(fmt.Errorf("--out is required"))
	}
	srcPath, err := resolveMigrateSourceDB(*dataDir, *sourceDB)
	if err != nil {
		return failCLI(err)
	}
	if _, err := os.Stat(srcPath); err != nil {
		return failCLI(fmt.Errorf("source control.db not found at %q: %w", srcPath, err))
	}

	fmtNorm := postgres.ExportFormat(strings.ToLower(strings.TrimSpace(*format)))
	manifest, err := postgres.Export(context.Background(), postgres.ExportOptions{
		SourceDBPath: srcPath,
		OutputPath:   out,
		ManifestPath: strings.TrimSpace(*manifestPath),
		Format:       fmtNorm,
		TempDir:      strings.TrimSpace(*tempDir),
	})
	if err != nil {
		return failCLI(err)
	}
	return writeCLIJSON(manifest)
}

func resolveMigrateSourceDB(rawDataDir, rawSourceDB string) (string, error) {
	if s := strings.TrimSpace(rawSourceDB); s != "" {
		if store.IsNetworkPathSyntax(s) {
			return "", fmt.Errorf("%w: remote source-db %q rejected", store.ErrNetworkFilesystem, s)
		}
		return s, nil
	}
	dir := strings.TrimSpace(rawDataDir)
	if dir == "" {
		return "", fmt.Errorf("--data-dir or --source-db is required")
	}
	if store.IsNetworkPathSyntax(dir) {
		return "", fmt.Errorf("%w: remote data-dir %q rejected", store.ErrNetworkFilesystem, dir)
	}
	nested := filepath.Join(dir, "factory", "control.db")
	if _, err := os.Stat(nested); err == nil {
		return nested, nil
	}
	direct := filepath.Join(dir, "control.db")
	if _, err := os.Stat(direct); err == nil {
		return direct, nil
	}
	return nested, nil
}
