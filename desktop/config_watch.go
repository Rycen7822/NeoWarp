package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	termshell "github.com/Rycen7822/NeoWarp/runtime/terminal/shell"
	"github.com/egoist/mygo/ui"
)

const (
	defaultConfigWatchPeriod    = 2500 * time.Millisecond
	defaultConfigWatchMaxPeriod = 10 * time.Second
	defaultConfigWatchDebounce  = 150 * time.Millisecond
)

type fileBackedStore interface {
	Path() string
}

type watchedFileState struct {
	path    string
	modTime time.Time
	size    int64
	hash    string
	known   bool
}

func fileSHA256Hex(path string) (string, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		if err == nil {
			err = os.ErrNotExist
		}
		return "", nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), info, nil
}

func (sh *Shell) settingsFilePath() string {
	if sh == nil {
		return ""
	}
	if fbs, ok := sh.store.(fileBackedStore); ok && fbs != nil {
		if p := strings.TrimSpace(fbs.Path()); p != "" {
			return p
		}
	}
	if dir := strings.TrimSpace(sh.cfg.DataDir); dir != "" {
		return filepath.Join(dir, config.SettingsFileName)
	}
	return ""
}

func (sh *Shell) saveSettings(ctx context.Context, st config.Settings) error {
	if sh == nil || sh.store == nil {
		return nil
	}
	err := sh.store.Save(ctx, st)
	if err != nil {
		return err
	}
	if p := sh.settingsFilePath(); p != "" {
		if digest, _, herr := fileSHA256Hex(p); herr == nil {
			sh.configWatchMu.Lock()
			sh.lastSettingsHash = digest
			sh.configWatchMu.Unlock()
		}
	}
	return nil
}

