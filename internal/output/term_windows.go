package output

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

var setConsoleMode = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")

func isTerminal(f *os.File) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(f.Fd()), &mode) == nil
}

func readPasswordNoEcho(f *os.File, prompt string, out io.Writer) (string, error) {
	const (
		processedInput = 0x0001
		lineInput      = 0x0002
		echoInput      = 0x0004
	)
	handle := syscall.Handle(f.Fd())
	var saved uint32
	if err := syscall.GetConsoleMode(handle, &saved); err != nil {
		return "", fmt.Errorf("read console settings: %w", err)
	}
	setMode := func(mode uint32) error {
		if ok, _, err := setConsoleMode.Call(uintptr(handle), uintptr(mode)); ok == 0 {
			return err
		}
		return nil
	}
	if err := setMode(saved&^echoInput | lineInput | processedInput); err != nil {
		return "", fmt.Errorf("turn off console echo: %w", err)
	}
	return readHiddenLine(f, prompt, out, func() error { return setMode(saved) })
}
