package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// txnControl is a statement that starts or ends a transaction.
type txnControl string

const (
	txnNone     txnControl = ""
	txnBegin    txnControl = "BEGIN"
	txnCommit   txnControl = "COMMIT"
	txnRollback txnControl = "ROLLBACK"
)

// txnControlOf returns the transaction statement a statement starts with,
// or txnNone.
func txnControlOf(statement string) txnControl {
	tokens := tokenize(statement)
	if len(tokens) == 0 {
		return txnNone
	}
	switch control := txnControl(strings.ToUpper(tokens[0])); control {
	case txnBegin, txnCommit, txnRollback:
		return control
	}
	return txnNone
}

// isWrite reports whether a statement is SET BLOCK, SET CHUNK or DELETE
// BLOCK, which answer `_` inside a transaction.
func isWrite(statement string) bool {
	tokens := tokenize(statement)
	return len(tokens) > 0 && (strings.EqualFold(tokens[0], "SET") || strings.EqualFold(tokens[0], "DELETE"))
}

// shellTxn is the shell's view of the transaction on its connection. The
// server keeps one transaction per connection, so the shell follows the
// replies: a BEGIN that succeeds opens it; COMMIT and ROLLBACK end it
// whatever they answer, unless the statement did not parse; a CONFLICT
// ends it (with a ROLLBACK unless it came from COMMIT).
type shellTxn struct {
	open bool
}

// control runs BEGIN, COMMIT or ROLLBACK and prints its reply: OK, or the
// version COMMIT gave every written chunk.
func (t *shellTxn) control(client *chunkclient.Client, control txnControl, statement string, opts statementOptions, stdout io.Writer) error {
	if opts.out != "" {
		return fmt.Errorf("%s takes no --out", control)
	}
	var parameters [][]byte
	if opts.hasIn() {
		tokens := rawChunkTokens(statement)
		if control != txnBegin || len(tokens) != 3 || !tokenIs(tokens, 1, "TAG") {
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
		data, err := readWriteTagFile(files[0])
		if err != nil {
			return fmt.Errorf("read %s: %w", files[0], err)
		}
		parameters = [][]byte{data}
	}
	reply, err := client.Do(statement, parameters...)
	if err == nil {
		if control == txnCommit {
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
		t.open = control == txnBegin
	case control != txnBegin && errors.As(err, &serverErr) && serverErr.Code != "SYNTAX":
		t.open = false
	}
	if err != nil {
		return err
	}
	if control == txnCommit && reply.Kind == chunkclient.KindNull && !opts.json {
		_, err = fmt.Fprintln(stdout, "(nothing written)")
		return err
	}
	return printReply(stdout, reply, opts)
}

// ended reports a CONFLICT, which ends the transaction without writing
// anything. A CONFLICT from COMMIT closes it; one from another statement
// leaves it on the connection, answering CONFLICT to every statement, until
// the ROLLBACK sent here.
func (t *shellTxn) ended(client *chunkclient.Client, statement string, err error) error {
	var serverErr *chunkclient.ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "CONFLICT" {
		return err
	}
	t.open = false
	if txnControlOf(statement) != txnCommit {
		reply, rollbackErr := client.Do(string(txnRollback))
		if rollbackErr == nil {
			rollbackErr = chunkclient.ValidateOK(string(txnRollback), reply)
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
