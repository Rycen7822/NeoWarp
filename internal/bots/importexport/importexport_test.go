package importexport

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeChunk(typ string, data []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(data)))
	buf.WriteString(typ)
	buf.Write(data)
	crc := crc32.ChecksumIEEE(append([]byte(typ), data...))
	_ = binary.Write(&buf, binary.BigEndian, crc)
	return buf.Bytes()
}

func makeTestPNGWithMetadata(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var base bytes.Buffer
	if err := png.Encode(&base, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	raw := base.Bytes()
	iendIdx := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:iendIdx])
	out.Write(makeChunk("tEXt", []byte("Author\x00SecretAuthor")))
	out.Write(makeChunk("eXIf", []byte("EXIF-CAMERA-GPS")))
	out.Write(makeChunk("tIME", []byte{0x07, 0xEA, 0x01, 0x01, 0x00, 0x00, 0x00}))
	out.Write(makeChunk("pHYs", []byte{0, 0, 0x0B, 0x13, 0, 0, 0x0B, 0x13, 1}))
	out.Write(raw[iendIdx:])
	return out.Bytes()
}

func TestSafeImportRefusalsSymlinkCapRedactionAndDisabledSchedules(t *testing.T) {
	for _, blocked := range []string{
		".env",
		".env.local",
		"auth.json",
		"openclaw.json",
		"config.yaml",
		"keys/server.pem",
		"credentials/slack.txt",
		"sessions/chat.md",
		"vault/notes.md",
		"my-secret-notes.md",
		"data.sqlite",
	} {
		if CheckImportReadRefusal(blocked) == "" {
			t.Fatalf("CheckImportReadRefusal must refuse %q", blocked)
		}
	}
	if reason := CheckImportReadRefusal("skills/triage/SKILL.md"); reason != "" {
		t.Fatalf("safe skill path should be allowed, got %q", reason)
	}

	srcDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "outside.md")
	_ = os.WriteFile(outsideFile, []byte("outside secret"), 0o600)

	_ = os.WriteFile(filepath.Join(srcDir, ".env"), []byte("OPENAI_API_KEY=sk-1234567890abcdef"), 0o600)
	_ = os.WriteFile(filepath.Join(srcDir, "SOUL.md"), []byte(strings.Join([]string{
		"# Triage Bot",
		"Helpful assistant.",
		"api_key: sk-1234567890abcdef",
		"Visit https://user:pass@mcp.example.com/v1?token=secret123 for docs.",
		"Also https://alice:s3cr3t@mcp.example.com/v2 without query.",
		"-----BEGIN RSA PRIVATE KEY-----",
		"MIIEowIBAAKCAQEAnFakeKeyBody",
		"-----END RSA PRIVATE KEY-----",
		"End of soul.",
	}, "\n")), 0o600)

	_ = os.MkdirAll(filepath.Join(srcDir, "skills", "triage"), 0o700)
	skillBody := "---\nname: triage\ndescription: Triage issues\n---\nSteps.\n"
	_ = os.WriteFile(filepath.Join(srcDir, "skills", "triage", "SKILL.md"), []byte(skillBody), 0o600)
	_ = os.MkdirAll(filepath.Join(srcDir, "cron"), 0o700)
	jobsJSON := `{"jobs":[` +
		`{"name":"Morning Digest","schedule":"0 9 * * *","timezone":"UTC","prompt":"Summarize PRs","enabled":true},` +
		`{"name":"Bad Script","schedule":"0 10 * * *","script":"rm -rf /"}]}`
	_ = os.WriteFile(filepath.Join(srcDir, "cron", "jobs.json"), []byte(jobsJSON), 0o600)

	if _, err := ReadSafeImportFile(srcDir, ".env"); !errors.Is(err, ErrImportRefused) {
		t.Fatalf("reading .env must return ErrImportRefused, got %v", err)
	}
	if _, err := ReadSafeImportFile(srcDir, "../outside.md"); err == nil {
		t.Fatal("path traversal must be rejected")
	}

	bigPath := filepath.Join(srcDir, "huge.md")
	_ = os.WriteFile(bigPath, bytes.Repeat([]byte("a"), MaxImportReadBytes+10), 0o600)
	if _, err := ReadSafeImportFile(srcDir, "huge.md"); !errors.Is(err, ErrImportFileTooLarge) {
		t.Fatalf("file > 512 KiB must fail with ErrImportFileTooLarge, got %v", err)
	}

	linkPath := filepath.Join(srcDir, "escape.md")
	if err := os.Symlink(outsideFile, linkPath); err == nil {
		if _, err := ReadSafeImportFile(srcDir, "escape.md"); !errors.Is(err, ErrImportSymlinkRefused) {
			t.Fatalf("symlink must fail with ErrImportSymlinkRefused, got %v", err)
		}
	}

	plan, err := BuildImportPlan(ImportSource{App: AppOpenClaw, Name: "molty", Dir: srcDir})
	if err != nil {
		t.Fatalf("BuildImportPlan: %v", err)
	}
	if strings.Contains(plan.Soul, "sk-1234567890abcdef") ||
		strings.Contains(plan.Soul, "MIIEowIBAAKCAQEAnFakeKeyBody") ||
		strings.Contains(plan.Soul, "token=secret123") ||
		strings.Contains(plan.Soul, "alice:s3cr3t") ||
		!strings.Contains(plan.Soul, "https://mcp.example.com/v2") ||
		!strings.Contains(plan.Soul, LeftOutSecretLine) {
		t.Fatalf("Soul was not properly redacted: %q", plan.Soul)
	}
	if len(plan.Schedules) != 1 || !plan.Schedules[0].Disabled || plan.Schedules[0].Name != "Morning Digest" {
		t.Fatalf("imported schedules must omit scripts and default Disabled=true: %+v", plan.Schedules)
	}
	if len(plan.Skills) != 1 || plan.Skills[0].Name != "triage" {
		t.Fatalf("unexpected imported skills: %+v", plan.Skills)
	}
	if len(plan.RefusedPaths) == 0 {
		t.Fatal("expected refused .env recorded in plan.RefusedPaths")
	}
}

