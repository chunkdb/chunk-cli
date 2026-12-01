package statement

import (
	"errors"
	"fmt"
	"io"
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

// isWrite reports whether a statement is SET BLOCK, SET CHUNK or DELETE
// BLOCK, which answer `_` inside a transaction.
func isWrite(statement string) bool {
	tokens := cql.Tokens(statement)
	return len(tokens) > 0 && (strings.EqualFold(tokens[0], "SET") || strings.EqualFold(tokens[0], "DELETE"))
}

// Transaction is the shell's view of the transaction on its connection. The
// server keeps one transaction per connection, so the shell follows the
// replies: a BEGIN that succeeds opens it; COMMIT and ROLLBACK end it
// whatever they answer, unless the statement did not parse; a CONFLICT
// ends it (with a ROLLBACK unless it came from COMMIT).
type Transaction struct {
	open bool
}

// control runs BEGIN, COMMIT or ROLLBACK and prints its reply: OK, or the
// version COMMIT gave every written chunk.
func (t *Transaction) control(client *chunkclient.Client, control txnControl, statement string, opts Options, stdout io.Writer) error {
	if opts.Out != "" {
		return fmt.Errorf("%s takes no --out", control)
	}
	var parameters [][]byte
	if opts.HasIn() {
		tokens := cql.RawTokens(statement)
		if control != Begin || len(tokens) != 3 || !cql.TokenIs(tokens, 1, "TAG") {
			return fmt.Errorf("%s takes no --in; use it with BEGIN TAG $1", control)
		}
		files, err := opts.inFiles()
		if err != nil {
			return err
		}
		if len(files) != 1 || chunkclient.ParameterCount(statement) != 1 {
			return errors.New("BEGIN TAG takes one parameter from --in")
		}
		if files[0] == "" {
			return errors.New("BEGIN TAG takes bytes from --in")
		}
		data, err := write.ReadTagFile(files[0])
		if err != nil {
			return fmt.Errorf("read %s: %w", files[0], err)
		}
		parameters = [][]byte{data}
	}
	reply, err := client.Do(statement, parameters...)
	if err == nil {
		if control == Commit {
			err = chunkclient.ValidateRevision(string(control), reply, true)
		} else {
			err = chunkclient.ValidateOK(string(control), reply)
		}
		if err != nil {
			client.RejectReply(err)
			t.open = false
			return err
		}
	}
	var serverErr *chunkclient.ServerError
	switch {
	case err == nil:
		t.open = control == Begin
	case control != Begin && errors.As(err, &serverErr) && serverErr.Code != "SYNTAX":
		t.open = false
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
	t.open = false
	if ControlOf(statement) != Commit {
		reply, rollbackErr := client.Do(string(Rollback))
		if rollbackErr == nil {
			rollbackErr = chunkclient.ValidateOK(string(Rollback), reply)
			if rollbackErr != nil {
				client.RejectReply(rollbackErr)
			}
		}
		if rollbackErr != nil {
			t.open = client.Broken() == nil
			return fmt.Errorf("%w (the transaction ended and wrote nothing, but ROLLBACK failed: %v)", err, rollbackErr)
		}
	}
	return fmt.Errorf("%w (the transaction ended and wrote nothing; run it again from BEGIN)", err)
}
