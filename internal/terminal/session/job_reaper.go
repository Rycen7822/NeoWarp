package session

import "time"

const unixReapGracePeriod = 50 * time.Millisecond

type processTarget struct {
	pid  int
	pgid int // > 0 only when safe to signal as a process group (-pgid)
}

type unixReaperOps struct {
	getpid  func() int
	getpgrp func() int
	getpgid func(pid int) (int, error)
	kill    func(target int, hard bool) error
	isESRCH func(err error) bool
	isEPERM func(err error) bool
	sleep   func(d time.Duration)
}

// resolveProcessTarget determines the safe PID / PGID reap target for pid.
// It returns (_, false) for non-positive PIDs or the current process itself,
// and clears pgid (falling back to direct PID signaling) when the child shares
// the caller's own process group so closing a tab can never signal the parent
// application or test runner.
func resolveProcessTarget(pid int, ops unixReaperOps) (processTarget, bool) {
	if pid <= 0 {
		return processTarget{}, false
	}
	selfPID := ops.getpid()
	selfPGID := ops.getpgrp()
	if selfPID > 0 && pid == selfPID {
		return processTarget{}, false
	}

	pgid, err := ops.getpgid(pid)
	if err != nil || pgid <= 0 {
		// If the session/group leader already exited, its PID may still be the
		// PGID of surviving grandchildren spawned under Setsid/Setpgid.
		pgid = pid
	}
	if pgid <= 0 || (selfPGID > 0 && pgid == selfPGID) || (selfPID > 0 && pgid == selfPID) {
		pgid = 0
	}
	return processTarget{pid: pid, pgid: pgid}, true
}

// reapProcessTargets terminates all tracked Unix foreground process trees.
// When immediateKill is false, it sends SIGTERM first, waits a short grace
// period for targets that were still alive, and escalates to SIGKILL.
func reapProcessTargets(targets []processTarget, immediateKill bool, ops unixReaperOps) error {
	var firstErr error
	var survivors []processTarget
	for _, target := range targets {
		next, alive, err := signalProcessTarget(target, immediateKill, ops)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if alive && !immediateKill {
			survivors = append(survivors, next)
		}
	}

	if len(survivors) > 0 {
		ops.sleep(unixReapGracePeriod)
		for _, target := range survivors {
			if _, _, err := signalProcessTarget(target, true, ops); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func signalProcessTarget(
	target processTarget,
	hard bool,
	ops unixReaperOps,
) (processTarget, bool, error) {
	selfPID := ops.getpid()
	selfPGID := ops.getpgrp()
	canGroup := target.pgid > 0 && target.pgid != selfPGID && target.pgid != selfPID
	canPID := target.pid > 0 && target.pid != selfPID

	if canGroup {
		err := ops.kill(-target.pgid, hard)
		if err == nil {
			return target, true, nil
		}
		if !ops.isESRCH(err) && !ops.isEPERM(err) {
			return processTarget{}, false, err
		}
		// On macOS/XNU, killpg1 returns EPERM instead of ESRCH when the process
		// group container still exists solely for zombie/exiting processes (e.g.
		// right after closing the PTY master FD sends SIGHUP), or when no member
		// in the group is signallable. Fall back to signaling the direct PID so
		// any still-alive child is terminated while already-dead/zombie targets
		// complete cleanly without surfacing spurious EPERM errors.
		if !canPID {
			return processTarget{}, false, nil
		}
		pidErr := ops.kill(target.pid, hard)
		if pidErr == nil {
			nextPGID := target.pgid
			if ops.isESRCH(err) {
				nextPGID = 0
			}
			return processTarget{pid: target.pid, pgid: nextPGID}, true, nil
		}
		if ops.isESRCH(pidErr) || ops.isEPERM(pidErr) {
			return processTarget{}, false, nil
		}
		return processTarget{}, false, pidErr
	}

	if !canPID {
		return processTarget{}, false, nil
	}
	pidErr := ops.kill(target.pid, hard)
	if pidErr == nil {
		return processTarget{pid: target.pid, pgid: 0}, true, nil
	}
	if ops.isESRCH(pidErr) || ops.isEPERM(pidErr) {
		return processTarget{}, false, nil
	}
	return processTarget{}, false, pidErr
}
