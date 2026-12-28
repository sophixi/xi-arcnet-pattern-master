//go:build !windows

package boxes

import (
	"errors"
	"syscall"
)

func shareAddress(_, _ string, c syscall.RawConn) (err error) {
	cerr := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	})
	return errors.Join(cerr, err)
}
