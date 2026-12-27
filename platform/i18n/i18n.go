// Package i18n provides en and zh-CN UI catalogs with automatic fallback to English.
package i18n

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/config"
)

type Locale = config.Locale

const (
	LocaleEN   Locale = config.LocaleEN
	LocaleZhCN Locale = config.LocaleZhCN
)

type Key string

const (
	KeyAppName       Key = "app.name"
	KeyCommonOK      Key = "common.ok"
	KeyCommonCancel  Key = "common.cancel"
	KeyCommonSave    Key = "common.save"
	KeyCommonReset   Key = "common.reset"
	KeyCommonClose   Key = "common.close"
	KeyCommonApply   Key = "common.apply"
	KeyCommonDelete  Key = "common.delete"
	KeyCommonCopy    Key = "common.copy"
	KeyCommonCopied  Key = "common.copied"
	KeyCommonOpen    Key = "common.open"
	KeyCommonRefresh Key = "common.refresh"
	KeyCommonSearch  Key = "common.search"
	KeyCommonLoading Key = "common.loading"
	KeyCommonEmpty   Key = "common.empty"
	KeyCommonError   Key = "common.error"
	KeyCommonWarning Key = "common.warning"
	KeyCommonRetry   Key = "common.retry"
	KeyCommonDismiss Key = "common.dismiss"
	KeyCommonBack    Key = "common.back"
	KeyCommonMore    Key = "common.more"
	KeyCommonYes     Key = "common.yes"
	KeyCommonNo      Key = "common.no"

	KeyTabsNew         Key = "tabs.new"
	KeyTabsClose       Key = "tabs.close"
	KeyTabsCloseOthers Key = "tabs.close_others"
	KeyTabsCloseRight  Key = "tabs.close_right"
	KeyTabsUndoClose   Key = "tabs.undo_close"
	KeyTabsRename      Key = "tabs.rename"
	KeyTabsDuplicate   Key = "tabs.duplicate"
	KeyTabsUntitled    Key = "tabs.untitled"
	KeyTabsHostLocal   Key = "tabs.host_local"
	KeyTabsHostWSL     Key = "tabs.host_wsl"
	KeyTabsHostSSH     Key = "tabs.host_ssh"
	KeyTabsExitCode    Key = "tabs.exit_code"
	KeyTabsRunning     Key = "tabs.running"
	KeyTabsExited      Key = "tabs.exited"

	KeySplitsHorizontal          Key = "splits.split_horizontal"
	KeySplitsVertical            Key = "splits.split_vertical"
	KeySplitsClosePane           Key = "splits.close_pane"
	KeySplitsFocusNext           Key = "splits.focus_next"
	KeySplitsFocusPrev           Key = "splits.focus_prev"
	KeySplitsZoomPane            Key = "splits.zoom_pane"
	KeySplitsUnzoomPane          Key = "splits.unzoom_pane"
	KeySplitsEqualize            Key = "splits.equalize"
	KeySplitsTerminalUnavailable Key = "splits.terminal_unavailable"

	KeyFindTitle         Key = "find.title"
	KeyFindPlaceholder   Key = "find.placeholder"
	KeyFindPrevious      Key = "find.previous"
	KeyFindNext          Key = "find.next"
	KeyFindClose         Key = "find.close"
	KeyFindNoMatches     Key = "find.no_matches"
	KeyFindSearching     Key = "find.searching"
	KeyFindMatchCount    Key = "find.match_count"
	KeyFindCaseSensitive Key = "find.case_sensitive"
	KeyFindRegex         Key = "find.regex"

	KeyPaletteTitle               Key = "palette.title"
	KeyPalettePlaceholder         Key = "palette.placeholder"
	KeyPaletteNoResults           Key = "palette.no_results"
	KeyPaletteRecent              Key = "palette.recent"
	KeyPaletteCategoryTabs        Key = "palette.category_tabs"
	KeyPaletteCategoryPanes       Key = "palette.category_panes"
	KeyPaletteCategoryTerminal    Key = "palette.category_terminal"
	KeyPaletteCategoryView        Key = "palette.category_view"
	KeyPaletteCategorySettings    Key = "palette.category_settings"
	KeyPaletteCategoryGit         Key = "palette.category_git"
	KeyPaletteCategoryProjects    Key = "palette.category_projects"
	KeyPaletteCategoryDiagnostics Key = "palette.category_diagnostics"

	KeyToolbeltRichInputTitle       Key = "toolbelt.rich_input_title"
	KeyToolbeltRichInputPlaceholder Key = "toolbelt.rich_input_placeholder"
	KeyToolbeltSend                 Key = "toolbelt.send"
	KeyToolbeltClear                Key = "toolbelt.clear"
	KeyToolbeltGitBranch            Key = "toolbelt.git_branch"
	KeyToolbeltGitDirty             Key = "toolbelt.git_dirty"
	KeyToolbeltGitClean             Key = "toolbelt.git_clean"
	KeyToolbeltShortcutHint         Key = "toolbelt.shortcut_hint"

	KeySettingsTitle                    Key = "settings.title"
	KeySettingsSectionGeneral           Key = "settings.section_general"
	KeySettingsSectionAppearance        Key = "settings.section_appearance"
	KeySettingsSectionFonts             Key = "settings.section_fonts"
	KeySettingsSectionKeybindings       Key = "settings.section_keybindings"
	KeySettingsSectionTerminal          Key = "settings.section_terminal"
	KeySettingsSectionDiagnostics       Key = "settings.section_diagnostics"
	KeySettingsLanguage                 Key = "settings.language"
	KeySettingsLanguageEN               Key = "settings.language_en"
	KeySettingsLanguageZhCN             Key = "settings.language_zh_cn"
	KeySettingsTheme                    Key = "settings.theme"
	KeySettingsThemeImport              Key = "settings.theme_import"
	KeySettingsThemeDefaultDark         Key = "settings.theme_default_dark"
	KeySettingsThemeDefaultLight        Key = "settings.theme_default_light"
	KeySettingsThemeCustom              Key = "settings.theme_custom"
	KeySettingsKeybindingsAction        Key = "settings.keybindings_action"
	KeySettingsKeybindingsChord         Key = "settings.keybindings_chord"
	KeySettingsKeybindingsScope         Key = "settings.keybindings_scope"
	KeySettingsKeybindingsConflict      Key = "settings.keybindings_conflict"
	KeySettingsKeybindingsReset         Key = "settings.keybindings_reset"
	KeySettingsKeybindingsUnbind        Key = "settings.keybindings_unbind"
	KeySettingsConfigCorruptRecovered   Key = "settings.config_corrupt_recovered"
	KeySettingsConfigUnsupportedVersion Key = "settings.config_unsupported_version"
	KeySettingsSaved                    Key = "settings.saved"

	KeyFontsUIHeading          Key = "fonts.ui_heading"
	KeyFontsUIFamily           Key = "fonts.ui_family"
	KeyFontsUIFamilySystem     Key = "fonts.ui_family_system_default"
	KeyFontsUISize             Key = "fonts.ui_size"
	KeyFontsUIWeight           Key = "fonts.ui_weight"
	KeyFontsTerminalHeading    Key = "fonts.terminal_heading"
	KeyFontsTerminalFamily     Key = "fonts.terminal_family"
	KeyFontsTerminalSize       Key = "fonts.terminal_size"
	KeyFontsTerminalWeight     Key = "fonts.terminal_weight"
	KeyFontsTerminalLineHeight Key = "fonts.terminal_line_height"
	KeyFontsCJKFallbackNote    Key = "fonts.cjk_fallback_note"
	KeyFontsIndependentNote    Key = "fonts.independent_note"
	KeyFontsPreviewSample      Key = "fonts.preview_sample"

	KeyThemeImportTitle                    Key = "theme_import.title"
	KeyThemeImportSuccess                  Key = "theme_import.success"
	KeyThemeImportUnsupportedBackgroundImg Key = "theme_import.unsupported_background_image"
	KeyThemeImportUnsupportedBlurGlass     Key = "theme_import.unsupported_blur_glass"
	KeyThemeImportFallbackPureColor        Key = "theme_import.fallback_pure_color"
	KeyThemeImportInvalidFile              Key = "theme_import.invalid_file"
	KeyThemeImportMissingColorsFallback    Key = "theme_import.missing_colors_fallback"
	KeyThemeImportCursorFallbackAccent     Key = "theme_import.cursor_fallback_accent"

	KeyFilesTitle             Key = "files.title"
	KeyFilesEmpty             Key = "files.empty"
	KeyFilesOpenExternal      Key = "files.open_external"
	KeyFilesCopyPath          Key = "files.copy_path"
	KeyFilesRevealInExplorer  Key = "files.reveal_in_explorer"
	KeyFilesPreviewTitle      Key = "files.preview_title"
	KeyFilesPreviewImage      Key = "files.preview_image"
	KeyFilesPreviewBinary     Key = "files.preview_binary_unsupported"
	KeyFilesPreviewTooLarge   Key = "files.preview_too_large"
	KeyFilesNotFound          Key = "files.file_not_found"
	KeyFilesFilterPlaceholder Key = "files.filter_placeholder"
	KeyFilesHiddenFiles       Key = "files.hidden_files"

	KeyGitReviewTitle     Key = "git.review_title"
	KeyGitWorkingTreeView Key = "git.working_tree_view"
	KeyGitToolChangesView Key = "git.tool_changes_view"
	KeyGitMergeBaseDiff   Key = "git.merge_base_diff"
	KeyGitFilesChanged    Key = "git.files_changed"
	KeyGitAdditions       Key = "git.additions"
	KeyGitDeletions       Key = "git.deletions"
	KeyGitExpandAll       Key = "git.expand_all"
	KeyGitCollapseAll     Key = "git.collapse_all"
	KeyGitNoChanges       Key = "git.no_changes"
	KeyGitDiffTruncated   Key = "git.diff_truncated"
	KeyGitBinaryFile      Key = "git.binary_file"
	KeyGitStage           Key = "git.stage"
	KeyGitUnstage         Key = "git.unstage"
	KeyGitDiscard         Key = "git.discard"
	KeyGitCopyPath        Key = "git.copy_path"
	KeyGitOpenFile        Key = "git.open_file"

	KeyProjectsTitle               Key = "projects.title"
	KeyProjectsNewProject          Key = "projects.new_project"
	KeyProjectsNewSession          Key = "projects.new_session"
	KeyProjectsResumeSession       Key = "projects.resume_session"
	KeyProjectsPinned              Key = "projects.pinned"
	KeyProjectsPin                 Key = "projects.pin"
	KeyProjectsUnpin               Key = "projects.unpin"
	KeyProjectsRecent              Key = "projects.recent"
	KeyProjectsShowHidden72h       Key = "projects.show_hidden_72h"
	KeyProjectsEmpty               Key = "projects.empty"
	KeyProjectsHostLocal           Key = "projects.host_local"
	KeyProjectsHostWSL             Key = "projects.host_wsl"
	KeyProjectsProviderLabel       Key = "projects.provider_label"
	KeyProjectsSessionAmbiguousErr Key = "projects.session_ambiguous_error"

	KeyDiagTitle                 Key = "diag.title"
	KeyDiagCrashDir              Key = "diag.crash_dir"
	KeyDiagOpenCrashDir          Key = "diag.open_crash_dir"
	KeyDiagNoCrashes             Key = "diag.no_crashes"
	KeyDiagCrashKindPanic        Key = "diag.crash_kind_panic"
	KeyDiagCrashKindNativeAV     Key = "diag.crash_kind_native_av"
	KeyDiagMinidumpCaptured      Key = "diag.minidump_captured"
	KeyDiagSanitizedBadge        Key = "diag.sanitized_badge"
	KeyDiagExportBundle          Key = "diag.export_bundle"
	KeyDiagExportSuccess         Key = "diag.export_success"
	KeyDiagCopyReport            Key = "diag.copy_report"
	KeyDiagNativeHandlerActive   Key = "diag.native_handler_active"
	KeyDiagNativeHandlerInactive Key = "diag.native_handler_inactive"

	KeyChatTitle                              Key = "chat.title"
	KeyChatNewTab                             Key = "chat.new_tab"
	KeyChatSplitRight                         Key = "chat.split_right"
	KeyChatToggleTerminalCover                Key = "chat.toggle_terminal_cover"
	KeyBotsTitle                              Key = "bots.title"
	KeyBotsHome                               Key = "bots.home"
	KeyBotsChiefOfStaff                       Key = "bots.chief_of_staff"
	KeySettingsChatHeading                    Key = "settings.chat.heading"
	KeySettingsChatDefaultAgent               Key = "settings.chat.default_agent"
	KeySettingsChatDefaultAgentDesc           Key = "settings.chat.default_agent_desc"
	KeySettingsChatAgentAuto                  Key = "settings.chat.agent_auto"
	KeySettingsChatQueueFollowUps             Key = "settings.chat.queue_follow_ups"
	KeySettingsChatQueueFollowUpsDesc         Key = "settings.chat.queue_follow_ups_desc"
	KeySettingsChatContentWidth               Key = "settings.chat.content_width"
	KeySettingsChatContentWidthDesc           Key = "settings.chat.content_width_desc"
	KeySettingsChatWidthDefault               Key = "settings.chat.width_default"
	KeySettingsChatWidthWide                  Key = "settings.chat.width_wide"
	KeySettingsChatWidthFull                  Key = "settings.chat.width_full"
	KeySettingsChatStepsExpandHeight          Key = "settings.chat.steps_expand_height"
	KeySettingsChatStepsExpandHeightDesc      Key = "settings.chat.steps_expand_height_desc"
	KeySettingsChatThinkingExpandHeight       Key = "settings.chat.thinking_expand_height"
	KeySettingsChatThinkingExpandHeightDesc   Key = "settings.chat.thinking_expand_height_desc"
	KeySettingsChatToolOutputExpandHeight     Key = "settings.chat.tool_output_expand_height"
	KeySettingsChatToolOutputExpandHeightDesc Key = "settings.chat.tool_output_expand_height_desc"
	KeySettingsChatInlineDiffExpandHeight     Key = "settings.chat.inline_diff_expand_height"
	KeySettingsChatInlineDiffExpandHeightDesc Key = "settings.chat.inline_diff_expand_height_desc"
	KeySettingsChatExpandCompact              Key = "settings.chat.expand_compact"
	KeySettingsChatExpandCompactA11y          Key = "settings.chat.expand_compact_a11y"
	KeySettingsChatExpandLarge                Key = "settings.chat.expand_large"
	KeySettingsChatExpandLargeA11y            Key = "settings.chat.expand_large_a11y"
	KeySettingsChatExpandFull                 Key = "settings.chat.expand_full"
	KeySettingsChatExpandFullA11y             Key = "settings.chat.expand_full_a11y"
	KeySettingsChatFontScale                  Key = "settings.chat.font_scale"
	KeySettingsChatFontScaleDesc              Key = "settings.chat.font_scale_desc"
	KeySettingsBotsHeading                    Key = "settings.bots.heading"
	KeySettingsBotsEnabled                    Key = "settings.bots.enabled"
	KeySettingsBotsEnabledDesc                Key = "settings.bots.enabled_desc"
	KeySettingsBotsKeepDaemonAlive            Key = "settings.bots.keep_daemon_alive"
	KeySettingsBotsKeepDaemonAliveDesc        Key = "settings.bots.keep_daemon_alive_desc"
	KeySettingsBotsAutoApproveUI              Key = "settings.bots.auto_approve_ui"
	KeySettingsBotsAutoApproveUIDesc          Key = "settings.bots.auto_approve_ui_desc"
)

