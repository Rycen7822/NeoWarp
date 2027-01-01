package swarm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	maxSwarmJSONBytes      = 8 << 20
	maxBoardLineBytes      = 4 << 20
	defaultTranscriptLimit = 200
)

var (
	boardScanBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 32<<10)
			return &b
		},
	}
	transcriptScanBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 64<<10)
			return &b
		},
	}
	transcriptReaderPool = sync.Pool{
		New: func() any {
			return bufio.NewReaderSize(nil, 64<<10)
		},
	}
	swarmModelKeyBytes       = []byte(`"model"`)
	swarmUsageKeyBytes       = []byte(`"usage"`)
	swarmInputTokensKeyBytes = []byte(`"input_tokens"`)
	swarmSysMsgKeyBytes      = []byte(`"SYSTEM_MESSAGE"`)
)

type transcriptStepCheckpoint struct {
	step     int
	offset   int64
	tail32   [32]byte
	tailLen  int
	model    string
	usage    TokenUsage
	lastStep int
}

type workerTranscriptPrefixEntry struct {
	head64      [64]byte
	headLen     int
	fileSize    int64
	checkpoints []transcriptStepCheckpoint
	usedSeq     uint64
}

var workerTranscriptPrefixCache = struct {
	mu      sync.Mutex
	seq     uint64
	entries map[string]*workerTranscriptPrefixEntry
}{
	entries: make(map[string]*workerTranscriptPrefixEntry),
}

const maxWorkerTranscriptPrefixCacheEntries = 32

func lookupTranscriptPrefixCheckpoint(
	path string, head []byte, fileSize int64, afterStep int,
) (transcriptStepCheckpoint, bool) {
	if afterStep < 0 || len(head) == 0 {
		return transcriptStepCheckpoint{}, false
	}
	workerTranscriptPrefixCache.mu.Lock()
	defer workerTranscriptPrefixCache.mu.Unlock()
	ent := workerTranscriptPrefixCache.entries[path]
	if ent == nil || ent.headLen != len(head) || !bytes.Equal(ent.head64[:ent.headLen], head) {
		return transcriptStepCheckpoint{}, false
	}
	workerTranscriptPrefixCache.seq++
	ent.usedSeq = workerTranscriptPrefixCache.seq
	var best transcriptStepCheckpoint
	found := false
	for _, cp := range ent.checkpoints {
		if cp.step <= afterStep && cp.offset <= fileSize && (!found || cp.step > best.step) {
			best = cp
			found = true
		}
	}
	return best, found
}

func evictOldestCacheEntry[V any](entries map[string]V, seq func(V) uint64) {
	var oldestKey string
	var oldestSeq uint64
	for k, v := range entries {
		if s := seq(v); oldestKey == "" || s < oldestSeq {
			oldestKey = k
			oldestSeq = s
		}
	}
	if oldestKey != "" {
		delete(entries, oldestKey)
	}
}

func matchesFileTailAt(f *os.File, offset int64, tail []byte) bool {
	if len(tail) == 0 {
		return true
	}
	if offset < int64(len(tail)) {
		return false
	}
	var tb [32]byte
	n, _ := f.ReadAt(tb[:len(tail)], offset-int64(len(tail)))
	return n == len(tail) && bytes.Equal(tb[:len(tail)], tail)
}

func readBoundedJSONLLine(
	r *bufio.Reader, scratch []byte, maxBytes int,
) (line, nextScratch []byte, n int64, hasNewline bool, err error) {
	frag, rerr := r.ReadSlice('\n')
	n = int64(len(frag))
	hasNewline = len(frag) > 0 && frag[len(frag)-1] == '\n'
	if !errors.Is(rerr, bufio.ErrBufferFull) {
		return bytes.TrimSpace(frag), scratch, n, hasNewline, rerr
	}
	scratch = append(scratch[:0], frag...)
	for {
		more, merr := r.ReadSlice('\n')
		n += int64(len(more))
		if len(more) > 0 && more[len(more)-1] == '\n' {
			hasNewline = true
		}
		if len(scratch)+len(more) <= maxBytes {
			scratch = append(scratch, more...)
		}
		if !errors.Is(merr, bufio.ErrBufferFull) {
			return bytes.TrimSpace(scratch), scratch, n, hasNewline, merr
		}
	}
}

func saveTranscriptPrefixCheckpoints(
	path string, head []byte, fileSize int64, cps []transcriptStepCheckpoint,
) {
	if len(head) == 0 || len(cps) == 0 {
		return
	}
	workerTranscriptPrefixCache.mu.Lock()
	defer workerTranscriptPrefixCache.mu.Unlock()
	if ent := workerTranscriptPrefixCache.entries[path]; ent != nil &&
		ent.headLen == len(head) && bytes.Equal(ent.head64[:ent.headLen], head) &&
		fileSize <= ent.fileSize && len(ent.checkpoints) >= len(cps) {
		workerTranscriptPrefixCache.seq++
		ent.usedSeq = workerTranscriptPrefixCache.seq
		return
	}
	if _, exists := workerTranscriptPrefixCache.entries[path]; !exists &&
		len(workerTranscriptPrefixCache.entries) >= maxWorkerTranscriptPrefixCacheEntries {
		evictOldestCacheEntry(workerTranscriptPrefixCache.entries, func(v *workerTranscriptPrefixEntry) uint64 {
			return v.usedSeq
		})
	}
	ent := &workerTranscriptPrefixEntry{
		headLen:     len(head),
		fileSize:    fileSize,
		checkpoints: cps,
	}
	copy(ent.head64[:], head)
	workerTranscriptPrefixCache.seq++
	ent.usedSeq = workerTranscriptPrefixCache.seq
	workerTranscriptPrefixCache.entries[path] = ent
}

type WSLRunningChecker interface {
	IsDistroRunning(ctx context.Context, distro string) (bool, error)
}

type ResolveOptions struct {
	ProviderSessionID string
	AccountHome       string
	AppDataDir        string
	UserHome          string
	WSLDistro         string
	WSLHome           string
	WSLChecker        WSLRunningChecker
}

