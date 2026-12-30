package connect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// UnknownOutcome reports a request that may have applied: OUTCOME_UNKNOWN, or
// a connection lost after the request was sent.
func UnknownOutcome(err error) bool {
	var lost *chunkclient.OutcomeUnknownError
	var server *chunkclient.ServerError
	return errors.As(err, &lost) || errors.As(err, &server) && server.Code == "OUTCOME_UNKNOWN"
}

// Repeat is a request with an ID whose outcome is unknown.
type Repeat struct {
	// Origin is the location that got the request. Request IDs belong to a
	// data directory or a managed group, so no other primary can settle them.
	Origin PrimaryLocation
	// Cause is the error that left the outcome unknown.
	Cause error
	// Started is when the request was first sent, and For how long the
	// caller allows repeats after it.
	Started time.Time
	For     time.Duration
	// Window is limits.request_id_window_ms of the origin, zero when absent.
	Window uint64
	// Settles reports an error that also answers what happened to the
	// first request.
	Settles func(error) bool
	// WithoutID marks a request that is safe to repeat without an ID.
	WithoutID bool
}

// deadline keeps repeats well inside the time the server remembers an ID.
// Later the same request would run as a new one.
func (r Repeat) deadline() time.Time {
	limit := r.For
	if half := r.Window / 2; r.Window > 0 && half < uint64(limit/time.Millisecond) {
		limit = time.Duration(half) * time.Millisecond
	}
	return r.Started.Add(limit)
}

// RepeatByID connects again and runs attempt until it answers, the deadline
// passes or an error shows that repeating cannot help. attempt owns the client.
func (t Target) RepeatByID(ctx context.Context, login chunkclient.Login, r Repeat, attempt func(*chunkclient.Client, PrimaryLocation) error) error {
	ctx, cancel := context.WithDeadline(ctx, r.deadline())
	defer cancel()
	last := errors.New("no repeat was sent in time")
	for i := 0; ; i++ {
		var server *chunkclient.ServerError
		var wait error
		if errors.As(last, &server) {
			wait = ServerRetryPause(ctx, i, server)
		} else {
			wait = RetryPause(ctx, i)
		}
		if wait != nil {
			return r.unresolved(last)
		}
		client, location, err := t.Open(ctx, login)
		if err != nil {
			if ctx.Err() != nil {
				return r.unresolved(last)
			}
			last = err
			var unavailable *DiscoveryError
			if TransportFailure(err) || errors.As(err, &unavailable) || errors.As(err, &server) && server.RetryClass() == "backoff" {
				continue
			}
			return r.unresolved(last)
		}
		if t.group == nil && !location.Same(r.Origin) {
			_ = client.Close()
			return r.unresolved(errors.New("another primary serves the table now, and it does not know the ID"))
		}
		if !r.WithoutID && !client.Info().Supports("request_ids") {
			_ = client.Close()
			return r.unresolved(errors.New("the server no longer reports request_ids"))
		}
		if err = attempt(client, location); err == nil || r.Settles(err) {
			return err
		}
		t.NoteLeaderRefusal(err)
		last = err
		if !repeatable(err) {
			return r.unresolved(last)
		}
	}
}

// repeatable reports errors that say nothing about the first request and can
// pass: the repeat was not admitted, waited too long or got lost itself.
func repeatable(err error) bool {
	if UnknownOutcome(err) || TransportFailure(err) || IsLeaderRefusal(err) || HasServerReason(err, "INVALID_ARGUMENT", "membership_pending") ||
		HasServerReason(err, "INTERNAL", "transaction_recovery") ||
		HasServerReason(err, "INVALID_ARGUMENT", "id_transcript") {
		return true
	}
	var server *chunkclient.ServerError
	return errors.As(err, &server) && (server.RetryClass() == "backoff" || server.Code == "CONFLICT" ||
		server.Code == "TIMEOUT" && server.Keys["applied"] == "false")
}

// unresolved keeps the code and exit status of the first error. The outcome
// stays unknown whatever the last repeat reported.
func (r Repeat) unresolved(last error) error {
	again := "with the same ID"
	if r.WithoutID {
		again = "the change"
	}
	note := fmt.Sprintf("the outcome is still unknown after repeating %s: %v", again, last)
	var server *chunkclient.ServerError
	if errors.As(r.Cause, &server) {
		failure := *server
		failure.Message += " (" + note + ")"
		return &failure
	}
	return fmt.Errorf("%w (%s)", r.Cause, note)
}

// Unresolved is the error of a change that was repeated without an ID and whose
// outcome is still unknown after the error last.
func Unresolved(cause, last error) error {
	return Repeat{Cause: cause, WithoutID: true}.unresolved(last)
}

// RequestByID is Request for a write with an ID. When the outcome is unknown
// it repeats the same request for up to limit.
func (s *Session) RequestByID(limit time.Duration, send func(*chunkclient.Client) error) error {
	return s.requestAgain(Repeat{For: limit, Settles: refusedWrite}, send)
}

// RequestChange is Request for a change of a group that does nothing twice: it
// names the configuration, or the member that shall lead. When the outcome is
// unknown it repeats the change for up to limit.
func (s *Session) RequestChange(limit time.Duration, send func(*chunkclient.Client) error) error {
	return s.requestAgain(Repeat{For: limit, Settles: refusedChange, WithoutID: true}, send)
}

// refusedChange recognizes answers that tell where the group is now. A change
// that is still on its way does not.
func refusedChange(err error) bool {
	var server *chunkclient.ServerError
	return errors.As(err, &server) && server.Code == "INVALID_ARGUMENT" && !IsLeaderRefusal(err) &&
		server.Keys["reason"] != "membership_pending"
}

func (s *Session) requestAgain(repeat Repeat, send func(*chunkclient.Client) error) error {
	repeat.Started = time.Now()
	err := s.Request(send)
	if !UnknownOutcome(err) {
		return err
	}
	if info := s.Info(); info != nil && !repeat.WithoutID {
		repeat.Window = info.Limits["request_id_window_ms"]
	}
	repeat.Origin, repeat.Cause = s.Location, err
	s.RejectReply(err)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return s.Target.RepeatByID(ctx, s.Login, repeat, func(client *chunkclient.Client, location PrimaryLocation) error {
		_ = s.Close()
		s.Client, s.Location = client, location
		return send(client)
	})
}

// refusedWrite recognizes answers the server gives only after it found no
// commit with the ID, so the first request did not apply either.
func refusedWrite(err error) bool {
	var server *chunkclient.ServerError
	if !errors.As(err, &server) {
		return false
	}
	switch server.Code {
	case "VERSION_MISMATCH", "CONDITION_FAILED", "CHECK_FAILED":
		return true
	}
	return ReusedID(err)
}

// ReusedID reports that the ID names a commit of another request.
func ReusedID(err error) bool { return HasServerReason(err, "INVALID_ARGUMENT", "id_reused") }
