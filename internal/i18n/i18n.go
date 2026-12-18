// Package i18n provides localized English (en) and Simplified Chinese (zh-CN)
// UI chrome catalogs for NeoWarp ADE with automatic fallback to English.
// It carries zero UI backend or database imports.
package i18n

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/config"
)

// Locale identifies a supported UI display language.
type Locale = config.Locale

const (
	// LocaleEN is the canonical fallback English locale.
	LocaleEN Locale = config.LocaleEN
	// LocaleZhCN is the Simplified Chinese locale.
	LocaleZhCN Locale = config.LocaleZhCN
)

// Key identifies a localized UI string in the NeoWarp catalog.
type Key string

// Canonical UI string keys across P1a, P1b, and P2 desktop surfaces.
const (
	// Common & application chrome.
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

	// Tabs & session status.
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

	// Splits & panes.
	KeySplitsHorizontal          Key = "splits.split_horizontal"
	KeySplitsVertical            Key = "splits.split_vertical"
	KeySplitsClosePane           Key = "splits.close_pane"
	KeySplitsFocusNext           Key = "splits.focus_next"
	KeySplitsFocusPrev           Key = "splits.focus_prev"
	KeySplitsZoomPane            Key = "splits.zoom_pane"
	KeySplitsUnzoomPane          Key = "splits.unzoom_pane"
	KeySplitsEqualize            Key = "splits.equalize"
	KeySplitsTerminalUnavailable Key = "splits.terminal_unavailable"

	// Terminal Find Bar.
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

	// Command Palette.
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

	// Toolbelt & Rich Input.
	KeyToolbeltRichInputTitle       Key = "toolbelt.rich_input_title"
	KeyToolbeltRichInputPlaceholder Key = "toolbelt.rich_input_placeholder"
	KeyToolbeltSend                 Key = "toolbelt.send"
	KeyToolbeltClear                Key = "toolbelt.clear"
	KeyToolbeltGitBranch            Key = "toolbelt.git_branch"
	KeyToolbeltGitDirty             Key = "toolbelt.git_dirty"
	KeyToolbeltGitClean             Key = "toolbelt.git_clean"
	KeyToolbeltShortcutHint         Key = "toolbelt.shortcut_hint"

	// Settings sections & controls.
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

	// Independent UI & Terminal Fonts.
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

	// Theme Import Warnings.
	KeyThemeImportTitle                    Key = "theme_import.title"
	KeyThemeImportSuccess                  Key = "theme_import.success"
	KeyThemeImportUnsupportedBackgroundImg Key = "theme_import.unsupported_background_image"
	KeyThemeImportUnsupportedBlurGlass     Key = "theme_import.unsupported_blur_glass"
	KeyThemeImportFallbackPureColor        Key = "theme_import.fallback_pure_color"
	KeyThemeImportInvalidFile              Key = "theme_import.invalid_file"
	KeyThemeImportMissingColorsFallback    Key = "theme_import.missing_colors_fallback"
	KeyThemeImportCursorFallbackAccent     Key = "theme_import.cursor_fallback_accent"

	// Files & Right Preview.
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

	// Git Review.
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

	// Projects & Sessions.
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
	KeyProjectsImportLegacy        Key = "projects.import_legacy"
	KeyProjectsHostLocal           Key = "projects.host_local"
	KeyProjectsHostWSL             Key = "projects.host_wsl"
	KeyProjectsProviderLabel       Key = "projects.provider_label"
	KeyProjectsSessionAmbiguousErr Key = "projects.session_ambiguous_error"

	// Diagnostics & Crash Reporting.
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

	KeyChatTitle                       Key = "chat.title"
	KeyChatNewTab                      Key = "chat.new_tab"
	KeyChatSplitRight                  Key = "chat.split_right"
	KeyChatToggleTerminalCover         Key = "chat.toggle_terminal_cover"
	KeyBotsTitle                       Key = "bots.title"
	KeyBotsHome                        Key = "bots.home"
	KeyBotsChiefOfStaff                Key = "bots.chief_of_staff"
	KeySettingsChatHeading             Key = "settings.chat.heading"
	KeySettingsChatDefaultAgent        Key = "settings.chat.default_agent"
	KeySettingsChatDefaultAgentDesc    Key = "settings.chat.default_agent_desc"
	KeySettingsChatAgentAuto           Key = "settings.chat.agent_auto"
	KeySettingsChatQueueFollowUps      Key = "settings.chat.queue_follow_ups"
	KeySettingsChatQueueFollowUpsDesc  Key = "settings.chat.queue_follow_ups_desc"
	KeySettingsChatContentWidth        Key = "settings.chat.content_width"
	KeySettingsChatContentWidthDesc    Key = "settings.chat.content_width_desc"
	KeySettingsChatWidthDefault        Key = "settings.chat.width_default"
	KeySettingsChatWidthWide           Key = "settings.chat.width_wide"
	KeySettingsChatWidthFull           Key = "settings.chat.width_full"
	KeySettingsChatFontScale           Key = "settings.chat.font_scale"
	KeySettingsChatFontScaleDesc       Key = "settings.chat.font_scale_desc"
	KeySettingsBotsHeading             Key = "settings.bots.heading"
	KeySettingsBotsEnabled             Key = "settings.bots.enabled"
	KeySettingsBotsEnabledDesc         Key = "settings.bots.enabled_desc"
	KeySettingsBotsKeepDaemonAlive     Key = "settings.bots.keep_daemon_alive"
	KeySettingsBotsKeepDaemonAliveDesc Key = "settings.bots.keep_daemon_alive_desc"
	KeySettingsBotsAutoApproveUI       Key = "settings.bots.auto_approve_ui"
	KeySettingsBotsAutoApproveUIDesc   Key = "settings.bots.auto_approve_ui_desc"
)

