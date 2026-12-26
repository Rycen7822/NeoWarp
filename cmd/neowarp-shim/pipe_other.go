//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"syscall"
)

func openDrainPipe(ctx context.Context, pipeName string) (drainPipeConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.OpenFile(pipeName, os.O_RDWR, 0)
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
