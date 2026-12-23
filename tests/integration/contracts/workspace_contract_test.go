package contracts_test

import (
	"errors"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

func TestClassifyPath(t *testing.T) {
	cases := map[string]workspace.PathKind{
		`C:\src\app`:                        workspace.PathWindowsNative,
		`d:/src/app`:                        workspace.PathWindowsNative,
		`\\wsl$\Ubuntu\home\me`:             workspace.PathWindowsUNC,
		`\\wsl.localhost\Ubuntu\home\me`:    workspace.PathWindowsUNC,
		`//server/share/x`:                  workspace.PathWindowsUNC,
		`\\?\UNC\wsl.localhost\Ubuntu\home`: workspace.PathWindowsExtendedUNC,
		`\\?\C:\src`:                        workspace.PathWindowsExtendedUNC,
		`/home/me/app`:                      workspace.PathLinux,
		`file:///home/me/app`:               workspace.PathOther,
		`src/main.go`:                       workspace.PathOther,
		`C:relative`:                        workspace.PathOther,
		``:                                  workspace.PathOther,
	}
	for in, want := range cases {
		if got := workspace.ClassifyPath(in); got != want {
			t.Errorf("ClassifyPath(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestHostValidate(t *testing.T) {
	valid := []workspace.Host{
		{Kind: workspace.HostLocal, ID: "local"},
		{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		{Kind: workspace.HostRemote, ID: "gpu-box"},
	}
	for _, h := range valid {
		if err := h.Validate(); err != nil {
			t.Errorf("%+v: unexpected error %v", h, err)
		}
	}
	invalid := []workspace.Host{
		{Kind: "ssh", ID: "x"},
		{Kind: workspace.HostLocal},
		{Kind: workspace.HostWSL, ID: "Ubuntu"},
		{Kind: workspace.HostLocal, ID: "local", Distro: "Ubuntu"},
	}
	for _, h := range invalid {
		if err := h.Validate(); !errors.Is(err, workspace.ErrInvalidHost) {
			t.Errorf("%+v: got %v, want ErrInvalidHost", h, err)
		}
	}
}
