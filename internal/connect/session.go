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
	// ReadOwnWrites makes every read see the writes that this session has
	// confirmed, also after a reconnect to another member.
	ReadOwnWrites bool

	position      chunkclient.ReadPosition
	positionGroup string
	lost          bool // A write has an unknown outcome and no position.
}

func (s *Session) CancelOnInterrupt(stderr io.Writer) func() {
	// CANCEL must use the same endpoint as the request, even if the next
	// attempt changes leaders before the cancellation goroutine finishes.
	location := s.Location
	return CancelOnInterrupt(s.Client, func() (*chunkclient.Client, error) {
		return s.Target.DialMember(context.Background(), location, s.Login)
	}, stderr)
}

// Request accepts one prepared request outside a transaction. Only an
// explicit refusal of that request permits sending it on a new session, once.
// Discovery waits for a serving leader before the second attempt.
func (s *Session) Request(send func(*chunkclient.Client) error) error {
	err := send(s.Client)
	if s.Broken() != nil || !s.Target.NoteLeaderRefusal(err) {
		return err
	}
	if failure := s.Reconnect(); failure != nil {
		return fmt.Errorf("leader discovery failed (%v): %w", failure, err)
	}
	return send(s.Client)
}

// RequestHere is Request for a transfer of the leadership that names no
// member. After a refusal it can go again to the same member, but never to the
// next leader, which would lose the leadership for no reason.
func (s *Session) RequestHere(send func(*chunkclient.Client) error) error {
	first := s.Location.Identity
	var refusal error
	return s.Request(func(client *chunkclient.Client) error {
		if s.Location.Identity == first {
			refusal = send(client)
		}
		return refusal
	})
}

// Reconnect replaces the connection without resending a statement.
func (s *Session) Reconnect() error {
	_ = s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	attempt := 1
	client, location, err := s.Target.openWithRetry(ctx, s.Login, &attempt)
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
