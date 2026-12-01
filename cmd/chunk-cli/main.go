package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

const version = "1.2.0"

type globalOptions struct {
	URI            string
	Endpoints      []chunkuri.Endpoint
	Table          string
	User           string
	PasswordFile   string
	Timeout        time.Duration
	TLSInsecure    bool
	TLSServerName  string
	TLSRootCAs     *x509.CertPool
	ChannelBinding chunkclient.ChannelBinding
	Statement      statementOptions
	SessionOptions map[string]chunkclient.Value
	helloReply     *chunkclient.Value
	NoRetry        bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run runs the CLI and returns the exit status.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var opts globalOptions
	fail := func(err error) int {
		return printError(stderr, err, opts.Statement.json)
	}
	opts, rest, err := parseGlobalFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return 0
		}
		return fail(err)
	}
	if len(rest) == 0 {
		printUsage(stderr)
		return 1
	}

	shell := false
	if len(rest) == 1 {
		switch strings.ToLower(rest[0]) {
		case "version":
			fmt.Fprintln(stdout, version)
			return 0
		case "help":
			printUsage(stdout)
			return 0
		case "shell":
			shell = true
		case "hello":
			if opts.Statement.hasIn() || opts.Statement.out != "" || opts.Statement.blocks || opts.Statement.newPasswordFile != "" {
				return fail(errors.New("hello takes connection options and --json"))
			}
			opts.helloReply = new(chunkclient.Value)
		}
	}

	if strings.EqualFold(rest[0], "watch") {
		watchArgs := rest[1:]
		if !wantsCatalog(watchArgs) && (len(watchArgs) == 0 || strings.HasPrefix(watchArgs[0], "-")) {
			uri, err := chunkuri.Parse(opts.URI)
			if err != nil {
				return fail(err)
			}
			table := opts.Table
			if table == "" {
				table = uri.Table
			}
			watchArgs = withURITable(watchArgs, table)
		}
		watch, err := parseWatchArgs(watchArgs, opts.Statement.json)
		if err != nil {
			return fail(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := runWatch(ctx, opts, watch, console{in: stdin, out: stderr}, stdout); err != nil {
			return printError(stderr, err, watch.json)
		}
		return 0
	}
	if strings.EqualFold(rest[0], "transaction") {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := runTransactionFile(ctx, opts, rest[1:], console{in: stdin, out: stderr}, stdout); err != nil {
			return fail(err)
		}
		return 0
	}

	migrationFileCommand := rest[0] == "migrate" && (len(rest) == 1 || !strings.HasPrefix(strings.TrimSpace(rest[1]), "'"))
	var migrations []migrationStep
	if migrationFileCommand || strings.EqualFold(rest[0], "migrations") {
		if err := checkMigrationOptions(opts.Statement); err != nil {
			return fail(err)
		}
		if migrationFileCommand {
			if len(rest) != 2 {
				return fail(errors.New("usage: chunk-cli [options] migrate <file>"))
			}
			migrations, err = readMigrationFile(rest[1])
			if err != nil {
				return fail(err)
			}
		} else if len(rest) != 1 {
			return fail(errors.New("usage: chunk-cli [options] migrations"))
		}
	}

	statement := strings.Join(rest, " ")
	if len(rest) > 1 && strings.EqualFold(rest[0], "backup") && rest[1] == "--stream" {
		if len(rest) != 3 || rest[2] == "" || opts.Statement.out != "" {
			return fail(errors.New("usage: chunk-cli [options] backup --stream <file>"))
		}
		opts.Statement.out = rest[2]
		statement = "BACKUP STREAM"
	}
	if control := txnControlOf(statement); !shell && control != txnNone {
		return fail(fmt.Errorf("%s runs in the shell (chunk-cli shell): a transaction lives on one connection, and a one-shot statement closes its connection", control))
	}

	term := console{in: stdin, out: stderr}
	target, err := newConnectionTarget(opts, nil, statement)
	if err != nil {
		return fail(err)
	}
	login, err := loginFor(opts, target.endpoints[0], term)
	if err != nil {
		return fail(err)
	}
	client, endpoint, err := target.openCommand(login)
	if err != nil {
		return fail(err)
	}
	if shell {
		return runShell(client, term, stdout, opts.Statement, target, login)
	}
	defer func() {
		_ = client.Close()
	}()

	if opts.helloReply != nil {
		err = printHelloReply(stdout, *opts.helloReply, opts.Statement)
	} else if migrations != nil {
		err = runMigrations(client, migrations, stdout, opts.Statement.json)
	} else if strings.EqualFold(rest[0], "migrations") {
		err = listMigrations(client, stdout, opts.Statement)
	} else {
		stop := cancelOnInterrupt(client, func() (*chunkclient.Client, error) {
			// Connection IDs are process-local.
			return connectEndpoint(context.Background(), opts, endpoint.uri, login)
		}, stderr)
		err = execute(client, nil, statement, opts.Statement, stdout, term)
		stop()
	}
	if err != nil {
		exit := fail(err)
		if target.multi() && needsRediscovery(client, err) {
			_ = client.Close()
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			target.rediscover(ctx, login)
		}
		return exit
	}
	return 0
}

// connectAgain opens the connection like connect and returns a function that
// opens another to the same endpoint with the same login.
func connectAgain(opts globalOptions, term console) (*chunkclient.Client, func() (*chunkclient.Client, error), error) {
	target, err := newConnectionTarget(opts, nil)
	if err != nil {
		return nil, nil, err
	}
	login, err := loginFor(opts, target.endpoints[0], term)
	if err != nil {
		return nil, nil, err
	}
	client, endpoint, err := target.openCommand(login)
	return client, func() (*chunkclient.Client, error) {
		return connectEndpoint(context.Background(), opts, endpoint.uri, login)
	}, err
}

// connect opens the connection and logs in with HELLO 3.
func connect(opts globalOptions, term console) (*chunkclient.Client, error) {
	client, _, err := connectAgain(opts, term)
	return client, err
}

// loginError adds the next step for a refused login.
func loginError(login chunkclient.Login, err error) error {
	var serverErr *chunkclient.ServerError
	switch {
	case login.User == "" && errors.Is(err, chunkclient.ErrAuthRequired):
		return fmt.Errorf("connecting failed: %w (log in with --user or chunk://user:password@host/)", err)
	case errors.Is(err, chunkclient.ErrAuthFailed) && errors.As(err, &serverErr) && serverErr.LoginReason() != "channel_binding":
		return fmt.Errorf("connecting failed: %w (check the password from --password-file, the URI or %s)", err, passwordEnv)
	}
	return fmt.Errorf("connecting failed: %w", err)
}

// runShell reads one statement per line and returns the exit status.
// A multi-address shell can reopen a lost connection.
// BEGIN, COMMIT and ROLLBACK run on the shell's connection, and the prompt
// shows an open transaction; leaving the shell closes the connection, which
// rolls an open transaction back.
func runShell(client *chunkclient.Client, term console, stdout io.Writer, defaults statementOptions, target connectionTarget, login chunkclient.Login) int {
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()
	stderr := term.out
	txn := &shellTxn{}
	interrupted := false
	scanner := bufio.NewScanner(term.in)
	scanner.Buffer(make([]byte, 0, 4096), 1024*1024)
	for {
		prompt := "chunk> "
		if interrupted {
			prompt = "chunk!> "
		} else if txn.open {
			prompt = "chunk*> "
		}
		if _, err := fmt.Fprint(stdout, prompt); err != nil {
			return printError(stderr, fmt.Errorf("write prompt: %w", err), defaults.json)
		}
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return printError(stderr, fmt.Errorf("read shell input: %w", err), defaults.json)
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
			if !strings.EqualFold(statement, "ROLLBACK") || opts.hasIn() || opts.out != "" {
				printError(stderr, errors.New("transaction interrupted by failover; run ROLLBACK before continuing"), opts.json)
				continue
			}
			interrupted = false
			if err := printReply(stdout, chunkclient.Value{Kind: chunkclient.KindSimple, Text: "OK"}, opts); err != nil {
				return printError(stderr, err, opts.json)
			}
			continue
		}
		if err == nil && target.multi() {
			err = target.checkStatement(statement)
		}
		wasOpen := txn.open
		if err == nil {
			err = execute(client, txn, statement, opts, stdout, term)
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
		exit := printError(stderr, err, opts.json)
		if target.multi() && needsRediscovery(client, err) {
			_ = client.Close()
			interrupted = wasOpen || txnControlOf(statement) == txnBegin
			*txn = shellTxn{}
			client, _, err = target.openCommand(login)
			if err != nil {
				return printError(stderr, err, opts.json)
			}
		} else if broken != nil {
			return exit
		}
	}
}

func parseGlobalFlags(args []string, stderr io.Writer) (globalOptions, []string, error) {
	opts := globalOptions{}

	fs := flag.NewFlagSet("chunk-cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // run formats the error, including JSON stderr.
	fs.Usage = func() {}

	fs.StringVar(&opts.URI, "uri", "chunk://127.0.0.1:4242/", "connection URI: chunk://user:password@host:port/ or chunks://user:password@host:port/")
	fs.Func("endpoint", "append a host[:port] to the URI (repeatable)", func(raw string) error {
		if len(opts.Endpoints) >= chunkuri.MaxEndpoints-1 {
			return fmt.Errorf("a connection target takes at most %d endpoints", chunkuri.MaxEndpoints)
		}
		endpoint, err := chunkuri.ParseEndpoint(raw)
		if err != nil {
			return err
		}
		opts.Endpoints = append(opts.Endpoints, endpoint)
		return nil
	})
	fs.StringVar(&opts.Table, "table", "", "routing table for a multi-address connection")
	fs.StringVar(&opts.User, "user", "", "the user to log in as (preferred over the URI's user)")
	fs.StringVar(&opts.PasswordFile, "password-file", "", "read the login password from the file's first line")
	fs.DurationVar(&opts.Timeout, "timeout", 5*time.Second, "network timeout")
	fs.BoolVar(&opts.NoRetry, "no-retry", false, "run a transaction file once")
	fs.BoolVar(&opts.TLSInsecure, "tls-insecure", false, "allow insecure TLS certificates for chunks://")
	fs.StringVar(&opts.TLSServerName, "tls-server-name", "", "optional TLS server name override")
	fs.Func("tls-ca", "verify chunks:// servers with the PEM certificates in this file instead of the system roots", func(file string) error {
		pem, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("%s holds no PEM certificate", file)
		}
		opts.TLSRootCAs = pool
		return nil
	})
	fs.Func("channel-binding", "bind the login to the TLS connection: auto, off or require (default auto)", func(text string) error {
		mode, err := chunkclient.ParseChannelBinding(text)
		opts.ChannelBinding = mode
		return err
	})
	setHelloOption := func(key string, value chunkclient.Value) error {
		if opts.SessionOptions == nil {
			opts.SessionOptions = map[string]chunkclient.Value{}
		}
		if _, found := opts.SessionOptions[key]; found {
			return fmt.Errorf("duplicate HELLO option %s", key)
		}
		opts.SessionOptions[key] = value
		return nil
	}
	fs.Func("default-tag-file", "read the HELLO default_tag from a binary file", func(file string) error {
		tag, err := readWriteTagFile(file)
		if err != nil {
			return fmt.Errorf("read default tag: %w", err)
		}
		return setHelloOption("default_tag", chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: tag})
	})
	fs.Func("hello-option", "HELLO key=value (repeatable; unknown values are bytes)", func(text string) error {
		key, value, found := strings.Cut(text, "=")
		key = strings.ToLower(key)
		if !found || key == "" {
			return errors.New("--hello-option needs key=value")
		}
		v := chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(value)}
		if key == "statement_timeout_ms" {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return fmt.Errorf("statement_timeout_ms: %w", err)
			}
			v = chunkclient.Value{Kind: chunkclient.KindBigNumber, Text: strconv.FormatUint(n, 10)}
		}
		if key == "block_value_lookup" {
			switch value {
			case "true", "false":
				v = chunkclient.Value{Kind: chunkclient.KindBool, Bool: value == "true"}
			default:
				return errors.New("block_value_lookup needs true or false")
			}
		}
		return setHelloOption(key, v)
	})
	fs.BoolVar(&opts.Statement.json, "json", false, "print replies as JSON")
	fs.BoolVar(&opts.Statement.blocks, "blocks", false, "print the values of every present block of a chunk")
	fs.Func("in", "send the file as parameter $1, or n=file as parameter $n; repeat for more", opts.Statement.addIn)
	fs.Func("in-null", "send NULL as parameter $n; repeat for more", opts.Statement.addInNull)
	fs.StringVar(&opts.Statement.out, "out", "", "write the reply's bytes to the file")
	fs.StringVar(&opts.Statement.newPasswordFile, "new-password-file", "", "the password of CREATE USER / ALTER USER ... PASSWORD")

	if err := fs.Parse(args); err != nil {
		return opts, nil, err
	}
	return opts, fs.Args(), nil
}

