//go:build windows

package ipc

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsUIWakeEventOwnerOnlyDACL(t *testing.T) {
	w, err := openUIWake(t.TempDir())
	if err != nil {
		t.Fatalf("openUIWake: %v", err)
	}
	defer func() { _ = w.close() }()

	liveSDDL, ctrl, err := InspectHandleSDDL(w.wakeEv)
	if err != nil {
		t.Fatalf("InspectHandleSDDL: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("wake event DACL is not protected: sddl=%q ctrl=0x%x", liveSDDL, uint16(ctrl))
	}
	if !strings.HasPrefix(liveSDDL, "D:P") {
		t.Fatalf("expected D:P prefix, got %q", liveSDDL)
	}

	userSIDStr, err := CurrentUserSID()
	if err != nil {
		t.Fatalf("CurrentUserSID: %v", err)
	}
	currentUserSID, err := windows.StringToSid(userSIDStr)
	if err != nil {
		t.Fatalf("StringToSid(%q): %v", userSIDStr, err)
	}
	systemSID, err := windows.StringToSid("SY")
	if err != nil {
		t.Fatalf("StringToSid(SY): %v", err)
	}

	aces := acePattern.FindAllString(liveSDDL, -1)
	if len(aces) != 2 {
		t.Fatalf("expected 2 ACEs (SYSTEM + current user), got %d in %q", len(aces), liveSDDL)
	}
	seenSY := false
	seenUser := false
	for _, ace := range aces {
		inner := strings.TrimSuffix(strings.TrimPrefix(ace, "("), ")")
		fields := strings.Split(inner, ";")
		if len(fields) != 6 || fields[0] != "A" {
			t.Fatalf("unexpected ACE %q in %q", ace, liveSDDL)
		}
		rights, trustee := fields[2], fields[5]
		if rights != "GA" && rights != "0x1f0003" {
			t.Fatalf("unexpected event ACE rights %q in %q", rights, liveSDDL)
		}
		sid, err := windows.StringToSid(trustee)
		if err != nil {
			t.Fatalf("resolve trustee %q: %v", trustee, err)
		}
		switch {
		case sid.Equals(systemSID):
			seenSY = true
		case sid.Equals(currentUserSID):
			seenUser = true
		default:
			t.Fatalf("forbidden trustee %s in wake event DACL %q", fmt.Sprintf("%s (%s)", trustee, sid.String()), liveSDDL)
		}
	}
	if !seenSY || !seenUser {
		t.Fatalf("missing required trustees (SY=%v, user=%v) in %q", seenSY, seenUser, liveSDDL)
	}
}
