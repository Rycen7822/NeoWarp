//go:build windows

package relay

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DefaultSealer returns a pure-Go Windows DPAPI sealer backed directly by
// Win32 CryptProtectData / CryptUnprotectData (zero CGO, zero PowerShell).
func DefaultSealer() Sealer {
	return dpapiSealer{}
}

type dpapiSealer struct{}

func (dpapiSealer) Available() bool {
	return true
}

func (dpapiSealer) Seal(plain []byte) ([]byte, error) {
	var in windows.DataBlob
	if len(plain) > 0 {
		in.Size = uint32(len(plain))
		in.Data = &plain[0]
	}
	var out windows.DataBlob
	err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	runtime.KeepAlive(plain)
	if err != nil {
		return nil, err
	}
	if out.Data == nil {
		return []byte{}, nil
	}
	defer func() {
		_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	}()
	src := unsafe.Slice(out.Data, out.Size)
	cp := make([]byte, len(src))
	copy(cp, src)
	return cp, nil
}

func (dpapiSealer) Unseal(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, ErrCredentialUnreadable
	}
	in := windows.DataBlob{
		Size: uint32(len(ciphertext)),
		Data: &ciphertext[0],
	}
	var out windows.DataBlob
	err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	runtime.KeepAlive(ciphertext)
	if err != nil {
		return nil, err
	}
	if out.Data == nil {
		return []byte{}, nil
	}
	defer func() {
		clear(unsafe.Slice(out.Data, out.Size))
		_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	}()
	src := unsafe.Slice(out.Data, out.Size)
	cp := make([]byte, len(src))
	copy(cp, src)
	return cp, nil
}
