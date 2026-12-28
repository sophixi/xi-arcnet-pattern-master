package engine

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps a black console window from opening.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
