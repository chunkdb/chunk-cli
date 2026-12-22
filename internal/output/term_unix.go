//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package output

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

func getTermios(fd uintptr) (syscall.Termios, error) {
	var state syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlGetTermios, uintptr(unsafe.Pointer(&state))); errno != 0 {
		return state, errno
	}
	return state, nil
}

func setTermios(fd uintptr, state *syscall.Termios) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlSetTermios, uintptr(unsafe.Pointer(state))); errno != 0 {
		return errno
	}
	return nil
}

func isTerminal(f *os.File) bool {
	_, err := getTermios(f.Fd())
	return err == nil
}

// readPasswordNoEcho turns echo off, writes the prompt and reads one line
// from the terminal; an interrupt turns echo back on before the process
// exits.
func readPasswordNoEcho(f *os.File, prompt string, out io.Writer) (string, error) {
	fd := f.Fd()
	saved, err := getTermios(fd)
	if err != nil {
		return "", fmt.Errorf("read the terminal settings: %w", err)
	}
	quiet := saved
	quiet.Lflag &^= syscall.ECHO
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if err := setTermios(fd, &quiet); err != nil {
		return "", fmt.Errorf("turn off echo: %w", err)
	}

	return readHiddenLine(f, prompt, out, func() error { return setTermios(fd, &saved) })
}
