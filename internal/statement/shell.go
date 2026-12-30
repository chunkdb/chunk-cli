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
func RunShell(session *connect.Session, term output.Console, stdout io.Writer, defaults Options) int {
	target := session.Target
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
		if err == nil && target.Routed() {
			err = target.CheckStatement(statement)
		}
		wasOpen := txn.open
		if err == nil {
			err = ExecuteSession(session, txn, statement, opts, stdout, term)
		}
		broken := session.Broken()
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
		if target.NeedsRediscovery(session.Client, err) {
			interrupted = wasOpen || ControlOf(statement) == Begin
			*txn = Transaction{}
			if err := session.Reconnect(); err != nil {
				return output.PrintError(stderr, err, opts.JSON)
			}
		} else if broken != nil {
			return exit
		}
	}
}

const shellHelp = `Type one CQL statement per line; exit or quit leaves the shell.
A line may start with --json, --blocks, --in <file>, --in <n>=<file>, --in-null <n>,
--id <id>, --out <file> or --new-password-file <file>. Before a read or BEGIN also
--after-position <position> or --after-latest, with --within <duration>.
--position prints the position of the reply.

Data
  GET BLOCK, SET BLOCK, DELETE BLOCK, GET CHUNK, SET CHUNK, GET AREA [WHERE],
  GET BLOCKS, AGGREGATE CHUNK|AREA|BLOCKS, SCAN CHUNKS, COMPACT TOMBSTONES,
  SHOW TABLE STATS
  EXPLAIN before GET AREA, GET BLOCKS with TO or WHERE, SCAN CHUNKS or AGGREGATE
  shows how the read finds its blocks, without reading a chunk.
  SET | DELETE AREA, AREA AROUND or BLOCKS [WHERE] [RETURNING], SET CHUNKS
  COPY selection FROM source INTO target AT x y [z] [CLEAR ABSENT] [WHERE] [RETURNING]
  MOVE selection IN table AT x y [z] with the same options
  AREA AROUND cx cy [cz] RADIUS r takes WITHIN x0 y0 [z0] TO x1 y1 [z1] in every
  statement. It keeps the chunks inside that box.
  SET BLOCK, DELETE BLOCK and SET CHUNK also take PUBLISH, TAG $n and ID $n.
  IF VERSION requires a single server address or --managed.
Tables and migrations
  CREATE TABLE, ALTER TABLE, DROP TABLE, RECOVER TABLE, CHECK TABLE, SWAP TABLES,
  CREATE INDEX, DROP INDEX, PROMOTE TABLE,
  SHOW TABLES, DESCRIBE, SHOW STATUS, ENABLE FEATURE, MIGRATE, SHOW MIGRATIONS
  MIGRATE separates steps of one unit with semicolons.
  SHOW STATUS prints frozen when a fenced table's durable slot frontier stops.
Transactions
  BEGIN [READ ONLY | [TAG $n] [ID $n]], COMMIT, ROLLBACK, SHOW COMMIT $1
  The chunk*> prompt marks an open transaction. COMMIT publishes its writes.
  After a reconnect, chunk!> requires ROLLBACK before continuing.
Users
  CREATE USER, ALTER USER, DROP USER, GRANT, REVOKE, SHOW USERS
  PASSWORD and ADD PASSWORD take a password and send its verifier.
Feeds
  CREATE SLOT, DROP SLOT, SHOW SLOTS [ON table] [PREFIX 'name']
  APPLY $1, APPLY CATALOG $1, SHOW APPLIED CATALOG
  APPLY GROUP $1 [$2 ...] applies one commit, also over several tables.
  SHOW REPLICATION GROUP reports the local member's state.
  Use chunk-cli watch <table> for WATCH and --area-input for WATCH AREA.
  Use --channel <name> to select commits by their published message channel.
  Use watch <table> --replication for WATCH REPLICATION.
  Use --slot <name> --partition <p[,p...]> to hold selected partitions.
  Use --slot <name> --member <name> --ack-timeout-ms <ms> for assigned partitions.
  Use watch --catalog [--after <epoch:revision>] for WATCH CATALOG.
  A slot watch sends ACK as it prints events. Ctrl-C sends UNWATCH.
Server
  ALTER REPLICATION GROUP ADD MEMBER | REMOVE MEMBER | REPLACE MEMBER | TRANSFER
  LEADERSHIP needs --managed. The group command has the same changes as options.
  PING, FLUSH WAL, SHOW METRICS, BACKUP TO [SKIP DAMAGED], --out <file> BACKUP STREAM,
  RESTORE TABLE [ALLOW SPLIT], RELOAD TLS,
  SHOW CONNECTIONS, CANCEL, KILL CONNECTION
  HELLO and AUTH are handled when the CLI connects. Use chunk-cli hello
  to print the greeting reply.
`
