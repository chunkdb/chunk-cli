package statement

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

// RunShell reads one statement per line and returns the exit status.
// A multi-address shell can reopen a lost connection.
// BEGIN, COMMIT and ROLLBACK run on the shell's connection, and the prompt
// shows an open transaction; leaving the shell closes the connection, which
// rolls an open transaction back.
func RunShell(client *chunkclient.Client, term output.Console, stdout io.Writer, defaults Options, target connect.Target, login chunkclient.Login) int {
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()
	stderr := term.Out
	txn := &Transaction{}
	interrupted := false
	scanner := bufio.NewScanner(term.In)
	scanner.Buffer(make([]byte, 0, 4096), 1024*1024)
	for {
		prompt := "chunk> "
		if interrupted {
			prompt = "chunk!> "
		} else if txn.open {
			prompt = "chunk*> "
		}
		if _, err := fmt.Fprint(stdout, prompt); err != nil {
			return output.PrintError(stderr, fmt.Errorf("write prompt: %w", err), defaults.JSON)
		}
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return output.PrintError(stderr, fmt.Errorf("read shell input: %w", err), defaults.JSON)
			}
			return 0
		}
		line := strings.TrimSpace(scanner.Text())
		switch strings.ToLower(line) {
		case "":
			continue
		case "exit", "quit":
			return 0
		case "help":
			fmt.Fprint(stdout, shellHelp)
			continue
		}
		opts, statement, err := parseLineOptions(line, defaults)
		if err == nil && interrupted {
			if !strings.EqualFold(statement, "ROLLBACK") || opts.HasIn() || opts.Out != "" {
				output.PrintError(stderr, errors.New("transaction interrupted by failover; run ROLLBACK before continuing"), opts.JSON)
				continue
			}
			interrupted = false
			if err := output.PrintReply(stdout, chunkclient.Value{Kind: chunkclient.KindSimple, Text: "OK"}, opts.JSON); err != nil {
				return output.PrintError(stderr, err, opts.JSON)
			}
			continue
		}
		if err == nil && target.Multi() {
			err = target.CheckStatement(statement)
		}
		wasOpen := txn.open
		if err == nil {
			err = Execute(client, txn, statement, opts, stdout, term)
		}
		broken := client.Broken()
		if err == nil && broken != nil {
			if errors.Is(broken, chunkclient.ErrSelfKilled) {
				return 0
			}
			err = broken
		}
		if err == nil {
			continue
		}
		exit := output.PrintError(stderr, err, opts.JSON)
		if target.Multi() && connect.NeedsRediscovery(client, err) {
			_ = client.Close()
			interrupted = wasOpen || ControlOf(statement) == Begin
			*txn = Transaction{}
			client, _, err = target.OpenCommand(login)
			if err != nil {
				return output.PrintError(stderr, err, opts.JSON)
			}
		} else if broken != nil {
			return exit
		}
	}
}

const shellHelp = `Type one CQL statement per line; exit or quit leaves the shell.
A line may start with --json, --blocks, --in <file>, --in <n>=<file>, --in-null <n>,
--out <file> or --new-password-file <file>.

Data
  GET BLOCK, SET BLOCK, DELETE BLOCK, GET CHUNK, SET CHUNK, GET AREA [WHERE],
  GET BLOCKS, AGGREGATE CHUNK|AREA|BLOCKS, SCAN CHUNKS, COMPACT TOMBSTONES,
  SHOW TABLE STATS
  SET BLOCK, DELETE BLOCK and SET CHUNK also take PUBLISH and TAG $n.
  IF VERSION requires a single server address.
Tables and migrations
  CREATE TABLE, ALTER TABLE, DROP TABLE, RECOVER TABLE, CHECK TABLE, SWAP TABLES,
  CREATE INDEX, DROP INDEX, PROMOTE TABLE,
  SHOW TABLES, DESCRIBE, SHOW STATUS, ENABLE FEATURE, MIGRATE, SHOW MIGRATIONS
  MIGRATE separates steps of one unit with semicolons.
  SHOW STATUS prints frozen when a fenced table's durable slot frontier stops.
Transactions
  BEGIN [READ ONLY | TAG $1], COMMIT, ROLLBACK
  The chunk*> prompt marks an open transaction. COMMIT publishes its writes.
  After a reconnect, chunk!> requires ROLLBACK before continuing.
Users
  CREATE USER, ALTER USER, DROP USER, GRANT, REVOKE, SHOW USERS
  PASSWORD and ADD PASSWORD take a password and send its verifier.
Feeds
  CREATE SLOT, DROP SLOT, SHOW SLOTS [ON table] [PREFIX 'name']
  APPLY $1, APPLY CATALOG $1, SHOW APPLIED CATALOG
  APPLY GROUP is accepted by the parser but unavailable on the server.
  SHOW REPLICATION GROUP reports the local member's state.
  REPLICATION HELLO and REPLICATION FETCH use a dedicated single-address shell.
  Use chunk-cli watch <table> for WATCH and --area-input for WATCH AREA.
  Use --channel <name> to select commits by their published message channel.
  Use watch <table> --replication for WATCH REPLICATION.
  Use --slot <name> --partition <p[,p...]> to hold selected partitions.
  Use --slot <name> --member <name> --ack-timeout-ms <ms> for assigned partitions.
  Use watch --catalog [--after <epoch:revision>] for WATCH CATALOG.
  A slot watch sends ACK as it prints events. Ctrl-C sends UNWATCH.
Server
  PING, FLUSH WAL, SHOW METRICS, BACKUP TO [SKIP DAMAGED], --out <file> BACKUP STREAM,
  RESTORE TABLE, RELOAD TLS,
  SHOW CONNECTIONS, CANCEL, KILL CONNECTION
  HELLO and AUTH are handled when the CLI connects. Use chunk-cli hello
  to print the greeting reply.
`