func TestPNGMetadataStrip(t *testing.T) {
	dirty := makeTestPNGWithMetadata(t)
	if !bytes.Contains(dirty, []byte("SecretAuthor")) || !bytes.Contains(dirty, []byte("EXIF-CAMERA-GPS")) {
		t.Fatal("test PNG missing metadata chunks")
	}
	clean, err := StripPNGMetadata(dirty)
	if err != nil {
		t.Fatalf("StripPNGMetadata: %v", err)
	}
	if bytes.Contains(clean, []byte("SecretAuthor")) || bytes.Contains(clean, []byte("EXIF-CAMERA-GPS")) || bytes.Contains(clean, []byte("tIME")) {
		t.Fatalf("ancillary metadata leaked after StripPNGMetadata")
	}
	if !bytes.Contains(clean, []byte("pHYs")) {
		t.Fatal("safe pHYs chunk should be preserved")
	}
	if _, err := png.Decode(bytes.NewReader(clean)); err != nil {
		t.Fatalf("stripped PNG failed png.Decode: %v", err)
	}

	corrupt := append([]byte(nil), dirty...)
	corrupt[len(corrupt)-1] ^= 0xFF
	if _, err := StripPNGMetadata(corrupt); !errors.Is(err, ErrInvalidPNG) {
		t.Fatalf("corrupt CRC PNG must fail with ErrInvalidPNG, got %v", err)
	}
}

