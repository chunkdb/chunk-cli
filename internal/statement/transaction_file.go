package statement

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

// transactionStatements snapshots the input before any request is sent.
func transactionStatements(source []byte) ([]string, error) {
	_, statements, err := parseTransactionFile(source)
	return statements, err
}

// parseTransactionFile returns the BEGIN statement that opens the file's
// transaction, BEGIN or BEGIN READ ONLY, and the statements inside it.
func parseTransactionFile(source []byte) (string, []string, error) {
	begin := "BEGIN"
	var statements []string
	scanner := bufio.NewScanner(bytes.NewReader(source))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		statements = append(statements, line)
	}
	if err := scanner.Err(); err != nil {
		return "", nil, fmt.Errorf("read transaction: %w", err)
	}
	if len(statements) >= 2 && strings.EqualFold(statements[len(statements)-1], "COMMIT") {
		switch words := strings.ToUpper(strings.Join(strings.Fields(statements[0]), " ")); words {
		case "BEGIN", "BEGIN READ ONLY":
			begin, statements = words, statements[1:len(statements)-1]
		}
	}
	if len(statements) == 0 {
		return "", nil, errors.New("transaction file has no statements")
	}
	for _, statement := range statements {
		if verb, _ := cql.Word(statement); strings.EqualFold(verb, "AFTER") {
			return "", nil, errors.New("a transaction file takes no AFTER; use --after-position or --after-latest, which apply to its BEGIN")
		}
		if ControlOf(statement) != NoControl {
			return "", nil, errors.New("transaction file may contain only one outer BEGIN or BEGIN READ ONLY and COMMIT pair")
		}
		if _, _, _, password := connect.PasswordStatement(statement); password {
			return "", nil, errors.New("password statements do not run in a transaction file")
		}
	}
	return begin, statements, nil
}