var catalogs = map[Locale]map[Key]string{
	LocaleEN:   catalogEN,
	LocaleZhCN: catalogZhCN,
}

type msg struct {
	en string
	zh string
}

func registerDomain(entries map[Key]msg) {
	for k, m := range entries {
		if _, dup := catalogEN[k]; dup {
			panic("i18n: duplicate key " + string(k))
		}
		catalogEN[k] = m.en
		catalogZhCN[k] = m.zh
	}
}

func SupportedLocales() []Locale {
	return []Locale{LocaleEN, LocaleZhCN}
}

// NormalizeLocale canonicalizes locale tags (e.g. "zh_CN", "zh-Hans", "en-US"), defaulting to LocaleEN.
func NormalizeLocale(raw string) Locale {
	norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, "_", "-")))
	switch {
	case norm == "zh" || strings.HasPrefix(norm, "zh-cn") || strings.HasPrefix(norm, "zh-hans"):
		return LocaleZhCN
	case norm == "en" || strings.HasPrefix(norm, "en-"):
		return LocaleEN
	default:
		return LocaleEN
	}
}

var (
	overlayMu       sync.RWMutex
	overlayDataDir  string
	overlayCatalogs map[Locale]map[Key]string
)

// LoadOverlays loads locale override maps from <dataDir>/locales/{en,zh-CN}.json layered over built-ins.
// Passing an empty dataDir clears active overlays and restores compiled-in catalogs only.
func LoadOverlays(dataDir string) (int, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		overlayMu.Lock()
		overlayDataDir = ""
		overlayCatalogs = nil
		overlayMu.Unlock()
		return 0, nil
	}
	next, count, err := readLocaleOverlayDir(trimmed)
	overlayMu.Lock()
	overlayDataDir = trimmed
	overlayCatalogs = next
	overlayMu.Unlock()
	return count, err
}

