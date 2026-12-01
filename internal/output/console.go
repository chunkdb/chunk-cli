package output

import (
	"errors"
	"io"
	"os"
)

// Console is where passwords are asked for: stdin when it is a terminal,
// with the prompts on stderr.
type Console struct {
	In  io.Reader
	Out io.Writer
}

// Terminal returns stdin when it is a terminal a password can be read from
// without echo.
func (c Console) Terminal() (*os.File, bool) {
	f, ok := c.In.(*os.File)
	return f, ok && isTerminal(f)
}

func (c Console) AskPassword(prompt string) (string, error) {
	f, ok := c.Terminal()
	if !ok {
		return "", errors.New("stdin is not a terminal to ask for the password on")
	}
	password, err := readPasswordNoEcho(f, prompt, c.Out)
	if err != nil {
		return "", err
	}
	if password == "" {
		return "", errors.New("empty password")
	}
	return password, nil
}
