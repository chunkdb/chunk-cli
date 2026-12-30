package connect

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

const (
	maxPositionWait     = time.Minute
	defaultPositionWait = time.Second
)

// Requirement is what a server must have before it runs a read or BEGIN.
type Requirement struct {
	// Position is the text of a position, and Latest asks the leader for every
	// write acknowledged so far.
	Position string
	Latest   bool
	// Within bounds the wait. Nil means the default.
	Within *time.Duration
	// Raw is an AFTER clause that the user wrote before the statement.
	Raw string
}

// Asked reports a requirement for this statement, as opposed to only a limit.
func (r Requirement) Asked() bool { return r.Position != "" || r.Latest || r.Raw != "" }

// SetPosition records a position given by the user.
func (r *Requirement) SetPosition(text string) error {
	if !chunkclient.ValidReadPosition(text) {
		return errors.New("--after-position needs a position as --position printed it")
	}
	r.Position = text
	return nil
}

// SetWithin records the longest wait.
func (r *Requirement) SetWithin(text string) error {
	limit, err := time.ParseDuration(text)
	if err == nil && (limit < 0 || limit > maxPositionWait) {
		err = errors.New("the wait takes 0s to 1m")
	}
	if err != nil {
		return fmt.Errorf("--within: %w", err)
	}
	r.Within = &limit
	return nil
}

// Cut takes an AFTER clause off a statement, so that the rest is recognized
// as it would be alone.
func (r *Requirement) Cut(statement string) (string, error) {
	prefix, latest, rest, ok := cql.CutAfter(statement)
	switch {
	case !ok:
		return "", errors.New("expected AFTER POSITION '<position>' or AFTER LATEST, an optional WITHIN <ms> and a statement")
	case prefix == "":
		return statement, nil
	case r.Asked():
		return "", errors.New("the statement has an AFTER clause already; leave out --after-position and --after-latest")
	}
	r.Raw, r.Latest = prefix, latest
	return rest, nil
}

// Clause returns the AFTER clause to send before a statement, with a space at
// its end. A statement can take the wait twice, once for DESCRIBE, so half of
// the network timeout has to be longer than the wait.
func (r Requirement) Clause(statement string, timeout time.Duration) (string, error) {
	if !r.Asked() {
		return "", nil
	}
	if r.Raw != "" {
		return r.Raw + " ", nil
	}
	if !readStatement(statement) {
		return "", errors.New("--after-position and --after-latest go before a read or BEGIN; the leader runs writes and has every earlier one")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	wait := min(defaultPositionWait, timeout/3)
	if r.Within != nil {
		wait = *r.Within
	}
	if wait > 0 && wait >= timeout/2 {
		return "", errors.New("--within must be shorter than half of --timeout")
	}
	clause := "AFTER LATEST"
	if !r.Latest {
		clause = "AFTER POSITION '" + strings.ReplaceAll(r.Position, "'", "''") + "'"
	}
	return clause + " WITHIN " + strconv.FormatInt(wait.Milliseconds(), 10) + " ", nil
}

func words(statement string) (first, second string) {
	first, rest := cql.Word(statement)
	second, _ = cql.Word(rest)
	return strings.ToUpper(first), strings.ToUpper(second)
}

func readStatement(statement string) bool {
	verb, object := words(statement)
	switch verb {
	case "BEGIN", "GET", "SCAN", "AGGREGATE", "DESCRIBE", "PING":
		return true
	case "SHOW":
		return object != "CONNECTIONS"
	}
	return false
}

// probe reports the reads that ask about one server. They do not wait for the
// position that a session carries.
func probe(statement string) bool {
	verb, object := words(statement)
	switch object {
	case "COMMIT", "STATUS", "METRICS", "REPLICATION":
		return verb == "SHOW"
	}
	return verb == "PING"
}

// Clause returns the AFTER clause of a statement outside a transaction: that
// of the user, or the position of a session that reads its own writes.
func (s *Session) Clause(statement string, asked Requirement) (string, error) {
	if !asked.Asked() && s.ReadOwnWrites && readStatement(statement) && !probe(statement) {
		asked.Position, asked.Latest = s.position.Text, s.lost
	}
	return asked.Clause(statement, s.Target.opts.Timeout)
}

// Observe keeps what the end of a statement says about the state that later
// reads need. A write with an unknown outcome has no position, so the next
// read asks the leader for the latest state.
func (s *Session) Observe(statement, clause string, inTxn bool, err error) {
	if !s.ReadOwnWrites {
		return
	}
	if seen := s.Position(); seen.Text != "" {
		var group string
		if info := s.Info(); info.Replication != nil && info.Replication.Group != nil {
			group = info.Replication.Group.GroupID
		}
		if s.position.Text == "" || group == s.positionGroup && seen.Index > s.position.Index {
			s.position, s.positionGroup = seen, group
		}
	}
	verb, _ := words(statement)
	write := verb == "COMMIT" || !inTxn && !readStatement(statement) && verb != "ROLLBACK"
	switch {
	case write && UnknownOutcome(err):
		s.lost = true
	case err == nil && (write || strings.HasPrefix(strings.ToUpper(clause), "AFTER LATEST")):
		s.lost = false
	}
}

// checkPositions refuses a server that cannot report positions, instead of
// going on with reads that can be older.
func checkPositions(opts Options, info *chunkclient.ServerInfo) error {
	if opts.HelloReply == nil && opts.SessionOptions["positions"].Bool &&
		(!info.Supports(chunkclient.ReadPositions) || !info.Options["positions"].Bool) {
		return errors.New("HELLO: server did not apply positions=true; --position and --read-own-writes need the feature " + chunkclient.ReadPositions)
	}
	return nil
}