func dirTreeFingerprint(roots ...string) string {
	const (
		maxEntries = 256
		maxBytes   = 1 << 20
		maxDepth   = 6
	)
	type entry struct {
		key         string
		size        int64
		modTimeNano int64
	}
	var found []entry
	for _, root := range roots {
		cleanRoot := strings.TrimSpace(root)
		if cleanRoot == "" {
			continue
		}
		info, err := os.Stat(cleanRoot)
		if err != nil || !info.IsDir() {
			continue
		}
		_ = filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if len(found) >= maxEntries {
				return fs.SkipAll
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(cleanRoot, p)
			if rerr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel != "." && strings.Count(rel, "/") >= maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			fi, ierr := d.Info()
			if ierr != nil || fi.Size() > maxBytes {
				return nil
			}
			found = append(found, entry{
				key:         cleanRoot + "|" + rel,
				size:        fi.Size(),
				modTimeNano: fi.ModTime().UnixNano(),
			})
			return nil
		})
	}
	if len(found) == 0 {
		return ""
	}
	sort.Slice(found, func(i, j int) bool { return found[i].key < found[j].key })
	h := sha256.New()
	var numBuf [32]byte
	for _, item := range found {
		_, _ = h.Write([]byte(item.key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(strconv.AppendInt(numBuf[:0], item.size, 10))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(strconv.AppendInt(numBuf[:0], item.modTimeNano, 10))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (sh *Shell) startConfigWatcher() {
	if sh == nil || sh.closed.Load() {
		return
	}
	settingsPath := sh.settingsFilePath()
	customTheme := strings.TrimSpace(sh.Settings().Theme.CustomPath)
	dataDir := strings.TrimSpace(sh.cfg.DataDir)
	if settingsPath == "" && customTheme == "" && dataDir == "" {
		return
	}
	sh.configWatchMu.Lock()
	if sh.configWatchCancel != nil {
		sh.configWatchMu.Unlock()
		return
	}
	parent := sh.lifeCtx
	if parent == nil {
		parent = context.Background()
	}
	wctx, cancel := context.WithCancel(parent)
	ready := make(chan struct{})
	done := make(chan struct{})
	nudge := make(chan struct{}, 1)
	customPeriod := sh.configWatchPeriod
	period := customPeriod
	debounce := sh.configWatchDebounce
	sh.configWatchCancel = cancel
	sh.configWatchNudge = nudge
	sh.configWatchReady = ready
	sh.configWatchDone = done
	sh.configWatchMu.Unlock()

	adaptive := customPeriod <= 0
	if period <= 0 {
		period = defaultConfigWatchPeriod
	}
	if debounce <= 0 {
		debounce = defaultConfigWatchDebounce
	}

	go func() {
		defer close(done)
		sh.runConfigWatchLoop(wctx, settingsPath, period, debounce, adaptive, nudge, ready)
	}()
}

func (sh *Shell) nudgeConfigWatcher() {
	if sh == nil {
		return
	}
	sh.configWatchMu.Lock()
	ch := sh.configWatchNudge
	sh.configWatchMu.Unlock()
	sendNonBlocking(ch)
}

func (sh *Shell) waitConfigWatcherReady() {
	if sh == nil {
		return
	}
	sh.configWatchMu.Lock()
	ready := sh.configWatchReady
	done := sh.configWatchDone
	sh.configWatchMu.Unlock()
	if ready == nil {
		return
	}
	select {
	case <-ready:
	case <-done:
	}
}

func (sh *Shell) waitConfigWatcher() {
	if sh == nil {
		return
	}
	sh.configWatchMu.Lock()
	cancel := sh.configWatchCancel
	done := sh.configWatchDone
	sh.configWatchCancel = nil
	sh.configWatchNudge = nil
	sh.configWatchReady = nil
	sh.configWatchDone = nil
	sh.configWatchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (sh *Shell) runConfigWatchLoop(
	ctx context.Context,
	settingsPath string,
	period, debounce time.Duration,
	adaptive bool,
	nudge chan struct{},
	ready chan struct{},
) {
	readyClosed := false
	markReady := func() {
		if ready != nil && !readyClosed {
			readyClosed = true
			close(ready)
		}
	}
	defer markReady()
	var settingsState watchedFileState
	if settingsPath != "" {
		settingsState.path = settingsPath
		if digest, info, err := fileSHA256Hex(settingsPath); err == nil {
			settingsState.modTime = info.ModTime()
			settingsState.size = info.Size()
			settingsState.hash = digest
			settingsState.known = true
		}
	}

	var themeState watchedFileState
	syncThemeBaseline := func() {
		curPath := strings.TrimSpace(sh.Settings().Theme.CustomPath)
		if curPath == themeState.path {
			return
		}
		themeState = watchedFileState{path: curPath}
		if curPath != "" {
			if digest, info, err := fileSHA256Hex(curPath); err == nil {
				themeState.modTime = info.ModTime()
				themeState.size = info.Size()
				themeState.hash = digest
				themeState.known = true
			}
		}
	}
	syncThemeBaseline()

	dataDir := strings.TrimSpace(sh.cfg.DataDir)
	localesDir := ""
	themesDir := ""
	bootstrapDir := ""
	var daemonPluginDirs []string
	if dataDir != "" {
		localesDir = filepath.Join(dataDir, "locales")
		themesDir = filepath.Join(dataDir, "themes")
		bootstrapDir = filepath.Join(dataDir, "plugins", "bootstrap")
		daemonPluginDirs = []string{
			filepath.Join(dataDir, "plugins", "acp.d"),
			filepath.Join(dataDir, "plugins", "adapters.d"),
			filepath.Join(dataDir, "plugins", "bots.d"),
			filepath.Join(dataDir, "plugins", "warehouse"),
			filepath.Join(dataDir, "plugins", "openui"),
		}
	}
	localesHash := dirTreeFingerprint(localesDir)
	themesHash := dirTreeFingerprint(themesDir)
	bootstrapHash := dirTreeFingerprint(bootstrapDir)
	daemonPluginsHash := dirTreeFingerprint(daemonPluginDirs...)
	markReady()

	curPeriod := period
	timer := time.NewTimer(curPeriod)
	defer timer.Stop()

	waitDebounce := func() bool {
		if debounce <= 0 {
			return true
		}
		t := time.NewTimer(debounce)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}

	dirCheckEvery := 1
	if period >= time.Second {
		dirCheckEvery = 4
	}
	tickCount := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-nudge:
			curPeriod = period
			timer.Stop()
			timer.Reset(curPeriod)
		case <-timer.C:
			if sh.closed.Load() {
				return
			}
			if sh.windowPausedAtomic.Load() {
				if adaptive {
					curPeriod = nextAdaptiveInterval(curPeriod, period, defaultConfigWatchMaxPeriod)
				}
				timer.Reset(curPeriod)
				continue
			}
			tickCount++
			anyChanged := false
			if settingsState.path != "" {
				if info, err := os.Stat(settingsState.path); err == nil && !info.IsDir() {
					changed := !settingsState.known || !info.ModTime().Equal(settingsState.modTime) || info.Size() != settingsState.size
					if changed {
						anyChanged = true
						if !waitDebounce() {
							return
						}
						if digest, freshInfo, herr := fileSHA256Hex(settingsState.path); herr == nil {
							settingsState.modTime = freshInfo.ModTime()
							settingsState.size = freshInfo.Size()
							prevHash := settingsState.hash
							wasKnown := settingsState.known
							settingsState.hash = digest
							settingsState.known = true

							sh.configWatchMu.Lock()
							selfHash := sh.lastSettingsHash
							sh.configWatchMu.Unlock()

							if (!wasKnown || digest != prevHash) && digest != selfHash {
								sh.reloadSettingsFromDisk(ctx)
							}
						}
					}
				}
			}

			syncThemeBaseline()
			if themeState.path != "" {
				if info, err := os.Stat(themeState.path); err == nil && !info.IsDir() {
					changed := !themeState.known || !info.ModTime().Equal(themeState.modTime) || info.Size() != themeState.size
					if changed {
						anyChanged = true
						if !waitDebounce() {
							return
						}
						if digest, freshInfo, herr := fileSHA256Hex(themeState.path); herr == nil {
							themeState.modTime = freshInfo.ModTime()
							themeState.size = freshInfo.Size()
							prevHash := themeState.hash
							wasKnown := themeState.known
							themeState.hash = digest
							themeState.known = true

							if !wasKnown || digest != prevHash {
								customPath := themeState.path
								sh.reloadCustomThemeFromDisk(customPath)
							}
						}
					}
				}
			}

			if dataDir != "" && tickCount%dirCheckEvery == 0 {
				if cur := dirTreeFingerprint(localesDir); cur != localesHash {
					anyChanged = true
					if !waitDebounce() {
						return
					}
					if fresh := dirTreeFingerprint(localesDir); fresh != localesHash {
						localesHash = fresh
						sh.reloadLocaleOverlaysFromDisk(dataDir)
					}
				}
				if cur := dirTreeFingerprint(themesDir); cur != themesHash {
					anyChanged = true
					if !waitDebounce() {
						return
					}
					if fresh := dirTreeFingerprint(themesDir); fresh != themesHash {
						themesHash = fresh
						sh.reloadThemeDirFromDisk(dataDir)
					}
				}
				if cur := dirTreeFingerprint(bootstrapDir); cur != bootstrapHash {
					anyChanged = true
					if !waitDebounce() {
						return
					}
					if fresh := dirTreeFingerprint(bootstrapDir); fresh != bootstrapHash {
						bootstrapHash = fresh
						sh.reloadBootstrapOverlaysFromDisk(dataDir)
					}
				}
				if cur := dirTreeFingerprint(daemonPluginDirs...); cur != daemonPluginsHash {
					anyChanged = true
					if !waitDebounce() {
						return
					}
					if fresh := dirTreeFingerprint(daemonPluginDirs...); fresh != daemonPluginsHash {
						daemonPluginsHash = fresh
						sh.reloadDaemonPluginsFromDisk(ctx)
					}
				}
			}
			if anyChanged {
				curPeriod = period
			} else if adaptive {
				curPeriod = nextAdaptiveInterval(curPeriod, period, defaultConfigWatchMaxPeriod)
			}
			timer.Reset(curPeriod)
		}
	}
}

func (sh *Shell) reloadLocaleOverlaysFromDisk(dataDir string) {
	if sh == nil || sh.closed.Load() || strings.TrimSpace(dataDir) == "" {
		return
	}
	_, _ = i18n.LoadOverlays(dataDir)
	sh.postSurfaceUI(func() {
		if sh.closed.Load() {
			return
		}
		normLocale := i18n.NormalizeLocale(string(sh.Settings().Locale))
		if sh.tr != nil {
			sh.tr.SetLocale(normLocale)
		}
		if sh.workspace != nil {
			sh.workspace.SetLocale(normLocale)
		}
		sh.bumpChrome()
	})
}

func (sh *Shell) reloadThemeDirFromDisk(dataDir string) {
	if sh == nil || sh.closed.Load() || strings.TrimSpace(dataDir) == "" {
		return
	}
	entries, _ := theme.DiscoverCustomThemes(dataDir)
	ref := sh.Settings().Theme
	resolved, _, _ := theme.ResolveWithCustomThemes(ref.ID, ref.CustomPath, entries)
	sh.postSurfaceUI(func() {
		if sh.closed.Load() {
			return
		}
		sh.mu.Lock()
		sh.customThemes = entries
		if resolved != nil {
			sh.resolvedTheme = resolved
			tb := buildThemeBundle(resolved, sh.settings)
			sh.tokens = tb.tokens
			sh.uiTheme = tb.uiTheme
			sh.editorTheme = tb.editorTheme
			if sh.editorState != nil {
				sh.editorState.Theme = tb.editorTheme
			}
			if sh.diffState != nil {
				sh.diffState.Theme = tb.editorTheme
			}
			tokensCopy := tb.tokens
			sh.mu.Unlock()
			sh.applyWorkbenchTokensNoSave(tokensCopy)
			if sh.workspace != nil {
				sh.workspace.SetTheme(resolved)
			}
			sh.syncWindowAppearance()
		} else {
			sh.mu.Unlock()
		}
		sh.bumpChrome()
	})
}

func (sh *Shell) reloadBootstrapOverlaysFromDisk(dataDir string) {
	if sh == nil || sh.closed.Load() || strings.TrimSpace(dataDir) == "" {
		return
	}
	termshell.SetBootstrapOverlayDir(dataDir)
	bootDir := strings.TrimSpace(sh.cfg.BootstrapDir)
	if bootDir == "" {
		bootDir = filepath.Join(dataDir, "bootstrap")
	}
	_, _ = termshell.StageBootstrapScripts(bootDir)
	sh.postSurfaceUI(func() {
		if sh.closed.Load() || sh.workspace == nil {
			return
		}
		sh.workspace.ReloadIdleShells()
	})
}

func (sh *Shell) reloadDaemonPluginsFromDisk(ctx context.Context) {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		return
	}
	_, _ = sh.wb.ade.ReloadDaemonConfig(ctx, "plugins-updated")
}

func (sh *Shell) reloadSettingsFromDisk(ctx context.Context) {
	if sh == nil || sh.store == nil || sh.closed.Load() {
		return
	}
	loaded, err := sh.store.Load(ctx)
	if err != nil {
		return
	}
	sh.postSurfaceUI(func() {
		sh.applyExternalSettingsOnUI(loaded)
	})
	if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
		_, _ = sh.wb.ade.ReloadDaemonConfig(ctx, "settings-updated")
	}
}

