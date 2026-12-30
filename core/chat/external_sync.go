package chat

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/chat/termback"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
)

const (
	defaultExternalSyncPollInterval = 2 * time.Second
	maxExternalSyncReadBytes        = 8 << 20
	externalSyncAnchorUserWindow    = 12
)

type externalTranscriptSyncState struct {
	providerKind      string
	providerSessionID string
	envID             string
	accountHome       string
	epoch             string
	transcriptPath    string
	fileVersion       *sessions.FileVersion
	lastJournalSeq    int64
	baselineOffset    int64
	baselineBoundary  []byte
	hasBaseline       bool
	lastTurnStartOff  int64
	lastTurnBoundary  []byte
	hasLastTurnStart  bool
	hasPendingTool    bool
	countedUsageIDs   map[string]struct{}
	lastCheckedAt     time.Time
}

type externalDecodedMsg struct {
	msg        sessions.ChatMessage
	lineOffset int64
}

type dbUserAnchor struct {
	itemID    string
	text      string
	norm      string
	createdAt time.Time
}

type dbTranscriptAnchor struct {
	totalContentItems      int
	dbUsers                []dbUserAnchor
	lastAsstText           string
	lastAsstNorm           string
	hasNonUserAfterLastUsr bool
	lastItemAt             time.Time
	lastContentIsExternal  bool
	lastExternalRecordID   string
	existingExtItems       map[string]existingExtItemInfo
	existingExtRecordIDs   map[string]struct{}
}

type existingExtItemInfo struct {
	payloadJSON string
	lifecycle   string
	blobLen     int
}

func (s *Service) externalSyncLockFor(sessionID string) *sync.Mutex {
	s.extSyncMu.Lock()
	defer s.extSyncMu.Unlock()
	if s.extSyncLocks == nil {
		s.extSyncLocks = make(map[string]*sync.Mutex)
	}
	mu := s.extSyncLocks[sessionID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.extSyncLocks[sessionID] = mu
	}
	return mu
}

func (s *Service) resetExternalSyncState(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" {
		return
	}
	s.extSyncMu.Lock()
	delete(s.extSyncStates, sid)
	s.extSyncMu.Unlock()
}

func (s *Service) effectiveExternalSyncPollInterval() time.Duration {
	if s != nil && s.opts.ExternalSyncPollInterval > 0 {
		return s.opts.ExternalSyncPollInterval
	}
	return defaultExternalSyncPollInterval
}

func (s *Service) ensureExternalSyncPoller(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || s.liveCtx == nil || s.isSessionClosed(sid) {
		return
	}
	s.extSyncMu.Lock()
	if s.extSyncPollers == nil {
		s.extSyncPollers = make(map[string]context.CancelFunc)
	}
	if _, exists := s.extSyncPollers[sid]; exists {
		s.extSyncMu.Unlock()
		return
	}
	pctx, cancel := context.WithCancel(s.liveCtx)
	s.extSyncPollers[sid] = cancel
	s.extSyncMu.Unlock()

	s.liveWG.Add(1)
	go func() {
		defer s.liveWG.Done()
		defer func() {
			s.extSyncMu.Lock()
			if cur, ok := s.extSyncPollers[sid]; ok {
				delete(s.extSyncPollers, sid)
				cur()
			}
			s.extSyncMu.Unlock()
		}()
		ticker := time.NewTicker(s.effectiveExternalSyncPollInterval())
		defer ticker.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-ticker.C:
				if !s.hasWireSubscribers(sid) || s.isSessionClosed(sid) {
					return
				}
				if s.isTurnRunning(sid) || s.hasActiveDispatch(sid) {
					continue
				}
				syncCtx, syncCancel := context.WithTimeout(pctx, 2*time.Second)
				_, _ = s.syncExternalTranscript(syncCtx, sid, true, true)
				syncCancel()
			}
		}
	}()
}

func (s *Service) stopExternalSyncPoller(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" {
		return
	}
	s.extSyncMu.Lock()
	cancel := s.extSyncPollers[sid]
	delete(s.extSyncPollers, sid)
	s.extSyncMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) stopAllExternalSyncPollers() {
	if s == nil {
		return
	}
	s.extSyncMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.extSyncPollers))
	for _, cancel := range s.extSyncPollers {
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	clear(s.extSyncPollers)
	s.extSyncMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Service) hasWireSubscribers(sessionID string) bool {
	if s == nil {
		return false
	}
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
	if st == nil {
		return false
	}
	st.emitMu.Lock()
	n := len(st.subscribers)
	st.emitMu.Unlock()
	return n > 0
}

