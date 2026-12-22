//go:build windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var acePattern = regexp.MustCompile(`\([^)]+\)`)

func validatePipeDACLTrustees(liveSDDL string, currentUserSID, systemSID *windows.SID) error {
	if currentUserSID == nil || systemSID == nil {
		return errors.New("currentUserSID and systemSID must be non-nil")
	}
	if !strings.HasPrefix(liveSDDL, "D:P") {
		return fmt.Errorf("expected protected DACL prefix D:P, got %q", liveSDDL)
	}
	aces := acePattern.FindAllString(liveSDDL, -1)
	if len(aces) != 2 {
		return fmt.Errorf("expected exactly 2 ACEs (SYSTEM + current user SID), got %d in %q", len(aces), liveSDDL)
	}
	seenSY := false
	seenUser := false
	for _, ace := range aces {
		inner := strings.TrimSuffix(strings.TrimPrefix(ace, "("), ")")
		fields := strings.Split(inner, ";")
		if len(fields) != 6 {
			return fmt.Errorf("unexpected ACE format %q in %q", ace, liveSDDL)
		}
		aceType, rights, trustee := fields[0], fields[2], fields[5]
		if aceType != "A" {
			return fmt.Errorf("unexpected ACE type %q in %q", aceType, ace)
		}
		if rights != "GA" && rights != "FA" && rights != "0x1f01ff" {
			return fmt.Errorf("unexpected ACE rights %q in %q", rights, ace)
		}
		sid, err := windows.StringToSid(trustee)
		if err != nil {
			return fmt.Errorf("resolve ACE trustee %q in %q: %w", trustee, liveSDDL, err)
		}
		matched := false
		if sid.Equals(systemSID) {
			seenSY = true
			matched = true
		}
		if sid.Equals(currentUserSID) {
			seenUser = true
			matched = true
		}
		if !matched {
			return fmt.Errorf("forbidden trustee %q (%s) granted access in pipe DACL %q", trustee, sid.String(), liveSDDL)
		}
	}
	if !seenSY || !seenUser {
		return fmt.Errorf("missing required trustees (SY=%v, user=%v) in %q", seenSY, seenUser, liveSDDL)
	}
	return nil
}

