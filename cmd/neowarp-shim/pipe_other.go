//go:build !windows

package main

import (
	"context"
	"os"
)

func openDrainPipe(ctx context.Context, pipeName string) (drainPipeConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.OpenFile(pipeName, os.O_RDWR, 0)
}
