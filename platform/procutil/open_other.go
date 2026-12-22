//go:build !windows

package procutil

import (
	"context"
	"os/exec"
)

func executeOpen(ctx context.Context, spec OpenSpec) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	return cmd.Start()
}
