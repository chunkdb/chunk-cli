//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package output

import "syscall"

const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
)
