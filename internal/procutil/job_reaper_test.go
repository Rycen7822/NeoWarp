package procutil

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

var (
	errFakeESRCH  = errors.New("fake ESRCH")
	errFakeEPERM  = errors.New("fake EPERM")
	errFakeEINVAL = errors.New("fake EINVAL")
)

type killCall struct {
	target int
	hard   bool
}

func newFakeReaperOps(
	selfPID, selfPGID int,
	getpgid func(int) (int, error),
	kill func(int, bool) error,
	sleeps *[]time.Duration,
) unixReaperOps {
	return unixReaperOps{
		getpid:  func() int { return selfPID },
		getpgrp: func() int { return selfPGID },
		getpgid: getpgid,
		kill:    kill,
		isESRCH: func(err error) bool { return errors.Is(err, errFakeESRCH) },
		isEPERM: func(err error) bool { return errors.Is(err, errFakeEPERM) },
		sleep: func(d time.Duration) {
			if sleeps != nil {
				*sleeps = append(*sleeps, d)
			}
		},
	}
}

func TestResolveProcessTargetIsolationAndSelfGuard(t *testing.T) {
	const (
		selfPID  = 100
		selfPGID = 90
	)
	ops := newFakeReaperOps(selfPID, selfPGID, func(pid int) (int, error) {
		switch pid {
		case 200:
			return 200, nil // isolated child group (Setsid/Setpgid)
		case 201:
			return selfPGID, nil // inherited caller's process group
		case 202:
			return selfPID, nil // pgid collides with caller PID
		case 203:
			return 0, errFakeESRCH // exited leader; fallback pgid = pid
		case selfPGID:
			return 0, errFakeESRCH // fallback would collide with selfPGID
		default:
			return 0, errFakeESRCH
		}
	}, nil, nil)

	if _, ok := resolveProcessTarget(0, ops); ok {
		t.Fatal("expected pid 0 to be rejected")
	}
	if _, ok := resolveProcessTarget(selfPID, ops); ok {
		t.Fatal("expected self PID to be skipped")
	}

	got, ok := resolveProcessTarget(200, ops)
	if !ok || got != (processTarget{pid: 200, pgid: 200}) {
		t.Fatalf("resolve(200) = (%+v, %v), want ({200 200}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(201, ops)
	if !ok || got != (processTarget{pid: 201, pgid: 0}) {
		t.Fatalf("resolve(201 shared pgid) = (%+v, %v), want ({201 0}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(202, ops)
	if !ok || got != (processTarget{pid: 202, pgid: 0}) {
		t.Fatalf("resolve(202 selfPID pgid) = (%+v, %v), want ({202 0}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(203, ops)
	if !ok || got != (processTarget{pid: 203, pgid: 203}) {
		t.Fatalf("resolve(203 ESRCH fallback) = (%+v, %v), want ({203 203}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(selfPGID, ops)
	if !ok || got != (processTarget{pid: selfPGID, pgid: 0}) {
		t.Fatalf("resolve(selfPGID) = (%+v, %v), want ({%d 0}, true)", got, ok, selfPGID)
	}
}

func TestReapProcessTargetsDarwinZombieGroupEPERM(t *testing.T) {
	t.Run("zombie group EPERM then direct PID already reaped ESRCH", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -500 {
				return errFakeEPERM // XNU killpg1 EPERM on zombie-only group
			}
			return errFakeESRCH // direct PID already reaped by waitpid
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 500, pgid: 500}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -500, hard: false},
			{target: 500, hard: false},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 0 {
			t.Fatalf("expected no grace sleep when target is already reaped, got %v", sleeps)
		}
	})

	t.Run("zombie group EPERM then direct PID returns nil then SIGKILL cleans up", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -501 {
				return errFakeEPERM
			}
			if !hard {
				return nil // XNU kill(zombie, SIGTERM) returns 0 or live child signaled
			}
			return errFakeESRCH // reaped by SIGKILL escalation
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 501, pgid: 501}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -501, hard: false},
			{target: 501, hard: false},
			{target: -501, hard: true},
			{target: 501, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 1 || sleeps[0] != unixReapGracePeriod {
			t.Fatalf("sleeps = %v, want [%v]", sleeps, unixReapGracePeriod)
		}
	})

	t.Run("both group and direct PID return EPERM without failing close", func(t *testing.T) {
		var calls []killCall
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return errFakeEPERM
		}, nil)

		if err := reapProcessTargets([]processTarget{{pid: 502, pgid: 502}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -502, hard: false},
			{target: 502, hard: false},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
	})
}

func TestReapProcessTargetsEscalationSharedPGIDAndErrors(t *testing.T) {
	t.Run("live process group gets SIGTERM then grace sleep then SIGKILL", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return nil
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 600, pgid: 600}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets: %v", err)
		}
		wantCalls := []killCall{
			{target: -600, hard: false},
			{target: -600, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 1 || sleeps[0] != unixReapGracePeriod {
			t.Fatalf("sleeps = %v, want [%v]", sleeps, unixReapGracePeriod)
		}
	})

	t.Run("immediateKill sends SIGKILL directly with no sleep", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return nil
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 601, pgid: 601}}, true, ops); err != nil {
			t.Fatalf("reapProcessTargets(immediateKill): %v", err)
		}
		wantCalls := []killCall{{target: -601, hard: true}}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 0 {
			t.Fatalf("expected zero sleeps for immediateKill, got %v", sleeps)
		}
	})

	t.Run("shared self PGID never signals negative selfPGID", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -90 || target == 100 || target == -100 {
				t.Fatalf("forbidden self/group signal target: %d", target)
			}
			return nil
		}, &sleeps)

		targets := []processTarget{
			{pid: 700, pgid: 90},  // even if pgid==selfPGID somehow slipped in
			{pid: 100, pgid: 100}, // self PID must never be signaled
		}
		if err := reapProcessTargets(targets, false, ops); err != nil {
			t.Fatalf("reapProcessTargets: %v", err)
		}
		wantCalls := []killCall{
			{target: 700, hard: false},
			{target: 700, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
	})

	t.Run("unexpected kernel error is propagated", func(t *testing.T) {
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			return errFakeEINVAL
		}, nil)

		err := reapProcessTargets([]processTarget{{pid: 800, pgid: 800}}, false, ops)
		if !errors.Is(err, errFakeEINVAL) {
			t.Fatalf("reapProcessTargets err = %v, want %v", err, errFakeEINVAL)
		}
	})
}