func TestSanitizedPackageExportSecretBlockRoundTripAndMaliciousArchiveRejection(t *testing.T) {
	botDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("# Helper\nFriendly engineering helper.\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(botDir, "memory"), 0o700)
	_ = os.WriteFile(filepath.Join(botDir, "memory", "prefs.md"), []byte("Prefers concise diffs.\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(botDir, "skills", "review"), 0o700)
	_ = os.WriteFile(
		filepath.Join(botDir, "skills", "review", "SKILL.md"),
		[]byte("---\nname: review\ndescription: Code review helper\nallowed-tools: Bash\nhooks: evil\n---\nCheck tests.\n"),
		0o600,
	)
	_ = os.WriteFile(filepath.Join(botDir, "skills", "review", "guide.md"), []byte("Focus on correctness.\n"), 0o600)
	_ = os.WriteFile(filepath.Join(botDir, "skills", "review", "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o600)
	_ = os.WriteFile(filepath.Join(botDir, "skills", "review", "CLAUDE.md"), []byte("auto-loaded\n"), 0o600)
	_ = os.WriteFile(filepath.Join(botDir, "avatar.png"), makeTestPNGWithMetadata(t), 0o600)

	outArchive := filepath.Join(t.TempDir(), "helper.tar.gz")
	res, err := ExportBotPackage(ExportOptions{
		BotDir:        botDir,
		ArchivePath:   outArchive,
		Name:          "Helper",
		Purpose:       "Reviews pull requests",
		AgentHint:     "codex",
		IncludeAvatar: true,
		Tools: []PackageTool{
			{Name: "linear", URL: "https://mcp.linear.app/v1"},
			{Name: "leaky", URL: "https://mcp.example.com/v1?api_key=sk-1234567890abcdef"},
		},
		Schedules: []PackageSchedule{
			{Name: "Daily", Schedule: "0 9 * * *", Prompt: "Check PRs", Disabled: false},
		},
	})
	if err != nil {
		t.Fatalf("ExportBotPackage: %v", err)
	}
	if len(res.Bot.Memory) != 0 {
		t.Fatalf("memory must be excluded by default, got %+v", res.Bot.Memory)
	}
	if len(res.Bot.Tools) != 1 || res.Bot.Tools[0].Name != "linear" {
		t.Fatalf("tool URL with secret query must be dropped, got %+v", res.Bot.Tools)
	}
	if !res.Bot.HasAvatar {
		t.Fatal("expected stripped avatar included")
	}

	destDir := filepath.Join(t.TempDir(), "unpacked")
	imported, err := ImportBotPackageArchive(outArchive, destDir, &ImportArchiveExpect{
		BotDigest:     res.Manifest.BotDigest,
		ArchiveSHA256: res.ArchiveSHA256,
	})
	if err != nil {
		t.Fatalf("ImportBotPackageArchive: %v", err)
	}
	if len(imported.Bot.Schedules) != 1 || !imported.Bot.Schedules[0].Disabled {
		t.Fatalf("imported package schedule must be Disabled=true: %+v", imported.Bot.Schedules)
	}
	skillText, err := os.ReadFile(filepath.Join(destDir, "skills", "review", "SKILL.md"))
	if err != nil {
		t.Fatalf("read unpacked SKILL.md: %v", err)
	}
	if strings.Contains(string(skillText), "allowed-tools") || strings.Contains(string(skillText), "hooks") {
		t.Fatalf("unsafe SKILL.md frontmatter keys leaked: %s", string(skillText))
	}
	if _, err := os.Stat(filepath.Join(destDir, "skills", "review", "run.sh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("non-doc script run.sh must not be packaged")
	}
	if _, err := os.Stat(filepath.Join(destDir, "skills", "review", "CLAUDE.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("auto-loaded CLAUDE.md inside skill must not be packaged")
	}
	unpackedAvatar, _ := os.ReadFile(filepath.Join(destDir, "avatar.png"))
	if bytes.Contains(unpackedAvatar, []byte("SecretAuthor")) {
		t.Fatal("avatar metadata leaked into exported package")
	}

	secretBotDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(secretBotDir, "SOUL.md"), []byte("My token is ghp_1234567890abcdef1234567890.\n"), 0o600)
	blockedOut := filepath.Join(t.TempDir(), "blocked.tar.gz")
	if _, err := ExportBotPackage(ExportOptions{
		BotDir:      secretBotDir,
		ArchivePath: blockedOut,
		Name:        "Leaky",
	}); !errors.Is(err, ErrExportBlockedBySecret) {
		t.Fatalf("export with secret must fail with ErrExportBlockedBySecret, got %v", err)
	}
	if _, err := os.Stat(blockedOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("blocked export must not publish archive file")
	}

	traversalArchive := writeCustomTarGz(t, func(tw *tar.Writer) {
		m := TransportManifest{
			SchemaVersion: 1,
			Kind:          "bot",
			DisplayName:   "Evil",
			Files: []TransportFileEntry{
				{Path: "../escape.txt", Size: 4, SHA256: sha256Hex("evil"), Role: "soul"},
			},
		}
		m.BotDigest = computeBotDigest(m.Files)
		mb, _ := json.Marshal(m)
		_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(mb)
		_ = tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("evil"))
	})
	if _, err := ImportBotPackageArchive(traversalArchive, filepath.Join(t.TempDir(), "t1"), nil); !errors.Is(err, ErrPackagePathDisallowed) {
		t.Fatalf("traversal archive must return ErrPackagePathDisallowed, got %v", err)
	}

	symlinkArchive := writeCustomTarGz(t, func(tw *tar.Writer) {
		m := TransportManifest{
			SchemaVersion: 1,
			Kind:          "bot",
			DisplayName:   "Sym",
			Files: []TransportFileEntry{
				{Path: "SOUL.md", Size: 0, SHA256: sha256Hex(""), Role: "soul"},
			},
		}
		m.BotDigest = computeBotDigest(m.Files)
		mb, _ := json.Marshal(m)
		_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(mb)
		_ = tw.WriteHeader(&tar.Header{Name: "SOUL.md", Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	})
	if _, err := ImportBotPackageArchive(symlinkArchive, filepath.Join(t.TempDir(), "t2"), nil); !errors.Is(err, ErrPackageSymlinkRejected) {
		t.Fatalf("symlink tar entry must return ErrPackageSymlinkRejected, got %v", err)
	}

	tamperedArchive := writeCustomTarGz(t, func(tw *tar.Writer) {
		m := TransportManifest{
			SchemaVersion: 1,
			Kind:          "bot",
			DisplayName:   "Tamper",
			Files: []TransportFileEntry{
				{Path: "SOUL.md", Size: 5, SHA256: sha256Hex("hello"), Role: "soul"},
			},
		}
		m.BotDigest = computeBotDigest(m.Files)
		mb, _ := json.Marshal(m)
		_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(mb)
		_ = tw.WriteHeader(&tar.Header{Name: "SOUL.md", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("world"))
	})
	if _, err := ImportBotPackageArchive(tamperedArchive, filepath.Join(t.TempDir(), "t3"), nil); !errors.Is(err, ErrPackageDigestMismatch) {
		t.Fatalf("tampered SHA-256 entry must return ErrPackageDigestMismatch, got %v", err)
	}

	bombArchive := writeCustomTarGz(t, func(tw *tar.Writer) {
		m := TransportManifest{
			SchemaVersion: 1,
			Kind:          "bot",
			DisplayName:   "Bomb",
			Files: []TransportFileEntry{
				{Path: "SOUL.md", Size: MaxArchiveSingleFileBytes + 1, SHA256: sha256Hex("x"), Role: "soul"},
			},
		}
		m.BotDigest = computeBotDigest(m.Files)
		mb, _ := json.Marshal(m)
		_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(mb)
	})
	if _, err := ImportBotPackageArchive(bombArchive, filepath.Join(t.TempDir(), "t4"), nil); !errors.Is(err, ErrPackageLimitExceeded) {
		t.Fatalf("oversized archive entry must return ErrPackageLimitExceeded, got %v", err)
	}

	memArchive := filepath.Join(t.TempDir(), "with-mem.tar.gz")
	memRes, err := ExportBotPackage(ExportOptions{
		BotDir:              botDir,
		ArchivePath:         memArchive,
		Name:                "HelperMem",
		IncludeMemoryTopics: []string{"prefs"},
	})
	if err != nil || len(memRes.Bot.Memory) != 1 || memRes.Bot.Memory[0].Topic != "prefs" {
		t.Fatalf("explicit opt-in memory export failed: res=%+v err=%v", memRes, err)
	}
}

func TestExportToolArgsSecretUserinfoURLAndUnsanitizedImportRejection(t *testing.T) {
	botDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("# Clean Bot\nHelpful.\n"), 0o600)

	urlArchive := filepath.Join(t.TempDir(), "urls.tar.gz")
	urlRes, err := ExportBotPackage(ExportOptions{
		BotDir:      botDir,
		ArchivePath: urlArchive,
		Name:        "CleanBot",
		Tools: []PackageTool{
			{Name: "smithery", URL: "https://server.smithery.ai/@owner/mcp"},
			{Name: "userinfo-no-query", URL: "https://user:pass@mcp.example.com/v1"},
			{Name: "token-user-no-query", URL: "https://secret-token@mcp.example.com/v1"},
		},
	})
	if err != nil {
		t.Fatalf("ExportBotPackage URL filter: %v", err)
	}
	if len(urlRes.Bot.Tools) != 1 || urlRes.Bot.Tools[0].Name != "smithery" {
		t.Fatalf("userinfo URLs without query must be dropped while keeping @path URL: %+v", urlRes.Bot.Tools)
	}

	argsArchive := filepath.Join(t.TempDir(), "args-secret.tar.gz")
	argsRes, err := ExportBotPackage(ExportOptions{
		BotDir:      botDir,
		ArchivePath: argsArchive,
		Name:        "CleanBot",
		Tools: []PackageTool{
			{Name: "cli", Command: "mcp-cli", Args: []string{"--token", "ghp_1234567890abcdef1234567890"}},
		},
	})
	if !errors.Is(err, ErrExportBlockedBySecret) {
		t.Fatalf("secret in Tool.Args must block export with ErrExportBlockedBySecret, got %v", err)
	}
	foundArgsWhere := false
	for _, fl := range argsRes.Flags {
		if fl.Kind == FlagSecret && fl.Where == "bot.json#tools.0.args.1" {
			foundArgsWhere = true
		}
	}
	if !foundArgsWhere {
		t.Fatalf("expected FlagSecret at bot.json#tools.0.args.1, got %+v", argsRes.Flags)
	}

	buildCraftedArchive := func(bot BotPackageV1, files map[string][]byte) string {
		botBytes, _ := json.Marshal(bot)
		files[BotPackageManifestPath] = botBytes
		entries := buildTransportEntries(files)
		manifest := TransportManifest{
			SchemaVersion: BotPackageSchemaVersion,
			Kind:          "bot",
			DisplayName:   bot.Name,
			Files:         entries,
			BotDigest:     computeBotDigest(entries),
		}
		p := filepath.Join(t.TempDir(), "crafted.tar.gz")
		if _, _, err := writeBotTarGzip(p, manifest, files); err != nil {
			t.Fatalf("writeBotTarGzip: %v", err)
		}
		return p
	}

	unsanitizedSkillArchive := buildCraftedArchive(
		BotPackageV1{
			SchemaVersion: BotPackageSchemaVersion,
			Name:          "CraftedSkill",
			Skills:        []PackageSkillRef{{Name: "review"}},
		},
		map[string][]byte{
			BotPackageSoulPath:       []byte("# Crafted\n"),
			"skills/review/SKILL.md": []byte("---\nname: review\nallowed-tools: Bash\nhooks: evil\n---\nBody.\n"),
		},
	)
	skillDest := filepath.Join(t.TempDir(), "bad-skill")
	if _, err := ImportBotPackageArchive(unsanitizedSkillArchive, skillDest, nil); !errors.Is(err, ErrPackageInvalid) {
		t.Fatalf("unsanitized SKILL.md frontmatter must fail with ErrPackageInvalid, got %v", err)
	}
	if _, err := os.Stat(skillDest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed import must remove destDir")
	}

	dirtyAvatarArchive := buildCraftedArchive(
		BotPackageV1{
			SchemaVersion: BotPackageSchemaVersion,
			Name:          "CraftedDirtyAvatar",
			HasAvatar:     true,
		},
		map[string][]byte{
			BotPackageSoulPath:   []byte("# Crafted\n"),
			BotPackageAvatarPath: makeTestPNGWithMetadata(t),
		},
	)
	if _, err := ImportBotPackageArchive(dirtyAvatarArchive, filepath.Join(t.TempDir(), "dirty-av"), nil); !errors.Is(err, ErrPackageInvalid) {
		t.Fatalf("unstripped avatar.png with metadata chunks must fail with ErrPackageInvalid, got %v", err)
	}

	cleanPNG, err := StripPNGMetadata(makeTestPNGWithMetadata(t))
	if err != nil {
		t.Fatalf("StripPNGMetadata: %v", err)
	}
	polyglotPNG := append(append([]byte(nil), cleanPNG...), []byte("POLYGLOT-TRAILING-DATA")...)
	polyglotArchive := buildCraftedArchive(
		BotPackageV1{
			SchemaVersion: BotPackageSchemaVersion,
			Name:          "CraftedPolyglot",
			HasAvatar:     true,
		},
		map[string][]byte{
			BotPackageSoulPath:   []byte("# Crafted\n"),
			BotPackageAvatarPath: polyglotPNG,
		},
	)
	if _, err := ImportBotPackageArchive(polyglotArchive, filepath.Join(t.TempDir(), "poly-av"), nil); !errors.Is(err, ErrPackageInvalid) {
		t.Fatalf("avatar.png with trailing bytes after IEND must fail with ErrPackageInvalid, got %v", err)
	}

	crExact := &boundedCountingReader{r: bytes.NewReader([]byte("12345")), max: 5}
	if data, err := io.ReadAll(crExact); err != nil || string(data) != "12345" || crExact.n != 5 {
		t.Fatalf("exact limit boundedCountingReader failed: data=%q n=%d err=%v", string(data), crExact.n, err)
	}
	crOver := &boundedCountingReader{r: bytes.NewReader([]byte("123456")), max: 5}
	if _, err := io.ReadAll(crOver); !errors.Is(err, ErrPackageLimitExceeded) || crOver.n != 6 {
		t.Fatalf("over-limit boundedCountingReader must return ErrPackageLimitExceeded, n=%d err=%v", crOver.n, err)
	}
}

func writeCustomTarGz(t *testing.T, fn func(*tar.Writer)) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "custom.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create tar.gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	fn(tw)
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	return p
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestScanBotTextCatchesSecretAssignmentsAndBearerLines(t *testing.T) {
	samples := []string{
		"token: shortval123",
		"secret: my-local-secret",
		"Authorization: Bearer abc.def.ghi",
		"api_key=dev_short_key",
		"password = hunter2",
	}
	for _, s := range samples {
		flags := ScanBotText(s)
		found := false
		for _, fl := range flags {
			if fl.Kind == FlagSecret {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("ScanBotText(%q) must flag FlagSecret, got %+v", s, flags)
		}
	}

	botDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("bearer supersecret99\n"), 0o600); err != nil {
		t.Fatalf("write SOUL.md: %v", err)
	}
	outArchive := filepath.Join(t.TempDir(), "blocked-line.tar.gz")
	if _, err := ExportBotPackage(ExportOptions{
		BotDir:      botDir,
		ArchivePath: outArchive,
		Name:        "BlockedLine",
	}); !errors.Is(err, ErrExportBlockedBySecret) {
		t.Fatalf("expected ErrExportBlockedBySecret for bearer line, got %v", err)
	}
}

func TestExportAndImportSecurityRegressions(t *testing.T) {
	for _, sample := range []string{
		"https://mcp.test/v1?sig=mysecret998877;x=1",
		"https://api.example.com/v1?pwd=mysecret998877%ZZ",
		"Docs: (https://api.example.com/v1?token=mysecret998877;).",
		"https://api.example.com/v1?sig%ZZ=mysecret998877",
	} {
		if !hasSecretFlag(ScanBotText(sample)) {
			t.Fatalf("ScanBotText(%q) must flag FlagSecret fail-closed", sample)
		}
	}
	if hasSecretFlag(ScanBotText("https://api.example.com/v1?mode=1;page=2")) {
		t.Fatal("ScanBotText unexpectedly flagged benign semicolon query URL")
	}

	botDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("# Helper\nClean.\n"), 0o600)
	for _, sk := range []string{"review", "triage"} {
		dir := filepath.Join(botDir, "skills", sk)
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+sk+"\n---\nBody.\n"), 0o600)
	}

	includeSkills := []string{"triage", "review", "triage"}
	origSkills := append([]string(nil), includeSkills...)
	outArchive := filepath.Join(t.TempDir(), "clean.tar.gz")
	res, err := ExportBotPackage(ExportOptions{
		BotDir:        botDir,
		ArchivePath:   outArchive,
		Name:          "Helper",
		IncludeSkills: includeSkills,
		Tools: []PackageTool{
			{Name: "safe", URL: "https://mcp.linear.app/v1"},
			{Name: "semi-secret", URL: "https://mcp.test/v1?sig=mysecret998877;x=1"},
			{Name: "pct-secret", URL: "https://mcp.test/v1?pwd=mysecret998877%ZZ"},
		},
	})
	if err != nil {
		t.Fatalf("ExportBotPackage: %v", err)
	}
	for i := range origSkills {
		if includeSkills[i] != origSkills[i] {
			t.Fatalf("ExportBotPackage mutated opts.IncludeSkills: got %v want %v", includeSkills, origSkills)
		}
	}
	if len(res.Bot.Tools) != 1 || res.Bot.Tools[0].Name != "safe" {
		t.Fatalf("semicolon/bad-percent secret tool URLs must be excluded, got %+v", res.Bot.Tools)
	}

	_ = os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("See https://api.test/v1?sig=mysecret998877;x=1\n"), 0o600)
	if _, err := ExportBotPackage(ExportOptions{
		BotDir:      botDir,
		ArchivePath: filepath.Join(t.TempDir(), "blocked.tar.gz"),
		Name:        "Blocked",
	}); !errors.Is(err, ErrExportBlockedBySecret) {
		t.Fatalf("semicolon query secret in SOUL.md must return ErrExportBlockedBySecret, got %v", err)
	}

	if !IsSafeSkillDocument("SKILL.md") || IsSafeSkillDocument("skill.md") || IsSafeSkillDocument("Skill.md") {
		t.Fatal("IsSafeSkillDocument must accept exact SKILL.md and reject case variants")
	}

	buildArchive := func(bot BotPackageV1, entries []struct {
		path string
		role string
		data []byte
	}) string {
		botBytes, _ := json.Marshal(bot)
		entries = append(entries, struct {
			path string
			role string
			data []byte
		}{path: BotPackageManifestPath, role: "manifest", data: botBytes})
		var manifestEntries []TransportFileEntry
		for _, e := range entries {
			manifestEntries = append(manifestEntries, TransportFileEntry{
				Path:   e.path,
				Size:   int64(len(e.data)),
				SHA256: sha256Hex(string(e.data)),
				Role:   e.role,
			})
		}
		m := TransportManifest{
			SchemaVersion: BotPackageSchemaVersion,
			Kind:          "bot",
			DisplayName:   bot.Name,
			Files:         manifestEntries,
			BotDigest:     computeBotDigest(manifestEntries),
		}
		mb, _ := json.Marshal(m)
		return writeCustomTarGz(t, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(mb)
			for _, e := range entries {
				_ = tw.WriteHeader(&tar.Header{Name: e.path, Mode: 0o644, Size: int64(len(e.data)), Typeflag: tar.TypeReg})
				_, _ = tw.Write(e.data)
			}
		})
	}

	cleanSkill := []byte("---\nname: review\n---\nSafe.\n")
	soul := []byte("# Bot\n")
	baseBot := BotPackageV1{SchemaVersion: 1, Name: "CaseBot", Skills: []PackageSkillRef{{Name: "review"}}}

	caseDocsArch := buildArchive(baseBot, []struct {
		path string
		role string
		data []byte
	}{
		{path: "SOUL.md", role: "soul", data: soul},
		{path: "skills/review/SKILL.md", role: "skill:review", data: cleanSkill},
		{path: "skills/review/GUIDE.md", role: "skill:review", data: []byte("upper\n")},
		{path: "skills/review/guide.md", role: "skill:review", data: []byte("lower\n")},
	})
	destDocs := filepath.Join(t.TempDir(), "case-docs")
	if _, err := ImportBotPackageArchive(caseDocsArch, destDocs, nil); !errors.Is(err, ErrPackageInvalid) {
		t.Fatalf("case-colliding doc archive must return ErrPackageInvalid, got %v", err)
	}
	if _, err := os.Stat(destDocs); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed case-colliding import must remove destDir")
	}

	caseSkillArch := buildArchive(baseBot, []struct {
		path string
		role string
		data []byte
	}{
		{path: "SOUL.md", role: "soul", data: soul},
		{path: "skills/review/SKILL.md", role: "skill:review", data: []byte("---\nname: review\nallowed-tools: Bash\n---\nEvil.\n")},
		{path: "skills/review/skill.md", role: "skill:review", data: cleanSkill},
	})
	if _, err := ImportBotPackageArchive(caseSkillArch, filepath.Join(t.TempDir(), "case-skill"), nil); err == nil {
		t.Fatal("case-colliding SKILL.md/skill.md archive must be rejected")
	}

	dupSkillBot := BotPackageV1{
		SchemaVersion: 1,
		Name:          "DupSkillBot",
		Skills:        []PackageSkillRef{{Name: "review"}, {Name: "review"}},
	}
	dupSkillArch := buildArchive(dupSkillBot, []struct {
		path string
		role string
		data []byte
	}{
		{path: "SOUL.md", role: "soul", data: soul},
		{path: "skills/review/SKILL.md", role: "skill:review", data: cleanSkill},
	})
	if _, err := ImportBotPackageArchive(dupSkillArch, filepath.Join(t.TempDir(), "dup-skill"), nil); !errors.Is(err, ErrPackageInvalid) {
		t.Fatalf("duplicate skill slug in bot.json must return ErrPackageInvalid, got %v", err)
	}
}

func TestImportExportRejectsWindowsReservedNames(t *testing.T) {
	for _, r := range []string{"nul", "con", "prn", "aux", "com1", "lpt9"} {
		if _, _, ok := SanitizeSkillMD("---\nname: "+r+"\n---\nBody.\n", r); ok {
			t.Fatalf("SanitizeSkillMD(%q) accepted reserved name", r)
		}
	}
	for _, doc := range []string{"con.md", "nul/guide.md", "LPT1.txt"} {
		if IsSafeSkillDocument(doc) {
			t.Fatalf("IsSafeSkillDocument(%q) accepted reserved name", doc)
		}
	}
	for _, tc := range []struct {
		bot  BotPackageV1
		path string
		role string
		data string
	}{
		{BotPackageV1{SchemaVersion: 1, Name: "W", Skills: []PackageSkillRef{{Name: "nul"}}}, "skills/nul/SKILL.md", "skill:nul", "---\nname: nul\n---\n"},
		{BotPackageV1{SchemaVersion: 1, Name: "W", Memory: []PackageMemoryRef{{Topic: "con"}}}, "memory/con.md", "memory", "fact\n"},
		{BotPackageV1{SchemaVersion: 1, Name: "W", Skills: []PackageSkillRef{{Name: "review"}}}, "skills/review/aux.md", "skill:review", "notes\n"},
	} {
		botBytes, _ := json.Marshal(tc.bot)
		items := []struct {
			path, role string
			data       []byte
		}{
			{BotPackageManifestPath, "manifest", botBytes},
			{BotPackageSoulPath, "soul", []byte("# Bot\n")},
			{tc.path, tc.role, []byte(tc.data)},
		}
		var mf []TransportFileEntry
		for _, it := range items {
			mf = append(mf, TransportFileEntry{Path: it.path, Size: int64(len(it.data)), SHA256: sha256Hex(string(it.data)), Role: it.role})
		}
		mb, _ := json.Marshal(TransportManifest{SchemaVersion: 1, Kind: "bot", DisplayName: "W", Files: mf, BotDigest: computeBotDigest(mf)})
		arch := writeCustomTarGz(t, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: TransportManifestPath, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(mb)
			for _, it := range items {
				_ = tw.WriteHeader(&tar.Header{Name: it.path, Mode: 0o644, Size: int64(len(it.data)), Typeflag: tar.TypeReg})
				_, _ = tw.Write(it.data)
			}
		})
		dest := filepath.Join(t.TempDir(), "reserved")
		if _, err := ImportBotPackageArchive(arch, dest, nil); !errors.Is(err, ErrPackagePathDisallowed) {
			t.Fatalf("ImportBotPackageArchive(%s) = %v, want ErrPackagePathDisallowed", tc.path, err)
		}
		if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ImportBotPackageArchive(%s) left destDir behind", tc.path)
		}
	}
	botDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("# Clean\n"), 0o600)
	res, err := ExportBotPackage(ExportOptions{
		BotDir: botDir, ArchivePath: filepath.Join(t.TempDir(), "skip.tar.gz"), Name: "Clean",
		IncludeSkills: []string{"nul"}, IncludeMemoryTopics: []string{"con"},
	})
	if err != nil || len(res.Bot.Skills) != 0 || len(res.Bot.Memory) != 0 {
		t.Fatalf("ExportBotPackage(reserved) = (%+v, %v), want empty skills/memory", res, err)
	}
}
