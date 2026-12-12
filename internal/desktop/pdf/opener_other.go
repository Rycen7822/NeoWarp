//go:build !windows

package pdf

import (
	"context"
	"os/exec"
)

func executeSystemOpen(ctx context.Context, spec SystemOpenSpec) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	return cmd.Start()
}
