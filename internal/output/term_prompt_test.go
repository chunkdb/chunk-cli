//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows

package output

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestHiddenPasswordLine(t *testing.T) {
	in := bytes.NewBufferString("pässword\r\nnext\n")
	var prompt bytes.Buffer
	restored := 0
	password, err := readHiddenLine(in, "Password: ", &prompt, func() error { restored++; return nil })
	if err != nil || password != "pässword" || prompt.String() != "Password: \n" || restored != 1 || in.String() != "next\n" {
		t.Fatal(err, prompt.String(), restored, in.String())
	}
	failure := errors.New("console error")
	if password, err := readHiddenLine(in, "", io.Discard, func() error { return failure }); !errors.Is(err, failure) || password != "" {
		t.Fatal("did not report mode restoration failure", err)
	}
	if _, err := readHiddenLine(strings.NewReader(""), "", io.Discard, func() error { restored++; return nil }); err == nil || restored != 2 {
		t.Fatal("did not restore after EOF", err, restored)
	}
}

func TestPasswordPromptRejectsRedirectedInput(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	var prompt bytes.Buffer
	term := Console{In: reader, Out: &prompt}
	if _, ok := term.Terminal(); ok {
		t.Fatal("pipe recognized as a terminal")
	}
	if _, err := term.AskPassword("Password: "); err == nil || prompt.Len() != 0 {
		t.Fatal(err, prompt.String())
	}
}
