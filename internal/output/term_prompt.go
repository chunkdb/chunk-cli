//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows

package output

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func readHiddenLine(in io.Reader, prompt string, out io.Writer, restore func() error) (password string, err error) {
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-interrupted:
			_ = restore()
			fmt.Fprintln(out)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		signal.Stop(interrupted)
		close(done)
		if restoreErr := restore(); restoreErr != nil {
			password, err = "", fmt.Errorf("restore terminal settings: %w", restoreErr)
		}
		fmt.Fprintln(out)
	}()
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return "", err
	}
	// Leave any following input for the next prompt or shell command.
	var line strings.Builder
	var buf [1]byte
	for {
		n, err := in.Read(buf[:])
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			line.WriteByte(buf[0])
		}
		if errors.Is(err, io.EOF) {
			if line.Len() == 0 {
				return "", errors.New("no password was typed")
			}
			break
		}
		if err != nil {
			return "", err
		}
	}
	return strings.TrimSuffix(line.String(), "\r"), nil
}
