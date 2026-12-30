package statement

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/backup"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

// TransferTimeout covers the handover of a server with the default limits. New
// writes wait for at most two seconds of it for each member that is tried.
const TransferTimeout = 15 * time.Second

// Execute sends one statement and prints its reply. A nil transaction denotes a one-shot statement.
func Execute(client *chunkclient.Client, txn *Transaction, statement string, opts Options, stdout io.Writer, term output.Console) error {
	return ExecuteSession(&connect.Session{Client: client}, txn, statement, opts, stdout, term)
}

func ExecuteSession(session *connect.Session, txn *Transaction, statement string, opts Options, stdout io.Writer, term output.Console) (err error) {
	if opts.Position {
		if info := session.Info(); info == nil || !info.Options["positions"].Bool {
			return errors.New("this connection reports no positions; start the shell with --position or --read-own-writes")
		}
		opts.Position = false
		var reply bytes.Buffer
		if err := ExecuteSession(session, txn, statement, opts, &reply, term); err != nil {
			return err
		}
		return output.PrintPosition(stdout, reply.Bytes(), session.Position(), opts.JSON)
	}
	client := session.Client
	tokens := strings.Fields(statement)
	if len(tokens) > 0 && strings.EqualFold(tokens[0], "WATCH") {
		return errors.New("WATCH streams use chunk-cli watch <table> or chunk-cli watch --catalog, outside the shell")
	}
	if err := connect.CheckAvailable(statement); err != nil {
		return err
	}
	inTxn := txn != nil && txn.open
	var after string
	if inTxn {
		if opts.After.Asked() {
			return errors.New("a transaction reads its own snapshot; put AFTER before BEGIN")
		}
	} else if after, err = session.Clause(statement, opts.After); err != nil {
		return err
	}
	defer func() { session.Observe(statement, after, inTxn, err) }()
	if txn != nil {
		defer func() {
			// COPY and MOVE can also conflict outside a transaction.
			if inTxn || ControlOf(statement) != NoControl {
				err = txn.ended(session.Client, statement, err)
			}
		}()
		if control := ControlOf(statement); control != NoControl {
			return txn.control(client, control, after, statement, opts, stdout)
		}
	}
	// A request that can move to another connection follows it with CANCEL.
	moves := session.Location.Identity != "" || opts.RetryID > 0
	if txn == nil && term.Out != nil && !moves {
		defer session.CancelOnInterrupt(term.Out)()
	}
	if len(tokens) > 0 && strings.EqualFold(tokens[0], "BACKUP") {
		words := cql.ReplyTokens(statement)
		if len(words) == 2 && cql.TokenIs(words, 1, "STREAM") {
			if opts.Out == "" {
				return errors.New("BACKUP STREAM needs an output file; use backup --stream <file> or --out <file> BACKUP STREAM")
			}
			if opts.HasIn() || opts.ID != "" || opts.Blocks || opts.NewPasswordFile != "" {
				return errors.New("BACKUP STREAM takes an output file, connection options and --json")
			}
			return backup.Stream(client, stdout, opts.Out, opts.JSON)
		}
	}

	var parameters [][]byte
	if opts.ID != "" {
		if inTxn {
			return errors.New("a write in a transaction takes no ID; give the ID to BEGIN")
		}
		if statement, err = withRequestID(statement, opts.ID); err != nil {
			return err
		}
	}
	idParameter, _ := write.IDParameter(statement)
	if opts.RetryID > 0 && txn == nil && idParameter == 0 {
		return errors.New("--retry-id repeats a write that has an ID; add --id <id>")
	}
	if rewritten, user, add, ok := connect.PasswordStatement(statement); ok {
		if opts.HasIn() {
			return errors.New("--in cannot be used with PASSWORD, whose verifier is the parameter $1")
		}
		info := client.Info()
		if add && (info == nil || info.LoginUser != user || len(info.LoginSalt) == 0) {
			return fmt.Errorf("ADD PASSWORD reuses the salt of %s's current verifier, which only a login as %s receives: connect as %s, or run ALTER USER %s ADD VERIFIER with a verifier computed elsewhere", user, user, user, user)
		}
		password, err := connect.NewPassword(opts.NewPasswordFile, user, term)
		if err != nil {
			return err
		}
		verifier, err := connect.PasswordVerifier(password, add, info)
		if err != nil {
			return err
		}
		statement, parameters = rewritten, [][]byte{[]byte(verifier)}
	} else if opts.HasIn() {
		files, err := opts.inFiles()
		if err != nil {
			return err
		}
		parameters, err = write.ReadParameters(client, statement, files)
		if err != nil {
			return err
		}
	}

	if opts.ID != "" {
		parameters = append(parameters, []byte(opts.ID))
	}

	info := read.Classify(statement)
	defer func() {
		if read.IsMalformedAreaReply(err) {
			session.RejectReply(err)
			if txn != nil {
				txn.open = false
			}
		}
	}()
	// Snapshot parameters once. Recheck negotiated limits on a new leader
	// and only retry a refusal of the statement itself, never of DESCRIBE
	// alongside a successful write with RETURNING.
	withSchema := opts.Out == "" && info.Kind != read.Other && info.Kind != read.Describe && info.Kind != read.ScanIndex
	var reply chunkclient.Value
	var replies []chunkclient.Reply
	send := func(client *chunkclient.Client) error {
		if err := requireAfter(client.Info(), after); err != nil {
			return err
		}
		if err := requireFeatures(client.Info(), statement, parameters); err != nil {
			return err
		}
		readLimits, err := read.ReplyLimits(client.Info(), statement, info)
		if err != nil {
			return err
		}
		if txn == nil && term.Out != nil && moves {
			defer session.CancelOnInterrupt(term.Out)()
		}
		if !withSchema {
			reply, err = limitedStatement(client, after, statement, readLimits, parameters)
			return err
		}
		// The schema must be as new as the rows that it describes.
		replies, err = client.Pipeline([]chunkclient.Request{
			{After: after, Statement: "DESCRIBE " + info.Table},
			{After: after, Statement: statement, Parameters: parameters, ReplyLimits: readLimits},
		})
		if err != nil {
			return err
		}
		if replies[1].Err != nil {
			return replies[1].Err
		}
		return nil
	}
	if inTxn {
		err = send(client)
	} else if opts.RetryID > 0 && idParameter != 0 {
		err = session.RequestByID(opts.RetryID, send)
	} else if transfers, named := cql.TransfersLeadership(statement); transfers && !named {
		err = session.RequestHere(send)
	} else {
		err = session.Request(send)
	}
	if err != nil {
		return err
	}
	if opts.Out != "" {
		if reply.Kind != chunkclient.KindBulk {
			return fmt.Errorf("--out needs a reply of bytes (such as GET CHUNK), got a %s", reply.Kind)
		}
		if err := validateStatementReply(statement, tokens, info, reply, inTxn); err != nil {
			return err
		}
		if err := os.WriteFile(opts.Out, reply.Bulk, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", opts.Out, err)
		}
		if opts.JSON {
			return output.WriteJSON(stdout, output.OrderedMap{{Key: "file", Value: opts.Out}, {Key: "bytes", Value: len(reply.Bulk)}})
		}
		_, err = fmt.Fprintf(stdout, "wrote %d bytes to %s\n", len(reply.Bulk), opts.Out)
		return err
	}

	if !withSchema {
		if err := validateStatementReply(statement, tokens, info, reply, inTxn); err != nil {
			return err
		}
		if info.Kind == read.Describe {
			schema, err := chunkclient.ParseDescribeMetadata(reply)
			if err != nil {
				return err
			}
			if err := output.ValidateSchema("DESCRIBE", reply, schema); err != nil {
				return err
			}
			if opts.JSON {
				return output.WriteJSON(stdout, output.SchemaJSON(reply, schema))
			}
			return output.PrintSchema(stdout, schema)
		}
		// A write inside a transaction answers `_`: it applies at COMMIT.
		if inTxn && reply.Kind == chunkclient.KindNull && !opts.JSON && isWrite(statement) {
			_, err = fmt.Fprintln(stdout, "(applies at COMMIT)")
			return err
		}
		if len(tokens) > 0 && strings.EqualFold(tokens[0], "EXPLAIN") {
			return output.PrintReadPlan(stdout, reply, opts.JSON)
		}
		return output.PrintReply(stdout, reply, opts.JSON)
	}

	if replies[0].Err != nil {
		return fmt.Errorf("DESCRIBE %s: %w", info.Table, replies[0].Err)
	}
	schema, err := info.ParseSchema(replies[0].Value, replies[1].Deadline)
	if err != nil {
		return err
	}
	if info.AreaWrite {
		return printAreaReturning(stdout, schema, info, replies[1].Value, inTxn, opts)
	}
	if info.Kind == read.Returning {
		return printReturning(stdout, schema, info, replies[1].Value, opts)
	}
	return read.Print(stdout, schema, info, replies[1], read.Options{JSON: opts.JSON, Blocks: opts.Blocks})
}

func limitedStatement(client *chunkclient.Client, after, statement string, limits *chunkclient.ReplyLimits, parameters [][]byte) (chunkclient.Value, error) {
	request := chunkclient.Request{After: after, Statement: statement, Parameters: parameters, ReplyLimits: limits}
	if transfers, _ := cql.TransfersLeadership(statement); transfers {
		request.MinTimeout = TransferTimeout
	}
	replies, err := client.Pipeline([]chunkclient.Request{request})
	if err != nil {
		return chunkclient.Value{}, err
	}
	if replies[0].Err != nil {
		return chunkclient.Value{}, replies[0].Err
	}
	return replies[0].Value, nil
}
