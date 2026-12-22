package connect

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// Session owns a command or shell connection, including its replacements.
type Session struct {
	*chunkclient.Client
	Target   Target
	Location PrimaryLocation
	Login    chunkclient.Login
}

func (s *Session) CancelOnInterrupt(stderr io.Writer) func() {
	// CANCEL must use the same endpoint as the request, even if the next
	// attempt changes leaders before the cancellation goroutine finishes.
	location := s.Location
	return CancelOnInterrupt(s.Client, func() (*chunkclient.Client, error) {
		return s.Target.DialRelated(context.Background(), location, s.Login)
	}, stderr)
}

// Request accepts one prepared request outside a transaction. Only an
// explicit refusal of that request permits sending it on a new session.
func (s *Session) Request(send func(*chunkclient.Client) error) error {
	err := send(s.Client)
	for attempt := 0; s.Broken() == nil && s.Target.NoteLeaderRefusal(err); {
		if attempt == MaxRetries {
			s.RejectReply(err)
			return err
		}
		if failure := s.reconnect(&attempt); failure != nil {
			return fmt.Errorf("leader discovery failed (%v): %w", failure, err)
		}
		err = send(s.Client)
	}
	return err
}

// Reconnect replaces a lost shell connection without resending a statement.
func (s *Session) Reconnect() error {
	attempt := 0
	return s.reconnect(&attempt)
}

func (s *Session) reconnect(attempt *int) error {
	_ = s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	*attempt++
	client, location, err := s.Target.openWithRetry(ctx, s.Login, attempt)
	if err != nil {
		s.RejectReply(err)
		return err
	}
	s.Client, s.Location = client, location
	return nil
}

// Do keeps a refused migration unit independent of earlier completed units.
func (s *Session) Do(statement string, parameters ...[]byte) (chunkclient.Value, error) {
	var reply chunkclient.Value
	err := s.Request(func(client *chunkclient.Client) error {
		var err error
		reply, err = client.Do(statement, parameters...)
		return err
	})
	return reply, err
}
