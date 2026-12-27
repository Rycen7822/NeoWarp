package sxs

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func createTestVersionFixture(
	t *testing.T,
	appRoot, version string,
	exeContent, vtContent, conptyContent []byte,
	writeSums bool,
) CurrentPointer {
	t.Helper()
	verDir := filepath.Join(appRoot, VersionsDirName, version)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", verDir, err)
	}
	exePath := filepath.Join(verDir, DefaultTargetExe)
	if err := os.WriteFile(exePath, exeContent, 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	vtPath := filepath.Join(verDir, DefaultGhosttyVTDLL)
	if err := os.WriteFile(vtPath, vtContent, 0o644); err != nil {
		t.Fatalf("write ghostty-vt.dll: %v", err)
	}

	exeHash, err := FileSHA256(exePath)
	if err != nil {
		t.Fatalf("hash exe: %v", err)
	}
	vtHash, err := FileSHA256(vtPath)
	if err != nil {
		t.Fatalf("hash vt: %v", err)
	}

	ptr := CurrentPointer{
		SchemaVersion:   PointerSchemaVersion,
		Version:         version,
		TargetExe:       DefaultTargetExe,
		TargetExeSHA256: exeHash,
		GhosttyVTDLL:    DefaultGhosttyVTDLL,
		GhosttyVTSHA256: vtHash,
		UpdatedAt:       "2026-12-24T00:00:00Z",
	}

	sumLines := []string{
		exeHash + "  " + DefaultTargetExe,
		vtHash + "  " + DefaultGhosttyVTDLL,
	}

	if conptyContent != nil {
		conptyPath := filepath.Join(verDir, DefaultConPTYDLL)
		if err := os.WriteFile(conptyPath, conptyContent, 0o644); err != nil {
			t.Fatalf("write conpty.dll: %v", err)
		}
		conptyHash, err := FileSHA256(conptyPath)
		if err != nil {
			t.Fatalf("hash conpty: %v", err)
		}
		ptr.ConPTYDLL = DefaultConPTYDLL
		ptr.ConPTYDLLSHA256 = conptyHash
		sumLines = append(sumLines, conptyHash+"  "+DefaultConPTYDLL)
	}

	if writeSums {
		sumsPath := filepath.Join(verDir, ChecksumsFileName)
		if err := os.WriteFile(sumsPath, []byte(strings.Join(sumLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write SHA256SUMS.txt: %v", err)
		}
	}
	return ptr
}

func TestSXSImportsStdlibOnly(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read platform/sxs dir: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		checked++
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, ".") {
				t.Errorf("%s imports non-stdlib package %q", entry.Name(), path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestValidateVersionAndFilename(t *testing.T) {
	validVersions := []string{
		"1.0.0",
		"1.0.0-alpha.1",
		"1.0.0-alpha.1+20261224170500",
		"v2_rc-1+build.42",
	}
	for _, v := range validVersions {
		if err := ValidateVersion(v); err != nil {
			t.Errorf("ValidateVersion(%q) unexpected error: %v", v, err)
		}
	}

	invalidVersions := []string{
		"",
		strings.Repeat("a", 65),
		"latest",
		"@latest",
		"LATEST",
		".",
		"..",
		"../evil",
		`..\evil`,
		"1.0..2",
		"1.0.0/",
		`1.0.0\bin`,
		"1.0:0",
		"1.0\x00",
		"-1.0.0",
		".1.0.0",
		"1.0.0.",
		"1.0.0 beta",
		"CON",
		"NUL.1",
		"COM1",
		"LPT9",
	}
	for _, v := range invalidVersions {
		if err := ValidateVersion(v); err == nil {
			t.Errorf("ValidateVersion(%q) succeeded, want error", v)
		}
	}

	if err := ValidateSafeFilename("neowarp.exe"); err != nil {
		t.Errorf("ValidateSafeFilename(neowarp.exe): %v", err)
	}
	for _, bad := range []string{"", ".", "..", `..\a.exe`, "sub/a.exe", ".hidden", "a.exe.", "a.exe ", "a*b.exe", "AUX.dll"} {
		if err := ValidateSafeFilename(bad); err == nil {
			t.Errorf("ValidateSafeFilename(%q) succeeded, want error", bad)
		}
	}
}

func TestReadWritePointerAndResolveVerify(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createTestVersionFixture(
		t, appRoot, "1.0.0-alpha.1+20261224170000",
		[]byte("exe-bytes"), []byte("vt-bytes"), []byte("conpty-bytes"), true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("WriteCurrentPointerAtomic: %v", err)
	}

	got, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer: %v", err)
	}
	if got.Version != ptr.Version || got.TargetExeSHA256 != ptr.TargetExeSHA256 {
		t.Fatalf("pointer mismatch: got %+v want %+v", got, ptr)
	}

	resolved, err := ResolveAndVerify(appRoot, got)
	if err != nil {
		t.Fatalf("ResolveAndVerify: %v", err)
	}
	if resolved.Version != ptr.Version || resolved.ConPTYPath == "" {
		t.Fatalf("unexpected resolved target: %+v", resolved)
	}

	if err := os.WriteFile(resolved.GhosttyVTPath, []byte("tampered-vt"), 0o644); err != nil {
		t.Fatalf("tamper vt: %v", err)
	}
	if _, err := ResolveAndVerify(appRoot, got); err == nil || !strings.Contains(err.Error(), "ghostty-vt integrity check failed") {
		t.Fatalf("expected ghostty-vt tamper error, got %v", err)
	}

	badJSON := filepath.Join(appRoot, PointerFileName)
	if err := os.WriteFile(badJSON, []byte(`{"schema_version":99}`), 0o644); err != nil {
		t.Fatalf("write bad schema: %v", err)
	}
	if _, err := ReadCurrentPointer(appRoot); err == nil {
		t.Fatal("expected unsupported schema_version error")
	}
}

func TestResolveFastOrVerifyAndTamperFallback(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createTestVersionFixture(
		t, appRoot, "1.2.0",
		[]byte("exe-fast"), []byte("vt-fast"), []byte("conpty-fast"), true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("WriteCurrentPointerAtomic: %v", err)
	}

	if _, ok := TryResolveFast(appRoot, ptr); ok {
		t.Fatal("expected TryResolveFast miss before stamp exists")
	}

	first, err := ResolveFastOrVerify(appRoot, ptr)
	if err != nil {
		t.Fatalf("ResolveFastOrVerify first: %v", err)
	}
	if _, err := os.Stat(filepath.Join(first.VersionDir, VerifiedStampName)); err != nil {
		t.Fatalf("missing stamp file: %v", err)
	}

	second, ok := TryResolveFast(appRoot, ptr)
	if !ok || second.TargetExe != first.TargetExe || second.ConPTYPath != first.ConPTYPath {
		t.Fatalf("expected TryResolveFast hit, got ok=%v res=%+v", ok, second)
	}

	if err := os.WriteFile(first.TargetExe, []byte("exe-tampered-different-len"), 0o644); err != nil {
		t.Fatalf("tamper exe: %v", err)
	}
	if _, ok := TryResolveFast(appRoot, ptr); ok {
		t.Fatal("expected TryResolveFast miss after exe modification")
	}
	if _, err := ResolveFastOrVerify(appRoot, ptr); err == nil || !strings.Contains(err.Error(), "target executable integrity check failed") {
		t.Fatalf("expected tamper rejection, got %v", err)
	}
}

func TestSwitchVersionAndRollback(t *testing.T) {
	appRoot := t.TempDir()
	v1 := createTestVersionFixture(t, appRoot, "1.0.0", []byte("e1"), []byte("v1"), []byte("c1"), true)
	_ = createTestVersionFixture(t, appRoot, "1.0.1", []byte("e2"), []byte("v2"), []byte("c2"), true)
	_ = createTestVersionFixture(t, appRoot, "1.0.2", []byte("e3"), []byte("v3"), nil, true)

	if err := WriteCurrentPointerAtomic(appRoot, v1); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if _, err := RollbackVersion(appRoot, nil); err == nil {
		t.Fatal("expected rollback error when previous_version is empty")
	}

	fixedNow := func() time.Time { return time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC) }
	ptr2, err := SwitchVersion(appRoot, "1.0.1", SwitchOptions{Now: fixedNow})
	if err != nil {
		t.Fatalf("SwitchVersion 1.0.1: %v", err)
	}
	if ptr2.Version != "1.0.1" || ptr2.PreviousVersion != "1.0.0" || ptr2.UpdatedAt != "2026-12-24T17:00:00Z" {
		t.Fatalf("unexpected ptr2: %+v", ptr2)
	}

	ptr2Again, err := SwitchVersion(appRoot, "1.0.1", SwitchOptions{Now: fixedNow})
	if err != nil {
		t.Fatalf("SwitchVersion same version: %v", err)
	}
	if ptr2Again.PreviousVersion != "1.0.0" {
		t.Fatalf("same-version switch lost previous_version: %+v", ptr2Again)
	}

	if err := os.WriteFile(filepath.Join(appRoot, VersionsDirName, "1.0.2", DefaultTargetExe), []byte("corrupt"), 0o755); err != nil {
		t.Fatalf("corrupt 1.0.2: %v", err)
	}
	if _, err := SwitchVersion(appRoot, "1.0.2", SwitchOptions{Now: fixedNow}); err == nil {
		t.Fatal("expected SHA256SUMS.txt rejection for corrupt 1.0.2")
	}

	cur, err := ReadCurrentPointer(appRoot)
	if err != nil || cur.Version != "1.0.1" {
		t.Fatalf("current.json changed after failed switch: cur=%+v err=%v", cur, err)
	}

	rolled, err := RollbackVersion(appRoot, fixedNow)
	if err != nil {
		t.Fatalf("RollbackVersion: %v", err)
	}
	if rolled.Version != "1.0.0" || rolled.PreviousVersion != "1.0.1" {
		t.Fatalf("unexpected rollback result: %+v", rolled)
	}

	raw, err := os.ReadFile(filepath.Join(appRoot, PointerFileName))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	var decoded CurrentPointer
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Version != "1.0.0" {
		t.Fatalf("persisted current.json mismatch: decoded=%+v err=%v", decoded, err)
	}
}

func TestParseSHA256SumsAndSubpathStrict(t *testing.T) {
	dir := t.TempDir()
	sampleFile := filepath.Join(dir, "sample.bin")
	if err := os.WriteFile(sampleFile, []byte("neowarp-sxs"), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	digest, err := FileSHA256(sampleFile)
	if err != nil {
		t.Fatalf("FileSHA256: %v", err)
	}
	if err := VerifySHA256File(sampleFile, strings.ToUpper(digest)); err != nil {
		t.Fatalf("VerifySHA256File uppercase: %v", err)
	}

	sumsPath := filepath.Join(dir, ChecksumsFileName)
	content := "# comment\n\n" + strings.ToUpper(digest) + "  *./sample.bin\n"
	if err := os.WriteFile(sumsPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write sums: %v", err)
	}
	sums, err := ParseSHA256Sums(sumsPath)
	if err != nil {
		t.Fatalf("ParseSHA256Sums: %v", err)
	}
	if sums["sample.bin"] != digest {
		t.Fatalf("sums[sample.bin] = %q, want %q", sums["sample.bin"], digest)
	}

	badSums := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(badSums, []byte("not-a-valid-line\n"), 0o644); err != nil {
		t.Fatalf("write bad sums: %v", err)
	}
	if _, err := ParseSHA256Sums(badSums); err == nil {
		t.Fatal("expected ParseSHA256Sums error on malformed line")
	}

	verDir := filepath.Join(dir, "versions", "1.0.0")
	if IsSubpathStrict(verDir, filepath.Join(dir, "versions", "1.0.0-evil", "neowarp.exe")) {
		t.Error("IsSubpathStrict must reject sibling prefix")
	}
	if IsSubpathStrict(verDir, verDir) {
		t.Error("IsSubpathStrict must reject identical dir")
	}
	if !IsSubpathStrict(verDir, filepath.Join(verDir, "neowarp.exe")) {
		t.Error("IsSubpathStrict rejected valid child")
	}
}

func TestPointerProtocolVersionsBackwardsCompatAndValidation(t *testing.T) {
	appRoot := t.TempDir()
	basePtr := createTestVersionFixture(t, appRoot, "1.0.0", []byte("e1"), []byte("v1"), []byte("c1"), true)
	if err := WriteCurrentPointerAtomic(appRoot, basePtr); err != nil {
		t.Fatalf("WriteCurrentPointerAtomic: %v", err)
	}
	rawDefault, err := os.ReadFile(filepath.Join(appRoot, PointerFileName))
	if err != nil {
		t.Fatalf("read current.json: %v", err)
	}
	if strings.Contains(string(rawDefault), "pty_protocol_version") ||
		strings.Contains(string(rawDefault), "agent_protocol_version") {
		t.Fatalf("zero protocol versions must be omitted for backwards compat, got %s", string(rawDefault))
	}
	gotLegacy, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer legacy: %v", err)
	}
	if gotLegacy.PTYProtocolVersion != 0 || gotLegacy.AgentProtocolVersion != 0 {
		t.Fatalf("legacy protocol versions = (%d, %d), want (0, 0)",
			gotLegacy.PTYProtocolVersion, gotLegacy.AgentProtocolVersion)
	}

	_ = createTestVersionFixture(t, appRoot, "1.1.0", []byte("e2"), []byte("v2"), []byte("c2"), true)
	switched, err := SwitchVersion(appRoot, "1.1.0", SwitchOptions{
		PTYProtocolVersion:   2,
		AgentProtocolVersion: 3,
	})
	if err != nil {
		t.Fatalf("SwitchVersion with protocol versions: %v", err)
	}
	if switched.PTYProtocolVersion != 2 || switched.AgentProtocolVersion != 3 {
		t.Fatalf("switched protocol versions = (%d, %d), want (2, 3)",
			switched.PTYProtocolVersion, switched.AgentProtocolVersion)
	}
	reloaded, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer reloaded: %v", err)
	}
	if reloaded.PTYProtocolVersion != 2 || reloaded.AgentProtocolVersion != 3 {
		t.Fatalf("reloaded protocol versions = (%d, %d), want (2, 3)",
			reloaded.PTYProtocolVersion, reloaded.AgentProtocolVersion)
	}
	resolved, err := ResolveAndVerify(appRoot, reloaded)
	if err != nil {
		t.Fatalf("ResolveAndVerify: %v", err)
	}
	if resolved.Pointer.PTYProtocolVersion != 2 || resolved.Pointer.AgentProtocolVersion != 3 {
		t.Fatalf("resolved pointer protocol versions = (%d, %d), want (2, 3)",
			resolved.Pointer.PTYProtocolVersion, resolved.Pointer.AgentProtocolVersion)
	}

	badPTY := reloaded
	badPTY.PTYProtocolVersion = -1
	if err := badPTY.Validate(); err == nil {
		t.Fatal("expected negative PTYProtocolVersion validation error")
	}
	badAgent := reloaded
	badAgent.AgentProtocolVersion = -2
	if err := badAgent.Validate(); err == nil {
		t.Fatal("expected negative AgentProtocolVersion validation error")
	}
	if _, err := SwitchVersion(appRoot, "1.1.0", SwitchOptions{PTYProtocolVersion: -1}); err == nil {
		t.Fatal("expected SwitchVersion to reject negative PTYProtocolVersion")
	}
}

func TestPokeUpdateSignalAndWatchUpdateDir(t *testing.T) {
	if got := UpdatePokePath("   "); got != "" {
		t.Fatalf("UpdatePokePath(blank) = %q, want empty", got)
	}
	PokeUpdateSignal("")
	PokeUpdateSignal(filepath.Join(t.TempDir(), "does-not-exist", "nested"))

	appRoot := t.TempDir()
	pokePath := UpdatePokePath(appRoot)
	if filepath.Base(pokePath) != UpdatePokeFileName {
		t.Fatalf("UpdatePokePath basename = %q, want %q", filepath.Base(pokePath), UpdatePokeFileName)
	}

	PokeUpdateSignal(appRoot)
	first, err := os.ReadFile(pokePath)
	if err != nil || len(strings.TrimSpace(string(first))) == 0 {
		t.Fatalf("first poke read failed: body=%q err=%v", string(first), err)
	}
	PokeUpdateSignal(appRoot)
	second, err := os.ReadFile(pokePath)
	if err != nil || string(second) == string(first) {
		t.Fatalf("expected distinct nonce on second poke: first=%q second=%q err=%v",
			string(first), string(second), err)
	}
	entries, err := os.ReadDir(appRoot)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "current.poke.tmp-") {
			t.Fatalf("stray poke temp file left behind: %s", e.Name())
		}
	}

	_ = createTestVersionFixture(t, appRoot, "2.0.0", []byte("e20"), []byte("v20"), nil, true)
	if _, err := SwitchVersion(appRoot, "2.0.0", SwitchOptions{}); err != nil {
		t.Fatalf("SwitchVersion: %v", err)
	}
	third, err := os.ReadFile(pokePath)
	if err != nil || string(third) == string(second) {
		t.Fatalf("SwitchVersion must update current.poke: before=%q after=%q err=%v",
			string(second), string(third), err)
	}

	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	watchCh, err := WatchUpdateDir(ctx, appRoot)
	if err != nil || watchCh == nil {
		cancel()
		t.Fatalf("WatchUpdateDir: ch=%v err=%v", watchCh, err)
	}

	start := time.Now()
	PokeUpdateSignal(appRoot)
	select {
	case _, ok := <-watchCh:
		if !ok {
			t.Fatal("watchCh closed unexpectedly")
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("WatchUpdateDir took %v after PokeUpdateSignal, want <= 50ms", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for WatchUpdateDir notification")
	}

	cancel()
	drainDeadline := time.After(500 * time.Millisecond)
	for {
		select {
		case _, ok := <-watchCh:
			if !ok {
				return
			}
		case <-drainDeadline:
			t.Fatal("watchCh did not close after context cancellation")
		}
	}
}