func (sh *Shell) reloadCustomThemeFromDisk(customPath string) {
	if sh == nil || sh.closed.Load() || strings.TrimSpace(customPath) == "" {
		return
	}
	ref := config.ThemeRef{ID: "custom", CustomPath: strings.TrimSpace(customPath)}
	resolved, _, importErr := ResolveTheme(ref)
	if importErr != nil || resolved == nil {
		return
	}
	sh.postSurfaceUI(func() {
		if sh.closed.Load() {
			return
		}
		sh.mu.Lock()
		if !strings.EqualFold(strings.TrimSpace(sh.settings.Theme.CustomPath), strings.TrimSpace(customPath)) {
			sh.mu.Unlock()
			return
		}
		sh.resolvedTheme = resolved
		tb := buildThemeBundle(resolved, sh.settings)
		sh.tokens = tb.tokens
		sh.uiTheme = tb.uiTheme
		sh.editorTheme = tb.editorTheme
		if sh.editorState != nil {
			sh.editorState.Theme = tb.editorTheme
		}
		if sh.diffState != nil {
			sh.diffState.Theme = tb.editorTheme
		}
		tokensCopy := tb.tokens
		sh.mu.Unlock()

		sh.applyWorkbenchTokensNoSave(tokensCopy)
		if sh.workspace != nil {
			sh.workspace.SetTheme(resolved)
		}
		sh.syncWindowAppearance()
		sh.bumpChrome()
	})
}

