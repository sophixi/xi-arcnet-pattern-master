//go:build !windows

package keeper

import "os/exec"

func hide(*exec.Cmd) {}
