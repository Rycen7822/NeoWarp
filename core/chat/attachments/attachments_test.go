package attachments

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openAttachmentTestStore(t *testing.T) (*sql.DB, *Store, *time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "att.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	jst, err := journal.NewStore(journal.StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("journal.NewStore: %v", err)
	}
	if err := jst.CreateSession(context.Background(), journal.Session{
		ID:           "s-1",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	st, err := NewStore(StoreOptions{
		RootDir: filepath.Join(t.TempDir(), "uploads"),
		DB:      db,
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return db, st, &now
}

func TestUploadConcurrencyDedupClaimAndSweepGC(t *testing.T) {
	ctx := context.Background()
	db, st, now := openAttachmentTestStore(t)

	ids := make([]string, 0, MaxConcurrentUploads)
	for i := 0; i < MaxConcurrentUploads; i++ {
		id, err := st.StartUpload("c-1", fmt.Sprintf("f-%d.txt", i), 4)
		if err != nil {
			t.Fatalf("StartUpload(%d): %v", i, err)
		}
		ids = append(ids, id)
	}
	if _, err := st.StartUpload("c-1", "overflow.txt", 4); !errors.Is(err, ErrTooManyUploads) {
		t.Fatalf("expected ErrTooManyUploads, got %v", err)
	}
	for _, id := range ids {
		if err := st.AbortUpload("c-1", id); err != nil {
			t.Fatalf("AbortUpload(%s): %v", id, err)
		}
	}

	first, err := st.UploadBytes(ctx, "c-1", `..\evil\shot.png`, []byte("png-bytes"))
	if err != nil {
		t.Fatalf("UploadBytes(1): %v", err)
	}
	if first.Deduplicated || first.Name != "shot.png" {
		t.Fatalf("unexpected first commit: %+v", first)
	}
	dup, err := st.UploadBytes(ctx, "c-1", "another.png", []byte("png-bytes"))
	if err != nil || !dup.Deduplicated || dup.UploadID != first.UploadID {
		t.Fatalf("expected content-hash dedup to reuse %s, got (%+v, %v)", first.UploadID, dup, err)
	}

	if err := st.Claim(ctx, "s-1", []string{first.UploadID}); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	unclaimed, err := st.UploadBytes(ctx, "c-1", "temp.txt", []byte("ephemeral"))
	if err != nil {
		t.Fatalf("UploadBytes(unclaimed): %v", err)
	}

	abandonedID, err := st.StartUpload("c-1", "partial.bin", 10)
	if err != nil {
		t.Fatalf("StartUpload(abandoned): %v", err)
	}
	abandonedDir := filepath.Join(st.RootDir(), abandonedID)
	st.mu.Lock()
	_ = st.inFlight[abandonedID].file.Close()
	delete(st.inFlight, abandonedID)
	st.mu.Unlock()
	twoHoursAgo := now.Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(abandonedDir, PartFileName), twoHoursAgo, twoHoursAgo)
	_ = os.Chtimes(abandonedDir, twoHoursAgo, twoHoursAgo)

	eightDaysAgo := now.Add(-8 * 24 * time.Hour)
	_ = os.Chtimes(unclaimed.Path, eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(filepath.Dir(unclaimed.Path), eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(first.Path, eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(filepath.Dir(first.Path), eightDaysAgo, eightDaysAgo)

	sweepingRes, err := st.UploadBytes(ctx, "c-1", "racing.txt", []byte("race"))
	if err != nil {
		t.Fatalf("UploadBytes(racing): %v", err)
	}
	if _, err := db.Exec(`INSERT INTO chat_attachment_sweeps (upload_id, started_at) VALUES (?, ?)`,
		sweepingRes.UploadID, journal.FormatTime(*now)); err != nil {
		t.Fatalf("seed sweep row: %v", err)
	}
	if err := st.Claim(ctx, "s-1", []string{sweepingRes.UploadID}); !errors.Is(err, ErrAttachmentExpired) {
		t.Fatalf("expected ErrAttachmentExpired when upload is being swept, got %v", err)
	}

	sweepOut, err := st.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(sweepOut.Removed) != 3 {
		t.Fatalf("expected 3 removed dirs (resumed sweep + 7d unclaimed + 1h part), got %v", sweepOut.Removed)
	}
	if _, err := os.Stat(first.Path); err != nil {
		t.Fatalf("claimed upload was erroneously swept: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(unclaimed.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unclaimed 8d dir removed, stat err=%v", err)
	}
	if _, err := os.Stat(abandonedDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected abandoned 2h part dir removed, stat err=%v", err)
	}

	aged, err := st.UploadBytes(ctx, "c-1", "aged-dedup.txt", []byte("reuse-me"))
	if err != nil {
		t.Fatalf("UploadBytes(aged): %v", err)
	}
	_ = os.Chtimes(aged.Path, eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(filepath.Dir(aged.Path), eightDaysAgo, eightDaysAgo)
	reused, err := st.UploadBytes(ctx, "c-1", "aged-dedup-2.txt", []byte("reuse-me"))
	if err != nil || !reused.Deduplicated || reused.UploadID != aged.UploadID {
		t.Fatalf("expected dedup reuse, got (%+v, %v)", reused, err)
	}
	if _, err := st.Sweep(ctx); err != nil {
		t.Fatalf("Sweep after dedup: %v", err)
	}
	if _, err := os.Stat(reused.Path); err != nil {
		t.Fatalf("deduplicated upload should survive Sweep via refreshed mtime: %v", err)
	}

	longUTF8 := SanitizeFilename(strings.Repeat("汉", 50) + ".png")
	if len(longUTF8) > 120 || !utf8.ValidString(longUTF8) {
		t.Fatalf("SanitizeFilename corrupted UTF-8 or exceeded 120 bytes: len=%d valid=%v", len(longUTF8), utf8.ValidString(longUTF8))
	}
}

func TestRestorePastesContainmentExtendedPrefixAndCap(t *testing.T) {
	base := t.TempDir()
	pasteRoot := filepath.Join(base, "pastes")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(pasteRoot, 0o755); err != nil {
		t.Fatalf("mkdir pasteRoot: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	validFile := filepath.Join(pasteRoot, "img.png")
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(validFile, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write validFile: %v", err)
	}
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}

	if !isInsidePasteFolderForOS(`\\?\D:\pastes`, `\\?\d:\pastes\sub\a.png`, true) {
		t.Fatal("expected extended-length prefix normalization to accept inside path")
	}
	if isInsidePasteFolderForOS(`\\?\UNC\srv\share\pastes`, `\\?\UNC\srv\share\other\a.png`, true) {
		t.Fatal("expected UNC prefix outside folder to be rejected")
	}

	candidates := []string{
		validFile,
		outsideFile,
		filepath.Join(pasteRoot, "..", "outside", "secret.txt"),
		"relative.png",
	}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, `\\?\`+validFile)
	}
	restored := RestorePastes(pasteRoot, candidates)
	if !restored[0].Kept || !restored[0].Exists {
		t.Fatalf("expected validFile kept, got %+v", restored[0])
	}
	if restored[1].Kept || restored[2].Kept || restored[3].Kept {
		t.Fatalf("expected outside/traversal/relative paths refused, got %+v", restored[1:4])
	}
	if runtime.GOOS == "windows" && (!restored[4].Kept || !restored[4].Exists) {
		t.Fatalf("expected \\\\?\\ prefixed valid path kept on Windows, got %+v", restored[4])
	}

	escapeLink := filepath.Join(pasteRoot, "link.txt")
	if err := os.Symlink(outsideFile, escapeLink); err == nil {
		res := RestorePastes(pasteRoot, []string{escapeLink})
		if res[0].Kept {
			t.Fatalf("expected symlink escape refused, got %+v", res[0])
		}
	}

	many := make([]string, MaxRestoredPastes+25)
	for i := range many {
		many[i] = validFile
	}
	capped := RestorePastes(pasteRoot, many)
	if len(capped) != MaxRestoredPastes {
		t.Fatalf("restored length = %d, want cap %d", len(capped), MaxRestoredPastes)
	}
}

func TestUploadIDTraversalContainment(t *testing.T) {
	ctx := context.Background()
	db, st, _ := openAttachmentTestStore(t)

	outsideDir := filepath.Join(filepath.Dir(st.RootDir()), "outside-victim")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	victimFile := filepath.Join(outsideDir, "keep.txt")
	if err := os.WriteFile(victimFile, []byte("intact"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}

	traversalIDs := []string{
		"",
		".",
		"..",
		"../outside-victim",
		`..\outside-victim`,
		"sub/dir",
		`sub\dir`,
		"C:evil",
	}
	for _, id := range traversalIDs {
		if err := st.Claim(ctx, "s-1", []string{id}); !errors.Is(err, ErrAttachmentExpired) {
			t.Fatalf("Claim(%q) err = %v, want ErrAttachmentExpired", id, err)
		}
	}

	if _, err := db.Exec(`INSERT INTO chat_attachment_sweeps (upload_id, started_at) VALUES (?, ?)`,
		"../outside-victim", journal.FormatTime(time.Now().UTC())); err != nil {
		t.Fatalf("seed poisoned sweep row: %v", err)
	}
	if _, err := st.Sweep(ctx); err != nil {
		t.Fatalf("Sweep with poisoned sweep row: %v", err)
	}
	got, err := os.ReadFile(victimFile)
	if err != nil || string(got) != "intact" {
		t.Fatalf("outside victim was damaged by Sweep! got=%q err=%v", string(got), err)
	}
}

func TestCommitAbortMutualExclusionAndDedupSweepSerialization(t *testing.T) {
	ctx := context.Background()
	_, st, now := openAttachmentTestStore(t)

	renameEntered := make(chan struct{})
	releaseRename := make(chan struct{})
	origRename := st.renameFn
	st.renameFn = func(oldPath, newPath string) error {
		close(renameEntered)
		<-releaseRename
		return origRename(oldPath, newPath)
	}

	id, err := st.StartUpload("c-1", "concurrent.bin", 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendChunk("c-1", id, 0, []byte("hello")); err != nil {
		t.Fatal(err)
	}

	type commitOut struct {
		res CommitResult
		err error
	}
	commitCh := make(chan commitOut, 1)
	go func() {
		res, err := st.CommitUpload(ctx, "c-1", id)
		commitCh <- commitOut{res: res, err: err}
	}()

	<-renameEntered
	if err := st.AbortUpload("c-1", id); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("AbortUpload during CommitUpload err = %v, want ErrUploadNotFound", err)
	}
	close(releaseRename)

	out := <-commitCh
	if out.err != nil {
		t.Fatalf("CommitUpload failed after rejected AbortUpload: %v", out.err)
	}
	if _, err := os.Stat(out.res.Path); err != nil {
		t.Fatalf("committed file missing on disk: %v", err)
	}

	st.renameFn = origRename
	for iter := 0; iter < 10; iter++ {
		payload := []byte(fmt.Sprintf("aged-payload-%d", iter))
		first, err := st.UploadBytes(ctx, "c-1", "aged.bin", payload)
		if err != nil {
			t.Fatalf("seed upload %d: %v", iter, err)
		}
		eightDaysAgo := now.Add(-8 * 24 * time.Hour)
		_ = os.Chtimes(first.Path, eightDaysAgo, eightDaysAgo)
		_ = os.Chtimes(filepath.Dir(first.Path), eightDaysAgo, eightDaysAgo)

		var wg sync.WaitGroup
		var upRes CommitResult
		var upErr, sweepErr, claimErr error
		wg.Add(3)
		go func() {
			defer wg.Done()
			upRes, upErr = st.UploadBytes(ctx, "c-2", "dup.bin", payload)
		}()
		go func() {
			defer wg.Done()
			_, sweepErr = st.Sweep(ctx)
		}()
		go func() {
			defer wg.Done()
			claimErr = st.Claim(ctx, "s-1", []string{first.UploadID})
		}()
		wg.Wait()
		if sweepErr != nil {
			t.Fatalf("iter %d Sweep err: %v", iter, sweepErr)
		}
		if upErr != nil {
			t.Fatalf("iter %d UploadBytes err: %v", iter, upErr)
		}
		if _, err := os.Stat(upRes.Path); err != nil {
			t.Fatalf("iter %d committed/dedup upload missing after concurrent Sweep: res=%+v err=%v", iter, upRes, err)
		}
		if claimErr != nil && !errors.Is(claimErr, ErrAttachmentExpired) {
			t.Fatalf("iter %d Claim unexpected err: %v", iter, claimErr)
		}
		if claimErr == nil {
			if _, err := os.Stat(first.Path); err != nil {
				t.Fatalf("iter %d claimed upload missing after concurrent Sweep: %v", iter, err)
			}
		}
	}
}
