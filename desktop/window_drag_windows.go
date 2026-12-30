//go:build windows

package desktop

import "syscall"

var (
	winDragUser32DLL     = syscall.NewLazyDLL("user32.dll")
	procGetAsyncKeyState = winDragUser32DLL.NewProc("GetAsyncKeyState")
)

const vkLButton = 0x01

func primaryMouseButtonDown() bool {
	state, _, _ := procGetAsyncKeyState.Call(vkLButton)
	return (uint16(state) & 0x8000) != 0
}
