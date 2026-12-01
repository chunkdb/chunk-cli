package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	stmt "github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestBlockLookupHelloOption(t *testing.T) {
	opts, _, err := parseGlobalFlags([]string{"--hello-option", "block_value_lookup=true"}, io.Discard)
	if err != nil || !opts.SessionOptions["block_value_lookup"].Bool {
		t.Fatal(opts.SessionOptions, err)
	}
	if _, _, err := parseGlobalFlags([]string{"--hello-option", "block_value_lookup=1"}, io.Discard); err == nil {
		t.Fatal("accepted a non-boolean block_value_lookup")
	}
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{}}})
	var out, failure bytes.Buffer
	exit := Run([]string{"--uri", uri, "GET BLOCKS FROM world WHERE n = 1"}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "server does not support block_value_lookup") {
		t.Fatal(exit, out.String(), failure.String())
	}
	const helloLine = "HELLO 3 WITH block_value_lookup = true"
	const rectangle = "GET BLOCKS 0 0 0 TO 4095 0 0 FROM world WHERE n = 1"
	hello := strings.Replace(testwire.Hello(), "%8\r\n", "%10\r\n", 1) +
		testwire.Bulk("features") + "*1\r\n" + testwire.Bulk("block_value_lookup") +
		testwire.Bulk("options") + testwire.Map("block_value_lookup", "#t\r\n")
	uri, done = testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: helloLine, Reply: hello}, {Command: "DESCRIBE world", Reply: testwire.ModelDescribe()},
		{Command: rectangle, Reply: "-ERR INVALID_ARGUMENT reason=no_index columns=n WHERE needs a usable secondary index or ALLOW SCAN\r\n"}}})
	out.Reset()
	failure.Reset()
	exit = Run([]string{"--uri", uri, "--hello-option", "block_value_lookup=true", rectangle}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "reason=no_index") {
		t.Fatal(exit, out.String(), failure.String())
	}
	uri, done = testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: helloLine, Reply: testwire.Hello()}, {}}})
	out.Reset()
	failure.Reset()
	exit = Run([]string{"--uri", uri, "--hello-option", "block_value_lookup=true", rectangle}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "did not apply block_value_lookup=true") {
		t.Fatal(exit, out.String(), failure.String())
	}
}

func TestParseGlobalFlagsDefaults(t *testing.T) {
	opts, args, err := parseGlobalFlags([]string{"PING"}, io.Discard)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opts.URI != "chunk://127.0.0.1:4242/" || opts.Timeout != 5*time.Second || !reflect.DeepEqual(opts.Statement, stmt.Options{}) {
		t.Fatalf("unexpected defaults: %+v", opts)
	}
	if len(args) != 1 || args[0] != "PING" {
		t.Fatalf("unexpected remaining args: %#v", args)
	}
}

func TestParseGlobalFlagsCustomValues(t *testing.T) {
	opts, args, err := parseGlobalFlags([]string{
		"--uri", "chunks://bot@example.com:9999/",
		"--endpoint", "replica.example:4243",
		"--endpoint", "[::1]",
		"--table", "world",
		"--user", "admin",
		"--password-file", "pw.txt",
		"--new-password-file", "new.txt",
		"--timeout", "3s",
		"--tls-insecure",
		"--tls-server-name", "example.com",
		"--json", "--blocks", "--in", "a.bin", "--out", "b.bin",
		"GET", "BLOCK", "-1", "2", "FROM", "world",
	}, io.Discard)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opts.URI != "chunks://bot@example.com:9999/" || opts.User != "admin" || opts.PasswordFile != "pw.txt" || opts.Timeout != 3*time.Second ||
		!opts.TLSInsecure || opts.TLSServerName != "example.com" {
		t.Fatalf("unexpected options: %+v", opts)
	}
	wantEndpoints := []chunkuri.Endpoint{{Host: "replica.example", Port: 4243}, {Host: "::1", Port: chunkuri.DefaultPort}}
	if opts.Table != "world" || !reflect.DeepEqual(opts.Endpoints, wantEndpoints) {
		t.Fatalf("unexpected route: table %q, endpoints %+v", opts.Table, opts.Endpoints)
	}
	if !opts.Statement.JSON || !opts.Statement.Blocks || !opts.Statement.HasIn() ||
		opts.Statement.Out != "b.bin" || opts.Statement.NewPasswordFile != "new.txt" {
		t.Fatalf("unexpected statement options: %+v", opts.Statement)
	}
	if strings.Join(args, " ") != "GET BLOCK -1 2 FROM world" {
		t.Fatalf("unexpected remaining args: %#v", args)
	}
}

func TestGlobalInputFileSendsParameter(t *testing.T) {
	const input = "\x00\xff\x01"
	file := filepath.Join(t.TempDir(), "parameter.bin")
	if err := os.WriteFile(file, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.Script(t, []string{"ECHO $1", "$3", input}, []string{"", "", "+OK\r\n"})
	var out, failure bytes.Buffer
	code := Run([]string{"--uri", uri, "--in", file, "ECHO $1"}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 0 || out.String() != "OK\n" || failure.Len() != 0 {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestParseGlobalFlagsErrors(t *testing.T) {
	if _, _, err := parseGlobalFlags([]string{"--help"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	for _, name := range []string{"--table", "--endpoint"} {
		if _, _, err := parseGlobalFlags([]string{name}, io.Discard); err == nil || !strings.Contains(err.Error(), "flag needs an argument") {
			t.Errorf("%s without a value: got %v, want an argument error", name, err)
		}
	}
	if _, _, err := parseGlobalFlags([]string{"--endpoint", "replica.example:65536", "PING"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "invalid port") {
		t.Errorf("invalid --endpoint port: got %v", err)
	}
	// Users replace the token.
	if _, _, err := parseGlobalFlags([]string{"--token", "x", "PING"}, io.Discard); err == nil {
		t.Fatal("expected an error for --token")
	}
}

func TestFoundationJSONFlagError(t *testing.T) {
	var out, failure bytes.Buffer
	if code := Run([]string{"--json", "--hello-option", "statement_timeout_ms=-1", "PING"}, strings.NewReader(""), &out, &failure); code != 1 || !json.Valid(failure.Bytes()) || !strings.Contains(failure.String(), `"code":"CLIENT_ERROR"`) {
		t.Fatal(code, out.String(), failure.String())
	}
}
