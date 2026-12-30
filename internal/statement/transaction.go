package statement

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

// txnControl is a statement that starts or ends a transaction.
type txnControl string

const (
	NoControl txnControl = ""
	Begin     txnControl = "BEGIN"
	Commit    txnControl = "COMMIT"
	Rollback  txnControl = "ROLLBACK"
)

// ControlOf returns the transaction statement a statement starts with,
// or NoControl.
func ControlOf(statement string) txnControl {
	tokens := cql.Tokens(statement)
	if len(tokens) == 0 {
		return NoControl
	}
	switch control := txnControl(strings.ToUpper(tokens[0])); control {
	case Begin, Commit, Rollback:
		return control
	}
	return NoControl
}

// isWrite reports whether a statement is a SET, DELETE, COPY or MOVE. Writes
// of one block or chunk answer `_` inside a transaction.
func isWrite(statement string) bool {
	tokens := cql.Tokens(statement)
	return len(tokens) > 0 && (strings.EqualFold(tokens[0], "SET") || strings.EqualFold(tokens[0], "DELETE") || cql.AreaCopy(statement))
}

// Transaction mirrors the connection's transaction state for the shell prompt
// and the formatting of staged writes.
type Transaction struct {
	open bool
	// id reports a BEGIN with a request ID. Its COMMIT can answer the result
	// of an earlier commit even after a statement reported a conflict.
	id bool
}

// control runs BEGIN, COMMIT or ROLLBACK and prints its reply: OK, or what
// COMMIT gave: one revision, or the transaction and a revision per table.
// The AFTER clause goes before BEGIN.
func (t *Transaction) control(client *chunkclient.Client, control txnControl, after, statement string, opts Options, stdout io.Writer) error {
	if opts.Out != "" {
		return fmt.Errorf("%s takes no --out", control)
	}
	var parameters [][]byte
	if opts.HasIn() {
		count := chunkclient.ParameterCount(statement)
		if control != Begin || count == 0 {
			return fmt.Errorf("%s takes no --in; use it with BEGIN TAG $1 or BEGIN ID $1", control)
		}
		files, err := opts.inFiles()
		if err != nil {
			return err
		}
		if len(files) != count {
			return fmt.Errorf("%s takes %d parameter(s) from --in", statement, count)
		}
		if slices.Contains(files, "") {
			return errors.New("BEGIN takes bytes from --in, not NULL")
		}
		if parameters, err = write.ReadParameters(client, statement, files); err != nil {
			return err
		}
	}
	if opts.ID != "" {
		if control != Begin {
			return fmt.Errorf("%s takes no --id; give the ID to BEGIN", control)
		}
		var err error
		if statement, err = withRequestID(statement, opts.ID); err != nil {
			return err
		}
		parameters = append(parameters, []byte(opts.ID))
	}
	if err := requireAfter(client.Info(), after); err != nil {
		return err
	}
	if err := requireFeatures(client.Info(), statement, parameters); err != nil {
		return err
	}
	reply, err := limitedStatement(client, after, statement, nil, parameters)
	t.open = client.InTransaction()
	if err == nil {
		if control == Begin {
			index, _ := write.IDParameter(statement)
			t.id = index != 0
		}
		if control == Commit {
			err = chunkclient.ValidateCommit(reply)
		} else {
			err = chunkclient.ValidateOK(string(control), reply)
		}
		if err != nil {
			client.RejectReply(err)
			t.open = false
			return err
		}
	}
	if err != nil {
		return err
	}
	if control == Commit && reply.Kind == chunkclient.KindNull && !opts.JSON {
		_, err = fmt.Fprintln(stdout, "(nothing written)")
		return err
	}
	return output.PrintReply(stdout, reply, opts.JSON)
}

// ended reports a CONFLICT, which ends the transaction without writing
// anything. A CONFLICT from COMMIT closes it; one from another statement
// leaves it on the connection, answering CONFLICT to every statement, until
// the ROLLBACK sent here.
func (t *Transaction) ended(client *chunkclient.Client, statement string, err error) error {
	var serverErr *chunkclient.ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "CONFLICT" {
		return err
	}
	if t.id {
		if ControlOf(statement) != Commit && t.open {
			return fmt.Errorf("%w (this attempt writes nothing; COMMIT still answers the result of an earlier commit with its ID)", err)
		}
		return fmt.Errorf("%w (this attempt wrote nothing; run it again from BEGIN with the same ID)", err)
	}
	if ControlOf(statement) != Commit {
		reply, rollbackErr := client.Do(string(Rollback))
		if rollbackErr == nil {
			rollbackErr = chunkclient.ValidateOK(string(Rollback), reply)
			if rollbackErr != nil {
				client.RejectReply(rollbackErr)
			}
		}
		t.open = client.InTransaction()
		if rollbackErr != nil {
			return fmt.Errorf("%w (the transaction ended and wrote nothing, but ROLLBACK failed: %v)", err, rollbackErr)
		}
	}
	return fmt.Errorf("%w (the transaction ended and wrote nothing; run it again from BEGIN)", err)
}
