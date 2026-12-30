package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/watch"
)

var version = func() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return moduleVersion(info.Main.Version)
	}
	return moduleVersion("")
}()

func moduleVersion(tag string) string {
	if strings.HasPrefix(tag, "v2.") {
		return strings.TrimPrefix(tag, "v")
	}
	return "2.0.0-dev"
}

// Run runs the CLI and returns the exit status.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var opts globalOptions
	fail := func(err error) int {
		return output.PrintError(stderr, err, opts.Statement.JSON)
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

	if opts.Statement.ID != "" || opts.Statement.RetryID > 0 {
		switch command := strings.ToLower(rest[0]); command {
		case "shell":
			if opts.Statement.ID != "" {
				return fail(errors.New("in the shell, put --id <id> before the statement; an ID belongs to one request"))
			}
		case "group":
			if opts.Statement.ID != "" {
				return fail(errors.New("group takes no --id"))
			}
		case "watch", "migrate", "migrations", "hello", "backup":
			return fail(fmt.Errorf("%s takes no --id or --retry-id", command))
		}
	}

	if err := checkPositionOptions(opts, rest[0]); err != nil {
		return fail(err)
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
			if opts.Statement.HasIn() || opts.Statement.Out != "" || opts.Statement.Blocks || opts.Statement.NewPasswordFile != "" {
				return fail(errors.New("hello takes connection options and --json"))
			}
			opts.HelloReply = new(chunkclient.Value)
		}
	}

	if strings.EqualFold(rest[0], "watch") {
		watchOpts, err := watch.Parse(rest[1:], opts.URI, opts.Table, opts.Statement.JSON)
		if err != nil {
			return fail(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if opts.Statement.Blocks || opts.Statement.HasIn() || opts.Statement.Out != "" || opts.Statement.NewPasswordFile != "" {
			return output.PrintError(stderr, errors.New("watch supports --json; statement file and --blocks options do not apply"), watchOpts.JSON())
		}
		if err := watch.Run(ctx, opts.Options, watchOpts, output.Console{In: stdin, Out: stderr}, stdout); err != nil {
			return output.PrintError(stderr, err, watchOpts.JSON())
		}
		return 0
	}
	if strings.EqualFold(rest[0], "transaction") {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := statement.RunTransactionFile(ctx, opts.Options, opts.Statement, opts.NoRetry, rest[1:], output.Console{In: stdin, Out: stderr}, stdout); err != nil {
			return fail(err)
		}
		return 0
	}

	migrationFileCommand := rest[0] == "migrate" && (len(rest) == 1 || !strings.HasPrefix(strings.TrimSpace(rest[1]), "'"))
	var migrations []statement.MigrationStep
	if migrationFileCommand || strings.EqualFold(rest[0], "migrations") {
		if err := statement.CheckMigrationOptions(opts.Statement); err != nil {
			return fail(err)
		}
		if migrationFileCommand {
			if len(rest) != 2 {
				return fail(errors.New("usage: chunk-cli [options] migrate <file>"))
			}
			migrations, err = statement.ReadMigrationFile(rest[1])
			if err != nil {
				return fail(err)
			}
		} else if len(rest) != 1 {
			return fail(errors.New("usage: chunk-cli [options] migrations"))
		}
	}

	query, err := opts.Statement.After.Cut(strings.Join(rest, " "))
	if err != nil {
		return fail(err)
	}
	inspect := opts.Managed && strings.EqualFold(strings.Join(strings.Fields(query), " "), "SHOW REPLICATION GROUP")
	if inspect || strings.EqualFold(rest[0], "group") {
		var args []string
		if !inspect {
			args = rest[1:]
		}
		command, err := parseGroupCommand(args, opts.Statement.JSON)
		opts.Statement.JSON = command.json
		if err != nil {
			return fail(err)
		}
		if opts.Statement.HasIn() || opts.Statement.Out != "" || opts.Statement.Blocks || opts.Statement.NewPasswordFile != "" ||
			opts.Statement.After.Asked() || opts.Statement.Position {
			return fail(errors.New("group takes connection options, --json and --retry-id"))
		}
		if command.action == "" && opts.Statement.RetryID > 0 {
			return fail(errors.New("--retry-id applies to a group command that changes the group"))
		}
		if err := runGroup(opts, command, output.Console{In: stdin, Out: stderr}, stdout); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(rest) > 1 && strings.EqualFold(rest[0], "backup") && rest[1] == "--stream" {
		if len(rest) != 3 || rest[2] == "" || opts.Statement.Out != "" {
			return fail(errors.New("usage: chunk-cli [options] backup --stream <file>"))
		}
		opts.Statement.Out = rest[2]
		query = "BACKUP STREAM"
	}
	if control := statement.ControlOf(query); !shell && control != statement.NoControl {
		return fail(fmt.Errorf("%s runs in the shell (chunk-cli shell): a transaction lives on one connection, and a one-shot statement closes its connection", control))
	}

	term := output.Console{In: stdin, Out: stderr}
	target, err := connect.NewTarget(opts.Options, query)
	if err != nil {
		return fail(err)
	}
	login, err := connect.Login(opts.Options, target.FirstEndpoint(), term)
	if err != nil {
		return fail(err)
	}
	search := opts.Statement.RetryID
	if shell {
		search = 0 // The flag then belongs to the statements of the shell.
	}
	client, endpoint, err := target.OpenCommand(login, search)
	if err != nil {
		return fail(err)
	}
	session := &connect.Session{Client: client, Target: target, Login: login, Location: endpoint, ReadOwnWrites: opts.ReadOwnWrites}
	defer func() {
		_ = session.Close()
	}()
	if shell {
		return statement.RunShell(session, term, stdout, opts.Statement)
	}

	if opts.HelloReply != nil {
		err = connect.PrintHelloReply(stdout, *opts.HelloReply, opts.Statement.JSON)
	} else if migrations != nil {
		err = statement.RunMigrations(session, migrations, stdout, opts.Statement.JSON)
	} else if strings.EqualFold(rest[0], "migrations") {
		err = statement.ListMigrations(session, stdout, opts.Statement)
	} else {
		err = statement.ExecuteSession(session, nil, query, opts.Statement, stdout, term)
	}
	if err != nil {
		exit := fail(err)
		if target.NeedsRediscovery(session.Client, err) {
			_ = session.Close()
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			target.Rediscover(ctx, login)
		}
		return exit
	}
	return 0
}

// checkPositionOptions refuses the position options with a command that has no
// use for them.
func checkPositionOptions(opts globalOptions, command string) error {
	command = strings.ToLower(command)
	after := opts.Statement.After
	if opts.ReadOwnWrites && command != "shell" {
		return errors.New("--read-own-writes applies to the shell; give one command --after-position or --after-latest")
	}
	if after.Within != nil && !after.Asked() && !opts.ReadOwnWrites {
		return errors.New("--within needs --after-position, --after-latest or --read-own-writes")
	}
	switch command {
	case "shell":
		if after.Asked() {
			return errors.New("in the shell, put --after-position or --after-latest before the statement, or start it with --read-own-writes")
		}
	case "watch", "migrate", "migrations", "hello", "group", "backup", "version", "help":
		if after.Asked() || opts.Statement.Position {
			return fmt.Errorf("%s takes no --after-position, --after-latest or --position", command)
		}
	}
	return nil
}