func (s *Service) markExternalTranscriptBaseline(ctx context.Context, sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || ctx.Err() != nil {
		return
	}
	mu := s.externalSyncLockFor(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, state, err := s.journal.GetSessionAndState(ctx, sid)
	if err != nil || isSessionRecordClosed(sess) || strings.TrimSpace(sess.ProviderSessionID) == "" {
		s.resetExternalSyncState(sid)
		return
	}
	transcriptPath, err := s.resolveExternalTranscriptPath(ctx, sess)
	if err != nil || transcriptPath == "" {
		s.resetExternalSyncState(sid)
		return
	}
	ver, err := sessions.ReadFileVersion(transcriptPath)
	if err != nil {
		s.resetExternalSyncState(sid)
		return
	}
	boundary, _ := readBoundaryRaw(transcriptPath, ver.Size)
	st := &externalTranscriptSyncState{
		providerKind:      CanonicalProvider(sess.ProviderKind),
		providerSessionID: strings.TrimSpace(sess.ProviderSessionID),
		envID:             strings.TrimSpace(sess.EnvID),
		accountHome:       strings.TrimSpace(sess.AccountHome),
		epoch:             state.Epoch,
		transcriptPath:    transcriptPath,
		fileVersion:       &ver,
		lastJournalSeq:    state.LastSequence,
		baselineOffset:    ver.Size,
		baselineBoundary:  boundary,
		hasBaseline:       true,
		lastCheckedAt:     time.Now().UTC(),
	}
	s.extSyncMu.Lock()
	if s.extSyncStates == nil {
		s.extSyncStates = make(map[string]*externalTranscriptSyncState)
	}
	s.extSyncStates[sid] = st
	s.extSyncMu.Unlock()
}

func (s *Service) syncExternalTranscript(
	ctx context.Context,
	sessionID string,
	emitWire bool,
	skipWSL bool,
) (int, error) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || s.journal == nil || s.db == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || s.isSessionClosed(sid) || s.isTurnRunning(sid) || s.hasActiveDispatch(sid) {
		return 0, nil
	}

	mu := s.externalSyncLockFor(sid)
	mu.Lock()
	defer mu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sid) || s.isTurnRunning(sid) || s.hasActiveDispatch(sid) {
		return 0, nil
	}

	sess, state, err := s.journal.GetSessionAndState(ctx, sid)
	if err != nil || isSessionRecordClosed(sess) {
		return 0, nil
	}
	if strings.TrimSpace(state.ActiveTurnItemID) != "" || s.isOwnedByAnotherLiveProcess(ctx, sid) {
		return 0, nil
	}
	provSID := strings.TrimSpace(sess.ProviderSessionID)
	if provSID == "" {
		return 0, nil
	}
	family := termback.NormalizeAgent(sess.ProviderKind)
	if family == "" {
		return 0, nil
	}
	if skipWSL && s.isWSLSession(ctx, sess) {
		return 0, nil
	}

	startClearGen := s.sessionClearGen(sid)
	canonProv := CanonicalProvider(sess.ProviderKind)

	s.extSyncMu.Lock()
	prev := s.extSyncStates[sid]
	var prevCopy externalTranscriptSyncState
	hasPrev := prev != nil &&
		prev.providerKind == canonProv &&
		prev.providerSessionID == provSID &&
		prev.envID == strings.TrimSpace(sess.EnvID) &&
		prev.accountHome == strings.TrimSpace(sess.AccountHome) &&
		prev.epoch == state.Epoch
	if hasPrev {
		prevCopy = *prev
	}
	s.extSyncMu.Unlock()

	transcriptPath := ""
	if hasPrev && prevCopy.transcriptPath != "" {
		if !skipWSL || !wspath.IsWSLUNC(prevCopy.transcriptPath) {
			if _, statErr := os.Stat(prevCopy.transcriptPath); statErr == nil {
				transcriptPath = prevCopy.transcriptPath
			}
		}
	}
	if transcriptPath == "" {
		resolved, rerr := s.resolveExternalTranscriptPath(ctx, sess)
		if rerr != nil || resolved == "" {
			return 0, nil
		}
		if skipWSL && wspath.IsWSLUNC(resolved) {
			return 0, nil
		}
		transcriptPath = resolved
	}
	if wspath.IsWSLUNC(transcriptPath) {
		if err := termback.GuardWSLPath(ctx, transcriptPath, s.opts.WSLRunningChecker); err != nil {
			return 0, nil
		}
	}

	curVer, err := sessions.ReadFileVersion(transcriptPath)
	if err != nil {
		return 0, nil
	}
	if hasPrev && prevCopy.fileVersion != nil &&
		!sessions.FileVersionChanged(curVer, *prevCopy.fileVersion) &&
		prevCopy.lastJournalSeq == state.LastSequence &&
		!prevCopy.hasPendingTool {
		return 0, nil
	}

	useBaselineOnly := false
	readStartOffset := int64(0)
	if hasPrev && prevCopy.hasBaseline && prevCopy.baselineOffset > 0 {
		curBound, berr := sessions.BoundaryFingerprint(transcriptPath, prevCopy.baselineOffset)
		if berr == nil {
			_, replaced := sessions.DetectFileReplacement(
				curVer, prevCopy.fileVersion, prevCopy.baselineOffset, prevCopy.baselineBoundary, curBound,
			)
			if !replaced {
				useBaselineOnly = true
				readStartOffset = prevCopy.baselineOffset
			}
		}
	}
	useTurnFastPath := false
	if !useBaselineOnly && hasPrev && prevCopy.hasLastTurnStart &&
		prevCopy.lastJournalSeq == state.LastSequence &&
		prevCopy.lastTurnStartOff > 0 && curVer.Size >= prevCopy.lastTurnStartOff {
		curBound, berr := sessions.BoundaryFingerprint(transcriptPath, prevCopy.lastTurnStartOff)
		if berr == nil {
			_, replaced := sessions.DetectFileReplacement(
				curVer, prevCopy.fileVersion, prevCopy.lastTurnStartOff, prevCopy.lastTurnBoundary, curBound,
			)
			if !replaced {
				useTurnFastPath = true
				readStartOffset = prevCopy.lastTurnStartOff
			}
		}
	}

	decoded, err := readExternalTranscriptMessages(transcriptPath, family, readStartOffset)
	if err != nil {
		return 0, nil
	}

	anchor, err := s.loadDBTranscriptAnchor(ctx, sid, state.Epoch, state.ContextBoundary)
	if err != nil {
		return 0, nil
	}

	startIdx := 0
	if (!useBaselineOnly && !useTurnFastPath) || prevCopy.lastJournalSeq != state.LastSequence {
		startIdx = alignExternalTranscriptStart(anchor, decoded, state.ContextBoundary)
	}

	var toBuild []externalDecodedMsg
	if startIdx >= 0 && startIdx < len(decoded) {
		toBuild = decoded[startIdx:]
	}

	candidates, pendingTools := buildExternalJournalItems(sid, state.Epoch, provSID, toBuild)
	var changed []externalBuiltItem
	for _, cand := range candidates {
		if prevInfo, exists := anchor.existingExtItems[cand.item.ItemID]; exists {
			if prevInfo.payloadJSON == cand.item.PayloadJSON &&
				prevInfo.lifecycle == cand.item.LifecycleState &&
				prevInfo.blobLen == len(cand.item.OutputBlob) {
				continue
			}
		}
		changed = append(changed, cand)
	}

	countedIDs := make(map[string]struct{}, len(prevCopy.countedUsageIDs)+len(anchor.existingExtRecordIDs))
	for id := range prevCopy.countedUsageIDs {
		countedIDs[id] = struct{}{}
	}
	for id := range anchor.existingExtRecordIDs {
		countedIDs[id] = struct{}{}
	}

	usageJSON, usageMerged, newUsageIDs := s.buildExternalContextUsageJSON(
		ctx, sess, state.ContextUsageJSON, toBuild, countedIDs, len(changed) > 0 || anchor.lastContentIsExternal,
	)

	finalJournalSeq := state.LastSequence
	var wires []chatjournal.WireItem
	persistedUsage := ""
	if len(changed) > 0 {
		persisted, newSeq, builtWires := s.commitExternalItems(
			ctx, sid, state.Epoch, provSID, startClearGen, changed, usageJSON,
		)
		if !persisted {
			return 0, nil
		}
		finalJournalSeq = newSeq
		wires = builtWires
		persistedUsage = usageJSON
	} else if usageJSON != "" {
		if s.commitExternalUsageOnly(ctx, sid, state.Epoch, provSID, startClearGen, usageJSON) {
			persistedUsage = usageJSON
		}
	}
	if persistedUsage != "" {
		for _, id := range newUsageIDs {
			countedIDs[id] = struct{}{}
		}
		if usageMerged != nil {
			s.syncIdleLiveEntryUsage(sid, *usageMerged, persistedUsage)
		}
	}

	nextState := &externalTranscriptSyncState{
		providerKind:      canonProv,
		providerSessionID: provSID,
		envID:             strings.TrimSpace(sess.EnvID),
		accountHome:       strings.TrimSpace(sess.AccountHome),
		epoch:             state.Epoch,
		transcriptPath:    transcriptPath,
		fileVersion:       &curVer,
		lastJournalSeq:    finalJournalSeq,
		hasPendingTool:    pendingTools > 0,
		countedUsageIDs:   countedIDs,
		lastCheckedAt:     time.Now().UTC(),
	}
	if useBaselineOnly {
		nextState.hasBaseline = true
		nextState.baselineOffset = prevCopy.baselineOffset
		nextState.baselineBoundary = prevCopy.baselineBoundary
	}
	if off, ok := findLastUserTurnOffset(decoded); ok && off > 0 {
		if b, berr := readBoundaryRaw(transcriptPath, off); berr == nil {
			nextState.lastTurnStartOff = off
			nextState.lastTurnBoundary = b
			nextState.hasLastTurnStart = true
		}
	} else if useTurnFastPath {
		nextState.lastTurnStartOff = prevCopy.lastTurnStartOff
		nextState.lastTurnBoundary = prevCopy.lastTurnBoundary
		nextState.hasLastTurnStart = true
	}

	s.extSyncMu.Lock()
	if s.extSyncStates == nil {
		s.extSyncStates = make(map[string]*externalTranscriptSyncState)
	}
	s.extSyncStates[sid] = nextState
	s.extSyncMu.Unlock()

	if emitWire && (len(wires) > 0 || persistedUsage != "") &&
		!s.isSessionClosed(sid) && s.sessionClearGen(sid) == startClearGen {
		s.emitWireEventAtClearGen(sid, startClearGen, chatjournal.WireEvent{
			Type:             chatjournal.WireEventBatch,
			Epoch:            state.Epoch,
			Items:            wires,
			TurnRunning:      false,
			ContextUsageJSON: persistedUsage,
		})
	}
	return len(wires), nil
}

func (s *Service) isWSLSession(ctx context.Context, sess chatjournal.Session) bool {
	if resolveWSLDistro(sess.EnvID, "") != "" {
		return true
	}
	if strings.TrimSpace(sess.EnvID) == "" && strings.TrimSpace(sess.WorkspaceID) != "" {
		if wsEnv := s.lookupWorkspaceEnvID(ctx, sess.WorkspaceID); resolveWSLDistro(wsEnv, "") != "" {
			return true
		}
	}
	return false
}

func (s *Service) resolveExternalTranscriptPath(ctx context.Context, sess chatjournal.Session) (string, error) {
	if s.opts.ResolveExternalTranscript != nil {
		return s.opts.ResolveExternalTranscript(ctx, sess)
	}
	pid := strings.TrimSpace(sess.ProviderSessionID)
	if pid == "" {
		return "", nil
	}
	family := termback.NormalizeAgent(sess.ProviderKind)
	if family == "" {
		return "", nil
	}

	envID := strings.TrimSpace(sess.EnvID)
	if envID == "" && strings.TrimSpace(sess.WorkspaceID) != "" {
		envID = s.lookupWorkspaceEnvID(ctx, sess.WorkspaceID)
	}
	wslDistro := resolveWSLDistro(envID, "")
	cwd := strings.TrimSpace(sess.WorkspaceDir)
	accountHome := strings.TrimSpace(sess.AccountHome)
	var envMap map[string]string

	if s.opts.ResolveSessionLaunch != nil && (strings.HasPrefix(sess.ID, "bot-") || (accountHome == "" && wslDistro == "")) {
		ov := s.opts.ResolveSessionLaunch(ctx, sess, sess.ProviderKind)
		if wslDistro == "" && strings.TrimSpace(ov.WSLDistro) != "" {
			wslDistro = strings.TrimSpace(ov.WSLDistro)
		}
		if accountHome == "" && strings.TrimSpace(ov.AccountHome) != "" {
			accountHome = strings.TrimSpace(ov.AccountHome)
		}
		if cwd == "" && strings.TrimSpace(ov.CWD) != "" {
			cwd = strings.TrimSpace(ov.CWD)
		}
		if len(ov.Env) > 0 {
			envMap = ov.Env
		}
	}

	if family == "antigravity" {
		return s.resolveExternalAntigravityPath(ctx, pid, wslDistro, cwd, accountHome, envMap)
	}
	envMap = withProviderAccountHomeEnv(family, accountHome, envMap)

	home := ""
	var mapper workspace.PathMapper
	if wslDistro != "" {
		if s.opts.WSLRunningChecker == nil {
			return "", nil
		}
		running, err := s.opts.WSLRunningChecker.IsDistroRunning(ctx, wslDistro)
		if err != nil || !running {
			return "", nil
		}
		mapper = wspath.DefaultPathMapper(workspace.Host{
			Kind:   workspace.HostWSL,
			ID:     workspace.HostID(wslDistro),
			Distro: wslDistro,
		})
		if u, ok := wspath.ParseWSLUNC(cwd); ok && strings.EqualFold(u.Distro, wslDistro) {
			cwd = u.LinuxPath
		}
		home = inferExternalWSLHome(cwd, accountHome, envMap)
	} else {
		home, _ = os.UserHomeDir()
	}

	return termback.ResolveTranscriptPath(ctx, termback.ResolveOptions{
		Agent:       family,
		SessionID:   pid,
		CWD:         cwd,
		Home:        home,
		Environment: envMap,
		WSLDistro:   wslDistro,
		HostOnly:    wslDistro == "",
		WSLChecker:  s.opts.WSLRunningChecker,
		PathMapper:  mapper,
	})
}

func (s *Service) resolveExternalAntigravityPath(
	ctx context.Context,
	providerSessionID, wslDistro, cwd, accountHome string,
	envMap map[string]string,
) (string, error) {
	if wslDistro != "" {
		if s.opts.WSLRunningChecker == nil {
			return "", nil
		}
		running, err := s.opts.WSLRunningChecker.IsDistroRunning(ctx, wslDistro)
		if err != nil || !running {
			return "", nil
		}
		if runtime.GOOS != "windows" {
			return "", nil
		}
		mapper := wspath.DefaultPathMapper(workspace.Host{
			Kind:   workspace.HostWSL,
			ID:     workspace.HostID(wslDistro),
			Distro: wslDistro,
		})
		roots := candidateWSLAntigravityRoots(wslDistro, cwd, accountHome, envMap, mapper)
		for _, root := range roots {
			if p, ok := sessions.DiscoverAntigravityTranscript(root, providerSessionID); ok {
				return p, nil
			}
		}
		return "", nil
	}

	roots := candidateLocalAntigravityRoots(accountHome, envMap)
	for _, root := range roots {
		if p, ok := sessions.DiscoverAntigravityTranscript(root, providerSessionID); ok {
			return p, nil
		}
	}
	return "", nil
}

