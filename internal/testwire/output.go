package testwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SlotOutput observes complete output writes and can stop or fail a selected
// write. A change includes its entire human block listing in one write.
type SlotOutput struct {
	bytes.Buffer
	Writes            chan string
	BlockType         string
	Blocked           chan struct{}
	Release           chan struct{}
	FailType          string
	Short             bool
	CancelAfterChange context.CancelFunc
}

func (w *SlotOutput) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *SlotOutput) Write(p []byte) (int, error) {
	s := string(p)
	kind := w.BlockType
	if kind == "" {
		kind = "change"
	}
	if w.Blocked != nil && (strings.HasPrefix(s, kind+" ") || strings.Contains(s, `"type":"`+kind+`"`)) {
		close(w.Blocked)
		<-w.Release
		w.Blocked = nil
	}
	if w.FailType != "" && (strings.HasPrefix(s, w.FailType+" ") || strings.Contains(s, `"type":"`+w.FailType+`"`)) {
		if w.Short {
			return len(p) - 1, nil
		}
		return 0, errors.New("output failed")
	}
	n, err := w.Buffer.Write(p)
	if w.CancelAfterChange != nil && strings.HasPrefix(s, "change ") {
		w.CancelAfterChange()
	}
	if w.Writes != nil {
		w.Writes <- s
	}
	return n, err
}

func WaitOutput(writes <-chan string, want string) error {
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case line, ok := <-writes:
			if !ok {
				return fmt.Errorf("output ended before %q", want)
			}
			if strings.Contains(line, want) {
				return nil
			}
		case <-deadline.C:
			return fmt.Errorf("output did not contain %q", want)
		}
	}
}