var catalogs = map[Locale]map[Key]string{
	LocaleEN:   catalogEN,
	LocaleZhCN: catalogZhCN,
}

// SupportedLocales returns all registered UI locales in deterministic order.
func SupportedLocales() []Locale {
	return []Locale{LocaleEN, LocaleZhCN}
}

// NormalizeLocale canonicalizes locale strings (such as "zh", "zh_CN", "zh-Hans",
// "en-US") into a supported Locale, falling back to LocaleEN.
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

// T resolves key for locale, falling back to English (en) if missing in the
// requested locale, and finally returning string(key) if completely unknown.
func T(locale Locale, key Key) string {
	return lookupCatalog(catalogs, locale, key)
}

// Tf resolves key for locale and formats it with args when args is non-empty.
func Tf(locale Locale, key Key, args ...any) string {
	tmpl := T(locale, key)
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

// Has reports whether locale explicitly defines a non-empty entry for key.
func Has(locale Locale, key Key) bool {
	cat, ok := catalogs[NormalizeLocale(string(locale))]
	if !ok {
		return false
	}
	v, exists := cat[key]
	return exists && v != ""
}

// Catalog returns a defensive copy of the catalog for locale (or en if unsupported).
func Catalog(locale Locale) map[Key]string {
	norm := NormalizeLocale(string(locale))
	src := catalogs[norm]
	if src == nil {
		src = catalogEN
	}
	dst := make(map[Key]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Keys returns all canonical keys in the English baseline catalog in sorted order.
func Keys() []Key {
	keys := make([]Key, 0, len(catalogEN))
	for k := range catalogEN {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

func lookupCatalog(table map[Locale]map[Key]string, locale Locale, key Key) string {
	norm := NormalizeLocale(string(locale))
	if cat := table[norm]; cat != nil {
		if val := cat[key]; val != "" {
			return val
		}
	}
	if en := table[LocaleEN]; en != nil {
		if val := en[key]; val != "" {
			return val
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

// NewTranslator constructs a Translator initialized to locale (normalized with
// fallback to LocaleEN).
func NewTranslator(locale Locale) *Translator {
	return &Translator{
		locale:   NormalizeLocale(string(locale)),
		catalogs: catalogs,
	}
}

// Locale returns the currently active locale.
func (t *Translator) Locale() Locale {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.locale
}

// SetLocale switches the active display locale (unsupported locales fall back to en).
func (t *Translator) SetLocale(locale Locale) {
	t.mu.Lock()
	t.locale = NormalizeLocale(string(locale))
	t.mu.Unlock()
}

// T resolves key in the Translator's active locale with fallback to en.
func (t *Translator) T(key Key) string {
	t.mu.RLock()
	loc := t.locale
	table := t.catalogs
	t.mu.RUnlock()
	return lookupCatalog(table, loc, key)
}

// Tf resolves key in the Translator's active locale and formats it with args.
func (t *Translator) Tf(key Key, args ...any) string {
	tmpl := t.T(key)
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}
