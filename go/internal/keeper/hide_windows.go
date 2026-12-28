package keeper

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

func hide(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow} }
