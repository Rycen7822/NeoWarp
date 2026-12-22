package i18n

import (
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
		KeySplitsHorizontal, KeySplitsVertical,
		KeyFindTitle, KeyFindMatchCount,
		KeyPaletteTitle, KeyToolbeltRichInputTitle,
		KeySettingsTitle, KeySettingsConfigCorruptRecovered,
		KeyFontsUIHeading, KeyFontsTerminalHeading,
		KeyThemeImportUnsupportedBackgroundImg, KeyThemeImportUnsupportedBlurGlass,
		KeyFilesTitle, KeyFilesPreviewImage,
		KeyGitReviewTitle, KeyGitWorkingTreeView, KeyGitToolChangesView,
		KeyProjectsTitle, KeyProjectsShowHidden72h,
		KeyDiagTitle, KeyDiagMinidumpCaptured, KeyDiagSanitizedBadge,
		KeyChatTitle, KeyChatNewTab, KeyChatToggleTerminalCover,
		KeyBotsTitle, KeyBotsHome, KeyBotsChiefOfStaff,
		KeySettingsChatHeading, KeySettingsBotsHeading, KeySettingsBotsEnabled,
		KeySettingsSelfControlHeading, KeySettingsSelfControlEnabled,
		KeySettingsSelfControlExternalClients, KeySettingsSelfControlDisabledNotice,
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