func TestWindowsNamedPipeDACLAndSingleInstance(t *testing.T) {
	dataDir := t.TempDir()

	lock1, err := AcquireInstanceLock(dataDir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock 1: %v", err)
	}
	defer func() { _ = lock1.Release() }()

	if !strings.HasPrefix(lock1.Name(), `Local\NeoWarpADE_Daemon_`) {
		t.Fatalf("unexpected mutex name: %q", lock1.Name())
	}

	lock2, err := AcquireInstanceLock(dataDir)
	if !errors.Is(err, ErrInstanceAlreadyRunning) {
		if lock2 != nil {
			_ = lock2.Release()
		}
		t.Fatalf("expected ErrInstanceAlreadyRunning on 2nd daemon mutex, got %v", err)
	}

	pipeName, err := DefaultPipeName(dataDir)
	if err != nil {
		t.Fatalf("DefaultPipeName: %v", err)
	}
	if !strings.HasPrefix(pipeName, `\\.\pipe\neowarp-ade-`) {
		t.Fatalf("unexpected pipe name: %q", pipeName)
	}

	ln, err := ListenNamedPipe(pipeName)
	if err != nil {
		t.Fatalf("ListenNamedPipe: %v", err)
	}
	defer func() { _ = ln.Close() }()

	ln2, err := ListenNamedPipe(pipeName)
	if !errors.Is(err, ErrInstanceAlreadyRunning) {
		if ln2 != nil {
			_ = ln2.Close()
		}
		t.Fatalf("expected ErrInstanceAlreadyRunning on 2nd Named Pipe bind, got %v", err)
	}

	userSID, err := CurrentUserSID()
	if err != nil {
		t.Fatalf("CurrentUserSID: %v", err)
	}
	wantConfigured := BuildOwnerOnlySDDL(userSID)
	if ln.ConfiguredSDDL() != wantConfigured {
		t.Fatalf("ConfiguredSDDL = %q, want %q", ln.ConfiguredSDDL(), wantConfigured)
	}

	liveSDDL, ctrl, err := ln.SecurityDescriptorSDDL()
	if err != nil {
		t.Fatalf("SecurityDescriptorSDDL: %v", err)
	}
	t.Logf("live kernel pipe SDDL: %s (control=0x%x)", liveSDDL, uint16(ctrl))

	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("pipe DACL is not protected (missing SE_DACL_PROTECTED): sddl=%q ctrl=0x%x", liveSDDL, uint16(ctrl))
	}
	currentUserSIDObj, err := windows.StringToSid(userSID)
	if err != nil {
		t.Fatalf("windows.StringToSid(%q): %v", userSID, err)
	}
	systemSIDObj, err := windows.StringToSid("SY")
	if err != nil {
		t.Fatalf("windows.StringToSid(SY): %v", err)
	}
	if err := validatePipeDACLTrustees(liveSDDL, currentUserSIDObj, systemSIDObj); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerConfig{ServerName: "neowarpd-winpipe-test"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, ln)
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, 3*time.Second)
	defer dialCancel()
	cli, err := Dial(dialCtx, ln.Endpoint(), ClientConfig{})
	if err != nil {
		t.Fatalf("Dial named pipe: %v", err)
	}

	hello, err := cli.Hello(dialCtx, "win-test", "1.0")
	if err != nil {
		t.Fatalf("Hello over named pipe: %v", err)
	}
	if hello.Server != "neowarpd-winpipe-test" {
		t.Fatalf("unexpected server name: %+v", hello)
	}

	var ping map[string]any
	if err := cli.Call(dialCtx, "rpc.ping", nil, &ping); err != nil {
		t.Fatalf("rpc.ping over named pipe: %v", err)
	}
	if ok, _ := ping["ok"].(bool); !ok {
		t.Fatalf("unexpected ping response: %+v", ping)
	}

	_ = cli.Close()
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not exit on context cancel")
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("Release lock1: %v", err)
	}
	lock3, err := AcquireInstanceLock(dataDir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock after release: %v", err)
	}
	_ = lock3.Release()
}

func TestValidatePipeDACLTrustees(t *testing.T) {
	systemSID, err := windows.StringToSid("SY")
	if err != nil {
		t.Fatalf("StringToSid(SY): %v", err)
	}
	laSID, err := windows.StringToSid("LA")
	if err != nil {
		t.Fatalf("StringToSid(LA): %v", err)
	}
	const nonAdminSIDStr = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	nonAdminSID, err := windows.StringToSid(nonAdminSIDStr)
	if err != nil {
		t.Fatalf("StringToSid(%q): %v", nonAdminSIDStr, err)
	}

	laSDDL := "D:P(A;;FA;;;SY)(A;;FA;;;LA)"
	if err := validatePipeDACLTrustees(laSDDL, laSID, systemSID); err != nil {
		t.Fatalf("expected LA DACL to pass when currentUserSID is LA (%s): %v", laSID.String(), err)
	}
	if err := validatePipeDACLTrustees(laSDDL, nonAdminSID, systemSID); err == nil {
		t.Fatalf("expected LA DACL to fail when currentUserSID is non-LA (%s)", nonAdminSID.String())
	}

	explicitSDDL := fmt.Sprintf("D:P(A;;FA;;;SY)(A;;FA;;;%s)", nonAdminSIDStr)
	if err := validatePipeDACLTrustees(explicitSDDL, nonAdminSID, systemSID); err != nil {
		t.Fatalf("expected explicit user SID DACL to pass: %v", err)
	}

	for _, forbidden := range []string{"WD", "AU", "BU", "BA", "S-1-5-21-1111111111-2222222222-3333333333-1002"} {
		badSDDL := fmt.Sprintf("D:P(A;;FA;;;SY)(A;;FA;;;%s)", forbidden)
		if err := validatePipeDACLTrustees(badSDDL, nonAdminSID, systemSID); err == nil {
			t.Fatalf("expected forbidden trustee %q to be rejected for non-LA user", forbidden)
		}
		if err := validatePipeDACLTrustees(badSDDL, laSID, systemSID); err == nil {
			t.Fatalf("expected forbidden trustee %q to be rejected for LA user", forbidden)
		}
	}
}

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
