//go:build linux || darwin || freebsd || openbsd || netbsd

package pty

import (
	"errors"
	"os/exec"
	"testing"
)

func TestUnixSessionJobAndDetachedAttr(t *testing.T) {
	job, err := NewSessionJob()
	if err != nil {
		t.Fatalf("NewSessionJob: %v", err)
	}
	if err := job.AssignProcess(0); !errors.Is(err, ErrInvalidPID) {
		t.Fatalf("AssignProcess(0) = %v, want ErrInvalidPID", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close empty job: %v", err)
	}
	if !job.Closed() {
		t.Fatal("expected Closed() == true")
	}
	if err := job.AssignProcess(1); !errors.Is(err, ErrSessionJobClosed) {
		t.Fatalf("AssignProcess after Close = %v, want ErrSessionJobClosed", err)
	}

	cmd := exec.Command("/bin/true")
	PrepareDetachedCmd(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Fatalf("expected Setsid=true on detached Unix command, got %+v", cmd.SysProcAttr)
	}
}
