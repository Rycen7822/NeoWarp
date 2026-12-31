package i18n

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

var printfVerbRE = regexp.MustCompile(`%(?:[+#0\- ]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[vTtbcdoOqxXUeEfFgGspq]|%)`)

func TestCatalogKeyParityENAndZhCN(t *testing.T) {
	if len(catalogEN) == 0 {
		t.Fatal("English catalog must not be empty")
	}
	if len(catalogEN) != len(catalogZhCN) {
		t.Errorf("catalog size mismatch: en=%d zh-CN=%d", len(catalogEN), len(catalogZhCN))
	}

	var missingInZh []Key
	for k, v := range catalogEN {
		if v == "" {
			t.Errorf("en catalog has empty string for key %q", k)
		}
		zhVal, ok := catalogZhCN[k]
		if !ok {
			missingInZh = append(missingInZh, k)
			continue
		}
		if zhVal == "" {
			t.Errorf("zh-CN catalog has empty string for key %q", k)
		}
		enVerbs := extractFormatVerbs(v)
		zhVerbs := extractFormatVerbs(zhVal)
		if !stringSlicesEqual(enVerbs, zhVerbs) {
			t.Errorf("format verb mismatch for %q: en=%v zh-CN=%v", k, enVerbs, zhVerbs)
		}
	}

	var extraInZh []Key
	for k := range catalogZhCN {
		if _, ok := catalogEN[k]; !ok {
			extraInZh = append(extraInZh, k)
		}
	}

	sort.Slice(missingInZh, func(i, j int) bool { return missingInZh[i] < missingInZh[j] })
	sort.Slice(extraInZh, func(i, j int) bool { return extraInZh[i] < extraInZh[j] })

	if len(missingInZh) > 0 {
		t.Errorf("keys present in en but missing in zh-CN: %v", missingInZh)
	}
	if len(extraInZh) > 0 {
		t.Errorf("keys present in zh-CN but missing in en: %v", extraInZh)
	}
}

