package vt

import (
	"bytes"
	"unsafe"
)

// What a Mirror reads of a terminal besides its rows, which a render state
// reads.

const (
	rowDataWrap           = 1
	rowDataSemanticPrompt = 6

	dataKittyKeyboardFlags = 8
	dataScrollbackRows     = 15
)

// ScrollbackRows returns how many rows the scrollback holds.
func (t *Terminal) ScrollbackRows() int {
	t.uptr = 0
	t.get(dataScrollbackRows, unsafe.Pointer(&t.uptr))
	return int(t.uptr)
}

// KittyKeyboardFlags returns the flags of the kitty keyboard protocol
// programs set.
func (t *Terminal) KittyKeyboardFlags() int {
	t.u8 = 0
	t.get(dataKittyKeyboardFlags, unsafe.Pointer(&t.u8))
	return int(t.u8)
}

// ModifyOtherKeys reports whether xterm's modifyOtherKeys mode 2 is on
// (CSI > 4 ; 2 m). The library tells it in no GhosttyTerminalData, but a
// key encoder takes it from the terminal with the other modes: without the
// Kitty keyboard protocol, Ctrl+P is CSI 27 ; 5 ; 112 ~ in mode 2, and ^P
// otherwise.
func (t *Terminal) ModifyOtherKeys() bool {
	if t.keyEnc == nil {
		e, err := NewKeyEncoder()
		if err != nil {
			return false
		}
		t.keyEnc = e
	}
	e := t.keyEnc
	t.args[0], t.args[1] = e.h, t.h
	callv(fnKeyEncoderSetoptFromTerminal, t.args[:2])
	t.u8 = 0
	t.args[0], t.args[1], t.args[2] = e.h, 5, uintptr(unsafe.Pointer(&t.u8))
	callv(fnKeyEncoderSetopt, t.args[:3])
	b := e.Encode(KeyEvent{Action: KeyPress, Key: KeyP, Mods: ModCtrl, Text: "p", Unshifted: 'p'})
	return bytes.HasPrefix(b, []byte("\x1b[27;"))
}
