package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/store"
)

func TestRestoreRejectsLockedLiveDatabaseAndSucceedsAfterClose(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.db")
	backupPath := filepath.Join(dir, "backup.db")

	st, err := store.Open(ctx, store.OpenOptions{
		Path:             livePath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open live: %v", err)
	}
	seedGoalAndTasks(t, st, "g-before", "t-before")

	bk, err := st.Backup(ctx, backupPath)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	seedGoalAndTasks(t, st, "g-after", "t-after")

	wdb, err := st.WriterDB()
	if err != nil {
		t.Fatalf("WriterDB: %v", err)
	}
	tx, err := wdb.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE goals SET title = 'locked-update' WHERE goal_id = 'g-after'`,
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("tx UPDATE: %v", err)
	}

	if _, err := store.Restore(ctx, backupPath, livePath); !errors.Is(err, store.ErrRestoreTargetBusy) {
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("Restore while writer tx active: err = %v, want ErrRestoreTargetBusy", err)
	}

	if _, err := os.Stat(livePath + ".restore.tmp"); !errors.Is(err, os.ErrNotExist) {
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("expected no staged temp file left after busy reject, stat err = %v", err)
	}
	if _, err := os.Stat(livePath + ".pre-restore.bak"); !errors.Is(err, os.ErrNotExist) {
		_ = tx.Rollback()
		_ = st.Close()
		t.Fatalf("expected no pre-restore stash left after busy reject, stat err = %v", err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close live store: %v", err)
	}

	res, err := store.Restore(ctx, backupPath, livePath)
	if err != nil {
		t.Fatalf("Restore after close: %v", err)
	}
	if res.SHA256 != bk.SHA256 {
		t.Fatalf("Restore SHA256 = %q, want %q", res.SHA256, bk.SHA256)
	}

	restored, err := store.Open(ctx, store.OpenOptions{
		Path:             livePath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open restored: %v", err)
	}
	defer func() { _ = restored.Close() }()

	if _, err := restored.GetGoal(ctx, "g-before"); err != nil {
		t.Fatalf("expected g-before in restored DB: %v", err)
	}
	if _, err := restored.GetGoal(ctx, "g-after"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected g-after absent in restored DB, got err=%v", err)
	}
}

func TestRestoreRejectsExternalExclusiveLock(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "ext_live.db")
	backupPath := filepath.Join(dir, "ext_backup.db")

	st, err := store.Open(ctx, store.OpenOptions{
		Path:             livePath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	seedGoalAndTasks(t, st, "g-orig", "t-orig")
	if _, err := st.Backup(ctx, backupPath); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	holder, err := sql.Open("sqlite", livePath)
	if err != nil {
		t.Fatalf("sql.Open holder: %v", err)
	}
	holder.SetMaxOpenConns(1)
	defer func() { _ = holder.Close() }()

	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatalf("holder Conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE;"); err != nil {
		_ = conn.Close()
		t.Fatalf("holder BEGIN EXCLUSIVE: %v", err)
	}

	if _, err := store.Restore(ctx, backupPath, livePath); !errors.Is(err, store.ErrRestoreTargetBusy) {
		_, _ = conn.ExecContext(ctx, "ROLLBACK;")
		_ = conn.Close()
		t.Fatalf("Restore while external BEGIN EXCLUSIVE active: err = %v, want ErrRestoreTargetBusy", err)
	}

	_, _ = conn.ExecContext(ctx, "ROLLBACK;")
	if err := conn.Close(); err != nil {
		t.Fatalf("holder conn Close: %v", err)
	}
	if err := holder.Close(); err != nil {
		t.Fatalf("holder Close: %v", err)
	}

	if _, err := store.Restore(ctx, backupPath, livePath); err != nil {
		t.Fatalf("Restore after releasing exclusive lock: %v", err)
	}
}

func TestRestoreSucceedsWithStaleSidecarsCorruptAndFreshTargets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.db")
	backupPath := filepath.Join(dir, "backup.db")

	st, err := store.Open(ctx, store.OpenOptions{
		Path:             srcPath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open src: %v", err)
	}
	seedGoalAndTasks(t, st, "g-ok", "t-ok")
	bk, err := st.Backup(ctx, backupPath)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close src: %v", err)
	}

	t.Run("closed wal db with real uncheckpointed wal and shm", func(t *testing.T) {
		liveWAL := filepath.Join(dir, "live_wal.db")
		walStore, err := store.Open(ctx, store.OpenOptions{
			Path:             liveWAL,
			DisableDiskGuard: true,
		})
		if err != nil {
			t.Fatalf("Open liveWAL: %v", err)
		}
		seedGoalAndTasks(t, walStore, "g-wal", "t-wal")

		target := filepath.Join(dir, "crashed_wal.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			data, readErr := os.ReadFile(liveWAL + suffix)
			if readErr != nil {
				if suffix != "" && errors.Is(readErr, os.ErrNotExist) {
					continue
				}
				_ = walStore.Close()
				t.Fatalf("read liveWAL%s: %v", suffix, readErr)
			}
			if err := os.WriteFile(target+suffix, data, 0o600); err != nil {
				_ = walStore.Close()
				t.Fatalf("write crashed target%s: %v", suffix, err)
			}
		}
		if err := walStore.Close(); err != nil {
			t.Fatalf("Close liveWAL: %v", err)
		}
		if _, err := os.Stat(target + "-wal"); err != nil {
			t.Fatalf("expected real -wal snapshot to exist before restore: %v", err)
		}

		res, err := store.Restore(ctx, backupPath, target)
		if err != nil {
			t.Fatalf("Restore over real uncheckpointed WAL snapshot: %v", err)
		}
		if res.SHA256 != bk.SHA256 {
			t.Fatalf("SHA256 = %q, want %q", res.SHA256, bk.SHA256)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(target + suffix); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected stale %s removed, stat err = %v", suffix, err)
			}
		}
	})

	t.Run("corrupt existing target", func(t *testing.T) {
		target := filepath.Join(dir, "corrupt_target.db")
		if err := os.WriteFile(target, []byte("corrupt non-sqlite data"), 0o600); err != nil {
			t.Fatalf("write corrupt target: %v", err)
		}
		res, err := store.Restore(ctx, backupPath, target)
		if err != nil {
			t.Fatalf("Restore over corrupt target: %v", err)
		}
		if res.SHA256 != bk.SHA256 {
			t.Fatalf("SHA256 = %q, want %q", res.SHA256, bk.SHA256)
		}
	})

	t.Run("fresh nonexistent target", func(t *testing.T) {
		target := filepath.Join(dir, "nested", "fresh.db")
		res, err := store.Restore(ctx, backupPath, target)
		if err != nil {
			t.Fatalf("Restore to fresh target: %v", err)
		}
		if res.SHA256 != bk.SHA256 {
			t.Fatalf("SHA256 = %q, want %q", res.SHA256, bk.SHA256)
		}
	})
}