func TestFallbackAndLocaleNormalization(t *testing.T) {
	normCases := []struct {
		raw  string
		want Locale
	}{
		{"en", LocaleEN},
		{"en-US", LocaleEN},
		{"EN_GB", LocaleEN},
		{"zh-CN", LocaleZhCN},
		{"zh_cn", LocaleZhCN},
		{"zh-Hans", LocaleZhCN},
		{"zh", LocaleZhCN},
		{"fr-FR", LocaleEN},
		{"", LocaleEN},
	}
	for _, tc := range normCases {
		if got := NormalizeLocale(tc.raw); got != tc.want {
			t.Errorf("NormalizeLocale(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if got := T(Locale("ja-JP"), KeySettingsTitle); got != "Settings" {
		t.Fatalf("unsupported locale fallback got %q, want %q", got, "Settings")
	}

	if got := T(LocaleZhCN, KeySettingsTitle); got != "设置" {
		t.Fatalf("zh-CN SettingsTitle = %q, want %q", got, "设置")
	}

	partial := map[Locale]map[Key]string{
		LocaleEN:   {KeyFindNoMatches: "No matches", KeyFindTitle: "Find in Terminal"},
		LocaleZhCN: {KeyFindTitle: "终端查找"},
	}
	if got := lookupCatalog(partial, LocaleZhCN, KeyFindNoMatches); got != "No matches" {
		t.Fatalf("missing zh-CN key should fall back to en, got %q", got)
	}

	const unknownKey Key = "nonexistent.ui.key"
	if got := T(LocaleZhCN, unknownKey); got != string(unknownKey) {
		t.Fatalf("unknown key fallback = %q, want %q", got, unknownKey)
	}

	if got := Tf(LocaleEN, KeyFindMatchCount, 2, 10); got != "2 of 10" {
		t.Fatalf("en Tf match count = %q", got)
	}
	if got := Tf(LocaleZhCN, KeyFindMatchCount, 2, 10); got != "第 2 / 10 项" {
		t.Fatalf("zh-CN Tf match count = %q", got)
	}
}

func TestTranslatorSwitchAndConcurrency(t *testing.T) {
	tr := NewTranslator(LocaleEN)
	if tr.Locale() != LocaleEN || tr.T(KeyTabsNew) != "New Tab" {
		t.Fatalf("unexpected initial translator state: locale=%q tabs.new=%q", tr.Locale(), tr.T(KeyTabsNew))
	}
	tr.SetLocale(LocaleZhCN)
	if tr.Locale() != LocaleZhCN || tr.T(KeyTabsNew) != "新建标签页" {
		t.Fatalf("unexpected zh-CN translator state: locale=%q tabs.new=%q", tr.Locale(), tr.T(KeyTabsNew))
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if (idx+j)%2 == 0 {
					tr.SetLocale(LocaleEN)
				} else {
					tr.SetLocale(LocaleZhCN)
				}
				if tr.T(KeyPaletteTitle) == "" {
					t.Errorf("empty translation returned concurrently")
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestCatalogCoversRequiredDomains(t *testing.T) {
	requiredKeys := []Key{
		KeyTabsNew, KeyTabsUndoClose,
		KeySplitsHorizontal, KeySplitsVertical, KeySplitsSwapPanes,
		KeyFindTitle, KeyFindMatchCount,
		KeyPaletteTitle, KeyToolbeltRichInputTitle,
		KeySettingsTitle, KeySettingsConfigCorruptRecovered,
		KeyFontsUIHeading, KeyFontsTerminalHeading,
		KeyThemeImportUnsupportedBackgroundImg, KeyThemeImportUnsupportedBlurGlass,
		KeyFilesTitle, KeyFilesPreviewImage,
		KeyGitReviewTitle, KeyGitWorkingTreeView, KeyGitToolChangesView,
		KeyProjectsTitle, KeyProjectsShowHidden72h,
		KeyProjectsRenameSession, KeyProjectsSessionTitle, KeyProjectsEnterSessionTitle,
		KeyProjectsSessionTitleRequired, KeyProjectsRenameSessionFailed,
		KeyDiagTitle, KeyDiagMinidumpCaptured, KeyDiagSanitizedBadge,
		KeyChatTitle, KeyChatNewTab, KeyChatSplitRight,
		KeyBotsTitle, KeyBotsHome, KeyBotsChiefOfStaff,
		KeySettingsChatHeading, KeySettingsBotsHeading, KeySettingsBotsEnabled,
		KeySettingsSelfControlHeading, KeySettingsSelfControlEnabled,
		KeySettingsSelfControlExternalClients, KeySettingsSelfControlDisabledNotice,
		KeySettingsChannelsHeading, KeySettingsChannelsEmptyTitle, KeySettingsChannelsEmptyDesc,
		KeySettingsChannelsGeneratePairing, KeySettingsChannelsAllowedSenders,
		KeyBoardRemoteSync, KeyBoardRemoteSyncStop, KeyBoardRemoteSynced,
		KeyShellCrossProjectApprovalTitle, KeyShellApprovalScopeOnce,
		KeyShellApprovalScopeSession, KeyShellApprovalScopeProject,
		KeyShellApprovalScopeRevoke, KeyKitToastDismiss, KeyKitStatusPillProgress,
	}
	for _, loc := range SupportedLocales() {
		for _, k := range requiredKeys {
			if !Has(loc, k) {
				t.Errorf("locale %q missing required domain key %q", loc, k)
			}
		}
	}
}

func TestCatalogNoForbiddenBotsTranslation(t *testing.T) {
	for k, v := range catalogZhCN {
		if strings.Contains(v, "机器人") {
			t.Errorf("zh-CN catalog key %q uses forbidden term '机器人': %q (keep 'Bot'/'Bots')", k, v)
		}
	}
}

func extractFormatVerbs(s string) []string {
	matches := printfVerbRE.FindAllString(s, -1)
	var verbs []string
	for _, m := range matches {
		if m == "%%" {
			continue
		}
		verbs = append(verbs, m)
	}
	return verbs
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestI18nOverlaysOverrideAddMalformedReloadAndConcurrency(t *testing.T) {
	t.Cleanup(func() {
		_, _ = LoadOverlays("")
	})

	tr := NewTranslator(LocaleZhCN)
	dataDir := t.TempDir()
	localesDir := filepath.Join(dataDir, "locales")
	if err := os.MkdirAll(localesDir, 0o755); err != nil {
		t.Fatalf("mkdir locales: %v", err)
	}

	enFile := filepath.Join(localesDir, "en.json")
	zhFile := filepath.Join(localesDir, "zh-CN.json")
	ignoredFile := filepath.Join(localesDir, "fr.json")
	if err := os.WriteFile(enFile, []byte(`{
		"settings.title": "Preferences",
		"plugin.hello": "Hello %s",
		"plugin.en_only": "English Plugin Label"
	}`), 0o600); err != nil {
		t.Fatalf("write en.json: %v", err)
	}
	if err := os.WriteFile(zhFile, []byte(`{
		"settings.title": "首选项",
		"plugin.hello": "你好 %s"
	}`), 0o600); err != nil {
		t.Fatalf("write zh-CN.json: %v", err)
	}
	if err := os.WriteFile(ignoredFile, []byte(`{"settings.title":"Parametres"}`), 0o600); err != nil {
		t.Fatalf("write fr.json: %v", err)
	}

	n, err := LoadOverlays(dataDir)
	if err != nil || n != 5 {
		t.Fatalf("LoadOverlays = (%d, %v), want (5, nil)", n, err)
	}
	if got := T(LocaleEN, KeySettingsTitle); got != "Preferences" {
		t.Fatalf("EN settings.title = %q, want Preferences", got)
	}
	if got := T(LocaleZhCN, KeySettingsTitle); got != "首选项" {
		t.Fatalf("zh-CN settings.title = %q, want 首选项", got)
	}
	if got := tr.T(KeySettingsTitle); got != "首选项" {
		t.Fatalf("existing Translator did not pick up overlay: %q", got)
	}
	if got := Tf(LocaleZhCN, Key("plugin.hello"), "NeoWarp"); got != "你好 NeoWarp" {
		t.Fatalf("zh-CN Tf(plugin.hello) = %q", got)
	}
	if got := T(LocaleZhCN, Key("plugin.en_only")); got != "English Plugin Label" {
		t.Fatalf("zh-CN fallback to EN overlay = %q, want English Plugin Label", got)
	}
	if !Has(LocaleEN, Key("plugin.en_only")) || Has(LocaleZhCN, Key("plugin.en_only")) {
		t.Fatal("Has must reflect locale-specific overlay presence")
	}
	if cat := Catalog(LocaleEN); cat[KeySettingsTitle] != "Preferences" || cat[Key("plugin.en_only")] != "English Plugin Label" {
		t.Fatalf("Catalog(en) missing overlay values")
	}
	foundPluginKey := false
	for _, k := range Keys() {
		if k == Key("plugin.en_only") {
			foundPluginKey = true
			break
		}
	}
	if !foundPluginKey {
		t.Fatal("Keys() must include active EN overlay keys")
	}

	if err := os.WriteFile(zhFile, []byte(`{malformed json`), 0o600); err != nil {
		t.Fatalf("corrupt zh-CN.json: %v", err)
	}
	if err := os.WriteFile(enFile, []byte(`{"settings.title":"Preferences v2"}`), 0o600); err != nil {
		t.Fatalf("update en.json: %v", err)
	}
	reloaded, err := ReloadOverlays()
	if err == nil || reloaded != 1 {
		t.Fatalf("ReloadOverlays with malformed zh-CN.json = (%d, %v), want (1, non-nil err)", reloaded, err)
	}
	if got := T(LocaleEN, KeySettingsTitle); got != "Preferences v2" {
		t.Fatalf("valid en.json must reload despite malformed zh-CN.json, got %q", got)
	}
	if got := T(LocaleZhCN, KeySettingsTitle); got != "设置" {
		t.Fatalf("malformed zh-CN.json must fall back cleanly to built-in 设置, got %q", got)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if T(LocaleEN, KeySettingsTitle) == "" || tr.T(KeyTabsNew) == "" {
					t.Errorf("concurrent i18n read returned empty string")
				}
				_ = Has(LocaleEN, KeySettingsTitle)
				_ = Catalog(LocaleZhCN)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				_, _ = ReloadOverlays()
			}
		}()
	}
	wg.Wait()

	if n, err := LoadOverlays(""); err != nil || n != 0 {
		t.Fatalf("LoadOverlays clear = (%d, %v), want (0, nil)", n, err)
	}
	if T(LocaleEN, KeySettingsTitle) != "Settings" || T(LocaleZhCN, KeySettingsTitle) != "设置" {
		t.Fatal("clearing i18n overlays must restore built-in catalogs")
	}
}