func candidateLocalAntigravityRoots(accountHome string, envMap map[string]string) []string {
	var roots []string
	seen := make(map[string]struct{})
	add := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		roots = append(roots, clean)
	}
	addGemini := func(base string) {
		clean := filepath.Clean(strings.TrimSpace(base))
		if clean == "" || clean == "." {
			return
		}
		lowBase := strings.ToLower(filepath.Base(clean))
		if lowBase == "antigravity-cli" || lowBase == "antigravity" {
			add(clean)
		}
		add(filepath.Join(clean, "antigravity-cli"))
		add(filepath.Join(clean, "antigravity"))
	}
	if strings.TrimSpace(accountHome) != "" {
		addGemini(accountHome)
	}
	if envDir := lookupEnvFold(envMap, "GEMINI_DIR"); envDir != "" {
		addGemini(envDir)
	}
	if envDir := strings.TrimSpace(os.Getenv("GEMINI_DIR")); envDir != "" {
		addGemini(envDir)
	}
	if envHome := lookupEnvFold(envMap, "USERPROFILE", "HOME"); envHome != "" {
		addGemini(filepath.Join(envHome, ".gemini"))
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		addGemini(filepath.Join(home, ".gemini"))
	}
	return roots
}

func candidateWSLAntigravityRoots(
	distro, cwd, accountHome string,
	envMap map[string]string,
	mapper workspace.PathMapper,
) []string {
	var roots []string
	seen := make(map[string]struct{})
	addNative := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		roots = append(roots, clean)
	}
	addPosixGemini := func(base string) {
		clean := strings.TrimRight(strings.TrimSpace(base), "/")
		if clean == "" || !strings.HasPrefix(clean, "/") {
			return
		}
		low := strings.ToLower(path.Base(clean))
		var cands []string
		if low == "antigravity-cli" || low == "antigravity" {
			cands = append(cands, clean)
		}
		cands = append(cands, clean+"/antigravity-cli", clean+"/antigravity")
		for _, c := range cands {
			if native, err := mapper.ToNative(c); err == nil && native != "" {
				addNative(native)
			}
		}
	}
	toPosix := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if u, ok := wspath.ParseWSLUNC(trimmed); ok && strings.EqualFold(u.Distro, distro) {
			return u.LinuxPath
		}
		if strings.HasPrefix(trimmed, "/") {
			return path.Clean(trimmed)
		}
		return ""
	}
	if p := toPosix(accountHome); p != "" {
		addPosixGemini(p)
	}
	if p := toPosix(lookupEnvFold(envMap, "GEMINI_DIR")); p != "" {
		addPosixGemini(p)
	}
	if home := inferExternalWSLHome(cwd, accountHome, envMap); home != "" {
		addPosixGemini(strings.TrimRight(home, "/") + "/.gemini")
	}
	return roots
}

func inferExternalWSLHome(cwd, accountHome string, envMap map[string]string) string {
	if h := strings.TrimSpace(lookupEnvFold(envMap, "HOME")); strings.HasPrefix(h, "/") && h != "/" {
		return path.Clean(h)
	}
	for _, cand := range []string{cwd, accountHome} {
		p := strings.TrimSpace(cand)
		if u, ok := wspath.ParseWSLUNC(p); ok {
			p = u.LinuxPath
		}
		if strings.HasPrefix(p, "/home/") {
			rest := strings.TrimPrefix(p, "/home/")
			if user, _, _ := strings.Cut(rest, "/"); user != "" && user != "." && user != ".." {
				return "/home/" + user
			}
		}
		if p == "/root" || strings.HasPrefix(p, "/root/") {
			return "/root"
		}
	}
	return ""
}

func withProviderAccountHomeEnv(family, accountHome string, envMap map[string]string) map[string]string {
	home := strings.TrimSpace(accountHome)
	if home == "" {
		return envMap
	}
	var key string
	switch family {
	case "claude":
		key = "CLAUDE_CONFIG_DIR"
	case "codex":
		key = "CODEX_HOME"
	case "pi", "omp":
		key = "PI_CODING_AGENT_DIR"
	case "grok":
		key = "GROK_HOME"
	case "copilot":
		key = "COPILOT_HOME"
	case "opencode":
		key = "XDG_DATA_HOME"
	default:
		return envMap
	}
	if lookupEnvFold(envMap, key) != "" {
		return envMap
	}
	out := make(map[string]string, len(envMap)+1)
	for k, v := range envMap {
		out[k] = v
	}
	out[key] = home
	return out
}

