//go:build !windows

package session

import (
	"errors"
	"testing"
)

func TestUnixProcessJobLifecycle(t *testing.T) {
	job, err := NewProcessJob()
	if err != nil {
		t.Fatalf("NewProcessJob: %v", err)
	}
	if err := job.AssignProcess(0); !errors.Is(err, ErrInvalidPID) {
		t.Fatalf("AssignProcess(0) = %v, want ErrInvalidPID", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !job.Closed() {
		t.Fatal("Closed() = false after Close")
	}
	if err := job.AssignProcess(12345); !errors.Is(err, ErrJobClosed) {
		t.Fatalf("AssignProcess after Close = %v, want ErrJobClosed", err)
	}
}
