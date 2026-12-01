package main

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
		if txnControlOf(statement) != txnNone {
			return "", nil, errors.New("transaction file may contain only one outer BEGIN or BEGIN READ ONLY and COMMIT pair")
		}
		if _, _, _, password := passwordStatement(statement); password {
			return "", nil, errors.New("password statements do not run in a transaction file")
		}
	}
	return begin, statements, nil
}

func runTransactionFile(ctx context.Context, opts globalOptions, args []string, term console, stdout io.Writer) error {
	if opts.Statement.out != "" || opts.Statement.newPasswordFile != "" || opts.Statement.blocks {
		return errors.New("transaction supports --json and --in; --out, --blocks and password options do not apply")
	}
	if len(opts.Statement.inMore) > 0 {
		return errors.New("transaction supports --json and --in <file>; numbered --in does not apply")
	}
	if len(opts.Statement.inNull) > 0 {
		return errors.New("transaction takes a source file; --in-null is for statement parameters")
	}
	file := opts.Statement.in
	if len(args) == 1 && file == "" {
		file = args[0]
	} else if len(args) != 0 || file == "" {
		return errors.New("usage: chunk-cli [options] transaction <file>, or chunk-cli --in <file> transaction")
	}
	var source []byte
	var err error
	if file == "-" {
		source, err = io.ReadAll(term.in)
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
	target, err := newConnectionTarget(opts, nil, statements...)
	if err != nil {
		return err
	}
	login, err := loginFor(opts, target.endpoints[0], term)
	if err != nil {
		return err
	}
	limit := maxRetries
	if opts.NoRetry {
		limit = 0
	}
	for attempt := 0; ; attempt++ {
		var output bytes.Buffer
		client, _, err := target.open(ctx, login)
		if err == nil {
			err = connectionCall(ctx, client, func() error {
				txn := &shellTxn{}
				statementOpts := statementOptions{json: opts.Statement.json}
				if err := txn.control(client, txnBegin, begin, statementOpts, &output); err != nil {
					return err
				}
				for _, statement := range statements {
					if err := execute(client, txn, statement, statementOpts, &output, term); err != nil {
						return err
					}
				}
				return txn.control(client, txnCommit, "COMMIT", statementOpts, &output)
			})
			// Closing discards any open transaction before the next attempt.
			_ = client.Close()
			if target.multi() && needsRediscovery(client, err) {
				target.rediscover(ctx, login)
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
		var unavailable *primaryDiscoveryError
		if attempt < limit && errors.As(err, &unavailable) {
			if err := retryPause(ctx, attempt); err != nil {
				return err
			}
			continue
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
		if err := serverRetryPause(ctx, attempt, server); err != nil {
			return err
		}
	}
}
