//go:build windows

package plugins

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand runs a single shell string. cmd.exe does not follow the CRT
// quoting rules that os/exec uses, so the command line is passed verbatim
// with /s /c "..." (the outer quotes are stripped by cmd.exe /s).
func shellCommand(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/d /s /c "` + script + `"`}
	return cmd
}