func (sh *Shell) applyWorkbenchTokensNoSave(tokensCopy kit.Tokens) {
	if sh.wb == nil {
		return
	}
	if sh.wb.previewState != nil {
		sh.wb.previewState.SetTokens(tokensCopy)
	}
	if sh.wb.reviewState != nil {
		sh.wb.reviewState.SetTokens(tokensCopy)
	}
	if sh.wb.ade != nil {
		sh.wb.ade.SetTokens(tokensCopy)
	}
}

func (sh *Shell) applyExternalSettingsOnUI(loaded config.Settings) {
	if sh == nil || sh.closed.Load() {
		return
	}
	resolved, _, _ := ResolveThemeWithDataDir(loaded.Theme, sh.cfg.DataDir)
	km, kmErr := config.NewKeymap(loaded.Keybindings)

	sh.mu.Lock()
	prev := sh.settings
	if len(loaded.Layout.Tabs) == 0 && len(prev.Layout.Tabs) > 0 {
		loaded.Layout = prev.Layout
	}
	sh.settings = loaded
	if kmErr == nil && km != nil {
		sh.keymap = km
	}
	sh.resolvedTheme = resolved
	tb := buildThemeBundle(resolved, loaded)
	sh.tokens = tb.tokens
	sh.uiTheme = tb.uiTheme
	sh.editorTheme = tb.editorTheme
	if sh.editorState != nil {
		sh.editorState.Theme = tb.editorTheme
	}
	if sh.diffState != nil {
		sh.diffState.Theme = tb.editorTheme
	}
	tokensCopy := tb.tokens
	sh.mu.Unlock()

	normLocale := i18n.NormalizeLocale(string(loaded.Locale))
	if sh.tr != nil {
		sh.tr.SetLocale(normLocale)
	}
	if sh.uiZoomSig != nil {
		sh.uiZoomSig.Set(loaded.UIZoomFactor())
	}
	if sh.motionSig != nil {
		sh.motionSig.Set(motionSettingFromConfig(loaded.EffectiveMotionMode()))
	}
	if sh.workspace != nil {
		sh.workspace.SetTheme(resolved)
		sh.workspace.SetLocale(normLocale)
		sh.workspace.SetTerminalFont(kit.ToTerminalFont(tokensCopy.TerminalFont))
		sh.workspace.SetUIFont(tokensCopy.UIFont)
		sh.workspace.SetInputMode(loaded.EffectiveInputMode())
		sh.workspace.SetTerminalPrefs(workspace.TerminalPrefsFromSettings(loaded))
		sh.workspace.SetDefaultScrollbackBytes(loaded.EffectiveScrollbackMiB() << 20)
		sh.workspace.SetNewTabAfterCurrent(loaded.EffectiveNewTabPlacement() == config.NewTabAfterCurrent)
		sh.workspace.SetUndoCloseConfig(loaded.UndoCloseTabEnabled(), loaded.EffectiveUndoCloseMax())
	}
	sh.applyWorkbenchTokensNoSave(tokensCopy)
	if sh.wb != nil {
		if sh.wb.previewState != nil {
			sh.wb.previewState.SetLineNumbers(mapEditorLineNumbers(loaded.EffectiveEditorLineNumbers()))
			sh.wb.previewState.SetWordWrap(loaded.PreviewWordWrap)
		}
		if sh.wb.reviewState != nil {
			sh.wb.reviewState.SetWrapLines(loaded.ReviewWordWrap)
			sh.wb.reviewState.SetDiffLayout(mapReviewDiffLayout(loaded.EffectiveReviewDiffLayout()))
			sh.wb.reviewState.SetAutoCollapseLines(loaded.EffectiveAutoCollapseDiffLines())
		}
	}
	sh.syncChatSessionsFromSettings(loaded)
	sh.syncSanitizerSettings()
	if sh.liveUIPolicy != nil {
		sh.livePolicySeq.Add(1)
		sh.liveUIPolicy.Set(livePolicyFromSettings(loaded))
	}
	if sh.settingsState != nil {
		if loaded.EffectiveGraphicsBackend() != prev.EffectiveGraphicsBackend() ||
			loaded.PreferLowPowerGPUEnabled() != prev.PreferLowPowerGPUEnabled() {
			sh.settingsState.GraphicsChanged.Set(true)
		}
	}
	sh.syncWindowAppearance()
	sh.bumpChrome()
}