// ReloadOverlays reloads locale overrides from the last configured overlay data directory.
func ReloadOverlays() (int, error) {
	overlayMu.RLock()
	dataDir := overlayDataDir
	overlayMu.RUnlock()
	if dataDir == "" {
		overlayMu.Lock()
		overlayCatalogs = nil
		overlayMu.Unlock()
		return 0, nil
	}
	next, count, err := readLocaleOverlayDir(dataDir)
	overlayMu.Lock()
	if overlayDataDir == dataDir {
		overlayCatalogs = next
	}
	overlayMu.Unlock()
	return count, err
}

func readLocaleOverlayDir(dataDir string) (map[Locale]map[Key]string, int, error) {
	localesDir := filepath.Join(dataDir, "locales")
	entries, err := os.ReadDir(localesDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("i18n: read locales dir %s: %w", localesDir, err)
	}

	out := make(map[Locale]map[Key]string)
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		loc, ok := overlayLocaleFromFilename(entry.Name())
		if !ok {
			continue
		}
		fullPath := filepath.Join(localesDir, entry.Name())
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		raw, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("i18n: read locale overlay %s: %w", entry.Name(), rerr))
			continue
		}
		trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
		if len(trimmed) == 0 {
			continue
		}
		var parsed map[string]string
		if jerr := json.Unmarshal(trimmed, &parsed); jerr != nil {
			errs = append(errs, fmt.Errorf("i18n: parse locale overlay %s: %w", entry.Name(), jerr))
			continue
		}
		dst := out[loc]
		if dst == nil {
			dst = make(map[Key]string, len(parsed))
			out[loc] = dst
		}
		for k, v := range parsed {
			key := strings.TrimSpace(k)
			if key == "" || v == "" {
				continue
			}
			dst[Key(key)] = v
		}
	}

	count := 0
	for loc, m := range out {
		if len(m) == 0 {
			delete(out, loc)
			continue
		}
		count += len(m)
	}
	if len(out) == 0 {
		return nil, 0, errors.Join(errs...)
	}
	return out, count, errors.Join(errs...)
}