func RunTransactionFile(ctx context.Context, conn connect.Options, opts Options, noRetry bool, args []string, term output.Console, stdout io.Writer) error {
	if opts.RetryID > 0 && (opts.ID == "" || noRetry) {
		return errors.New("--retry-id repeats a transaction that has an ID; add --id <id> and leave --no-retry out")
	}
	if opts.Out != "" || opts.NewPasswordFile != "" || opts.Blocks {
		return errors.New("transaction supports --json, --id and --in; --out, --blocks and password options do not apply")
	}
	if len(opts.inMore) > 0 {
		return errors.New("transaction supports --json and --in <file>; numbered --in does not apply")
	}
	if len(opts.inNull) > 0 {
		return errors.New("transaction takes a source file; --in-null is for statement parameters")
	}
	file := opts.in
	if len(args) == 1 && file == "" {
		file = args[0]
	} else if len(args) != 0 || file == "" {
		return errors.New("usage: chunk-cli [options] transaction <file>, or chunk-cli --in <file> transaction")
	}
	var source []byte
	var err error
	if file == "-" {
		source, err = io.ReadAll(term.In)
	} else {
		source, err = os.ReadFile(file)
	}
	if err != nil {
		return fmt.Errorf("read transaction %s: %w", file, err)
	}
	begin, statements, err := parseTransactionFile(source)
	if err != nil {
		return err
	}
	if opts.ID != "" {
		if begin != "BEGIN" {
			return errors.New("--id does not apply to BEGIN READ ONLY, which commits nothing")
		}
		if err := write.CheckID([]byte(opts.ID)); err != nil {
			return fmt.Errorf("--id: %w", err)
		}
	}
	after, err := opts.After.Clause("BEGIN", conn.Timeout)
	if err != nil {
		return err
	}
	unit := transactionUnit{begin, after, statements, opts, term}
	target, err := connect.NewTarget(conn, statements...)
	if err != nil {
		return err
	}
	login, err := connect.Login(conn, target.FirstEndpoint(), term)
	if err != nil {
		return err
	}
	limit := connect.MaxRetries
	if noRetry {
		limit = 0
	}
	var refusal error
	for attempt := 0; ; attempt++ {
		var output transactionOutput
		var client *chunkclient.Client
		var location connect.PrimaryLocation
		var err error
		search := attempt == 0 && opts.RetryID > 0
		if search {
			client, location, err = target.OpenUnsent(ctx, login, opts.RetryID)
		} else {
			client, location, err = target.Open(ctx, login)
		}
		if err == nil {
			info, started := client.Info(), time.Now()
			err = connect.Call(ctx, client, func() error { return unit.run(client, false, &output) })
			// Closing discards any open transaction before the next attempt.
			_ = client.Close()
			if opts.RetryID > 0 && ctx.Err() == nil && connect.UnknownOutcome(err) {
				err = unit.repeat(ctx, target, login, connect.Repeat{Origin: location, Cause: err, Started: started,
					For: opts.RetryID, Window: info.Limits["request_id_window_ms"], Settles: connect.ReusedID}, &output)
				if err != nil {
					return err
				}
				return output.print(stdout)
			}
			// A leadership refusal leaves the whole transaction unapplied, so
			// it can run once more on the leader. The next Open finds it.
			if refusal == nil && attempt < limit && target.NoteLeaderRefusal(err) {
				refusal = err
				if err := connect.RetryPause(ctx, attempt); err != nil {
					return err
				}
				continue
			}
			if target.NeedsRediscovery(client, err) {
				target.Rediscover(ctx, login)
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return output.print(stdout)
		}
		var unavailable *connect.DiscoveryError
		if attempt < limit && !search && errors.As(err, &unavailable) {
			if err := connect.RetryPause(ctx, attempt); err != nil {
				return err
			}
			continue
		}
		if refusal != nil && unavailable != nil {
			return fmt.Errorf("leader discovery failed (%v): %w", unavailable, refusal)
		}
		// A reread error repeats on the same statements, and a lost
		// connection may have committed: neither is run again.
		var server *chunkclient.ServerError
		if !errors.As(err, &server) || server.RetryClass() != "rerun" && server.RetryClass() != "backoff" {
			return err
		}
		if attempt >= limit {
			failure := *server
			failure.Message = fmt.Sprintf("transaction gave up after %d attempt(s): %s", attempt+1, server.Message)
			return &failure
		}
		if err := connect.ServerRetryPause(ctx, attempt, server); err != nil {
			return err
		}
	}
}

// transactionUnit is a transaction file ready to run on any connection.
type transactionUnit struct {
	begin      string
	after      string // the AFTER clause of BEGIN
	statements []string
	opts       Options
	term       output.Console
}

// transactionOutput keeps the reply of COMMIT apart from the statements'.
type transactionOutput struct{ replies, commit bytes.Buffer }

func (o *transactionOutput) print(w io.Writer) error {
	_, err := io.WriteString(w, o.replies.String()+o.commit.String())
	return err
}

// run sends the whole transaction. With committed set, an earlier commit holds
// its ID: statements then only have to be the same, so the errors the server
// answers to them are left to COMMIT, which returns the first result.
func (u transactionUnit) run(client *chunkclient.Client, committed bool, out *transactionOutput) error {
	txn := &Transaction{}
	opts := Options{JSON: u.opts.JSON}
	begin := opts
	begin.ID = u.opts.ID
	if err := txn.control(client, Begin, u.after, u.begin, begin, &out.replies); err != nil {
		return err
	}
	for _, statement := range u.statements {
		err := Execute(client, txn, statement, opts, &out.replies, u.term)
		var server *chunkclient.ServerError
		if err != nil && !(committed && errors.As(err, &server) && client.InTransaction()) {
			return err
		}
	}
	if !u.opts.Position {
		return txn.control(client, Commit, "", "COMMIT", opts, &out.commit)
	}
	var reply bytes.Buffer
	if err := txn.control(client, Commit, "", "COMMIT", opts, &reply); err != nil {
		return err
	}
	return output.PrintPosition(&out.commit, reply.Bytes(), client.Position(), opts.JSON)
}

// repeat settles a transaction with an ID whose outcome is unknown. SHOW
// COMMIT tells whether it applied. If it did, the file runs again only to have
// COMMIT compare it, and the replies of the run that applied are kept.
func (u transactionUnit) repeat(ctx context.Context, target connect.Target, login chunkclient.Login, r connect.Repeat, out *transactionOutput) error {
	return target.RepeatByID(ctx, login, r, func(client *chunkclient.Client, _ connect.PrimaryLocation) error {
		defer func() { _ = client.Close() }()
		return connect.Call(ctx, client, func() error {
			known, err := client.Do("SHOW COMMIT $1", []byte(u.opts.ID))
			if err == nil {
				err = chunkclient.ValidateShowCommit(known)
			}
			if err != nil {
				return err
			}
			committed := known.Kind != chunkclient.KindNull
			var again transactionOutput
			err = u.run(client, committed, &again)
			if !committed && (err == nil || connect.UnknownOutcome(err)) {
				out.replies = again.replies
			}
			if err == nil {
				out.commit = again.commit
			}
			return err
		})
	})
}