var chordKeyMap = map[string]ui.Key{
	",":         ui.KeyComma,
	".":         ui.KeyPeriod,
	"+":         ui.KeyEqual,
	"=":         ui.KeyEqual,
	"-":         ui.KeyMinus,
	"/":         ui.KeySlash,
	`\`:         ui.KeyBackslash,
	"[":         ui.KeyBracketLeft,
	"]":         ui.KeyBracketRight,
	";":         ui.KeySemicolon,
	"'":         ui.KeyQuote,
	"`":         ui.KeyBackquote,
	"Escape":    ui.KeyEscape,
	"Enter":     ui.KeyEnter,
	"Tab":       ui.KeyTab,
	"Space":     ui.KeySpace,
	"Backspace": ui.KeyBackspace,
	"Delete":    ui.KeyDelete,
	"Insert":    ui.KeyInsert,
	"Home":      ui.KeyHome,
	"End":       ui.KeyEnd,
	"PageUp":    ui.KeyPageUp,
	"PageDown":  ui.KeyPageDown,
	"Up":        ui.KeyUp,
	"Down":      ui.KeyDown,
	"Left":      ui.KeyLeft,
	"Right":     ui.KeyRight,
	"0":         ui.Key0,
	"1":         ui.Key1,
	"2":         ui.Key2,
	"3":         ui.Key3,
	"4":         ui.Key4,
	"5":         ui.Key5,
	"6":         ui.Key6,
	"7":         ui.Key7,
	"8":         ui.Key8,
	"9":         ui.Key9,
	"A":         ui.KeyA,
	"B":         ui.KeyB,
	"C":         ui.KeyC,
	"D":         ui.KeyD,
	"E":         ui.KeyE,
	"F":         ui.KeyF,
	"G":         ui.KeyG,
	"H":         ui.KeyH,
	"I":         ui.KeyI,
	"J":         ui.KeyJ,
	"K":         ui.KeyK,
	"L":         ui.KeyL,
	"M":         ui.KeyM,
	"N":         ui.KeyN,
	"O":         ui.KeyO,
	"P":         ui.KeyP,
	"Q":         ui.KeyQ,
	"R":         ui.KeyR,
	"S":         ui.KeyS,
	"T":         ui.KeyT,
	"U":         ui.KeyU,
	"V":         ui.KeyV,
	"W":         ui.KeyW,
	"X":         ui.KeyX,
	"Y":         ui.KeyY,
	"Z":         ui.KeyZ,
	"F1":        ui.KeyF1,
	"F2":        ui.KeyF2,
	"F3":        ui.KeyF3,
	"F4":        ui.KeyF4,
	"F5":        ui.KeyF5,
	"F6":        ui.KeyF6,
	"F7":        ui.KeyF7,
	"F8":        ui.KeyF8,
	"F9":        ui.KeyF9,
	"F10":       ui.KeyF10,
	"F11":       ui.KeyF11,
	"F12":       ui.KeyF12,
}

