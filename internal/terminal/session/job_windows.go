//go:build windows

package session

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

// ProcessJob owns a per-session Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so closing a foreground terminal tab
// deterministically reaps its entire child/grandchild process tree while
// persistent neowarpd and runner sessions remain outside the job.
type ProcessJob struct {
	job *procutil.Job
}

// NewProcessJob creates an unnamed Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func NewProcessJob() (*ProcessJob, error) {
	j, err := procutil.NewJob()
	if err != nil {
		return nil, err
	}
	return &ProcessJob{job: j}, nil
}

// AssignProcess opens pid with PROCESS_SET_QUOTA|PROCESS_TERMINATE and assigns
// it to the Windows Job Object. All descendant processes spawned by pid inherit
// job membership automatically.
func (j *ProcessJob) AssignProcess(pid int) error {
	return mapJobErr(j.job.AssignProcess(pid))
}

// AssignHandle assigns an existing Windows process handle to the Job Object.
func (j *ProcessJob) AssignHandle(processHandle uintptr) error {
	return mapJobErr(j.job.AssignHandle(processHandle))
}

// ActiveProcessCount queries the Windows kernel for the number of currently
// alive processes assigned to this Job Object.
func (j *ProcessJob) ActiveProcessCount() (uint32, error) {
	return j.job.ActiveProcessCount()
}

// Terminate explicitly terminates every process in the Job Object with exitCode
// and closes the job handle.
func (j *ProcessJob) Terminate(exitCode uint32) error {
	return j.job.Terminate(exitCode)
}

// Close closes the Job Object handle, triggering JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// to reap all foreground processes and descendants assigned to this job.
// Safe to call multiple times.
func (j *ProcessJob) Close() error {
	return j.job.Close()
}

// Closed reports whether Close or Terminate has already been called.
func (j *ProcessJob) Closed() bool {
	return j.job.Closed()
}

func mapJobErr(err error) error {
	switch {
	case errors.Is(err, procutil.ErrInvalidPID):
		return ErrInvalidPID
	case errors.Is(err, procutil.ErrJobClosed):
		return ErrJobClosed
	default:
		return err
	}
}
