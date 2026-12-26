//go:build linux || darwin || freebsd || openbsd || netbsd

package procutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Job tracks Unix child process trees for deterministic SIGTERM -> SIGKILL reaping.
type Job struct {
	mu      sync.Mutex
	targets []processTarget
	seen    map[processTarget]struct{}
	closed  bool
	ops     unixReaperOps
}

func defaultUnixReaperOps() unixReaperOps {
	return unixReaperOps{
		getpid:  os.Getpid,
		getpgrp: syscall.Getpgrp,
		getpgid: syscall.Getpgid,
		kill: func(target int, hard bool) error {
			sig := syscall.SIGTERM
			if hard {
				sig = syscall.SIGKILL
			}
			return syscall.Kill(target, sig)
		},
		isESRCH: func(err error) bool { return errors.Is(err, syscall.ESRCH) },
		isEPERM: func(err error) bool { return errors.Is(err, syscall.EPERM) },
		sleep:   time.Sleep,
	}
}

func NewJob() (*Job, error) {
	return NewJobWithLimits(JobLimits{})
}

func NewJobWithLimits(_ JobLimits) (*Job, error) {
	return &Job{
		seen: make(map[processTarget]struct{}),
		ops:  defaultUnixReaperOps(),
	}, nil
}

// AssignProcess registers pid and its isolated process group when safe.
func (j *Job) AssignProcess(pid int) error {
	if pid <= 0 {
		return ErrInvalidPID
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJobClosed
	}
	target, ok := resolveProcessTarget(pid, j.ops)
	if !ok {
		return nil
	}
	if _, exists := j.seen[target]; !exists {
		j.seen[target] = struct{}{}
		j.targets = append(j.targets, target)
	}
	return nil
}

func (j *Job) ActiveProcessCount() (uint32, error) {
	j.mu.Lock()
	if j.closed || len(j.targets) == 0 {
		j.mu.Unlock()
		return 0, nil
	}
	targets := append([]processTarget(nil), j.targets...)
	selfPID := j.ops.getpid()
	j.mu.Unlock()

	if procs, err := listUnixProcesses(); err == nil && len(procs) > 0 {
		return countActiveUnixTargets(targets, procs, selfPID), nil
	}

	var alive uint32
	for _, t := range targets {
		probeTarget := t.pid
		if t.pgid > 0 {
			probeTarget = -t.pgid
		}
		if err := syscall.Kill(probeTarget, 0); err == nil || errors.Is(err, syscall.EPERM) {
			alive++
		}
	}
	return alive, nil
}

type unixProcEntry struct {
	pid    int
	ppid   int
	pgid   int
	sess   string
	zombie bool
}

func listUnixProcesses() ([]unixProcEntry, error) {
	if runtime.GOOS == "linux" {
		if procs, err := listLinuxProcEntries("/proc"); err == nil {
			return procs, nil
		}
	}
	return listPSUnixEntries()
}

func listLinuxProcEntries(procRoot string) ([]unixProcEntry, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	procs := make([]unixProcEntry, 0, len(entries))
	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(de.Name())
		if err != nil || pid <= 0 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procRoot, de.Name(), "stat"))
		if err != nil {
			continue
		}
		if entry, ok := parseLinuxProcStat(pid, string(raw)); ok {
			procs = append(procs, entry)
		}
	}
	return procs, nil
}