// ResolveAppDataRoots returns candidate Antigravity appData directories in
// priority order (explicit override -> antigravity-cli -> antigravity).
func ResolveAppDataRoots(geminiDir, appDataDir, userHome string) []string {
	var roots []string
	add := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		for _, prev := range roots {
			if strings.EqualFold(prev, clean) {
				return
			}
		}
		roots = append(roots, clean)
	}
	g := strings.TrimSpace(geminiDir)
	a := strings.TrimSpace(appDataDir)
	if a != "" && filepath.IsAbs(a) {
		add(a)
		if g == "" && strings.TrimSpace(userHome) == "" {
			return roots
		}
	}
	if g != "" {
		if a != "" && !filepath.IsAbs(a) {
			add(filepath.Join(g, a))
		}
		add(filepath.Join(g, "antigravity-cli"))
		add(filepath.Join(g, "antigravity"))
	}
	if envDir := strings.TrimSpace(os.Getenv("GEMINI_DIR")); envDir != "" && g == "" {
		add(filepath.Join(envDir, "antigravity-cli"))
		add(filepath.Join(envDir, "antigravity"))
	}
	home := strings.TrimSpace(userHome)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home != "" {
		if a != "" && !filepath.IsAbs(a) {
			add(filepath.Join(home, ".gemini", a))
		}
		add(filepath.Join(home, ".gemini", "antigravity-cli"))
		add(filepath.Join(home, ".gemini", "antigravity"))
	}
	return roots
}

