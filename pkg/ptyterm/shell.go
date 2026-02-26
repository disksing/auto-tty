package ptyterm

import (
	"context"
	"os"
	"os/exec"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// StartShell starts an interactive shell attached to PTY in non-blocking mode.
func StartShell(ctx context.Context, shell string) (*exec.Cmd, *os.File, error) {
	if shell == "" {
		shell = "bash"
	}
	cmd := exec.CommandContext(ctx, shell)
	f, err := pty.Start(cmd)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.SetNonblock(int(f.Fd()), true); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return cmd, f, nil
}
