package path

import (
	"errors"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

func mustMapper(t *testing.T, host workspace.Host, localOS string) *Mapper {
	t.Helper()
	m, err := NewMapperForOS(host, localOS)
	if err != nil {
		t.Fatalf("NewMapperForOS(%+v, %q): %v", host, localOS, err)
	}
	return m
}

func TestParseWSLUNC(t *testing.T) {
	cases := []struct {
		in     string
		wantOK bool
		distro string
		linux  string
	}{
		{`\\wsl.localhost\Ubuntu\home\me\app`, true, "Ubuntu", "/home/me/app"},
		{`\\WSL.LOCALHOST\Ubuntu-22.04\home\me\`, true, "Ubuntu-22.04", "/home/me"},
		{`\\wsl$\Ubuntu\home\me\app`, true, "Ubuntu", "/home/me/app"},
		{`\\WSL$\Ubuntu`, true, "Ubuntu", "/"},
		{`\\wsl.localhost\Ubuntu\`, true, "Ubuntu", "/"},
		{`//wsl.localhost/Ubuntu/home/me/app`, true, "Ubuntu", "/home/me/app"},
		{`//wsl$/Ubuntu/home/me/app`, true, "Ubuntu", "/home/me/app"},
		{`\\?\UNC\wsl.localhost\Ubuntu\home\me\app`, true, "Ubuntu", "/home/me/app"},
		{`\\?\unc\wsl$\Ubuntu\home\me\..\you`, true, "Ubuntu", "/home/you"},
		{`//?/UNC/wsl.localhost/Ubuntu`, true, "Ubuntu", "/"},
		{`\\?\UNC\wsl.localhost\Ubuntu\..\Debian\etc`, true, "Ubuntu", "/Debian/etc"},
		{`\\?\D:\a\b`, false, "", ""},
		{`\\server\share\a\b`, false, "", ""},
		{`\\?\UNC\server\share\a\b`, false, "", ""},
		{`D:\a\b`, false, "", ""},
		{`/home/me/app`, false, "", ""},
		{"\\\\wsl$\\Ubuntu\\a\x00b", false, "", ""},
	}
	for _, tc := range cases {
		got, ok := ParseWSLUNC(tc.in)
		if ok != tc.wantOK {
			t.Errorf("ParseWSLUNC(%q) ok = %v, want %v (got %+v)", tc.in, ok, tc.wantOK, got)
			continue
		}
		if ok && (got.Distro != tc.distro || got.LinuxPath != tc.linux) {
			t.Errorf("ParseWSLUNC(%q) = %+v, want distro=%q linux=%q", tc.in, got, tc.distro, tc.linux)
		}
	}

	wslDeviceCases := []struct {
		in   string
		want bool
	}{
		{`\\wsl.localhost.\Ubuntu\home\me\train.log`, true},
		{`\\wsl$.\Ubuntu\home\me\train.log`, true},
		{`\??\UNC\wsl.localhost\Ubuntu\home\me\train.log`, true},
		{`\\?\GLOBALROOT\Device\Mup\wsl.localhost\Ubuntu\home\me\train.log`, true},
		{`\\?\GLOBALROOT\Device\Mup\wsl$\Ubuntu\home\me\train.log`, true},
		{`\\?\GLOBALROOT\Device\P9Rdr\wsl.localhost\Ubuntu\home\me\train.log`, true},
		{`\\.\GLOBALROOT\Device\P9Rdr\;Ubuntu\home\me\train.log`, true},
		{`\Device\P9Rdr\Ubuntu\home\me\train.log`, true},
		{`\\?\GLOBALROOT\Device\HarddiskVolume1\Users\me\train.log`, false},
		{`\\?\GLOBALROOT\Device\Mup\fileserver\share\train.log`, false},
		{`\??\UNC\fileserver\share\train.log`, false},
		{`C:\Users\me\wsl.localhost\train.log`, false},
	}
	for _, tc := range wslDeviceCases {
		if got := IsWSLUNC(tc.in); got != tc.want {
			t.Errorf("IsWSLUNC(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestWSLMapperConversionsAndClipboard(t *testing.T) {
	m := mustMapper(t, workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}, "windows")

	toLinuxCases := map[string]string{
		`/home/me/app`:                       `/home/me/app`,
		`/home/me/app/`:                      `/home/me/app`,
		`/`:                                  `/`,
		`\\wsl.localhost\Ubuntu\home\me\app`: `/home/me/app`,
		`\\wsl$\ubuntu\home\me\app`:          `/home/me/app`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\me\app`: `/home/me/app`,
		`\\?\UNC\wsl$\UBUNTU\`:                     `/`,
		`//wsl.localhost/Ubuntu/home/Me/App`:       `/home/Me/App`,
	}
	for in, want := range toLinuxCases {
		got, err := m.ToLinux(in)
		if err != nil || got != want {
			t.Errorf("ToLinux(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	foreignInputs := []string{
		`\\wsl$\Debian\home\me`,
		`\\?\UNC\wsl.localhost\Debian\home\me`,
		`\\fileserver\share\repo`,
		`D:\a\b`,
		`\\?\D:\a\b`,
	}
	for _, in := range foreignInputs {
		if got, err := m.ToLinux(in); !errors.Is(err, workspace.ErrForeignPath) {
			t.Errorf("ToLinux(%q) = (%q, %v), want ErrForeignPath", in, got, err)
		}
		if got, err := m.ToNative(in); !errors.Is(err, workspace.ErrForeignPath) {
			t.Errorf("ToNative(%q) = (%q, %v), want ErrForeignPath", in, got, err)
		}
	}

	nativeCases := map[string]string{
		`/home/me/app`:              `\\wsl.localhost\Ubuntu\home\me\app`,
		`/`:                         `\\wsl.localhost\Ubuntu\`,
		`\\wsl$\Ubuntu\home\me\app`: `\\wsl.localhost\Ubuntu\home\me\app`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\me\app`: `\\wsl.localhost\Ubuntu\home\me\app`,
		`src/main.go`:         `src/main.go`,
		`file:///home/me/app`: `file:///home/me/app`,
	}
	for in, want := range nativeCases {
		got, err := m.ToNative(in)
		if err != nil || got != want {
			t.Errorf("ToNative(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	clipCases := map[string]string{
		`/home/me/app`:                             `/home/me/app`,
		`\\wsl.localhost\Ubuntu\home\me\app`:       `/home/me/app`,
		`\\wsl$\Ubuntu\home\me\app`:                `/home/me/app`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\me\app`: `/home/me/app`,
		`file:///home/me/app`:                      `file:///home/me/app`,
		`file:///C:/src/app`:                       `file:///C:/src/app`,
		`src/main.go`:                              `src/main.go`,
		`./relative/file.txt`:                      `./relative/file.txt`,
		``:                                         ``,
	}
	for in, want := range clipCases {
		if got := m.ClipboardForm(in); got != want {
			t.Errorf("ClipboardForm(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocalAndRemoteMappers(t *testing.T) {
	winLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "windows")
	if got, err := winLocal.ToNative(`D:\a\b`); err != nil || got != `D:\a\b` {
		t.Errorf("winLocal.ToNative = (%q, %v), want D:\\a\\b", got, err)
	}
	if _, err := winLocal.ToLinux(`D:\a\b`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("winLocal.ToLinux = %v, want ErrForeignPath", err)
	}
	if _, err := winLocal.ToNative(`\\wsl$\Ubuntu\home\me`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("winLocal.ToNative(wsl) = %v, want ErrForeignPath", err)
	}
	if _, err := winLocal.ToNative(`/home/me`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("winLocal.ToNative(linux) = %v, want ErrForeignPath", err)
	}
	if got := winLocal.ClipboardForm(`D:\a\b`); got != `D:\a\b` {
		t.Errorf("winLocal.ClipboardForm = %q, want unchanged", got)
	}

	linuxLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "linux")
	if got, err := linuxLocal.ToNative(`/home/me/app`); err != nil || got != `/home/me/app` {
		t.Errorf("linuxLocal.ToNative = (%q, %v)", got, err)
	}
	if _, err := linuxLocal.ToNative(`D:\a\b`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("linuxLocal.ToNative(win) = %v, want ErrForeignPath", err)
	}
	if _, err := linuxLocal.ToLinux(`/home/me/app`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("linuxLocal.ToLinux = %v, want ErrForeignPath", err)
	}

	remote := mustMapper(t, workspace.Host{Kind: workspace.HostRemote, ID: "gpu-01"}, "windows")
	if got, err := remote.ToLinux(`/srv/work/`); err != nil || got != `/srv/work` {
		t.Errorf("remote.ToLinux = (%q, %v)", got, err)
	}
	if _, err := remote.ToLinux(`D:\a\b`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("remote.ToLinux(win) = %v, want ErrForeignPath", err)
	}
	if _, err := remote.ToNative(`/srv/work`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("remote.ToNative = %v, want ErrForeignPath", err)
	}
}

func TestSamePathCaseSensitivityAndUNCNormalization(t *testing.T) {
	winLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "windows")
	if !winLocal.SamePath(`D:\Repo\Sub\..\File.Go`, `\\?\d:/repo/file.go`) {
		t.Error("Windows local SamePath must be case-insensitive and unify extended drive paths")
	}
	if !winLocal.SamePath(`\\Server\Share\Dir\`, `\\?\UNC\server\share\dir`) {
		t.Error("Windows local SamePath must unify standard and extended UNC")
	}
	if winLocal.SamePath(`D:\Repo\a`, `E:\Repo\a`) {
		t.Error("different drives must not match")
	}

	wsl := mustMapper(t, workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}, "windows")
	if !wsl.SamePath(`\\wsl.localhost\Ubuntu\home\Me\App`, `\\?\UNC\wsl$\ubuntu\home\Me\App\`) {
		t.Error("WSL SamePath must unify standard/extended UNC and match distro case-insensitively")
	}
	if !wsl.SamePath(`/home/Me/App`, `\\wsl$\Ubuntu\home\Me\App`) {
		t.Error("WSL SamePath must match Linux path with UNC form")
	}
	if wsl.SamePath(`/home/Me/App`, `/home/me/app`) {
		t.Error("WSL SamePath must be case-sensitive on Linux path components")
	}
	if wsl.SamePath(`\\wsl$\Ubuntu\home\me`, `\\wsl$\Debian\home\me`) {
		t.Error("WSL SamePath must reject different distros")
	}

	linuxLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "linux")
	if !linuxLocal.SamePath(`/home/me/app/`, `/home/me/sub/../app`) {
		t.Error("Linux local SamePath must clean paths")
	}
	if linuxLocal.SamePath(`/home/Me/App`, `/home/me/app`) {
		t.Error("Linux local SamePath must be case-sensitive")
	}
}

func TestBoundaryContainmentAndSafeJoin(t *testing.T) {
	wsl := mustMapper(t, workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}, "windows")
	root := `\\wsl$\Ubuntu\home\me\repo`

	if rel, err := wsl.RelWithin(root, `\\?\UNC\wsl.localhost\Ubuntu\home\me\repo\src\main.go`); err != nil || rel != "src/main.go" {
		t.Errorf("RelWithin extended UNC = (%q, %v), want (src/main.go, nil)", rel, err)
	}
	if rel, err := wsl.RelWithin(root, `/home/me/repo`); err != nil || rel != "." {
		t.Errorf("RelWithin self = (%q, %v), want (., nil)", rel, err)
	}
	if rel, err := wsl.RelWithin(root, `src/sub/../main.go`); err != nil || rel != "src/main.go" {
		t.Errorf("RelWithin relative = (%q, %v), want (src/main.go, nil)", rel, err)
	}

	escapes := []string{
		`/home/me/repo2/main.go`,
		`/home/me/repo/../other/secret`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\me\other\secret`,
		`../secret`,
		`a/b/../../../secret`,
	}
	for _, bad := range escapes {
		if rel, err := wsl.RelWithin(root, bad); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("RelWithin(%q) = (%q, %v), want ErrOutsideRoot", bad, rel, err)
		}
		if wsl.Contains(root, bad) {
			t.Errorf("Contains(%q) = true, want false", bad)
		}
	}

	if _, err := wsl.RelWithin(root, `\\wsl$\Debian\home\me\repo\a.go`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Errorf("RelWithin other distro = %v, want ErrForeignPath", err)
	}

	if joined, err := wsl.SafeJoin(root, `src/pkg/file.go`); err != nil || joined != `/home/me/repo/src/pkg/file.go` {
		t.Errorf("SafeJoin = (%q, %v)", joined, err)
	}
	if _, err := wsl.SafeJoin(`/`, `../etc/passwd`); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("SafeJoin root traversal = %v, want ErrOutsideRoot", err)
	}
	if _, err := wsl.SafeJoin(root, `/etc/passwd`); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("SafeJoin absolute rel = %v, want ErrInvalidPath", err)
	}

	winLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "windows")
	if rel, err := winLocal.RelWithin(`D:\Repo`, `\\?\d:\repo\Sub\File.go`); err != nil || rel != "Sub/File.go" {
		t.Errorf("winLocal RelWithin = (%q, %v), want (Sub/File.go, nil)", rel, err)
	}
	if _, err := winLocal.RelWithin(`D:\Repo`, `D:\Repo2\File.go`); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("winLocal sibling prefix must fail with ErrOutsideRoot, got %v", err)
	}
	if _, err := winLocal.RelWithin(`D:\Repo`, `C:\Repo\File.go`); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("winLocal different drive must fail with ErrOutsideRoot, got %v", err)
	}
	if _, err := winLocal.RelWithin(`D:\Repo`, `C:relative`); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("winLocal drive-relative must fail with ErrInvalidPath, got %v", err)
	}
	if joined, err := winLocal.SafeJoin(`\\?\D:\Repo`, `src/a.go`); err != nil || joined != `D:\Repo\src\a.go` {
		t.Errorf("winLocal SafeJoin = (%q, %v), want D:\\Repo\\src\\a.go", joined, err)
	}
}

func TestValidateRelPath(t *testing.T) {
	if got, err := ValidateRelPath(`src/main.go`); err != nil || got != `src/main.go` {
		t.Errorf("ValidateRelPath valid = (%q, %v)", got, err)
	}
	bad := []string{
		"",
		".",
		"..",
		"../secret",
		"src/../secret",
		"/etc/passwd",
		`\windows\system32`,
		`C:\src\a.go`,
		`C:relative`,
		`src//a.go`,
		"src/a\x00b",
		"file:///etc/passwd",
	}
	for _, in := range bad {
		if got, err := ValidateRelPath(in); err == nil {
			t.Errorf("ValidateRelPath(%q) = %q, want error", in, got)
		}
	}
}

func TestWSLUNCDeviceAndMixedSlashIsolation(t *testing.T) {
	winLocal := mustMapper(t, workspace.Host{Kind: workspace.HostLocal, ID: "local"}, "windows")
	wsl := mustMapper(t, workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}, "windows")

	wslPaths := []string{
		`\\?\wsl.localhost\Ubuntu\home\me\repo`,
		`\\.\wsl$\Ubuntu\home\me\repo`,
		`\\.\UNC\wsl$\Ubuntu\home\me\repo`,
		`\\?/UNC/wsl.localhost/Ubuntu/home/me/repo`,
		`//?\UNC\wsl.localhost\Ubuntu\home\me\repo`,
		`\\./UNC/wsl$/Ubuntu/home/me/repo`,
	}
	for _, p := range wslPaths {
		if !IsWSLUNC(p) {
			t.Errorf("IsWSLUNC(%q) = false, want true", p)
		}
		parsed, ok := ParseWSLUNC(p)
		if !ok || parsed.LinuxPath != "/home/me/repo" || parsed.Distro != "Ubuntu" {
			t.Errorf("ParseWSLUNC(%q) = (%+v, %v), want Ubuntu /home/me/repo", p, parsed, ok)
		}
		if norm, err := winLocal.Normalize(p); !errors.Is(err, workspace.ErrForeignPath) {
			t.Errorf("winLocal.Normalize(%q) = (%q, %v), want ErrForeignPath", p, norm, err)
		}
		if got, err := wsl.ToLinux(p); err != nil || got != "/home/me/repo" {
			t.Errorf("wsl.ToLinux(%q) = (%q, %v), want /home/me/repo", p, got, err)
		}
	}
	if got, err := winLocal.Normalize(`\\?/C:/Users/me/repo`); err != nil || got != `C:\Users\me\repo` {
		t.Errorf("winLocal.Normalize(mixed drive) = (%q, %v), want C:\\Users\\me\\repo", got, err)
	}
}
