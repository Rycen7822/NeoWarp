package projects

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func openLocalEnvTestService(t *testing.T) *Service {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		CREATE TABLE runtime_environments (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			label TEXT NOT NULL,
			wsl_distro TEXT NOT NULL DEFAULT '',
			ssh_config_json TEXT NOT NULL DEFAULT '',
			auto_discovered INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		INSERT INTO runtime_environments (id, kind, label, created_at, updated_at)
		VALUES (?, ?, 'Local', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
	`, EnvLocalID, EnvKindLocal); err != nil {
		t.Fatalf("init runtime_environments: %v", err)
	}
	return &Service{db: db}
}

func readDirNameSet(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	out := make(map[string]bool, len(entries))
	for _, ent := range entries {
		out[ent.Name()] = true
	}
	return out
}

func TestLocalFileOpAndEnvFileOpCaseOnlyRename(t *testing.T) {
	ctx := context.Background()
	svc := openLocalEnvTestService(t)
	root := t.TempDir()

	lowerFile := filepath.Join(root, "readme.md")
	upperFile := filepath.Join(root, "README.md")
	otherFile := filepath.Join(root, "other.md")
	if err := os.WriteFile(lowerFile, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write readme.md: %v", err)
	}
	if err := os.WriteFile(otherFile, []byte("other"), 0o644); err != nil {
		t.Fatalf("write other.md: %v", err)
	}

	res, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    EnvLocalID,
		RootPath: root,
		Op:       FileOpRename,
		Path:     lowerFile,
		NewPath:  upperFile,
	})
	if err != nil {
		t.Fatalf("EnvFileOp case-only file rename failed: %v", err)
	}
	if res.Path != upperFile {
		t.Fatalf("EnvFileOp result path = %q, want %q", res.Path, upperFile)
	}
	names := readDirNameSet(t, root)
	if !names["README.md"] || names["readme.md"] {
		t.Fatalf("on-disk names after EnvFileOp case-only rename = %v, want README.md without readme.md", names)
	}

	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    EnvLocalID,
		RootPath: root,
		Op:       FileOpRename,
		Path:     upperFile,
		NewPath:  upperFile,
	}); err != nil {
		t.Fatalf("EnvFileOp identical path rename failed: %v", err)
	}

	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    EnvLocalID,
		RootPath: root,
		Op:       FileOpRename,
		Path:     upperFile,
		NewPath:  otherFile,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("EnvFileOp collision err = %v, want ErrConflict", err)
	}

	lowerDir := filepath.Join(root, "docs")
	upperDir := filepath.Join(root, "DOCS")
	if err := os.MkdirAll(lowerDir, 0o755); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	if err := localFileOp(FileOpRename, lowerDir, upperDir, false); err != nil {
		t.Fatalf("localFileOp case-only dir rename failed: %v", err)
	}
	names = readDirNameSet(t, root)
	if !names["DOCS"] || names["docs"] {
		t.Fatalf("on-disk dir names after localFileOp rename = %v, want DOCS without docs", names)
	}
}