func parseLinuxProcStat(pid int, statLine string) (unixProcEntry, bool) {
	rparen := strings.LastIndexByte(statLine, ')')
	if rparen < 0 || rparen+1 >= len(statLine) {
		return unixProcEntry{}, false
	}
	fields := strings.Fields(statLine[rparen+1:])
	if len(fields) < 4 {
		return unixProcEntry{}, false
	}
	state := fields[0]
	ppid, err1 := strconv.Atoi(fields[1])
	pgid, err2 := strconv.Atoi(fields[2])
	sid, err3 := strconv.Atoi(fields[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return unixProcEntry{}, false
	}
	sess := ""
	if sid > 0 {
		sess = strconv.Itoa(sid)
	}
	return unixProcEntry{
		pid:    pid,
		ppid:   ppid,
		pgid:   pgid,
		sess:   sess,
		zombie: len(state) > 0 && (state[0] == 'Z' || state[0] == 'X' || state[0] == 'x'),
	}, true
}

func listPSUnixEntries() ([]unixProcEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=,ppid=,pgid=,sess=,state=").Output()
	withSess := true
	if err != nil {
		withSess = false
		ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
		defer cancel2()
		out, err = exec.CommandContext(ctx2, "ps", "-ax", "-o", "pid=,ppid=,pgid=,state=").Output()
		if err != nil {
			return nil, err
		}
	}
	return parsePSUnixOutput(string(out), withSess), nil
}

func parsePSUnixOutput(output string, withSess bool) []unixProcEntry {
	lines := strings.Split(output, "\n")
	procs := make([]unixProcEntry, 0, len(lines))
	minFields := 4
	if withSess {
		minFields = 5
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < minFields {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		pgid, err3 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil || err3 != nil || pid <= 0 {
			continue
		}
		var sess, state string
		if withSess {
			sess = strings.TrimSpace(fields[3])
			state = fields[4]
		} else {
			state = fields[3]
		}
		if sess == "0" {
			sess = ""
		}
		procs = append(procs, unixProcEntry{
			pid:    pid,
			ppid:   ppid,
			pgid:   pgid,
			sess:   sess,
			zombie: len(state) > 0 && (state[0] == 'Z' || state[0] == 'X' || state[0] == 'x'),
		})
	}
	return procs
}

func countActiveUnixTargets(targets []processTarget, procs []unixProcEntry, selfPID int) uint32 {
	if len(targets) == 0 || len(procs) == 0 {
		return 0
	}
	byPID := make(map[int]unixProcEntry, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		if p.pid <= 0 {
			continue
		}
		byPID[p.pid] = p
		if p.ppid > 0 && p.ppid != p.pid {
			children[p.ppid] = append(children[p.ppid], p.pid)
		}
	}

	selfSess := ""
	if selfPID > 0 {
		if selfEntry, ok := byPID[selfPID]; ok {
			selfSess = selfEntry.sess
		}
	}

	targetPIDs := make(map[int]struct{}, len(targets))
	targetPGIDs := make(map[int]struct{}, len(targets))
	targetSessions := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if t.pid > 0 {
			targetPIDs[t.pid] = struct{}{}
		}
		if t.pgid > 0 {
			targetPGIDs[t.pgid] = struct{}{}
		}
		if entry, ok := byPID[t.pid]; ok && entry.sess != "" && entry.sess != "0" {
			if selfSess != "" {
				if entry.sess != selfSess {
					targetSessions[entry.sess] = struct{}{}
				}
			} else if entry.sess == strconv.Itoa(t.pid) {
				targetSessions[entry.sess] = struct{}{}
			}
		}
	}

	matched := make(map[int]struct{}, len(targets)*2)
	visited := make(map[int]struct{}, len(targets)*2)
	queue := make([]int, 0, len(targets)*2)
	enqueue := func(pid int, recordAlive bool) {
		if recordAlive {
			if e, ok := byPID[pid]; ok && !e.zombie {
				matched[pid] = struct{}{}
			}
		}
		if _, seen := visited[pid]; !seen {
			visited[pid] = struct{}{}
			queue = append(queue, pid)
		}
	}

	for pid := range targetPIDs {
		enqueue(pid, true)
	}
	for _, p := range procs {
		if p.zombie {
			continue
		}
		if _, ok := targetPGIDs[p.pgid]; ok && p.pgid > 0 {
			enqueue(p.pid, true)
			continue
		}
		if p.sess != "" {
			if _, ok := targetSessions[p.sess]; ok {
				enqueue(p.pid, true)
			}
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, cid := range children[cur] {
			enqueue(cid, true)
		}
	}
	return uint32(len(matched))
}

// Terminate sends SIGKILL to all tracked targets and marks j closed.
func (j *Job) Terminate(_ uint32) error {
	return j.reap(true)
}

// Close sends SIGTERM, waits briefly, then escalates to SIGKILL; safe to repeat.
func (j *Job) Close() error {
	return j.reap(false)
}

func (j *Job) reap(immediateKill bool) error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	targets := append([]processTarget(nil), j.targets...)
	j.targets = nil
	j.seen = nil
	ops := j.ops
	j.mu.Unlock()

	return reapProcessTargets(targets, immediateKill, ops)
}

func (j *Job) Closed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closed
}

// StartInJob starts cmd with Setpgid=true and tracks its process group in a Job.
func StartInJob(cmd *exec.Cmd, opts JobStartOptions) (*JobProcess, error) {
	if cmd == nil {
		return nil, ErrNilCmd
	}
	job := opts.Job
	ownsJob := job == nil
	if ownsJob {
		var err error
		job, err = NewJob()
		if err != nil {
			return nil, err
		}
	} else if job.Closed() {
		return nil, ErrJobClosed
	}

	PrepareProcessGroup(cmd)
	applyLinuxPdeathsig(cmd)
	if err := cmd.Start(); err != nil {
		if ownsJob {
			_ = job.Close()
		}
		return nil, err
	}
	if opts.Limits.BelowNormalPriority {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, 10)
	}
	if err := job.AssignProcess(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ownsJob {
			_ = job.Close()
		}
		return nil, err
	}
	return &JobProcess{
		Cmd:     cmd,
		Job:     job,
		ownsJob: ownsJob,
	}, nil
}

func (p *JobProcess) Terminate() error {
	if p == nil {
		return nil
	}
	if p.ownsJob && p.Job != nil {
		return p.Job.Close()
	}
	if p.Cmd != nil && p.Cmd.Process != nil {
		ops := defaultUnixReaperOps()
		if target, ok := resolveProcessTarget(p.Cmd.Process.Pid, ops); ok {
			return reapProcessTargets([]processTarget{target}, false, ops)
		}
	}
	return nil
}

func (p *JobProcess) Close() error {
	if p == nil || !p.ownsJob || p.Job == nil {
		return nil
	}
	return p.Job.Close()
}
