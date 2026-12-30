package cli

import (
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

type globalOptions struct {
	connect.Options
	Statement     statement.Options
	NoRetry       bool
	ReadOwnWrites bool
}

func parseGlobalFlags(args []string, stderr io.Writer) (globalOptions, []string, error) {
	opts := globalOptions{}

	fs := flag.NewFlagSet("chunk-cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // run formats the error, including JSON stderr.
	fs.Usage = func() {}

	fs.StringVar(&opts.URI, "uri", "chunk://127.0.0.1:4242/", "connection URI: chunk://user:password@host:port/ or chunks://user:password@host:port/")
	// The flag package repeats a refused value, which can be a URI.
	var endpointErr error
	fs.Func("endpoint", "append a host[:port] to the URI (repeatable)", func(raw string) error {
		if len(opts.Endpoints) >= chunkuri.MaxEndpoints-1 {
			endpointErr = fmt.Errorf("a connection target takes at most %d endpoints", chunkuri.MaxEndpoints)
			return endpointErr
		}
		endpoint, err := chunkuri.ParseEndpoint(raw)
		if err != nil {
			endpointErr = fmt.Errorf("invalid --endpoint: %w", err)
			return endpointErr
		}
		opts.Endpoints = append(opts.Endpoints, endpoint)
		return nil
	})
	fs.StringVar(&opts.Table, "table", "", "routing table for a multi-address connection")
	fs.BoolVar(&opts.Managed, "managed", false, "use the URI and endpoints as managed replication group seeds")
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
		tag, err := write.ReadTagFile(file)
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
		if key == "block_value_lookup" || key == "positions" {
			switch value {
			case "true", "false":
				v = chunkclient.Value{Kind: chunkclient.KindBool, Bool: value == "true"}
			default:
				return fmt.Errorf("%s needs true or false", key)
			}
		}
		return setHelloOption(key, v)
	})
	fs.BoolVar(&opts.Statement.JSON, "json", false, "print replies as JSON")
	fs.BoolVar(&opts.Statement.Blocks, "blocks", false, "print the values of every present block of a chunk")
	fs.Func("in", "send the file as parameter $1, or n=file as parameter $n; repeat for more", opts.Statement.AddIn)
	fs.Func("in-null", "send NULL as parameter $n; repeat for more", opts.Statement.AddInNull)
	fs.Func("id", "request ID of a write, a transaction file or SHOW COMMIT", func(id string) error {
		opts.Statement.ID = id
		return write.CheckID([]byte(id))
	})
	fs.Func("retry-id", "repeat a request with an ID for this long after its outcome became unknown", func(text string) error {
		limit, err := time.ParseDuration(text)
		if err == nil && limit <= 0 {
			err = errors.New("the duration must be positive")
		}
		opts.Statement.RetryID = limit
		return err
	})
	fs.Func("after-position", "run the read once the server has reached this position", opts.Statement.After.SetPosition)
	fs.BoolVar(&opts.Statement.After.Latest, "after-latest", false, "run the read on the leader after every acknowledged write")
	fs.Func("within", "the longest wait for the position or the quorum (default 1s)", opts.Statement.After.SetWithin)
	fs.BoolVar(&opts.Statement.Position, "position", false, "print the position of the reply")
	fs.BoolVar(&opts.ReadOwnWrites, "read-own-writes", false, "make each read of the shell see its earlier writes")
	fs.StringVar(&opts.Statement.Out, "out", "", "write the reply's bytes to the file")
	fs.StringVar(&opts.Statement.NewPasswordFile, "new-password-file", "", "the password of CREATE USER / ALTER USER ... PASSWORD")

	if err := fs.Parse(args); err != nil {
		if endpointErr != nil {
			err = endpointErr
		} else if unknownFlagHoldsURI(err.Error()) {
			err = errors.New("unknown option with a connection URI; use --uri <URI>")
		}
		return opts, nil, err
	}
	if err := opts.Statement.CheckAfter(); err != nil {
		return opts, nil, err
	}
	if opts.Statement.Position || opts.ReadOwnWrites {
		if value, found := opts.SessionOptions["positions"]; found && !value.Bool {
			return opts, nil, errors.New("--position and --read-own-writes need the HELLO option positions")
		} else if !found {
			_ = setHelloOption("positions", chunkclient.Value{Kind: chunkclient.KindBool, Bool: true})
		}
	}
	return opts, fs.Args(), nil
}

// unknownFlagHoldsURI finds a URI joined to an option name, which the flag
// package would repeat.
func unknownFlagHoldsURI(text string) bool {
	return (strings.HasPrefix(text, "flag provided but not defined: ") || strings.HasPrefix(text, "bad flag syntax: ")) &&
		(strings.Contains(text, "://") || strings.Contains(text, "-uri"))
}
