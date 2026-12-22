//go:build windows

package actions

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand runs a single shell string. cmd.exe has its own quoting rules
// that differ from os/exec's CRT escaping, so the command line is passed
// verbatim with /d /s /c "..." (cmd.exe /s strips the outer quotes).
func shellCommand(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/d /s /c "` + script + `"`}
	return cmd
}