func overlayLocaleFromFilename(name string) (Locale, bool) {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(stem, "_", "-")))
	switch norm {
	case "en":
		return LocaleEN, true
	case "zh-cn":
		return LocaleZhCN, true
	default:
		return "", false
	}
}

// T resolves key for locale, checking active overlays before built-ins and falling back to LocaleEN.
func T(locale Locale, key Key) string {
	overlayMu.RLock()
	val := lookupCatalogWithOverlay(catalogs, overlayCatalogs, locale, key)
	overlayMu.RUnlock()
	return val
}

func Tf(locale Locale, key Key, args ...any) string {
	tmpl := T(locale, key)
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

// Has reports whether locale explicitly defines a non-empty entry for key (including overlays).
func Has(locale Locale, key Key) bool {
	norm := NormalizeLocale(string(locale))
	overlayMu.RLock()
	if ov := overlayCatalogs[norm]; ov != nil && ov[key] != "" {
		overlayMu.RUnlock()
		return true
	}
	overlayMu.RUnlock()
	cat, ok := catalogs[norm]
	if !ok {
		return false
	}
	v, exists := cat[key]
	return exists && v != ""
}

// Catalog returns a defensive merged copy for locale, falling back to LocaleEN.
func Catalog(locale Locale) map[Key]string {
	norm := NormalizeLocale(string(locale))
	src := catalogs[norm]
	if src == nil {
		src = catalogEN
	}
	overlayMu.RLock()
	ov := overlayCatalogs[norm]
	dst := make(map[Key]string, len(src)+len(ov))
	for k, v := range src {
		dst[k] = v
	}
	for k, v := range ov {
		dst[k] = v
	}
	overlayMu.RUnlock()
	return dst
}

// Keys returns all canonical English catalog keys (including active overlays) in sorted order.
func Keys() []Key {
	overlayMu.RLock()
	ovEN := overlayCatalogs[LocaleEN]
	seen := make(map[Key]struct{}, len(catalogEN)+len(ovEN))
	for k := range catalogEN {
		seen[k] = struct{}{}
	}
	for k := range ovEN {
		seen[k] = struct{}{}
	}
	overlayMu.RUnlock()
	keys := make([]Key, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

func lookupCatalog(table map[Locale]map[Key]string, locale Locale, key Key) string {
	return lookupCatalogWithOverlay(table, nil, locale, key)
}

func lookupCatalogWithOverlay(
	table map[Locale]map[Key]string,
	overlays map[Locale]map[Key]string,
	locale Locale,
	key Key,
) string {
	norm := NormalizeLocale(string(locale))
	if ov := overlays[norm]; ov != nil {
		if val := ov[key]; val != "" {
			return val
		}
	}
	if cat := table[norm]; cat != nil {
		if val := cat[key]; val != "" {
			return val
		}
	}
	if norm != LocaleEN {
		if ov := overlays[LocaleEN]; ov != nil {
			if val := ov[key]; val != "" {
				return val
			}
		}
		if en := table[LocaleEN]; en != nil {
			if val := en[key]; val != "" {
				return val
			}
		}
	}
	return string(key)
}

// Translator provides stateful, concurrency-safe string lookup for a selected Locale.
type Translator struct {
	mu       sync.RWMutex
	locale   Locale
	catalogs map[Locale]map[Key]string
}

func NewTranslator(locale Locale) *Translator {
	return &Translator{
		locale:   NormalizeLocale(string(locale)),
		catalogs: catalogs,
	}
}

func (t *Translator) Locale() Locale {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.locale
}

func (t *Translator) SetLocale(locale Locale) {
	t.mu.Lock()
	t.locale = NormalizeLocale(string(locale))
	t.mu.Unlock()
}

func (t *Translator) T(key Key) string {
	t.mu.RLock()
	loc := t.locale
	table := t.catalogs
	t.mu.RUnlock()
	overlayMu.RLock()
	val := lookupCatalogWithOverlay(table, overlayCatalogs, loc, key)
	overlayMu.RUnlock()
	return val
}

func (t *Translator) Tf(key Key, args ...any) string {
	tmpl := t.T(key)
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}
