package swarm

import (
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	defaultDiscoverMaxAge     = 2 * time.Hour
	defaultFallbackLiveMaxAge = 10 * time.Minute
	maxBrainScanEntries       = 512
	maxDetailedSwarmChecks    = 16
	maxTranscriptProbeBytes   = 12 << 10
)

type WorkspaceDiscoverOptions struct {
	WorkspaceDir      string
	AccountHome       string
	AppDataDir        string
	UserHome          string
	WSLDistro         string
	WSLHome           string
	WSLChecker        WSLRunningChecker
	MaxAge            time.Duration
	AllowFallbackLive bool
}

// ExtractSwarmRefFromTranscriptPath parses an Antigravity transcript path into
// its appDataRoot and providerSessionID while rejecting unsafe path segments.
func ExtractSwarmRefFromTranscriptPath(transcriptPath string) (appDataRoot, providerSessionID string, ok bool) {
	raw := strings.TrimSpace(transcriptPath)
	if raw == "" {
		return "", "", false
	}
	norm := strings.ReplaceAll(raw, `\`, "/")
	const marker = "/brain/"
	idx := strings.LastIndex(strings.ToLower(norm), marker)
	if idx <= 0 {
		return "", "", false
	}
	rootPart := raw[:idx]
	rest := norm[idx+len(marker):]
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return "", "", false
	}
	sid := strings.TrimSpace(rest[:slash])
	if !isSafeIDSegment(sid) {
		return "", "", false
	}
	if !strings.HasPrefix(strings.ToLower(rest[slash+1:]), ".system_generated/") {
		return "", "", false
	}
	cleanRoot := filepath.Clean(rootPart)
	if cleanRoot == "" || cleanRoot == "." {
		return "", "", false
	}
	return cleanRoot, sid, true
}

// DiscoverActiveSwarmForWorkspace scans candidate Antigravity brain roots in
// strictly read-only mode to match an active or recent Swarm for a terminal workspace.
func DiscoverActiveSwarmForWorkspace(ctx context.Context, opts WorkspaceDiscoverOptions) (appDataRoot, providerSessionID string, ok bool) {
	roots := resolveCandidateAppDataRoots(ctx, ResolveOptions{
		AccountHome: opts.AccountHome,
		AppDataDir:  opts.AppDataDir,
		UserHome:    opts.UserHome,
		WSLDistro:   opts.WSLDistro,
		WSLHome:     opts.WSLHome,
		WSLChecker:  opts.WSLChecker,
	})
	if len(roots) == 0 {
		return "", "", false
	}
	maxAge := opts.MaxAge
	if maxAge <= 0 {
		maxAge = defaultDiscoverMaxAge
	}
	now := time.Now()
	cutoff := now.Add(-maxAge)

	type candidate struct {
		root      string
		sid       string
		swarmDir  string
		sessDir   string
		mtime     time.Time
		live      bool
		wsMatched bool
	}

	var cands []candidate
	for _, root := range roots {
		brainRoot := filepath.Clean(filepath.Join(root, "brain"))
		entries, err := os.ReadDir(brainRoot)
		if err != nil {
			continue
		}
		scanned := 0
		for _, ent := range entries {
			if scanned >= maxBrainScanEntries {
				break
			}
			scanned++
			if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			sid := ent.Name()
			if !isSafeIDSegment(sid) {
				continue
			}
			sessDir := filepath.Clean(filepath.Join(brainRoot, sid))
			swarmDir := filepath.Join(sessDir, ".system_generated", "swarm")
			if !pathguard.IsStrictlyWithinRoot(brainRoot, swarmDir) {
				continue
			}
			mtime, exists := latestSwarmArtifactMtime(swarmDir)
			if !exists || mtime.Before(cutoff) {
				continue
			}
			cands = append(cands, candidate{
				root:     root,
				sid:      sid,
				swarmDir: swarmDir,
				sessDir:  sessDir,
				mtime:    mtime,
			})
		}
	}
	if len(cands) == 0 {
		return "", "", false
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].mtime.After(cands[j].mtime)
	})
	if len(cands) > maxDetailedSwarmChecks {
		cands = cands[:maxDetailedSwarmChecks]
	}

	targetWS := normalizeWorkspaceComparePath(opts.WorkspaceDir)
	for i := range cands {
		c := &cands[i]
		c.live = swarmHasLiveWorker(c.swarmDir)
		if targetWS != "" {
			c.wsMatched = swarmMatchesWorkspace(c.sessDir, targetWS)
		}
	}

	for _, c := range cands {
		if c.wsMatched && c.live {
			return c.root, c.sid, true
		}
	}
	for _, c := range cands {
		if c.wsMatched {
			return c.root, c.sid, true
		}
	}
	if opts.AllowFallbackLive {
		liveCutoff := now.Add(-defaultFallbackLiveMaxAge)
		for _, c := range cands {
			if c.live && !c.mtime.Before(liveCutoff) {
				return c.root, c.sid, true
			}
		}
	}
	return "", "", false
}

func latestSwarmArtifactMtime(swarmDir string) (time.Time, bool) {
	metaInfo, err := os.Lstat(filepath.Join(swarmDir, "swarm.json"))
	if err != nil || !metaInfo.Mode().IsRegular() {
		return time.Time{}, false
	}
	latest := metaInfo.ModTime()
	for _, name := range []string{"members.json", "board.jsonl", "plan.json"} {
		if info, serr := os.Lstat(filepath.Join(swarmDir, name)); serr == nil && info.Mode().IsRegular() {
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
		}
	}
	return latest, true
}

func swarmHasLiveWorker(swarmDir string) bool {
	var mf diskMembersFile
	if err := readRegularJSON(filepath.Join(swarmDir, "members.json"), &mf); err != nil {
		return false
	}
	for name, rec := range mf.Members {
		if classifyMemberGroup(name, rec) == GroupActive {
			return true
		}
	}
	return false
}

func swarmMatchesWorkspace(sessionDir, targetNorm string) bool {
	subMeta := readSubagentMetadataMap(filepath.Join(sessionDir, ".system_generated", "subagents"))
	for _, meta := range subMeta {
		for _, uri := range meta.WorkspaceUris {
			if workspacePathsOverlap(targetNorm, normalizeWorkspaceComparePath(uri)) {
				return true
			}
		}
	}
	transcriptPath := filepath.Join(sessionDir, ".system_generated", "logs", "transcript.jsonl")
	info, err := os.Lstat(transcriptPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(transcriptPath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	head, _ := io.ReadAll(io.LimitReader(f, maxTranscriptProbeBytes))
	if len(head) == 0 {
		return false
	}
	lowHead := strings.ToLower(strings.ReplaceAll(string(head), `\`, "/"))
	lowHead = strings.ReplaceAll(lowHead, "//", "/")
	return strings.Contains(lowHead, targetNorm)
}

func normalizeWorkspaceComparePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil {
			p, perr := url.PathUnescape(u.Path)
			if perr != nil {
				p = u.Path
			}
			s = p
		}
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if strings.HasPrefix(strings.ToLower(s), "//wsl.localhost/") || strings.HasPrefix(strings.ToLower(s), "//wsl$/") {
		parts := strings.Split(strings.TrimPrefix(s, "//"), "/")
		if len(parts) >= 3 {
			s = "/" + strings.Join(parts[2:], "/")
		}
	}
	if len(s) >= 3 && s[0] == '/' && s[2] == ':' {
		s = s[1:]
	}
	if strings.HasPrefix(strings.ToLower(s), "/mnt/") && len(s) >= 7 && s[6] == '/' {
		drive := strings.ToLower(s[5:6])
		s = drive + ":" + s[6:]
	}
	s = strings.TrimRight(s, "/")
	return strings.ToLower(s)
}

func workspacePathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// IsAgyCLICommand reports whether a terminal command line invokes the agy CLI.
func IsAgyCLICommand(cmd string) bool {
	fields := strings.Fields(strings.TrimSpace(cmd))
	skipNext := false
	for _, tok := range fields {
		clean := strings.Trim(tok, `"'`)
		if clean == "" {
			continue
		}
		if skipNext {
			skipNext = false
			continue
		}
		if strings.Contains(clean, "=") && !strings.HasPrefix(clean, "-") {
			continue
		}
		if strings.HasPrefix(clean, "-") {
			switch strings.ToLower(clean) {
			case "-d", "--distribution", "-u", "--user", "--cd", "-e", "--exec":
				skipNext = true
			}
			continue
		}
		low := strings.ToLower(filepath.Base(strings.ReplaceAll(clean, `\`, "/")))
		if low == "env" || low == "wsl" || low == "wsl.exe" || low == "npx" {
			continue
		}
		return low == "agy" || low == "agy.exe" || low == "agy.cmd" || low == "antigravity"
	}
	return false
}