func parseChordToUI(chord string) (ui.Modifiers, ui.Key, bool) {
	norm, err := config.NormalizeChord(chord)
	if err != nil || norm == "" {
		return 0, ui.KeyUnknown, false
	}
	var mods ui.Modifiers
	keyToken := ""
	rest := norm
	for rest != "" {
		if rest == "+" {
			keyToken = "+"
			break
		}
		idx := strings.IndexByte(rest, '+')
		var tok string
		if idx < 0 {
			tok = rest
			rest = ""
		} else {
			tok = rest[:idx]
			rest = rest[idx+1:]
		}
		switch tok {
		case "Ctrl":
			mods |= ui.Ctrl
		case "Cmd":
			mods |= ui.Super
		case "Alt":
			mods |= ui.Alt
		case "Shift":
			mods |= ui.Shift
		default:
			keyToken = tok
		}
	}
	k, ok := chordKeyMap[keyToken]
	if !ok {
		return 0, ui.KeyUnknown, false
	}
	return mods, k, true
}

func (sh *Shell) runFindShortcut(fromTerminal bool) {
	if sh == nil || sh.SettingsActive() {
		return
	}
	if fromTerminal {
		sh.OpenFind()
		return
	}
	if sess := sh.activeChatSessionForShortcuts(); sess != nil {
		sess.ToggleFind(true)
		return
	}
	if sh.hasTerminalVisible() {
		sh.OpenFind()
	}
}