var wslDistroRootFunc = func(distro string) string {
	return `\\wsl.localhost\` + distro
}

func resolveCandidateAppDataRoots(ctx context.Context, opts ResolveOptions) []string {
	if distro := strings.TrimSpace(opts.WSLDistro); distro != "" {
		return resolveWSLCandidateAppDataRoots(ctx, distro, opts)
	}
	return ResolveAppDataRoots(opts.AccountHome, opts.AppDataDir, opts.UserHome)
}

func resolveWSLCandidateAppDataRoots(ctx context.Context, distro string, opts ResolveOptions) []string {
	if !isSafeIDSegment(distro) || opts.WSLChecker == nil {
		return nil
	}
	running, rerr := opts.WSLChecker.IsDistroRunning(ctx, distro)
	if rerr != nil || !running {
		return nil
	}
	wslRoot := filepath.Clean(wslDistroRootFunc(distro))
	if wslRoot == "" || wslRoot == "." {
		return nil
	}

	var candidates []string
	add := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		for _, prev := range candidates {
			if strings.EqualFold(prev, clean) {
				return
			}
		}
		candidates = append(candidates, clean)
	}
	addSafeSubdir := func(base, rel string) {
		if base == "" || !isSafeRelativePath(rel) {
			return
		}
		joined := filepath.Clean(filepath.Join(base, filepath.FromSlash(rel)))
		if !pathguard.IsStrictlyWithinRoot(base, joined) {
			return
		}
		add(joined)
	}

	a := strings.TrimSpace(opts.AppDataDir)
	g := strings.TrimSpace(opts.AccountHome)
	h := strings.TrimSpace(opts.WSLHome)

	relAppData := ""
	if a != "" {
		if isWSLOrAbsPath(a) {
			if mapped, ok := mapWSLPathToHost(wslRoot, distro, a); ok {
				add(mapped)
			}
			if g == "" && h == "" {
				return candidates
			}
		} else if isSafeRelativePath(a) {
			relAppData = a
		}
	}

	if g != "" {
		if mappedG, ok := mapWSLPathToHost(wslRoot, distro, g); ok {
			if relAppData != "" {
				addSafeSubdir(mappedG, relAppData)
			}
			addSafeSubdir(mappedG, "antigravity-cli")
			addSafeSubdir(mappedG, "antigravity")
		}
	}

	addHome := func(homeHostDir string) {
		if info, err := os.Lstat(homeHostDir); err == nil && pathguard.IsSymlinkOrReparsePoint(info) {
			return
		}
		gemDir := filepath.Clean(filepath.Join(homeHostDir, ".gemini"))
		if !pathguard.IsStrictlyWithinRoot(homeHostDir, gemDir) {
			return
		}
		if relAppData != "" {
			addSafeSubdir(gemDir, relAppData)
		}
		addSafeSubdir(gemDir, "antigravity-cli")
		addSafeSubdir(gemDir, "antigravity")
	}

	if h != "" {
		if mappedH, ok := mapWSLPathToHost(wslRoot, distro, h); ok {
			addHome(mappedH)
		}
		return candidates
	}

	homeBase := filepath.Clean(filepath.Join(wslRoot, "home"))
	if pathguard.IsStrictlyWithinRoot(wslRoot, homeBase) {
		if info, err := os.Lstat(homeBase); err == nil && info.IsDir() && !pathguard.IsSymlinkOrReparsePoint(info) {
			if entries, rerr := os.ReadDir(homeBase); rerr == nil {
				for _, ent := range entries {
					if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !isSafeIDSegment(ent.Name()) {
						continue
					}
					userHome := filepath.Clean(filepath.Join(homeBase, ent.Name()))
					if !pathguard.IsStrictlyWithinRoot(homeBase, userHome) {
						continue
					}
					addHome(userHome)
				}
			}
		}
	}
	rootHome := filepath.Clean(filepath.Join(wslRoot, "root"))
	if pathguard.IsStrictlyWithinRoot(wslRoot, rootHome) {
		if info, err := os.Lstat(rootHome); err == nil && info.IsDir() && !pathguard.IsSymlinkOrReparsePoint(info) {
			addHome(rootHome)
		}
	}
	return candidates
}

func isWSLOrAbsPath(raw string) bool {
	return strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) || wspath.IsWSLUNC(raw)
}

func hasPathTraversalOrCtrl(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return true
	}
	norm := strings.ReplaceAll(raw, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isSafeRelativePath(rel string) bool {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || isWSLOrAbsPath(trimmed) || hasPathTraversalOrCtrl(trimmed) {
		return false
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func mapWSLPathToHost(wslRoot, distro, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if hasPathTraversalOrCtrl(trimmed) {
		return "", false
	}
	if u, ok := wspath.ParseWSLUNC(trimmed); ok {
		if !strings.EqualFold(u.Distro, distro) {
			return "", false
		}
		return joinWSLPosixUnderRoot(wslRoot, u.LinuxPath)
	}
	if wspath.IsWSLUNC(trimmed) {
		return "", false
	}
	if strings.HasPrefix(trimmed, "/") {
		return joinWSLPosixUnderRoot(wslRoot, trimmed)
	}
	if filepath.IsAbs(trimmed) {
		return filepath.Clean(trimmed), true
	}
	return "", false
}

func joinWSLPosixUnderRoot(wslRoot, posixPath string) (string, bool) {
	cleaned := path.Clean(posixPath)
	if !strings.HasPrefix(cleaned, "/") || cleaned == "/" {
		return "", false
	}
	rel := strings.TrimPrefix(cleaned, "/")
	cand := filepath.Clean(filepath.Join(wslRoot, filepath.FromSlash(rel)))
	if !pathguard.IsStrictlyWithinRoot(wslRoot, cand) {
		return "", false
	}
	return cand, true
}

func hasSymlinkComponent(base, target string) bool {
	info, err := os.Lstat(base)
	if err != nil || pathguard.IsSymlinkOrReparsePoint(info) {
		return true
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return true
	}
	cur := base
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		fi, lerr := os.Lstat(cur)
		if lerr != nil || pathguard.IsSymlinkOrReparsePoint(fi) {
			return true
		}
	}
	return false
}

// ResolveSwarmDir locates a session's read-only .system_generated/swarm
// directory while enforcing path containment and WSL stopped-distro guards.
func ResolveSwarmDir(ctx context.Context, opts ResolveOptions) (swarmDir, appDataRoot string, ok bool, err error) {
	sid := strings.TrimSpace(opts.ProviderSessionID)
	if !isSafeIDSegment(sid) {
		return "", "", false, nil
	}
	candidates := resolveCandidateAppDataRoots(ctx, opts)

	for _, root := range candidates {
		brainRoot := filepath.Clean(filepath.Join(root, "brain"))
		dir := filepath.Clean(filepath.Join(brainRoot, sid, ".system_generated", "swarm"))
		if !pathguard.IsStrictlyWithinRoot(brainRoot, dir) {
			continue
		}
		if hasSymlinkComponent(brainRoot, dir) {
			continue
		}
		metaFile := filepath.Join(dir, "swarm.json")
		if info, serr := os.Lstat(metaFile); serr == nil && info.Mode().IsRegular() {
			return dir, root, true, nil
		}
	}
	return "", "", false, nil
}

type diskSwarmMeta struct {
	Version   int    `json:"version"`
	Backend   string `json:"backend"`
	SwarmID   string `json:"swarm_id"`
	CreatedAt string `json:"created_at"`
}

type diskMemberRecord struct {
	ConversationID     string `json:"conversation_id"`
	Role               string `json:"role"`
	DesiredState       string `json:"desired_state"`
	DesiredModel       string `json:"desired_model"`
	AppliedModel       string `json:"applied_model"`
	WorkspaceMode      string `json:"workspace_mode"`
	Phase              string `json:"phase"`
	WakeMode           string `json:"wake_mode"`
	WaitSince          int    `json:"wait_since"`
	LastReadSeq        int    `json:"last_read_seq"`
	LastNudgedSeq      int    `json:"last_nudged_seq"`
	LastParkBlockedSeq int    `json:"last_park_blocked_seq"`
	Killed             bool   `json:"killed"`
	Model              string `json:"model"`
}

type diskMembersFile struct {
	Title   string                      `json:"title"`
	Members map[string]diskMemberRecord `json:"members"`
}

type diskPlanThread struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Goal  string   `json:"goal"`
	Tasks []string `json:"tasks"`
}

type diskPlanFile struct {
	Goal    Goal              `json:"goal"`
	Tasks   map[string]string `json:"tasks"`
	Threads []diskPlanThread  `json:"threads"`
}

type diskBoardPost struct {
	Seq       int    `json:"seq"`
	Agent     string `json:"agent"`
	Text      string `json:"text"`
	Time      string `json:"time"`
	Kind      string `json:"kind"`
	RequestID string `json:"request_id"`
}

type diskSubagentMeta struct {
	ConversationID string   `json:"conversationId"`
	State          string   `json:"state"`
	SpawnStepIndex int      `json:"spawnStepIndex"`
	WorkspaceUris  []string `json:"workspaceUris"`
}

// ReadSnapshot performs a strictly read-only snapshot load of a local Swarm directory.
func ReadSnapshot(appDataRoot, providerSessionID string, rev uint64) (Snapshot, error) {
	sid := strings.TrimSpace(providerSessionID)
	root := strings.TrimSpace(appDataRoot)
	if root == "" || !isSafeIDSegment(sid) {
		return Snapshot{}, nil
	}
	brainRoot := filepath.Clean(filepath.Join(root, "brain"))
	sessionDir := filepath.Clean(filepath.Join(brainRoot, sid))
	swarmDir := filepath.Join(sessionDir, ".system_generated", "swarm")
	if !pathguard.IsStrictlyWithinRoot(brainRoot, swarmDir) {
		return Snapshot{}, errors.New("swarm: session path escapes brain root")
	}

	var meta diskSwarmMeta
	if err := readRegularJSON(filepath.Join(swarmDir, "swarm.json"), &meta); err != nil {
		if os.IsNotExist(err) {
			return Snapshot{}, nil
		}
		return Snapshot{}, err
	}

	snap := Snapshot{
		HasSwarm:  true,
		Revision:  rev,
		Version:   meta.Version,
		SwarmID:   firstNonEmpty(meta.SwarmID, sid),
		CreatedAt: meta.CreatedAt,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if meta.Version > 1 {
		snap.SchemaWarning = "newer swarm artifact version detected"
	}

	var membersFile diskMembersFile
	_ = readRegularJSON(filepath.Join(swarmDir, "members.json"), &membersFile)
	snap.Title = strings.TrimSpace(membersFile.Title)

	var planFile diskPlanFile
	if err := readRegularJSON(filepath.Join(swarmDir, "plan.json"), &planFile); err == nil {
		if strings.TrimSpace(planFile.Goal.Title) != "" || len(planFile.Threads) > 0 || len(planFile.Tasks) > 0 {
			snap.HasPlan = true
		}
	}

	subMeta := readSubagentMetadataMap(filepath.Join(sessionDir, ".system_generated", "subagents"))
	knownNames := make(map[string]bool, len(membersFile.Members)+1)
	knownNames["coordinator"] = true
	for name := range membersFile.Members {
		knownNames[strings.ToLower(strings.TrimSpace(name))] = true
	}

	posts := readBoardPosts(filepath.Join(swarmDir, "board.jsonl"), knownNames)
	snap.Posts = posts
	snap.TotalPosts = len(posts)
	snap.DurationSec = computeBoardDurationSec(posts, meta.CreatedAt)
	for _, p := range posts {
		if p.HasAllMention {
			snap.AllMentionPosts++
		}
	}

	briefByMember := make(map[string]string)
	lastPostByMember := make(map[string]Post)
	lastTerminalByAgent := make(map[string]int)
	lastCoordDoneSeq := 0
	for _, p := range posts {
		lastPostByMember[p.Agent] = p
		if isTerminalSwarmPostText(p.Text) {
			lastTerminalByAgent[p.Agent] = p.Seq
			if strings.EqualFold(p.Agent, "coordinator") {
				lastCoordDoneSeq = p.Seq
			}
		}
		if strings.EqualFold(p.Kind, "brief") && len(p.Recipients) > 0 {
			target := p.Recipients[0]
			if _, exists := briefByMember[target]; !exists {
				briefByMember[target] = summarizeBrief(p.Text, target)
			}
		}
	}

	members := buildMembers(
		membersFile.Members,
		planFile,
		briefByMember,
		lastPostByMember,
		lastTerminalByAgent,
		lastCoordDoneSeq,
		subMeta,
		root,
	)
	snap.Members = members
	for _, m := range members {
		if m.Internal {
			continue
		}
		switch m.Group {
		case GroupActive:
			snap.ActiveCount++
		case GroupStandingBy:
			snap.StandingByCount++
		case GroupRetired:
			snap.RetiredCount++
		}
		if m.InReview {
			snap.InReviewCount++
		}
	}
	snap.Status = deriveSwarmStatus(snap.ActiveCount, snap.StandingByCount, snap.RetiredCount)

	if snap.HasPlan && strings.TrimSpace(planFile.Goal.Title) != "" {
		snap.Goal = planFile.Goal
	} else {
		snap.Goal = Goal{
			Title: firstNonEmpty(snap.Title, "Swarm"),
			Line:  synthesizeGoalLine(posts),
		}
	}

	threads, doneTasks, totalTasks, openThreads := buildThreads(members, planFile, snap.HasPlan)
	snap.Threads = threads
	snap.TasksDone = doneTasks
	snap.TasksTotal = totalTasks
	snap.OpenThreads = openThreads
	if snap.Title == "" {
		snap.Title = firstNonEmpty(snap.Goal.Title, "Swarm")
	}
	return snap, nil
}

func buildMembers(
	raw map[string]diskMemberRecord,
	plan diskPlanFile,
	briefByMember map[string]string,
	lastPostByMember map[string]Post,
	lastTerminalByAgent map[string]int,
	lastCoordDoneSeq int,
	subMeta map[string]diskSubagentMeta,
	appDataRoot string,
) []Member {
	out := make([]Member, 0, len(raw))
	for name, rec := range raw {
		group := classifyMemberGroup(name, rec)
		internal := isInternalSwarmMonitor(name, briefByMember[name], plan)
		model := firstNonEmpty(rec.AppliedModel, rec.Model, rec.DesiredModel)
		wsMode := strings.TrimSpace(rec.WorkspaceMode)
		wsPath := ""
		spawnStep := 0
		if sm, ok := subMeta[rec.ConversationID]; ok {
			spawnStep = sm.SpawnStepIndex
			if (wsMode == "share" || wsMode == "branch") && len(sm.WorkspaceUris) > 0 {
				wsPath = shortenWorkspaceURI(sm.WorkspaceUris[0])
			}
		}
		taskTitle := strings.TrimSpace(plan.Tasks[name])
		if taskTitle == "" {
			taskTitle = briefByMember[name]
		}
		lp := lastPostByMember[name]
		curAction := ""
		if !internal && group == GroupActive && rec.ConversationID != "" {
			curAction = ReadWorkerLatestActivity(appDataRoot, rec.ConversationID)
		}
		inReview := !internal && detectMemberInReview(group, lp, lastCoordDoneSeq, lastTerminalByAgent)
		out = append(out, Member{
			Name:            name,
			ConversationID:  rec.ConversationID,
			Role:            rec.Role,
			Group:           group,
			Internal:        internal,
			Phase:           rec.Phase,
			WakeMode:        rec.WakeMode,
			Killed:          rec.Killed,
			Model:           model,
			WorkspaceMode:   wsMode,
			WorkspacePath:   wsPath,
			TaskTitle:       taskTitle,
			CurrentAction:   curAction,
			InReview:        inReview,
			LastPostSeq:     lp.Seq,
			LastPostPreview: firstLinePreview(lp.Text, 120),
			LastReadSeq:     rec.LastReadSeq,
			WaitSince:       rec.WaitSince,
			SpawnStepIndex:  spawnStep,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := memberGroupRank(out[i].Group), memberGroupRank(out[j].Group)
		if ri != rj {
			return ri < rj
		}
		if (out[i].Group == GroupStandingBy || out[i].Group == GroupRetired) && out[i].LastPostSeq != out[j].LastPostSeq {
			return out[i].LastPostSeq > out[j].LastPostSeq
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func isStallMonitorTaskDesc(taskDesc string) bool {
	low := strings.ToLower(strings.TrimSpace(taskDesc))
	if low == "" {
		return true
	}
	return strings.Contains(low, "stall") ||
		strings.Contains(low, "swarm_monitor") ||
		strings.Contains(low, "swarm health") ||
		strings.Contains(low, "unstick")
}

func isInternalSwarmMonitor(name, brief string, plan diskPlanFile) bool {
	lowBrief := strings.ToLower(strings.TrimSpace(brief))
	taskDesc := strings.TrimSpace(plan.Tasks[name])
	if strings.Contains(lowBrief, "swarm_monitor") || strings.Contains(lowBrief, "stall monitor") {
		return isStallMonitorTaskDesc(taskDesc)
	}
	if taskDesc != "" {
		return false
	}
	for _, th := range plan.Threads {
		for _, taskMember := range th.Tasks {
			if taskMember == name {
				return false
			}
		}
	}
	return strings.EqualFold(strings.TrimSpace(name), "monitor") && lowBrief == ""
}

func isTerminalSwarmPostText(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "[landed]") || strings.Contains(low, "[done]")
}

func isReviewRecipient(name string) bool {
	rl := strings.ToLower(name)
	return strings.Contains(rl, "verifier") || strings.Contains(rl, "shepherd") || strings.Contains(rl, "review")
}

func classifyMemberGroup(name string, rec diskMemberRecord) MemberGroup {
	if strings.EqualFold(name, "coordinator") || strings.EqualFold(rec.Role, "coordinator") {
		return GroupCoordinator
	}
	if rec.Killed || strings.EqualFold(rec.Phase, "KILLED") || strings.EqualFold(rec.DesiredState, "KILLED") {
		return GroupRetired
	}
	if strings.EqualFold(rec.WakeMode, "working") {
		return GroupActive
	}
	return GroupStandingBy
}

func memberGroupRank(g MemberGroup) int {
	switch g {
	case GroupCoordinator:
		return 0
	case GroupActive:
		return 1
	case GroupStandingBy:
		return 2
	default:
		return 3
	}
}

func detectMemberInReview(
	group MemberGroup,
	lastPost Post,
	lastCoordDoneSeq int,
	lastTerminalByAgent map[string]int,
) bool {
	if group != GroupActive && group != GroupStandingBy {
		return false
	}
	if lastPost.Seq == 0 || lastCoordDoneSeq > lastPost.Seq {
		return false
	}
	low := strings.ToLower(lastPost.Text)
	if isTerminalSwarmPostText(low) || strings.Contains(low, "[stall]") {
		return false
	}
	hasPendingReviewer := false
	for _, r := range lastPost.Recipients {
		if !isReviewRecipient(r) {
			continue
		}
		if lastTerminalByAgent[r] > lastPost.Seq {
			return false
		}
		hasPendingReviewer = true
	}
	return hasPendingReviewer || strings.Contains(low, "[ready]") || strings.Contains(low, "in review")
}

func deriveSwarmStatus(active, standing, retired int) Status {
	if active > 0 {
		return StatusLive
	}
	if standing > 0 {
		return StatusIdle
	}
	if retired > 0 {
		return StatusDone
	}
	return StatusIdle
}

func buildThreads(members []Member, plan diskPlanFile, hasPlan bool) ([]Thread, int, int, int) {
	byName := make(map[string]Member, len(members))
	var workers []Member
	for _, m := range members {
		byName[m.Name] = m
		if m.Group != GroupCoordinator && !m.Internal {
			workers = append(workers, m)
		}
	}

	assigned := make(map[string]bool)
	var threads []Thread
	if hasPlan && len(plan.Threads) > 0 {
		for _, pt := range plan.Threads {
			th := Thread{
				ID:    firstNonEmpty(pt.ID, pt.Title),
				Title: firstNonEmpty(pt.Title, pt.ID),
				Goal:  strings.TrimSpace(pt.Goal),
			}
			for _, mName := range pt.Tasks {
				m, ok := byName[mName]
				if !ok || m.Group == GroupCoordinator || m.Internal {
					continue
				}
				assigned[mName] = true
				item := memberToTaskItem(m)
				th.Tasks = append(th.Tasks, item)
				th.Total++
				if m.Group == GroupRetired {
					th.Done++
				}
				if th.NowAction == "" && m.CurrentAction != "" {
					th.NowAction = m.CurrentAction
				}
			}
			if th.Total > 0 {
				th.Status = threadStatus(th.Done, th.Total)
				threads = append(threads, th)
			}
		}
	}

	var activeUnassigned, retiredUnassigned []Member
	for _, m := range workers {
		if assigned[m.Name] {
			continue
		}
		if m.Group == GroupRetired {
			retiredUnassigned = append(retiredUnassigned, m)
		} else {
			activeUnassigned = append(activeUnassigned, m)
		}
	}

	if len(activeUnassigned) > 0 {
		th := Thread{
			ID:     "active-work",
			Title:  "Active Work",
			Status: "moving",
		}
		for _, m := range activeUnassigned {
			th.Tasks = append(th.Tasks, memberToTaskItem(m))
			th.Total++
			if th.NowAction == "" && m.CurrentAction != "" {
				th.NowAction = m.CurrentAction
			}
		}
		threads = append(threads, th)
	}

	if len(retiredUnassigned) > 0 {
		th := Thread{
			ID:      "other",
			Title:   "Other",
			Status:  "done",
			Done:    len(retiredUnassigned),
			Total:   len(retiredUnassigned),
			IsOther: true,
		}
		for _, m := range retiredUnassigned {
			th.Tasks = append(th.Tasks, memberToTaskItem(m))
		}
		threads = append(threads, th)
	}

	totalDone, totalAll, openThreads := 0, 0, 0
	for _, th := range threads {
		totalDone += th.Done
		totalAll += th.Total
		if th.Done < th.Total {
			openThreads++
		}
	}
	return threads, totalDone, totalAll, openThreads
}

func memberToTaskItem(m Member) TaskItem {
	st := "running"
	switch m.Group {
	case GroupRetired:
		st = "done"
	case GroupStandingBy:
		st = "standing_by"
	}
	return TaskItem{
		Member:        m.Name,
		Title:         firstNonEmpty(m.TaskTitle, m.Name),
		Status:        st,
		InReview:      m.InReview,
		CurrentAction: firstNonEmpty(m.CurrentAction, m.LastPostPreview),
		Model:         m.Model,
	}
}

func threadStatus(done, total int) string {
	if total > 0 && done >= total {
		return "done"
	}
	return "moving"
}

type boardPostsCacheEntry struct {
	knownSig string
	head64   [64]byte
	headLen  int
	tail32   [32]byte
	tailLen  int
	offset   int64
	modNano  int64
	posts    []Post
	usedSeq  uint64
}

var boardPostsCache = struct {
	mu      sync.Mutex
	seq     uint64
	entries map[string]*boardPostsCacheEntry
}{
	entries: make(map[string]*boardPostsCacheEntry),
}

const maxBoardPostsCacheEntries = 32

func buildKnownMembersSig(knownMembers map[string]bool) string {
	if len(knownMembers) == 0 {
		return ""
	}
	names := make([]string, 0, len(knownMembers))
	for k, ok := range knownMembers {
		if ok {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "\x00")
}

func lookupBoardPostsCache(
	path, knownSig string, head []byte, fileSize, modNano int64,
) (boardPostsCacheEntry, bool) {
	boardPostsCache.mu.Lock()
	defer boardPostsCache.mu.Unlock()
	ent := boardPostsCache.entries[path]
	if ent == nil || ent.knownSig != knownSig || ent.headLen != len(head) ||
		!bytes.Equal(ent.head64[:ent.headLen], head) || ent.offset <= 0 ||
		!(fileSize > ent.offset || (fileSize == ent.offset && modNano == ent.modNano)) {
		return boardPostsCacheEntry{}, false
	}
	boardPostsCache.seq++
	ent.usedSeq = boardPostsCache.seq
	return *ent, true
}

func saveBoardPostsCache(
	path, knownSig string,
	head, tail []byte,
	offset, modNano int64,
	posts []Post,
) {
	boardPostsCache.mu.Lock()
	defer boardPostsCache.mu.Unlock()
	if _, exists := boardPostsCache.entries[path]; !exists && len(boardPostsCache.entries) >= maxBoardPostsCacheEntries {
		evictOldestCacheEntry(boardPostsCache.entries, func(v *boardPostsCacheEntry) uint64 {
			return v.usedSeq
		})
	}
	ent := &boardPostsCacheEntry{
		knownSig: knownSig,
		headLen:  len(head),
		tailLen:  len(tail),
		offset:   offset,
		modNano:  modNano,
		posts:    slices.Clone(posts),
	}
	copy(ent.head64[:], head)
	copy(ent.tail32[:], tail)
	boardPostsCache.seq++
	ent.usedSeq = boardPostsCache.seq
	boardPostsCache.entries[path] = ent
}

func readBoardPosts(path string, knownMembers map[string]bool) []Post {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	fileSize := info.Size()
	if fileSize == 0 {
		boardPostsCache.mu.Lock()
		delete(boardPostsCache.entries, path)
		boardPostsCache.mu.Unlock()
		return nil
	}
	modNano := info.ModTime().UnixNano()
	knownSig := buildKnownMembersSig(knownMembers)

	var headBuf [64]byte
	headLen, _ := f.ReadAt(headBuf[:], 0)

	var out []Post
	var startOff int64
	if cand, ok := lookupBoardPostsCache(path, knownSig, headBuf[:headLen], fileSize, modNano); ok &&
		matchesFileTailAt(f, cand.offset, cand.tail32[:cand.tailLen]) {
		if fileSize == cand.offset {
			return slices.Clone(cand.posts)
		}
		if _, err := f.Seek(cand.offset, io.SeekStart); err == nil {
			out = slices.Clone(cand.posts)
			startOff = cand.offset
		}
	}
	if out == nil {
		initCap := min(max(int(fileSize/320), 16), 32768)
		out = make([]Post, 0, initCap)
	}
	bp := boardScanBufPool.Get().(*[]byte)
	defer func() {
		if cap(*bp) <= 256<<10 {
			boardScanBufPool.Put(bp)
		}
	}()
	reader := transcriptReaderPool.Get().(*bufio.Reader)
	reader.Reset(f)
	defer func() {
		reader.Reset(nil)
		transcriptReaderPool.Put(reader)
	}()

	curOff := startOff
	completeOff := startOff
	completeCount := len(out)
	lineScratch := (*bp)[:0]

	for {
		rawLine, nextScratch, n, hasNewline, rerr := readBoundedJSONLLine(reader, lineScratch, maxBoardLineBytes)
		lineScratch = nextScratch
		curOff += n
		if len(rawLine) > 0 {
			var raw diskBoardPost
			if json.Unmarshal(rawLine, &raw) == nil {
				recips, hasAll := ParseMentions(raw.Text, knownMembers)
				out = append(out, Post{
					Seq:           raw.Seq,
					Agent:         strings.TrimSpace(raw.Agent),
					Recipients:    recips,
					Text:          raw.Text,
					Time:          strings.TrimSpace(raw.Time),
					UnixSec:       parseBoardTimestamp(raw.Time),
					Kind:          strings.TrimSpace(raw.Kind),
					RequestID:     strings.TrimSpace(raw.RequestID),
					HasAllMention: hasAll,
					HasNoMention:  len(recips) == 0 && !hasAll,
				})
			}
		}
		if hasNewline {
			completeOff = curOff
			completeCount = len(out)
		}
		if rerr != nil {
			break
		}
	}
	if cap(lineScratch) <= 256<<10 {
		*bp = lineScratch[:0]
	}

	if completeOff > 0 {
		var tailBuf [32]byte
		tStart := max(int64(0), completeOff-32)
		tailLen, _ := f.ReadAt(tailBuf[:completeOff-tStart], tStart)
		if tailLen < 0 {
			tailLen = 0
		}
		saveBoardPostsCache(path, knownSig, headBuf[:headLen], tailBuf[:tailLen], completeOff, modNano, out[:completeCount])
	}
	return out
}

func readSubagentMetadataMap(dir string) map[string]diskSubagentMeta {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make(map[string]diskSubagentMeta, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		var sm diskSubagentMeta
		if readRegularJSON(filepath.Join(dir, e.Name()), &sm) == nil && sm.ConversationID != "" {
			out[sm.ConversationID] = sm
		}
	}
	return out
}

func readRegularJSON(path string, dst any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("swarm: refusing non-regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	size := info.Size()
	if size > maxSwarmJSONBytes {
		size = maxSwarmJSONBytes
	}
	if size <= 0 {
		return io.EOF
	}
	buf := bytes.NewBuffer(make([]byte, 0, int(size)+1))
	if _, err := io.Copy(buf, io.LimitReader(f, maxSwarmJSONBytes)); err != nil {
		return err
	}
	return json.Unmarshal(buf.Bytes(), dst)
}

// ReadWorkerTranscript reads and decodes a worker's transcript.jsonl (resolving
// truncated fields from sibling transcript_full.jsonl) in read-only mode.
func ReadWorkerTranscript(appDataRoot, workerConvID string, afterStep, limit int) (WorkerTranscriptPage, error) {
	page := WorkerTranscriptPage{WorkerID: strings.TrimSpace(workerConvID)}
	path, ok := resolveWorkerTranscriptFile(appDataRoot, page.WorkerID)
	if !ok {
		return page, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = defaultTranscriptLimit
	}
	f, err := os.Open(path)
	if err != nil {
		return page, err
	}
	defer func() { _ = f.Close() }()

	var fileSize int64
	var headBuf [64]byte
	headLen := 0
	if info, serr := f.Stat(); serr == nil {
		fileSize = info.Size()
	}
	if fileSize > 0 {
		n, _ := f.ReadAt(headBuf[:], 0)
		headLen = n
	}

	decoder, closeDec := sessions.NewAntigravityStreamDecoderForFile(path)
	defer closeDec()

	var filtered []WorkerStepItem
	totalSteps := 0
	lastStep := -1
	var curOffset int64
	var recordedCPs []transcriptStepCheckpoint
	usedCheckpoint := false

	if cp, ok := lookupTranscriptPrefixCheckpoint(path, headBuf[:headLen], fileSize, afterStep); ok &&
		cp.offset > 0 && matchesFileTailAt(f, cp.offset, cp.tail32[:cp.tailLen]) {
		if _, serr := f.Seek(cp.offset, io.SeekStart); serr == nil {
			curOffset = cp.offset
			page.Model = cp.model
			page.Usage = cp.usage
			lastStep = cp.lastStep
			usedCheckpoint = true
		}
	}

	bp := transcriptScanBufPool.Get().(*[]byte)
	defer func() {
		if cap(*bp) <= 256<<10 {
			transcriptScanBufPool.Put(bp)
		}
	}()
	reader := transcriptReaderPool.Get().(*bufio.Reader)
	reader.Reset(f)
	defer func() {
		reader.Reset(nil)
		transcriptReaderPool.Put(reader)
	}()

	type workerUsageRaw struct {
		InputTokens     int64 `json:"input_tokens"`
		CacheReadTokens int64 `json:"cache_read_input_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
	}

	const cpStrideSteps = 512
	nextCPStep := cpStrideSteps
	lineScratch := (*bp)[:0]
	for {
		lineStart := curOffset
		rawLine, nextScratch, n, _, rerr := readBoundedJSONLLine(reader, lineScratch, maxBoardLineBytes)
		lineScratch = nextScratch
		curOffset += n
		if len(rawLine) == 0 {
			if rerr != nil {
				break
			}
			continue
		}
		stepIdx, hasStep := sessions.ExtractAntigravityStepIndexInt(rawLine)
		if !usedCheckpoint && hasStep && stepIdx >= nextCPStep {
			cp := transcriptStepCheckpoint{
				step:     stepIdx - 1,
				offset:   lineStart,
				model:    page.Model,
				usage:    page.Usage,
				lastStep: lastStep,
			}
			if lineStart >= 32 {
				if n, _ := f.ReadAt(cp.tail32[:], lineStart-32); n == 32 {
					cp.tailLen = 32
				}
			}
			recordedCPs = append(recordedCPs, cp)
			nextCPStep = ((stepIdx / cpStrideSteps) + 1) * cpStrideSteps
		}
		if hasStep {
			if stepIdx > lastStep {
				lastStep = stepIdx
			}
			if afterStep >= 0 && stepIdx <= afterStep {
				if page.Model == "" && bytes.Contains(rawLine, swarmModelKeyBytes) {
					var m struct {
						Model string `json:"model"`
					}
					if json.Unmarshal(rawLine, &m) == nil && m.Model != "" {
						page.Model = m.Model
					}
				}
				if bytes.Contains(rawLine, swarmUsageKeyBytes) || bytes.Contains(rawLine, swarmInputTokensKeyBytes) {
					var u struct {
						InputTokens     int64           `json:"input_tokens"`
						CacheReadTokens int64           `json:"cache_read_tokens"`
						OutputTokens    int64           `json:"output_tokens"`
						Usage           *workerUsageRaw `json:"usage"`
					}
					if json.Unmarshal(rawLine, &u) == nil {
						if u.Usage != nil {
							page.Usage.InputTokens += u.Usage.InputTokens
							page.Usage.CacheReadTokens += u.Usage.CacheReadTokens
							page.Usage.OutputTokens += u.Usage.OutputTokens
						} else if u.InputTokens > 0 || u.CacheReadTokens > 0 || u.OutputTokens > 0 {
							page.Usage.InputTokens += u.InputTokens
							page.Usage.CacheReadTokens += u.CacheReadTokens
							page.Usage.OutputTokens += u.OutputTokens
						}
					}
				}
				if rerr != nil {
					break
				}
				continue
			}
		}

		if (!hasStep || stepIdx == 0) && bytes.Contains(rawLine, swarmSysMsgKeyBytes) {
			var sysHdr struct {
				StepIndex int    `json:"step_index"`
				Type      string `json:"type"`
				Status    string `json:"status"`
				Content   string `json:"content"`
			}
			if json.Unmarshal(rawLine, &sysHdr) == nil && sysHdr.StepIndex == 0 && sysHdr.Type == "SYSTEM_MESSAGE" {
				if sysHdr.StepIndex > lastStep {
					lastStep = sysHdr.StepIndex
				}
				if afterStep >= 0 && sysHdr.StepIndex <= afterStep {
					if rerr != nil {
						break
					}
					continue
				}
				if brief := extractWorkerAssignment(sysHdr.Content); brief != "" {
					totalSteps++
					filtered = append(filtered, WorkerStepItem{
						StepIndex: 0,
						Kind:      "assignment",
						Role:      "system",
						Text:      brief,
						Status:    strings.ToLower(sysHdr.Status),
					})
				}
				if rerr != nil {
					break
				}
				continue
			}
		}

		var hdr struct {
			StepIndex int    `json:"step_index"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			ExitCode  *int   `json:"exit_code"`
		}
		if json.Unmarshal(rawLine, &hdr) != nil {
			if rerr != nil {
				break
			}
			continue
		}
		if hdr.StepIndex > lastStep {
			lastStep = hdr.StepIndex
		}
		if afterStep >= 0 && hdr.StepIndex <= afterStep {
			if rerr != nil {
				break
			}
			continue
		}
		msg := decoder(string(rawLine), "step")
		if msg == nil {
			if rerr != nil {
				break
			}
			continue
		}
		if msg.Model != "" && page.Model == "" {
			page.Model = msg.Model
		}
		if msg.Usage != nil {
			page.Usage.InputTokens += msg.Usage.InputTokens
			page.Usage.CacheReadTokens += msg.Usage.CacheReadInputTokens
			page.Usage.OutputTokens += msg.Usage.OutputTokens
		}
		for _, blk := range msg.Blocks {
			item := WorkerStepItem{
				StepIndex:   hdr.StepIndex,
				Role:        string(msg.Role),
				TimestampMs: msg.TimestampMs,
				Model:       msg.Model,
				Status:      strings.ToLower(hdr.Status),
			}
			switch blk.Type {
			case sessions.ChatBlockText:
				if blk.Presentation == "thinking" {
					item.Kind = "thinking"
					item.Thinking = blk.Text
				} else {
					item.Kind = "message"
					item.Text = blk.Text
				}
			case sessions.ChatBlockToolCall:
				item.Kind = "tool_call"
				item.CallID = blk.CallID
				item.ToolName = blk.Name
				if blk.Input != nil {
					if b, merr := json.Marshal(blk.Input); merr == nil {
						item.ToolInput = string(b)
					}
				}
			case sessions.ChatBlockToolResult:
				item.Kind = "tool_result"
				item.CallID = blk.CallID
				item.ToolOutput = blk.Output
				item.IsError = blk.IsError
				item.ExitCode = hdr.ExitCode
			default:
				continue
			}
			totalSteps++
			filtered = append(filtered, item)
		}
		if rerr != nil {
			break
		}
	}
	if cap(lineScratch) <= 256<<10 {
		*bp = lineScratch[:0]
	}
	if !usedCheckpoint && len(recordedCPs) > 0 && headLen > 0 {
		saveTranscriptPrefixCheckpoints(path, headBuf[:headLen], fileSize, recordedCPs)
	}

	page.TotalSteps = totalSteps
	page.LastStepIndex = lastStep
	if len(filtered) > limit {
		page.HasMore = true
		start := len(filtered) - limit
		minStart := max(0, start-32)
		for start > minStart && filtered[start].Kind == "tool_result" {
			start--
		}
		for start > minStart && filtered[start].Kind == "tool_call" &&
			filtered[start-1].Kind == "tool_call" &&
			filtered[start-1].StepIndex == filtered[start].StepIndex {
			start--
		}
		filtered = filtered[start:]
	}
	page.Items = filtered
	return page, nil
}

func extractWorkerAssignment(content string) string {
	const marker = "content="
	idx := strings.Index(content, marker)
	if idx < 0 {
		return ""
	}
	body := content[idx+len(marker):]
	if end := strings.Index(body, "</SYSTEM_MESSAGE>"); end >= 0 {
		body = body[:end]
	}
	return strings.TrimSpace(body)
}

func summarizeBrief(text, target string) string {
	s := strings.TrimSpace(text)
	prefix := "@" + target
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		s = strings.TrimSpace(s[len(prefix):])
	}
	return firstLinePreview(s, 120)
}

func synthesizeGoalLine(posts []Post) string {
	for _, p := range posts {
		if strings.EqualFold(p.Agent, "coordinator") {
			return firstLinePreview(p.Text, 140)
		}
	}
	return ""
}

func firstLinePreview(s string, maxRunes int) string {
	return truncateRunes(firstLine(s), maxRunes)
}

func decodeFileURI(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil {
			p, err := url.PathUnescape(u.Path)
			if err != nil {
				p = u.Path
			}
			s = p
		}
	}
	return s
}

func shortenWorkspaceURI(raw string) string {
	s := decodeFileURI(raw)
	if runtime.GOOS == "windows" && len(s) >= 3 && s[0] == '/' && s[2] == ':' {
		s = s[1:]
	}
	s = strings.ReplaceAll(s, `\`, "/")
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) <= 2 {
		return s
	}
	return "…/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func parseBoardTimestamp(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if len(s) == 19 {
		if s[10] == ' ' {
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
				return t.Unix()
			}
		} else if s[10] == 'T' {
			if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local); err == nil {
				return t.Unix()
			}
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Unix()
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func boardStartUnix(posts []Post, createdAt string) int64 {
	var first int64
	if created := parseBoardTimestamp(createdAt); created > 0 {
		first = created
	}
	for _, p := range posts {
		if p.UnixSec > 0 && (first == 0 || p.UnixSec < first) {
			first = p.UnixSec
		}
	}
	return first
}

func computeBoardDurationSec(posts []Post, createdAt string) int64 {
	first := boardStartUnix(posts, createdAt)
	var last int64
	for _, p := range posts {
		if p.UnixSec > last {
			last = p.UnixSec
		}
	}
	if first > 0 && last >= first {
		return last - first
	}
	return 0
}

func ElapsedDurationSec(snap Snapshot, seq int, live bool, now time.Time) int64 {
	first := boardStartUnix(snap.Posts, snap.CreatedAt)
	if live && snap.Status == StatusLive {
		if first > 0 && !now.IsZero() {
			elapsed := now.Unix() - first
			if elapsed > snap.DurationSec {
				return elapsed
			}
		}
		if snap.DurationSec > 0 {
			return snap.DurationSec
		}
		return 0
	}
	if !live && first > 0 && seq > 0 && seq < snap.TotalPosts {
		var last int64
		for i, p := range snap.Posts {
			postSeq := p.Seq
			if postSeq <= 0 {
				postSeq = i + 1
			}
			if postSeq <= seq && p.UnixSec > last {
				last = p.UnixSec
			}
		}
		if last >= first {
			return last - first
		}
		return 0
	}
	if snap.DurationSec > 0 {
		return snap.DurationSec
	}
	return 0
}

func isSafeIDSegment(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return false
		}
	}
	return strings.TrimRight(id, ". ") == id
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// FormatBoardPostTime renders HH:MM from a board post timestamp.
func FormatBoardPostTime(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 16 {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
			return t.Format("15:04")
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Local().Format("15:04")
		}
	}
	return s
}

// FormatDurationCompact renders durations like "558h 02m", "14m 22s", or "45s".
func FormatDurationCompact(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return strconv.FormatInt(h, 10) + "h " + pad2(m) + "m"
	}
	if m > 0 {
		return strconv.FormatInt(m, 10) + "m " + pad2(s) + "s"
	}
	return strconv.FormatInt(s, 10) + "s"
}

func pad2(v int64) string {
	if v < 10 {
		return "0" + strconv.FormatInt(v, 10)
	}
	return strconv.FormatInt(v, 10)
}