const shellHelp = `Type one CQL statement per line; exit or quit leaves the shell.
A line may start with --json, --blocks, --in <file>, --in <n>=<file>, --in-null <n>,
--out <file> or --new-password-file <file>.

Data
  GET BLOCK, SET BLOCK, DELETE BLOCK, GET CHUNK, SET CHUNK, GET AREA [WHERE],
  GET BLOCKS, AGGREGATE CHUNK|AREA|BLOCKS, SCAN CHUNKS, COMPACT TOMBSTONES,
  SHOW TABLE STATS
  SET BLOCK, DELETE BLOCK and SET CHUNK also take PUBLISH and TAG $n.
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

func printUsage(w io.Writer) {
	fmt.Fprint(w, `chunk-cli `+version+`

Usage:
  chunk-cli [options] <CQL statement>
  chunk-cli [options] shell
  chunk-cli [options] transaction <file>
  chunk-cli [options] watch [<table>] [watch options]
  chunk-cli [options] watch --catalog [--after <epoch:revision>] [--json] [--no-reconnect]
  chunk-cli [options] backup --stream <file>
  chunk-cli [options] migrate <file>
  chunk-cli [options] migrations
  chunk-cli [options] hello
  chunk-cli version | help

Options:
  --uri <chunk[s]://user:password@host[:port][,host[:port]...]/[table]>
  --endpoint <host[:port]>  append another endpoint to the URI (repeatable)
  --table <name>            routing table for a multi-address connection
  --user <name>             the user to log in as (preferred over the URI's)
  --password-file <file>    the login password, from the file's first line
                            (also CHUNKDB_PASSWORD; asked for on a terminal)
  --timeout <duration>      (default 5s)
  --no-retry                run a transaction file once
  --tls-insecure
  --tls-server-name <name>
  --tls-ca <file>           verify the server with these PEM CA certificates
  --channel-binding <auto|off|require>
                            bind the login to the TLS connection (default auto);
                            off for TLS that ends at a load balancer
  --hello-option <key=value> repeatable HELLO session option
  --default-tag-file <file>  send the file bytes as the HELLO default_tag
  --json                    print replies as JSON
  --blocks                  print the values of every present block of a chunk
  --in <file>               send parameter $1; SET CHUNK needs known column types
  --in <n>=<file>           send parameter $n; repeat for several, from $1 on
  --in-null <n>             send NULL as parameter $n
  --out <file>              save reply bytes (such as GET CHUNK or BACKUP STREAM)
  --new-password-file <file>
                            the password of CREATE USER <name> PASSWORD and
                            ALTER USER <name> [ADD] PASSWORD (asked for on a terminal)

Watch options:
  --catalog                 stream table, user and slot changes (WATCH CATALOG)
  --replication             stream replication events (takes --after, --json, --no-reconnect)
  --slot <name>             durable consumer slot
  --partition <p[,p...]>     hold selected partitions (requires --slot)
  --member <name>            join a slot group (requires --slot and --ack-timeout-ms)
  --ack-every <n>           acknowledge every n printed eligible events (default 1)
  --area <cx0,cy0,cx1,cy1>   inclusive chunk rectangle; three-axis tables take
                            cx0,cy0,cz0,cx1,cy1,cz1
                            (repeat for several areas)
  --area-input              read WATCH AREA statements from stdin
  --columns <a,b>           projected columns
  --channel <name>          only commits published on this channel (repeat for several)
  --no-before               omit before rows
  --chunks                  stream committed chunk forms
  --after <epoch:revision>  resume from a retained position
  --takeover                replace the slot's consumer (requires --slot)
  --ack-timeout-ms <ms>      mutation ACK deadline (requires --slot)
  --json                    one JSON object per event
  --no-reconnect            stop a watch after losing its connection

Examples:
  chunk-cli "CREATE TABLE world (id u16, name text(32) NULL) CHUNK 16 x 16"
  chunk-cli "SET BLOCK 10 4 IN world id = 7, name = 'door'"
  chunk-cli "GET BLOCK 10 4 FROM world"
  chunk-cli --blocks "GET CHUNK 0 0 FROM world"
  chunk-cli --out chunk.bin "GET CHUNK 0 0 FROM world"
  chunk-cli --in chunk.bin 'SET CHUNK 1 0 IN world $1'
  chunk-cli --uri chunks://admin@db.example:4242/ shell
  chunk-cli --new-password-file bot.password "CREATE USER bot PASSWORD"
  chunk-cli "GRANT READ ON world TO bot"
`)
}