func (sh *Shell) shortcutActionRunner(action string, fromTerminal bool) func(*Shell) {
	switch action {
	case config.ActionCommandPalette:
		return (*Shell).OpenCommandPalette
	case config.ActionNewTab:
		return func(s *Shell) {
			s.settingsState.Active.Set(false)
			_, _ = s.NewTab(context.Background())
		}
	case config.ActionCloseTab:
		return (*Shell).closeActiveTabOrSettings
	case config.ActionUndoCloseTab:
		return func(s *Shell) {
			s.settingsState.Active.Set(false)
			_, _ = s.UndoCloseTab(context.Background())
		}
	case config.ActionNextTab:
		return func(s *Shell) { s.CycleTab(1) }
	case config.ActionPrevTab:
		return func(s *Shell) { s.CycleTab(-1) }
	case config.ActionSplitV:
		return func(s *Shell) {
			s.settingsState.Active.Set(false)
			_, _ = s.SplitActivePane(context.Background(), termcontract.SplitHorizontal)
		}
	case config.ActionSplitH:
		return func(s *Shell) {
			s.settingsState.Active.Set(false)
			_, _ = s.SplitActivePane(context.Background(), termcontract.SplitVertical)
		}
	case config.ActionClosePane:
		return func(s *Shell) { _ = s.CloseActivePane() }
	case config.ActionFindBar:
		return func(s *Shell) { s.runFindShortcut(fromTerminal) }
	case config.ActionRichInput:
		return func(s *Shell) {
			if s.wb != nil && s.wb.toolbeltState != nil {
				s.wb.toolbeltState.ToggleRichInput()
			}
		}
	case config.ActionSettings:
		return func(s *Shell) {
			if s.SettingsActive() {
				s.CloseSettings()
			} else {
				s.OpenSettings()
			}
		}
	case config.ActionReasoningEffortDown:
		if fromTerminal {
			return nil
		}
		return func(s *Shell) { s.stepActiveChatEffort(-1) }
	case config.ActionReasoningEffortUp:
		if fromTerminal {
			return nil
		}
		return func(s *Shell) { s.stepActiveChatEffort(1) }
	default:
		return nil
	}
}

