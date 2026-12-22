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

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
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
	if opts.Out != "" || opts.NewPasswordFile != "" || opts.Blocks {
		return errors.New("transaction supports --json and --in; --out, --blocks and password options do not apply")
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
		var output bytes.Buffer
		client, _, err := target.Open(ctx, login)
		if err == nil {
			err = connect.Call(ctx, client, func() error {
				txn := &Transaction{}
				statementOpts := Options{JSON: opts.JSON}
				if err := txn.control(client, Begin, begin, statementOpts, &output); err != nil {
					return err
				}
				for _, statement := range statements {
					if err := Execute(client, txn, statement, statementOpts, &output, term); err != nil {
						return err
					}
				}
				return txn.control(client, Commit, "COMMIT", statementOpts, &output)
			})
			// Closing discards any open transaction before the next attempt.
			_ = client.Close()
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
			_, err = io.Copy(stdout, &output)
			return err
		}
		var unavailable *connect.DiscoveryError
		if attempt < limit && errors.As(err, &unavailable) {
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
