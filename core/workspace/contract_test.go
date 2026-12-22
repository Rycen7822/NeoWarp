package workspace

import (
	"errors"
	"testing"
)

func TestClassifyPath(t *testing.T) {
	cases := map[string]PathKind{
		`C:\src\app`:                        PathWindowsNative,
		`d:/src/app`:                        PathWindowsNative,
		`\\wsl$\Ubuntu\home\me`:             PathWindowsUNC,
		`\\wsl.localhost\Ubuntu\home\me`:    PathWindowsUNC,
		`//server/share/x`:                  PathWindowsUNC,
		`\\?\UNC\wsl.localhost\Ubuntu\home`: PathWindowsExtendedUNC,
		`\\?\C:\src`:                        PathWindowsExtendedUNC,
		`/home/me/app`:                      PathLinux,
		`file:///home/me/app`:               PathOther,
		`src/main.go`:                       PathOther,
		`C:relative`:                        PathOther,
		``:                                  PathOther,
	}
	for in, want := range cases {
		if got := ClassifyPath(in); got != want {
			t.Errorf("ClassifyPath(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestHostValidate(t *testing.T) {
	valid := []Host{
		{Kind: HostLocal, ID: "local"},
		{Kind: HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		{Kind: HostRemote, ID: "gpu-box"},
	}
	for _, h := range valid {
		if err := h.Validate(); err != nil {
			t.Errorf("%+v: unexpected error %v", h, err)
		}
	}
	invalid := []Host{
		{Kind: "ssh", ID: "x"},
		{Kind: HostLocal},
		{Kind: HostWSL, ID: "Ubuntu"},
		{Kind: HostLocal, ID: "local", Distro: "Ubuntu"},
	}
	for _, h := range invalid {
		if err := h.Validate(); !errors.Is(err, ErrInvalidHost) {
			t.Errorf("%+v: got %v, want ErrInvalidHost", h, err)
		}
	}
}