func lookupEnvFold(env map[string]string, keys ...string) string {
	for _, key := range keys {
		if v, ok := env[key]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		for k, v := range env {
			if strings.EqualFold(k, key) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func readBoundaryRaw(filePath string, offset int64) ([]byte, error) {
	if offset <= 0 {
		return nil, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	start := max(offset-sessions.BoundaryFingerprintBytes, 0)
	buf := make([]byte, offset-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

func readExternalTranscriptMessages(filePath, family string, startOffset int64) ([]externalDecodedMsg, error) {
	if family == "pi" {
		return readExternalPiTranscript(filePath)
	}
	var decode sessions.LineDecoder
	if family == "antigravity" {
		decode = sessions.NewAntigravityLineDecoderForFile(filePath)
	} else {
		decode = sessions.ChatDecoderForAgent(family)
	}
	if decode == nil {
		return nil, fmt.Errorf("unsupported transcript family %q", family)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	reader := bufio.NewReaderSize(f, 64<<10)
	offset := startOffset
	var out []externalDecodedMsg
	lineNum := 0

	for {
		lineStart := offset
		raw, nRead, oversized, rerr := readExactLineBytes(reader, maxExternalSyncReadBytes)
		if nRead > 0 {
			offset += nRead
			lineNum++
			if !oversized && len(raw) > 0 {
				line := strings.TrimSpace(string(raw))
				if line != "" {
					fallbackID := fmt.Sprintf("line:%d:%d", lineStart, lineNum)
					if msg := decode(line, fallbackID); msg != nil {
						out = append(out, externalDecodedMsg{msg: *msg, lineOffset: lineStart})
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, rerr
		}
	}
	return out, nil
}

func readExactLineBytes(r *bufio.Reader, maxBytes int) ([]byte, int64, bool, error) {
	var buf []byte
	var total int64
	oversized := false
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			total += int64(len(frag))
			if !oversized {
				if len(buf)+len(frag) > maxBytes {
					buf = nil
					oversized = true
				} else {
					buf = append(buf, frag...)
				}
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, total, oversized, err
		}
	}
}

func readExternalPiTranscript(filePath string) ([]externalDecodedMsg, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	collector := sessions.NewPiActiveBranchCollector()
	reader := bufio.NewReaderSize(f, 64<<10)
	var offset int64
	var pending []byte
	pendingStart := int64(0)
	dropping := false
	lineNum := 0
	for {
		part, isPrefix, rerr := reader.ReadLine()
		if len(part) > 0 || isPrefix || rerr == nil {
			if !dropping {
				if len(pending) == 0 {
					pendingStart = offset
				}
				if len(pending)+len(part) > maxExternalSyncReadBytes {
					pending = pending[:0]
					dropping = true
				} else {
					pending = append(pending, part...)
				}
			}
			offset += int64(len(part))
			if !isPrefix && rerr == nil {
				offset++
				lineNum++
				if !dropping && len(pending) > 0 {
					line := strings.TrimSpace(string(pending))
					if line != "" {
						_ = collector.Record(line, fmt.Sprintf("pi:%d", lineNum), pendingStart)
					}
				}
				pending = pending[:0]
				dropping = false
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, rerr
		}
	}
	msgs, err := collector.ActiveMessages()
	if err != nil {
		return nil, err
	}
	out := make([]externalDecodedMsg, len(msgs))
	for i, m := range msgs {
		out[i] = externalDecodedMsg{msg: m}
	}
	return out, nil
}

func (s *Service) loadDBTranscriptAnchor(
	ctx context.Context,
	sessionID, epoch string,
	contextBoundary int64,
) (dbTranscriptAnchor, error) {
	return s.loadDBTranscriptAnchorExcluding(ctx, sessionID, epoch, contextBoundary, "")
}

func (s *Service) loadDBTranscriptAnchorExcluding(
	ctx context.Context,
	sessionID, epoch string,
	contextBoundary int64,
	excludeItemID string,
) (dbTranscriptAnchor, error) {
	anchor := dbTranscriptAnchor{
		existingExtItems:     make(map[string]existingExtItemInfo),
		existingExtRecordIDs: make(map[string]struct{}),
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT item_id, kind, role, lifecycle_state, payload_json, LENGTH(output_blob), created_at
		FROM chat_items
		WHERE session_id = ? AND epoch = ? AND sequence > ?
		ORDER BY sequence ASC, ordinal ASC`,
		sessionID, epoch, contextBoundary,
	)
	if err != nil {
		return anchor, err
	}
	defer rows.Close()

	exclude := strings.TrimSpace(excludeItemID)
	for rows.Next() {
		var itemID, kind, role, lifecycle, payloadJSON, createdRaw string
		var blobLen sql.NullInt64
		if err := rows.Scan(&itemID, &kind, &role, &lifecycle, &payloadJSON, &blobLen, &createdRaw); err != nil {
			return anchor, err
		}
		if exclude != "" && itemID == exclude {
			continue
		}
		if strings.HasPrefix(itemID, "ext-") {
			anchor.existingExtItems[itemID] = existingExtItemInfo{
				payloadJSON: payloadJSON,
				lifecycle:   lifecycle,
				blobLen:     int(blobLen.Int64),
			}
			if recID := extractExternalRecordID(payloadJSON); recID != "" {
				anchor.existingExtRecordIDs[recID] = struct{}{}
			}
		}
		if kind == string(chatjournal.ItemKindTurn) ||
			kind == string(chatjournal.ItemKindStatus) ||
			kind == string(chatjournal.ItemKindApproval) ||
			kind == string(chatjournal.ItemKindQuestion) {
			continue
		}
		createdAt := chatjournal.ParseTime(createdRaw)
		anchor.totalContentItems++
		if !createdAt.IsZero() && createdAt.After(anchor.lastItemAt) {
			anchor.lastItemAt = createdAt
		}
		extRecID := extractExternalRecordID(payloadJSON)
		anchor.lastContentIsExternal = strings.HasPrefix(itemID, "ext-") && extRecID != ""
		if anchor.lastContentIsExternal {
			anchor.lastExternalRecordID = extRecID
		} else {
			anchor.lastExternalRecordID = ""
		}

		if kind == string(chatjournal.ItemKindMessage) && role == "user" {
			txt := extractJSONPayloadText(payloadJSON)
			anchor.dbUsers = append(anchor.dbUsers, dbUserAnchor{
				itemID:    itemID,
				text:      txt,
				norm:      normalizeSyncCompareText(txt),
				createdAt: createdAt,
			})
			anchor.lastAsstText = ""
			anchor.lastAsstNorm = ""
			anchor.hasNonUserAfterLastUsr = false
			continue
		}
		anchor.hasNonUserAfterLastUsr = true
		if kind == string(chatjournal.ItemKindMessage) && role == "assistant" {
			if txt := extractJSONPayloadText(payloadJSON); strings.TrimSpace(txt) != "" {
				anchor.lastAsstText = txt
				anchor.lastAsstNorm = normalizeSyncCompareText(txt)
			}
		}
	}
	return anchor, rows.Err()
}

func alignExternalTranscriptStart(
	anchor dbTranscriptAnchor,
	decoded []externalDecodedMsg,
	contextBoundary int64,
) int {
	if len(decoded) == 0 {
		return 0
	}
	if anchor.totalContentItems == 0 {
		if contextBoundary > 0 {
			return len(decoded)
		}
		return 0
	}

	if anchor.lastContentIsExternal && anchor.lastExternalRecordID != "" {
		for i := len(decoded) - 1; i >= 0; i-- {
			if decoded[i].msg.ID == anchor.lastExternalRecordID {
				return findTurnStartAtOrBefore(decoded, i)
			}
		}
	}

	var trUsers []int
	for i, d := range decoded {
		if d.msg.Role == sessions.ChatRoleUser {
			trUsers = append(trUsers, i)
		}
	}

	if len(anchor.dbUsers) > 0 && len(trUsers) > 0 {
		suffixStart := max(len(anchor.dbUsers)-externalSyncAnchorUserWindow, 0)
		suffix := anchor.dbUsers[suffixStart:]
		lastUser := suffix[len(suffix)-1]

		bestJ := -1
		bestMatches := -1
		bestAsstMatch := false
		bestTimeDelta := int64(1<<62 - 1)

		for j := 0; j < len(trUsers); j++ {
			uIdx := trUsers[j]
			if !syncTextMatches(lastUser.norm, normalizeSyncCompareText(extractChatMsgText(decoded[uIdx].msg))) {
				continue
			}
			matches := 1
			tj := j - 1
			for si := len(suffix) - 2; si >= 0 && tj >= 0; si-- {
				want := suffix[si].norm
				matched := false
				for look := 0; look < 3 && tj-look >= 0; look++ {
					candText := normalizeSyncCompareText(extractChatMsgText(decoded[trUsers[tj-look]].msg))
					if syncTextMatches(want, candText) {
						matches++
						tj = tj - look - 1
						matched = true
						break
					}
				}
				if !matched {
					break
				}
			}
			nextUIdx := len(decoded)
			if j+1 < len(trUsers) {
				nextUIdx = trUsers[j+1]
			}
			asstMatched := anchor.lastAsstNorm != "" &&
				findLastMatchingAssistantIdx(decoded, uIdx+1, nextUIdx, anchor.lastAsstNorm) >= 0

			timeDelta := int64(1<<62 - 1)
			if decoded[uIdx].msg.HasTimestamp && !lastUser.createdAt.IsZero() {
				d := decoded[uIdx].msg.TimestampMs - lastUser.createdAt.UnixMilli()
				if d < 0 {
					d = -d
				}
				timeDelta = d
			}

			better := false
			if bestJ == -1 {
				better = true
			} else if matches != bestMatches {
				better = matches > bestMatches
			} else if asstMatched != bestAsstMatch {
				better = asstMatched
			} else if timeDelta < bestTimeDelta && bestTimeDelta-timeDelta > 5000 {
				better = true
			}
			if better {
				bestJ = j
				bestMatches = matches
				bestAsstMatch = asstMatched
				bestTimeDelta = timeDelta
			}
		}

		if bestJ >= 0 {
			uIdx := trUsers[bestJ]
			nextUIdx := len(decoded)
			if bestJ+1 < len(trUsers) {
				nextUIdx = trUsers[bestJ+1]
			}
			if anchor.lastAsstNorm != "" {
				if aIdx := findLastMatchingAssistantIdx(decoded, uIdx+1, nextUIdx, anchor.lastAsstNorm); aIdx >= 0 {
					return aIdx + 1
				}
			}
			if !anchor.hasNonUserAfterLastUsr {
				return uIdx + 1
			}
			return nextUIdx
		}
	}

	if len(anchor.lastAsstNorm) >= 24 {
		if aIdx := findLastMatchingAssistantIdx(decoded, 0, len(decoded), anchor.lastAsstNorm); aIdx >= 0 {
			return aIdx + 1
		}
	}

	if !anchor.lastItemAt.IsZero() {
		cutoffMs := anchor.lastItemAt.UnixMilli() + 2000
		for _, uIdx := range trUsers {
			if decoded[uIdx].msg.HasTimestamp && decoded[uIdx].msg.TimestampMs > cutoffMs {
				return uIdx
			}
		}
	}

	return len(decoded)
}

func findTurnStartAtOrBefore(decoded []externalDecodedMsg, idx int) int {
	for i := idx; i >= 0; i-- {
		if decoded[i].msg.Role == sessions.ChatRoleUser {
			return i
		}
	}
	return idx
}

func findLastUserTurnOffset(decoded []externalDecodedMsg) (int64, bool) {
	for i := len(decoded) - 1; i >= 0; i-- {
		if decoded[i].msg.Role == sessions.ChatRoleUser && decoded[i].lineOffset > 0 {
			return decoded[i].lineOffset, true
		}
	}
	return 0, false
}

func findLastMatchingAssistantIdx(decoded []externalDecodedMsg, start, end int, wantNorm string) int {
	if wantNorm == "" {
		return -1
	}
	for i := end - 1; i >= start; i-- {
		m := decoded[i].msg
		if m.Role != sessions.ChatRoleAssistant {
			continue
		}
		cand := normalizeSyncCompareText(extractChatMsgText(m))
		if syncTextMatches(wantNorm, cand) {
			return i
		}
	}
	return -1
}

type externalBuiltItem struct {
	item chatjournal.Item
	wire chatjournal.WireItem
}

type externalPendingTool struct {
	itemIdx    int
	itemID     string
	turnID     string
	recordID   string
	callID     string
	toolName   string
	rawInput   json.RawMessage
	startedAt  time.Time
	completed  bool
	isError    bool
	filePath   string
	diffPatch  string
	added      int
	removed    int
	output     string
	durationMs int64
}

type externalTurnBuilder struct {
	turnID       string
	userItemID   string
	startedAt    time.Time
	completedAt  time.Time
	toolCount    int
	errorCount   int
	added        int
	removed      int
	files        []string
	fileSet      map[string]struct{}
	hasContent   bool
	toolByCallID map[string]*externalPendingTool
	pendingFIFO  []*externalPendingTool
}

func buildExternalJournalItems(
	sessionID, epoch, providerSessionID string,
	decoded []externalDecodedMsg,
) ([]externalBuiltItem, int) {
	if len(decoded) == 0 {
		return nil, 0
	}
	var built []externalBuiltItem
	var curTurn *externalTurnBuilder

	finalizeTurn := func(forceComplete bool) {
		if curTurn == nil || !curTurn.hasContent {
			return
		}
		if !forceComplete && len(curTurn.pendingFIFO) > 0 {
			return
		}
		for _, pt := range curTurn.pendingFIFO {
			if !pt.completed {
				updateBuiltToolItem(&built[pt.itemIdx], pt, "completed")
			}
		}
		completedAt := curTurn.completedAt
		if completedAt.IsZero() {
			completedAt = curTurn.startedAt
		}
		turnPayload := encodeTurnPayload(
			curTurn.turnID, curTurn.userItemID, curTurn.startedAt, completedAt,
			"completed", curTurn.toolCount, curTurn.errorCount, curTurn.added, curTurn.removed, curTurn.files,
		)
		built = append(built, externalBuiltItem{
			item: chatjournal.Item{
				SessionID:      sessionID,
				Epoch:          epoch,
				ItemID:         curTurn.turnID,
				Revision:       1,
				TurnItemID:     curTurn.turnID,
				Kind:           chatjournal.ItemKindTurn,
				LifecycleState: "completed",
				PayloadJSON:    turnPayload,
				CreatedAt:      curTurn.startedAt,
				UpdatedAt:      completedAt,
			},
			wire: chatjournal.WireItem{
				ItemID:         curTurn.turnID,
				Kind:           chatjournal.ItemKindTurn,
				TurnItemID:     curTurn.turnID,
				LifecycleState: "completed",
				PayloadJSON:    turnPayload,
				CreatedAt:      chatjournal.FormatTime(curTurn.startedAt),
				UpdatedAt:      chatjournal.FormatTime(completedAt),
			},
		})
	}

	ensureTurn := func(recID string, ts time.Time) {
		if curTurn != nil {
			return
		}
		tid := externalItemID("ext-turn", providerSessionID, recID, 0)
		curTurn = &externalTurnBuilder{
			turnID:       tid,
			startedAt:    ts,
			completedAt:  ts,
			fileSet:      make(map[string]struct{}),
			toolByCallID: make(map[string]*externalPendingTool),
		}
	}

	now := time.Now().UTC()
	for i, dm := range decoded {
		msg := dm.msg
		recID := strings.TrimSpace(msg.ID)
		if recID == "" {
			recID = fmt.Sprintf("idx:%d", i)
		}
		ts := now
		if msg.HasTimestamp && msg.TimestampMs > 0 {
			ts = time.UnixMilli(msg.TimestampMs).UTC()
		}

		if msg.Role == sessions.ChatRoleUser {
			text := extractChatMsgText(msg)
			if strings.TrimSpace(text) == "" {
				continue
			}
			finalizeTurn(true)
			tid := externalItemID("ext-turn", providerSessionID, recID, 0)
			uid := externalItemID("ext-u", providerSessionID, recID, 0)
			curTurn = &externalTurnBuilder{
				turnID:       tid,
				userItemID:   uid,
				startedAt:    ts,
				completedAt:  ts,
				fileSet:      make(map[string]struct{}),
				toolByCallID: make(map[string]*externalPendingTool),
			}
			payload := encodeExternalTextPayload(text, recID, ts, ts, 0)
			built = append(built, externalBuiltItem{
				item: chatjournal.Item{
					SessionID:      sessionID,
					Epoch:          epoch,
					ItemID:         uid,
					Revision:       1,
					TurnItemID:     tid,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "user",
					LifecycleState: "completed",
					PayloadJSON:    payload,
					CreatedAt:      ts,
					UpdatedAt:      ts,
				},
				wire: chatjournal.WireItem{
					ItemID:         uid,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "user",
					TurnItemID:     tid,
					LifecycleState: "completed",
					Text:           text,
					PayloadJSON:    payload,
					CreatedAt:      chatjournal.FormatTime(ts),
					UpdatedAt:      chatjournal.FormatTime(ts),
				},
			})
			continue
		}

		ensureTurn(recID, ts)
		if ts.After(curTurn.completedAt) {
			curTurn.completedAt = ts
		}

		var thinkingBlocks []sessions.ChatBlock
		var textBlocks []sessions.ChatBlock
		var toolCalls []sessions.ChatBlock
		var toolResults []sessions.ChatBlock
		for _, blk := range msg.Blocks {
			switch blk.Type {
			case sessions.ChatBlockText:
				if strings.TrimSpace(blk.Text) == "" {
					continue
				}
				if blk.Presentation == "thinking" || msg.Role == sessions.ChatRoleReasoning {
					thinkingBlocks = append(thinkingBlocks, blk)
				} else {
					textBlocks = append(textBlocks, blk)
				}
			case sessions.ChatBlockToolCall:
				toolCalls = append(toolCalls, blk)
			case sessions.ChatBlockToolResult:
				toolResults = append(toolResults, blk)
			}
		}

		for idx, blk := range thinkingBlocks {
			id := externalItemID("ext-think", providerSessionID, recID, idx)
			payload := encodeExternalTextPayload(blk.Text, recID, ts, ts, 0)
			curTurn.hasContent = true
			built = append(built, externalBuiltItem{
				item: chatjournal.Item{
					SessionID:      sessionID,
					Epoch:          epoch,
					ItemID:         id,
					Revision:       1,
					TurnItemID:     curTurn.turnID,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "reasoning",
					LifecycleState: "completed",
					PayloadJSON:    payload,
					CreatedAt:      ts,
					UpdatedAt:      ts,
				},
				wire: chatjournal.WireItem{
					ItemID:         id,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "reasoning",
					TurnItemID:     curTurn.turnID,
					LifecycleState: "completed",
					Text:           blk.Text,
					PayloadJSON:    payload,
					CreatedAt:      chatjournal.FormatTime(ts),
					UpdatedAt:      chatjournal.FormatTime(ts),
				},
			})
		}

		for idx, blk := range textBlocks {
			id := externalItemID("ext-asst", providerSessionID, recID, idx)
			payload := encodeExternalTextPayload(blk.Text, recID, ts, ts, 0)
			curTurn.hasContent = true
			built = append(built, externalBuiltItem{
				item: chatjournal.Item{
					SessionID:      sessionID,
					Epoch:          epoch,
					ItemID:         id,
					Revision:       1,
					TurnItemID:     curTurn.turnID,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "assistant",
					LifecycleState: "completed",
					PayloadJSON:    payload,
					CreatedAt:      ts,
					UpdatedAt:      ts,
				},
				wire: chatjournal.WireItem{
					ItemID:         id,
					Kind:           chatjournal.ItemKindMessage,
					Role:           "assistant",
					TurnItemID:     curTurn.turnID,
					LifecycleState: "completed",
					Text:           blk.Text,
					PayloadJSON:    payload,
					CreatedAt:      chatjournal.FormatTime(ts),
					UpdatedAt:      chatjournal.FormatTime(ts),
				},
			})
		}

		for idx, blk := range toolCalls {
			id := externalItemID("ext-tool", providerSessionID, recID, idx)
			var rawIn json.RawMessage
			if blk.Input != nil {
				if b, err := json.Marshal(blk.Input); err == nil {
					rawIn = b
				}
			}
			pt := &externalPendingTool{
				itemIdx:   len(built),
				itemID:    id,
				turnID:    curTurn.turnID,
				recordID:  recID,
				callID:    strings.TrimSpace(blk.CallID),
				toolName:  strings.TrimSpace(blk.Name),
				rawInput:  rawIn,
				startedAt: ts,
			}
			curTurn.hasContent = true
			curTurn.toolCount++
			if pt.callID != "" {
				curTurn.toolByCallID[pt.callID] = pt
			}
			curTurn.pendingFIFO = append(curTurn.pendingFIFO, pt)
			built = append(built, makeBuiltToolItem(sessionID, epoch, pt, "running"))
		}

		for idx, blk := range toolResults {
			var matched *externalPendingTool
			cid := strings.TrimSpace(blk.CallID)
			if cid != "" {
				if pt, ok := curTurn.toolByCallID[cid]; ok && !pt.completed {
					matched = pt
					delete(curTurn.toolByCallID, cid)
				}
			}
			if matched == nil && len(curTurn.pendingFIFO) > 0 {
				matched = curTurn.pendingFIFO[0]
				curTurn.pendingFIFO = curTurn.pendingFIFO[1:]
				if matched.callID != "" {
					delete(curTurn.toolByCallID, matched.callID)
				}
			} else if matched != nil {
				curTurn.pendingFIFO = removePendingTool(curTurn.pendingFIFO, matched)
			}

			filePath, diffPatch, added, removed := formatExternalEditPatch(blk.EditPatch)
			if matched != nil {
				matched.completed = true
				matched.output = blk.Output
				matched.isError = blk.IsError
				matched.filePath = filePath
				matched.diffPatch = diffPatch
				matched.added = added
				matched.removed = removed
				matched.durationMs = durationMillis(matched.startedAt, ts)
				lifecycle := "completed"
				if blk.IsError {
					lifecycle = "failed"
					curTurn.errorCount++
				}
				if filePath != "" {
					if _, seen := curTurn.fileSet[filePath]; !seen {
						curTurn.fileSet[filePath] = struct{}{}
						curTurn.files = append(curTurn.files, filePath)
					}
				}
				curTurn.added += added
				curTurn.removed += removed
				updateBuiltToolItem(&built[matched.itemIdx], matched, lifecycle)
				built[matched.itemIdx].item.UpdatedAt = ts
				built[matched.itemIdx].wire.UpdatedAt = chatjournal.FormatTime(ts)
			} else {
				id := externalItemID("ext-tres", providerSessionID, recID, idx)
				pt := &externalPendingTool{
					itemID:    id,
					turnID:    curTurn.turnID,
					recordID:  recID,
					toolName:  "tool",
					startedAt: ts,
					completed: true,
					isError:   blk.IsError,
					filePath:  filePath,
					diffPatch: diffPatch,
					added:     added,
					removed:   removed,
					output:    blk.Output,
				}
				lifecycle := "completed"
				if blk.IsError {
					lifecycle = "failed"
					curTurn.errorCount++
				}
				curTurn.hasContent = true
				curTurn.toolCount++
				built = append(built, makeBuiltToolItem(sessionID, epoch, pt, lifecycle))
			}
		}
	}

	pendingCount := 0
	if curTurn != nil {
		pendingCount = len(curTurn.pendingFIFO)
		finalizeTurn(false)
	}
	return built, pendingCount
}

func removePendingTool(list []*externalPendingTool, target *externalPendingTool) []*externalPendingTool {
	for i, pt := range list {
		if pt == target {
			return append(list[:i], list[i+1:]...)
		}
	}
	return list
}

func makeBuiltToolItem(sessionID, epoch string, pt *externalPendingTool, lifecycle string) externalBuiltItem {
	enc := encodeExternalToolPayload(pt, lifecycle)
	return externalBuiltItem{
		item: chatjournal.Item{
			SessionID:      sessionID,
			Epoch:          epoch,
			ItemID:         pt.itemID,
			Revision:       1,
			TurnItemID:     pt.turnID,
			Kind:           chatjournal.ItemKindToolCall,
			Role:           "tool",
			LifecycleState: lifecycle,
			PayloadJSON:    enc.payloadJSON,
			OutputBlob:     enc.outputBlob,
			CreatedAt:      pt.startedAt,
			UpdatedAt:      pt.startedAt,
		},
		wire: chatjournal.WireItem{
			ItemID:          pt.itemID,
			Kind:            chatjournal.ItemKindToolCall,
			Role:            "tool",
			TurnItemID:      pt.turnID,
			LifecycleState:  lifecycle,
			OutputTruncated: enc.outputTruncated,
			Text:            pt.toolName,
			OutputHead:      enc.previewOutput,
			ToolName:        pt.toolName,
			RawInput:        enc.rawInput,
			FilePath:        pt.filePath,
			DiffPatch:       enc.diffPatch,
			Added:           pt.added,
			Removed:         pt.removed,
			IsError:         pt.isError,
			DurationMs:      pt.durationMs,
			PayloadJSON:     enc.payloadJSON,
			CreatedAt:       chatjournal.FormatTime(pt.startedAt),
			UpdatedAt:       chatjournal.FormatTime(pt.startedAt),
		},
	}
}

func updateBuiltToolItem(dst *externalBuiltItem, pt *externalPendingTool, lifecycle string) {
	enc := encodeExternalToolPayload(pt, lifecycle)
	dst.item.LifecycleState = lifecycle
	dst.item.PayloadJSON = enc.payloadJSON
	dst.item.OutputBlob = enc.outputBlob
	dst.wire.LifecycleState = lifecycle
	dst.wire.OutputTruncated = enc.outputTruncated
	dst.wire.OutputHead = enc.previewOutput
	dst.wire.RawInput = enc.rawInput
	dst.wire.FilePath = pt.filePath
	dst.wire.DiffPatch = enc.diffPatch
	dst.wire.Added = pt.added
	dst.wire.Removed = pt.removed
	dst.wire.IsError = pt.isError
	dst.wire.DurationMs = pt.durationMs
	dst.wire.PayloadJSON = enc.payloadJSON
}

func encodeExternalToolPayload(pt *externalPendingTool, lifecycle string) encodedToolPayload {
	enc := encodeToolPayloadForStorage(toolPayloadInput{
		toolName:   pt.toolName,
		rawInput:   pt.rawInput,
		output:     pt.output,
		filePath:   pt.filePath,
		diffPatch:  pt.diffPatch,
		added:      pt.added,
		removed:    pt.removed,
		isError:    pt.isError,
		lifecycle:  lifecycle,
		durationMs: pt.durationMs,
	})
	if pt.recordID != "" {
		var m map[string]any
		if json.Unmarshal([]byte(enc.payloadJSON), &m) == nil && m != nil {
			m["ext_record_id"] = pt.recordID
			if b, err := json.Marshal(m); err == nil {
				enc.payloadJSON = string(b)
			}
		}
	}
	return enc
}

func formatExternalEditPatch(ep *sessions.ChatEditPatch) (filePath, patch string, added, removed int) {
	if ep == nil || len(ep.Hunks) == 0 {
		return "", "", 0, 0
	}
	var b strings.Builder
	for _, h := range ep.Hunks {
		if h.OldStart > 0 || h.NewStart > 0 || h.OldLines > 0 || h.NewLines > 0 {
			fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		}
		for _, line := range h.Lines {
			if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
				added++
			} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
				removed++
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(ep.FilePath), b.String(), added, removed
}

func (s *Service) commitExternalItems(
	ctx context.Context,
	sessionID, epoch, providerSessionID string,
	expectedClearGen uint64,
	built []externalBuiltItem,
	usageJSON string,
) (bool, int64, []chatjournal.WireItem) {
	if len(built) == 0 || ctx.Err() != nil {
		return false, 0, nil
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sessionID) ||
		s.isTurnRunning(sessionID) || s.hasActiveDispatch(sessionID) ||
		s.sessionClearGen(sessionID) != expectedClearGen {
		return false, 0, nil
	}
	sess, state, err := s.journal.GetSessionAndState(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) ||
		state.Epoch != epoch ||
		strings.TrimSpace(sess.ProviderSessionID) != providerSessionID ||
		strings.TrimSpace(state.ActiveTurnItemID) != "" {
		return false, 0, nil
	}

	nextSeq := state.LastSequence
	items := make([]chatjournal.Item, 0, len(built))
	wires := make([]chatjournal.WireItem, 0, len(built))
	for _, b := range built {
		it := b.item
		nextSeq++
		it.Ordinal = nextSeq
		it.Sequence = nextSeq
		items = append(items, it)
		wires = append(wires, b.wire)
	}
	if err := s.journal.UpsertItems(ctx, items); err != nil {
		return false, 0, nil
	}
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	if strings.TrimSpace(usageJSON) != "" {
		_, _ = s.db.ExecContext(
			ctx,
			`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
			 WHERE session_id = ? AND epoch = ?`,
			usageJSON, nowRaw, sessionID, epoch,
		)
	}
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_sessions SET updated_at = ? WHERE id = ? AND closed_at IS NULL`,
		nowRaw, sessionID,
	)
	return true, nextSeq, wires
}

func (s *Service) commitExternalUsageOnly(
	ctx context.Context,
	sessionID, epoch, providerSessionID string,
	expectedClearGen uint64,
	usageJSON string,
) bool {
	if strings.TrimSpace(usageJSON) == "" || ctx.Err() != nil {
		return false
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) ||
		s.isTurnRunning(sessionID) || s.hasActiveDispatch(sessionID) ||
		s.sessionClearGen(sessionID) != expectedClearGen {
		return false
	}
	sess, state, err := s.journal.GetSessionAndState(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) ||
		state.Epoch != epoch ||
		strings.TrimSpace(sess.ProviderSessionID) != providerSessionID ||
		strings.TrimSpace(state.ActiveTurnItemID) != "" {
		return false
	}
	if strings.TrimSpace(state.ContextUsageJSON) == strings.TrimSpace(usageJSON) {
		return false
	}
	_, err = s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
		 WHERE session_id = ? AND epoch = ?`,
		usageJSON, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch,
	)
	return err == nil
}

func (s *Service) buildExternalContextUsageJSON(
	ctx context.Context,
	sess chatjournal.Session,
	prevRaw string,
	toBuild []externalDecodedMsg,
	countedIDs map[string]struct{},
	allowUpdate bool,
) (string, *adapters.TokenUsage, []string) {
	if !allowUpdate || len(toBuild) == 0 {
		return "", nil, nil
	}
	var (
		hasAny                                   bool
		lastIn, lastCR, lastCW, lastOut, lastTot int64
		deltaIn, deltaCR, deltaCW, deltaOut      int64
		lastModel                                string
		newUsageIDs                              []string
	)
	seenInBatch := make(map[string]struct{})
	for i, dm := range toBuild {
		if m := strings.TrimSpace(dm.msg.Model); m != "" {
			lastModel = m
		}
		u := dm.msg.Usage
		if u == nil {
			continue
		}
		normIn, normOut, normTot := adapters.NormalizeUsageCounts(
			u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, 0, 0, true,
		)
		if normTot <= 0 && normIn <= 0 && normOut <= 0 && u.CacheReadInputTokens <= 0 && u.CacheCreationInputTokens <= 0 {
			continue
		}
		hasAny = true
		lastIn = normIn
		lastCR = max(u.CacheReadInputTokens, 0)
		lastCW = max(u.CacheCreationInputTokens, 0)
		lastOut = normOut
		lastTot = normTot

		recID := strings.TrimSpace(dm.msg.ID)
		if recID == "" {
			recID = fmt.Sprintf("idx:%d", i)
		}
		if _, already := countedIDs[recID]; !already {
			if _, dup := seenInBatch[recID]; !dup {
				seenInBatch[recID] = struct{}{}
				newUsageIDs = append(newUsageIDs, recID)
				deltaIn += normIn
				deltaCR += max(u.CacheReadInputTokens, 0)
				deltaCW += max(u.CacheCreationInputTokens, 0)
				deltaOut += normOut
			}
		}
	}
	if !hasAny {
		return "", nil, nil
	}

	var prev adapters.TokenUsage
	hasPrev := false
	if clean := strings.TrimSpace(prevRaw); clean != "" {
		if json.Unmarshal([]byte(clean), &prev) == nil {
			hasPrev = true
		}
	}
	merged := prev
	merged.InputTokens = lastIn
	merged.CacheReadTokens = lastCR
	merged.CacheWriteTokens = lastCW
	merged.OutputTokens = lastOut
	merged.TotalTokens = lastTot
	merged.ContextReset = false
	merged.ResetContext = false
	merged.UsageKey = ""

	if merged.ContextWindow <= 0 {
		model := lastModel
		if model == "" {
			model = s.loadSessionOptions(ctx, sess.ID).Model
		}
		if cached, ok := s.lookupCachedModel(ctx, sess, model); ok && cached.ContextWindow > 0 {
			merged.ContextWindow = adapters.EffectiveProviderContextWindow(sess.ProviderKind, int64(cached.ContextWindow))
		}
	} else {
		merged.ContextWindow = adapters.EffectiveProviderContextWindow(sess.ProviderKind, merged.ContextWindow)
	}

	if merged.InstructionsTokens > 0 {
		merged.ConversationTokens = max(merged.TotalTokens-merged.InstructionsTokens, 0)
	} else {
		merged.ConversationTokens = merged.TotalTokens
	}

	baseIn := prev.SessionInputTokens
	if baseIn <= 0 {
		baseIn = prev.InputTokens
	}
	baseCR := prev.SessionCacheReadTokens
	if baseCR <= 0 {
		baseCR = prev.CacheReadTokens
	}
	baseCW := prev.SessionCacheWriteTokens
	if baseCW <= 0 {
		baseCW = prev.CacheWriteTokens
	}
	baseOut := prev.SessionOutputTokens
	if baseOut <= 0 {
		baseOut = prev.OutputTokens
	}
	if len(newUsageIDs) > 0 || !hasPrev {
		merged.SessionInputTokens = max(baseIn, 0) + deltaIn
		merged.SessionCacheReadTokens = max(baseCR, 0) + deltaCR
		merged.SessionCacheWriteTokens = max(baseCW, 0) + deltaCW
		merged.SessionOutputTokens = max(baseOut, 0) + deltaOut
	}
	if denom := lastIn + lastCR + lastCW; denom > 0 {
		merged.CacheHitPct = float64(lastCR) * 100.0 / float64(denom)
		merged.HasCacheHitPct = true
	}

	if hasPrev && !usageCountersChanged(prev, merged) {
		return "", nil, newUsageIDs
	}
	raw, err := json.Marshal(&merged)
	if err != nil {
		return "", nil, nil
	}
	return string(raw), &merged, newUsageIDs
}

func (s *Service) mergeReplayUsageJSON(
	ctx context.Context,
	sess chatjournal.Session,
	prevRaw string,
	replayUsage *adapters.TokenUsage,
) (string, *adapters.TokenUsage) {
	if replayUsage == nil {
		return "", nil
	}
	var prev adapters.TokenUsage
	hasPrev := false
	if clean := strings.TrimSpace(prevRaw); clean != "" {
		if json.Unmarshal([]byte(clean), &prev) == nil {
			hasPrev = true
		}
	}
	merged := prev
	if replayUsage.TotalTokens > 0 {
		merged.TotalTokens = replayUsage.TotalTokens
	}
	if replayUsage.InputTokens > 0 {
		merged.InputTokens = replayUsage.InputTokens
	}
	if replayUsage.OutputTokens > 0 {
		merged.OutputTokens = replayUsage.OutputTokens
	}
	if replayUsage.CacheReadTokens > 0 {
		merged.CacheReadTokens = replayUsage.CacheReadTokens
	}
	if replayUsage.CacheWriteTokens > 0 {
		merged.CacheWriteTokens = replayUsage.CacheWriteTokens
	}
	if replayUsage.ContextWindow > 0 {
		merged.ContextWindow = adapters.EffectiveProviderContextWindow(sess.ProviderKind, replayUsage.ContextWindow)
	} else if merged.ContextWindow <= 0 {
		model := s.loadSessionOptions(ctx, sess.ID).Model
		if cached, ok := s.lookupCachedModel(ctx, sess, model); ok && cached.ContextWindow > 0 {
			merged.ContextWindow = adapters.EffectiveProviderContextWindow(sess.ProviderKind, int64(cached.ContextWindow))
		}
	}
	if replayUsage.InstructionsTokens > 0 {
		merged.InstructionsTokens = replayUsage.InstructionsTokens
	}
	if merged.InstructionsTokens > 0 && merged.TotalTokens > 0 {
		merged.ConversationTokens = max(merged.TotalTokens-merged.InstructionsTokens, 0)
	} else if replayUsage.ConversationTokens > 0 {
		merged.ConversationTokens = replayUsage.ConversationTokens
	} else if merged.TotalTokens > 0 {
		merged.ConversationTokens = merged.TotalTokens
	}
	if denom := merged.InputTokens + merged.CacheReadTokens + merged.CacheWriteTokens; denom > 0 {
		merged.CacheHitPct = float64(merged.CacheReadTokens) * 100.0 / float64(denom)
		merged.HasCacheHitPct = true
	}
	merged.ContextReset = false
	merged.ResetContext = false
	merged.UsageKey = ""
	if hasPrev && !usageCountersChanged(prev, merged) {
		return "", nil
	}
	raw, err := json.Marshal(&merged)
	if err != nil {
		return "", nil
	}
	return string(raw), &merged
}

func (s *Service) syncIdleLiveEntryUsage(sessionID string, merged adapters.TokenUsage, usageJSON string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || usageJSON == "" {
		return
	}
	s.liveMu.Lock()
	if entry := s.liveSessions[sessionID]; entry != nil {
		entry.lastUsageJSON = usageJSON
		entry.lastPersistedUsage = merged
		entry.lastPersistedUsageJSON = usageJSON
		entry.lastPersistedUsageAt = time.Now()
		if merged.TotalTokens > 0 {
			entry.lastTotalTokens = merged.TotalTokens
		}
		if merged.ContextWindow > 0 {
			entry.contextWindow = merged.ContextWindow
		}
		if merged.InstructionsTokens > 0 {
			entry.instructionsTokens = merged.InstructionsTokens
		}
		entry.usageSeeded = false
		entry.usageLedger = sessionUsageLedger{}
	}
	s.liveMu.Unlock()
}

func externalItemID(prefix, providerSessionID, recordID string, subIdx int) string {
	sum := sha256.Sum256([]byte(providerSessionID + "\x00" + recordID + "\x00" + fmt.Sprintf("%d", subIdx)))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

func encodeExternalTextPayload(text, recordID string, startedAt, completedAt time.Time, durationMs int64) string {
	payload := struct {
		Text        string `json:"text"`
		StartedAt   string `json:"startedAt,omitempty"`
		CompletedAt string `json:"completedAt,omitempty"`
		DurationMs  int64  `json:"durationMs,omitempty"`
		ExtRecordID string `json:"ext_record_id,omitempty"`
	}{
		Text:        text,
		StartedAt:   chatjournal.FormatTime(startedAt),
		CompletedAt: chatjournal.FormatTime(completedAt),
		DurationMs:  durationMs,
		ExtRecordID: recordID,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func extractJSONPayloadText(payloadJSON string) string {
	var p struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(payloadJSON), &p) == nil {
		return p.Text
	}
	return ""
}

func extractExternalRecordID(payloadJSON string) string {
	var p struct {
		ExtRecordID string `json:"ext_record_id"`
	}
	if json.Unmarshal([]byte(payloadJSON), &p) == nil {
		return strings.TrimSpace(p.ExtRecordID)
	}
	return ""
}

func extractChatMsgText(msg sessions.ChatMessage) string {
	var parts []string
	for _, blk := range msg.Blocks {
		if blk.Type == sessions.ChatBlockText && blk.Presentation != "thinking" && strings.TrimSpace(blk.Text) != "" {
			parts = append(parts, blk.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func normalizeSyncCompareText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func syncTextMatches(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	minLen := min(len(ra), len(rb))
	if minLen >= 160 && string(ra[:160]) == string(rb[:160]) {
		return true
	}
	if utf8.RuneCountInString(a) >= 40 && strings.HasPrefix(b, a) {
		return true
	}
	if utf8.RuneCountInString(b) >= 40 && strings.HasPrefix(a, b) {
		return true
	}
	return false
}

func (s *Service) applyLiveHistoryReplay(
	ctx context.Context,
	sessionID, fallbackEpoch, providerSessionID, beforeItemID string,
	replayMsgs []adapters.HistoryReplayMessage,
	replayUsage *adapters.TokenUsage,
) int {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || (len(replayMsgs) == 0 && replayUsage == nil) || s.journal == nil || s.db == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || s.isSessionClosed(sid) {
		return 0
	}

	mu := s.externalSyncLockFor(sid)
	mu.Lock()
	defer mu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sid) {
		return 0
	}
	sess, state, err := s.journal.GetSessionAndState(ctx, sid)
	if err != nil || isSessionRecordClosed(sess) {
		return 0
	}
	epoch := state.Epoch
	if epoch == "" {
		epoch = fallbackEpoch
	}
	provSID := strings.TrimSpace(providerSessionID)
	if provSID == "" {
		provSID = strings.TrimSpace(sess.ProviderSessionID)
	}
	if provSID == "" {
		provSID = sid
	}
	startClearGen := s.sessionClearGen(sid)

	usageJSON, usageMerged := s.mergeReplayUsageJSON(ctx, sess, state.ContextUsageJSON, replayUsage)

	var changed []externalBuiltItem
	decoded := decodedFromHistoryReplay(replayMsgs)
	if len(decoded) > 0 {
		anchor, aerr := s.loadDBTranscriptAnchorExcluding(ctx, sid, epoch, state.ContextBoundary, beforeItemID)
		if aerr == nil {
			startIdx := alignExternalTranscriptStart(anchor, decoded, state.ContextBoundary)
			if startIdx >= 0 && startIdx < len(decoded) {
				candidates, _ := buildExternalJournalItems(sid, epoch, provSID, decoded[startIdx:])
				for _, cand := range candidates {
					if prevInfo, exists := anchor.existingExtItems[cand.item.ItemID]; exists {
						if prevInfo.payloadJSON == cand.item.PayloadJSON &&
							prevInfo.lifecycle == cand.item.LifecycleState &&
							prevInfo.blobLen == len(cand.item.OutputBlob) {
							continue
						}
					}
					changed = append(changed, cand)
				}
			}
		}
	}
	if len(changed) == 0 && usageJSON == "" {
		return 0
	}

	var (
		ok         bool
		removedIDs []string
		wires      []chatjournal.WireItem
	)
	if len(changed) > 0 {
		ok, removedIDs, wires = s.commitExternalReplayItems(
			ctx, sid, epoch, startClearGen, strings.TrimSpace(beforeItemID), changed, usageJSON,
		)
	} else if usageJSON != "" {
		ok = s.commitExternalReplayUsageOnly(ctx, sid, epoch, startClearGen, usageJSON)
	}
	if !ok {
		return 0
	}
	if usageJSON != "" && usageMerged != nil {
		s.syncIdleLiveEntryUsage(sid, *usageMerged, usageJSON)
	}
	if !s.isSessionClosed(sid) && s.sessionClearGen(sid) == startClearGen && (len(wires) > 0 || usageJSON != "") {
		s.emitWireEventAtClearGen(sid, startClearGen, chatjournal.WireEvent{
			Type:             chatjournal.WireEventBatch,
			Epoch:            epoch,
			RemovedItemIDs:   removedIDs,
			Items:            wires,
			TurnRunning:      s.isTurnRunning(sid) || s.hasActiveDispatch(sid),
			ContextUsageJSON: usageJSON,
		})
	}
	return len(changed)
}

func decodedFromHistoryReplay(replayMsgs []adapters.HistoryReplayMessage) []externalDecodedMsg {
	out := make([]externalDecodedMsg, 0, len(replayMsgs))
	for i, rm := range replayMsgs {
		id := strings.TrimSpace(rm.ID)
		if id == "" {
			id = fmt.Sprintf("replay:%d", i+1)
		}
		role := sessions.ChatRoleAssistant
		switch strings.ToLower(strings.TrimSpace(rm.Role)) {
		case "user":
			role = sessions.ChatRoleUser
		case "reasoning":
			role = sessions.ChatRoleReasoning
		case "tool":
			role = sessions.ChatRoleTool
		}
		var blocks []sessions.ChatBlock
		for bIdx, blk := range rm.Blocks {
			switch blk.Type {
			case "thinking":
				if strings.TrimSpace(blk.Text) != "" {
					blocks = append(blocks, sessions.ChatBlock{
						Type:         sessions.ChatBlockText,
						Text:         blk.Text,
						Presentation: "thinking",
					})
				}
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					blocks = append(blocks, sessions.ChatBlock{
						Type: sessions.ChatBlockText,
						Text: blk.Text,
					})
				}
			case "tool_call":
				cid := strings.TrimSpace(blk.CallID)
				if cid == "" {
					cid = fmt.Sprintf("%s:%d", id, bIdx)
				}
				var inputAny any
				if len(blk.RawInput) > 0 {
					_ = json.Unmarshal(blk.RawInput, &inputAny)
				}
				blocks = append(blocks, sessions.ChatBlock{
					Type:   sessions.ChatBlockToolCall,
					Name:   blk.ToolName,
					Input:  inputAny,
					CallID: cid,
				})
				if blk.Output != "" || blk.DiffPatch != "" || blk.FilePath != "" || blk.IsError {
					var ep *sessions.ChatEditPatch
					if blk.DiffPatch != "" || blk.FilePath != "" {
						ep = editPatchFromUnified(blk.FilePath, blk.DiffPatch)
					}
					blocks = append(blocks, sessions.ChatBlock{
						Type:      sessions.ChatBlockToolResult,
						CallID:    cid,
						Output:    blk.Output,
						IsError:   blk.IsError,
						EditPatch: ep,
					})
				}
			case "tool_result":
				blocks = append(blocks, sessions.ChatBlock{
					Type:    sessions.ChatBlockToolResult,
					CallID:  strings.TrimSpace(blk.CallID),
					Output:  blk.Output,
					IsError: blk.IsError,
				})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		msg := sessions.ChatMessage{
			ID:           id,
			Role:         role,
			Blocks:       blocks,
			TimestampMs:  rm.TimestampMs,
			HasTimestamp: rm.TimestampMs > 0,
			Source:       sessions.ChatSourceTranscript,
		}
		out = append(out, externalDecodedMsg{msg: msg})
	}
	return out
}

func editPatchFromUnified(filePath, diffPatch string) *sessions.ChatEditPatch {
	if strings.TrimSpace(filePath) == "" && strings.TrimSpace(diffPatch) == "" {
		return nil
	}
	ep := &sessions.ChatEditPatch{FilePath: strings.TrimSpace(filePath)}
	if strings.TrimSpace(diffPatch) != "" {
		lines := strings.Split(strings.TrimRight(strings.ReplaceAll(diffPatch, "\r\n", "\n"), "\n"), "\n")
		ep.Hunks = []sessions.ChatEditHunk{{Lines: lines}}
	}
	return ep
}

func (s *Service) commitExternalReplayItems(
	ctx context.Context,
	sessionID, epoch string,
	expectedClearGen uint64,
	beforeItemID string,
	built []externalBuiltItem,
	usageJSON string,
) (bool, []string, []chatjournal.WireItem) {
	if len(built) == 0 || ctx.Err() != nil {
		return false, nil, nil
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != expectedClearGen {
		return false, nil, nil
	}
	sess, state, err := s.journal.GetSessionAndState(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) || state.Epoch != epoch {
		return false, nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, nil
	}
	defer func() { _ = tx.Rollback() }()

	var (
		insertStartSeq = state.LastSequence + 1
		finalMaxSeq    = state.LastSequence + int64(len(built))
		removedIDs     []string
		shiftedWire    *chatjournal.WireItem
	)
	if beforeItemID != "" {
		var (
			bSeq, bOrd                           int64
			bTurn, bKind, bRole, bLife, bPayload string
			bCreated, bUpdated                   string
		)
		scanErr := tx.QueryRowContext(ctx, `
			SELECT sequence, ordinal, COALESCE(turn_item_id, ''), kind, role,
			       lifecycle_state, payload_json, created_at, updated_at
			FROM chat_items
			WHERE session_id = ? AND epoch = ? AND item_id = ?`,
			sessionID, epoch, beforeItemID,
		).Scan(&bSeq, &bOrd, &bTurn, &bKind, &bRole, &bLife, &bPayload, &bCreated, &bUpdated)
		if scanErr == nil && bSeq == state.LastSequence {
			newBeforeSeq := bSeq + int64(len(built))
			if _, uerr := tx.ExecContext(ctx, `
				UPDATE chat_items SET ordinal = ?, sequence = ?
				WHERE session_id = ? AND epoch = ? AND item_id = ?`,
				newBeforeSeq, newBeforeSeq, sessionID, epoch, beforeItemID,
			); uerr != nil {
				return false, nil, nil
			}
			insertStartSeq = bSeq
			finalMaxSeq = newBeforeSeq
			removedIDs = []string{beforeItemID}
			shiftedWire = &chatjournal.WireItem{
				ItemID:         beforeItemID,
				Kind:           chatjournal.ItemKind(bKind),
				Role:           bRole,
				TurnItemID:     bTurn,
				LifecycleState: bLife,
				Text:           extractJSONPayloadText(bPayload),
				PayloadJSON:    bPayload,
				CreatedAt:      bCreated,
				UpdatedAt:      bUpdated,
			}
		}
	}

	const upsertSQL = `
		INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
			kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
			payload_json, output_blob, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, epoch, item_id) DO UPDATE SET
			revision = chat_items.revision + 1,
			turn_item_id = excluded.turn_item_id,
			kind = excluded.kind,
			role = excluded.role,
			lifecycle_state = excluded.lifecycle_state,
			payload_json = excluded.payload_json,
			output_blob = excluded.output_blob,
			updated_at = excluded.updated_at`

	now := time.Now().UTC()
	nowRaw := chatjournal.FormatTime(now)
	wires := make([]chatjournal.WireItem, 0, len(built)+1)
	invalidateOutline := false
	for i, b := range built {
		seq := insertStartSeq + int64(i)
		it := b.item
		if it.CreatedAt.IsZero() {
			it.CreatedAt = now
		}
		if it.UpdatedAt.IsZero() {
			it.UpdatedAt = now
		}
		if _, err := tx.ExecContext(ctx, upsertSQL,
			it.SessionID, it.Epoch, it.ItemID, seq, 1, seq,
			chatjournal.NullableText(it.TurnItemID), string(it.Kind), it.Role,
			chatjournal.NullableText(it.ProducerAgentID), chatjournal.NullableText(it.ProducerParentRef),
			it.LifecycleState, it.PayloadJSON, it.OutputBlob,
			chatjournal.FormatTime(it.CreatedAt), chatjournal.FormatTime(it.UpdatedAt),
		); err != nil {
			return false, nil, nil
		}
		if it.Kind == chatjournal.ItemKindMessage && it.Role == "user" {
			invalidateOutline = true
		}
		wires = append(wires, b.wire)
	}
	if invalidateOutline || shiftedWire != nil {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_outline_cache WHERE session_id = ? AND epoch = ?`,
			sessionID, epoch,
		); err != nil {
			return false, nil, nil
		}
	}
	if strings.TrimSpace(usageJSON) != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state
			SET last_sequence = MAX(last_sequence, ?), context_usage_json = ?, last_activity_at = ?
			WHERE session_id = ? AND epoch = ?`,
			finalMaxSeq, usageJSON, nowRaw, sessionID, epoch,
		); err != nil {
			return false, nil, nil
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state
			SET last_sequence = MAX(last_sequence, ?), last_activity_at = ?
			WHERE session_id = ? AND epoch = ?`,
			finalMaxSeq, nowRaw, sessionID, epoch,
		); err != nil {
			return false, nil, nil
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_sessions SET updated_at = ? WHERE id = ? AND closed_at IS NULL`,
		nowRaw, sessionID,
	); err != nil {
		return false, nil, nil
	}
	if err := tx.Commit(); err != nil {
		return false, nil, nil
	}
	if shiftedWire != nil {
		wires = append(wires, *shiftedWire)
	}
	return true, removedIDs, wires
}

func (s *Service) commitExternalReplayUsageOnly(
	ctx context.Context,
	sessionID, epoch string,
	expectedClearGen uint64,
	usageJSON string,
) bool {
	if strings.TrimSpace(usageJSON) == "" || ctx.Err() != nil {
		return false
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != expectedClearGen {
		return false
	}
	sess, state, err := s.journal.GetSessionAndState(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) || state.Epoch != epoch {
		return false
	}
	if strings.TrimSpace(state.ContextUsageJSON) == strings.TrimSpace(usageJSON) {
		return false
	}
	_, err = s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
		 WHERE session_id = ? AND epoch = ?`,
		usageJSON, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch,
	)
	return err == nil
}