var builtinShellShortcuts = []shellShortcut{
	{ui.Cmd, ui.KeyB, func(sh *Shell) {
		if sh.wb != nil {
			sh.ToggleSidebar()
		}
	}},
	{ui.Cmd, ui.KeyEqual, func(sh *Shell) { sh.stepActiveFontSize(1, 5, false) }},
	{ui.Cmd, ui.KeyMinus, func(sh *Shell) { sh.stepActiveFontSize(-1, -5, false) }},
	{ui.Cmd, ui.Key0, func(sh *Shell) { sh.stepActiveFontSize(0, 0, true) }},
	{ui.Cmd | ui.Shift, ui.KeyN, func(sh *Shell) { sh.OpenNewWorkspaceDialog("", "") }},
	{ui.Alt, ui.KeyS, func(sh *Shell) { sh.openSwarmPanel() }},
}

type chordKey struct {
	mods ui.Modifiers
	key  ui.Key
}

func (sh *Shell) resolvedShortcuts(fromTerminal bool) []shellShortcut {
	sh.mu.RLock()
	km := sh.keymap
	sh.mu.RUnlock()

	used := make(map[chordKey]struct{}, 24)
	out := make([]shellShortcut, 0, 24)

	if km != nil {
		for _, kb := range km.Bindings() {
			runner := sh.shortcutActionRunner(kb.Action, fromTerminal)
			if runner == nil {
				continue
			}
			mods, key, ok := parseChordToUI(kb.Chord)
			if !ok {
				continue
			}
			ck := chordKey{mods: mods, key: key}
			if _, dup := used[ck]; dup {
				continue
			}
			used[ck] = struct{}{}
			out = append(out, shellShortcut{mods: mods, key: key, run: runner})
		}
	}

	for _, sc := range builtinShellShortcuts {
		ck := chordKey{mods: sc.mods, key: sc.key}
		if _, dup := used[ck]; dup {
			continue
		}
		used[ck] = struct{}{}
		out = append(out, sc)
	}
	return out
}

func chordMatchesKeyEvent(chord string, ev ui.KeyEvent) bool {
	mods, key, ok := parseChordToUI(chord)
	if !ok || ev.Mods != mods {
		return false
	}
	if ev.Key == key {
		return true
	}
	switch key {
	case ui.KeyComma:
		return ev.Code == ui.CodeComma
	case ui.KeyPeriod:
		return ev.Code == ui.CodePeriod
	default:
		return false
	}
}

func (sh *Shell) matchChatEffortKeyEvent(ev ui.KeyEvent) int {
	if sh == nil {
		return 0
	}
	sh.mu.RLock()
	km := sh.keymap
	sh.mu.RUnlock()
	if km == nil {
		return 0
	}
	if kb, ok := km.BindingFor(config.ActionReasoningEffortDown); ok && chordMatchesKeyEvent(kb.Chord, ev) {
		return -1
	}
	if kb, ok := km.BindingFor(config.ActionReasoningEffortUp); ok && chordMatchesKeyEvent(kb.Chord, ev) {
		return 1
	}
	return 0
}
