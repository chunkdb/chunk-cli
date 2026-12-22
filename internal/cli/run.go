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

	query := strings.Join(rest, " ")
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
	client, endpoint, err := target.OpenCommand(login)
	if err != nil {
		return fail(err)
	}
	if shell {
		return statement.RunShell(client, term, stdout, opts.Statement, target, login)
	}
	defer func() {
		_ = client.Close()
	}()

	if opts.HelloReply != nil {
		err = connect.PrintHelloReply(stdout, *opts.HelloReply, opts.Statement.JSON)
	} else if migrations != nil {
		err = statement.RunMigrations(client, migrations, stdout, opts.Statement.JSON)
	} else if strings.EqualFold(rest[0], "migrations") {
		err = statement.ListMigrations(client, stdout, opts.Statement)
	} else {
		stop := connect.CancelOnInterrupt(client, func() (*chunkclient.Client, error) {
			// Connection IDs are process-local.
			return connect.Dial(context.Background(), opts.Options, endpoint.URI, login)
		}, stderr)
		err = statement.Execute(client, nil, query, opts.Statement, stdout, term)
		stop()
	}
	if err != nil {
		exit := fail(err)
		if target.Multi() && connect.NeedsRediscovery(client, err) {
			_ = client.Close()
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			target.Rediscover(ctx, login)
		}
		return exit
	}
	return 0
}
