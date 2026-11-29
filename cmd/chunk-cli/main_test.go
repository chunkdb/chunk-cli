package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

func TestParseGlobalFlagsDefaults(t *testing.T) {
	opts, args, err := parseGlobalFlags([]string{"PING"}, io.Discard)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opts.URI != "chunk://127.0.0.1:4242/" || opts.Timeout != 5*time.Second || !reflect.DeepEqual(opts.Statement, statementOptions{}) {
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
	if !reflect.DeepEqual(opts.Statement, statementOptions{json: true, blocks: true, in: "a.bin", out: "b.bin", newPasswordFile: "new.txt"}) {
		t.Fatalf("unexpected statement options: %+v", opts.Statement)
	}
	if strings.Join(args, " ") != "GET BLOCK -1 2 FROM world" {
		t.Fatalf("unexpected remaining args: %#v", args)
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

func TestRunLocalCommands(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		code       int
		out, error string
	}{
		{[]string{"version"}, 0, version + "\n", ""},
		{[]string{"help"}, 0, "Usage:", ""},
		{[]string{"--help"}, 0, "Usage:", ""},
		{nil, 1, "", "Usage:"},
		{[]string{"--uri", "http://x/", "PING"}, 1, "", "error: unsupported scheme"},
		// A URI that does not parse is shown without its password.
		{[]string{"--uri", "chunk://bot:s3cret%zz@h:1/", "PING"}, 1, "", "error: invalid uri chunk://bot:xxxxx@h:1/;"},
		{[]string{"--json", "--uri", "chunk://bot:s3cret%zz@h:1/", "PING"}, 1, "", "invalid uri chunk://bot:xxxxx@h:1/;"},
		// A one-shot statement cannot hold a transaction; nothing connects.
		{[]string{"--uri", "http://x/", "BEGIN"}, 1, "", "error: BEGIN runs in the shell (chunk-cli shell)"},
		{[]string{"--uri", "http://x/", "commit"}, 1, "", "error: COMMIT runs in the shell"},
		{[]string{"--uri", "http://x/", "ROLLBACK"}, 1, "", "error: ROLLBACK runs in the shell"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(tc.args, strings.NewReader(""), &stdout, &stderr)
		if code != tc.code || !strings.Contains(stdout.String(), tc.out) || !strings.Contains(stderr.String(), tc.error) ||
			strings.Contains(stdout.String()+stderr.String(), "s3cret") {
			t.Errorf("%v: got %d, %q, %q", tc.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]statementInfo{
		"GET BLOCK 10 4 FROM world":                        {kind: statementGetBlock, table: "world", cx: 10, cy: 4, dims: 2},
		"get block -1 4 from world columns id, name":       {kind: statementGetBlock, table: "world", columns: []string{"id", "name"}, cx: -1, cy: 4, dims: 2},
		"GET CHUNK -2 3 FROM world COLUMNS a":              {kind: statementGetChunk, table: "world", columns: []string{"a"}, cx: -2, cy: 3, dims: 2},
		"GET AREA 0 0 TO 1 1 FROM w":                       {kind: statementGetArea, table: "w"},
		"GET AREA AROUND 0 0 RADIUS 2 FROM w COLUMNS a,b":  {kind: statementGetArea, table: "w", columns: []string{"a", "b"}},
		"DESCRIBE world":                                   {kind: statementDescribe, table: "world"},
		"SET BLOCK 0 0 IN world name = 'GET BLOCK FROM x'": {},
		"GET CHUNK x 0 FROM world":                         {},
		"GET BLOCK 0 0 FROM":                               {},
		"GET BLOCK 0 0 FROM w LIMIT":                       {},
		"SHOW TABLES":                                      {},
		"PING":                                             {},
		"":                                                 {},
		"DESCRIBE":                                         {},
		"GET BLOCK 0 0 FROM w COLUMNS":                     {},
		"GET SOMETHING 0 0 FROM w":                         {},
	}
	for statement, want := range cases {
		if got := classify(statement); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v, want %+v", statement, got, want)
		}
	}
}

func TestTxnStatements(t *testing.T) {
	for statement, want := range map[string]txnControl{
		"BEGIN":                             txnBegin,
		" begin ":                           txnBegin,
		"Commit":                            txnCommit,
		"ROLLBACK":                          txnRollback,
		"COMMIT x":                          txnCommit,
		"BEGINS":                            txnNone,
		"PING":                              txnNone,
		"":                                  txnNone,
		"SET BLOCK 0 0 IN w name = 'BEGIN'": txnNone,
	} {
		if got := txnControlOf(statement); got != want {
			t.Errorf("txnControlOf(%q) = %q, want %q", statement, got, want)
		}
	}
	for statement, want := range map[string]bool{
		"SET BLOCK 0 0 IN w a = 1": true,
		"set chunk 0 0 in w $1":    true,
		"DELETE BLOCK 0 0 FROM w":  true,
		"GET BLOCK 0 0 FROM w":     false,
		"CREATE TABLE w (a u8)":    false,
		"":                         false,
	} {
		if got := isWrite(statement); got != want {
			t.Errorf("isWrite(%q) = %v, want %v", statement, got, want)
		}
	}
}

func TestParseLineOptions(t *testing.T) {
	defaults := statementOptions{json: true}
	opts, statement, err := parseLineOptions("--blocks --out a.bin  GET CHUNK 0 0 FROM w  ", defaults)
	if err != nil || statement != "GET CHUNK 0 0 FROM w" || !reflect.DeepEqual(opts, statementOptions{json: true, blocks: true, out: "a.bin"}) {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("--in c.bin SET CHUNK 1 0 IN w $1", statementOptions{})
	if err != nil || statement != "SET CHUNK 1 0 IN w $1" || opts.in != "c.bin" {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("SET BLOCK 0 0 IN w name = '--json  x'", defaults)
	if err != nil || statement != "SET BLOCK 0 0 IN w name = '--json  x'" || !reflect.DeepEqual(opts, defaults) {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("--new-password-file pw.txt ALTER USER bot PASSWORD", statementOptions{})
	if err != nil || statement != "ALTER USER bot PASSWORD" || opts.newPasswordFile != "pw.txt" {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	for _, line := range []string{"--json", "--in", "--out ", "--new-password-file", "--bogus PING"} {
		if _, _, err := parseLineOptions(line, defaults); err == nil {
			t.Errorf("%q: expected an error", line)
		}
	}
}

func TestFormatValue(t *testing.T) {
	typ := func(text string) *chunkclient.ColumnType {
		parsed, err := chunkclient.ParseColumnType(text)
		if err != nil {
			t.Fatal(err)
		}
		return &parsed
	}
	bulk := func(s string) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(s)}
	}
	for _, tc := range []struct {
		value chunkclient.Value
		typ   *chunkclient.ColumnType
		want  string
	}{
		{chunkclient.Value{Kind: chunkclient.KindNull}, typ("u8"), "NULL"},
		{chunkclient.Value{Kind: chunkclient.KindBool, Bool: true}, typ("bool"), "true"},
		{chunkclient.Value{Kind: chunkclient.KindInteger, Text: "18446744073709551615"}, typ("u64"), "18446744073709551615"},
		{chunkclient.Value{Kind: chunkclient.KindDouble, Text: "-inf"}, typ("f64"), "-inf"},
		{bulk("it's"), typ("text(8)"), "'it''s'"},
		{bulk("a\nb"), typ("text(8)"), `"a\nb"`},
		{bulk("\x00\r\n"), typ("bytes(8)"), "x'000d0a'"},
		{bulk(""), typ("bytes(8)"), "x''"},
		{bulk("\x05"), typ("bits(5)"), "b'10100'"},
		{bulk("default"), nil, "default"},
		{bulk("\xff"), nil, "x'ff'"},
		{chunkclient.Value{Kind: chunkclient.KindSimple, Text: "OK"}, nil, "OK"},
	} {
		if got := formatValue(tc.value, tc.typ); got != tc.want {
			t.Errorf("formatValue(%+v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestPrintReply(t *testing.T) {
	scan := chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{
		{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte("chunks")}, Value: chunkclient.Value{Kind: chunkclient.KindArray, Items: []chunkclient.Value{
			{Kind: chunkclient.KindArray, Items: []chunkclient.Value{{Kind: chunkclient.KindInteger, Text: "0"}, {Kind: chunkclient.KindInteger, Text: "-1"}}},
		}}},
		{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte("more")}, Value: chunkclient.Value{Kind: chunkclient.KindBool}},
	}}
	var out bytes.Buffer
	if err := printReply(&out, scan, statementOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "chunks:\n  1) [0, -1]\nmore = false\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := printReply(&out, scan, statementOptions{json: true}); err != nil {
		t.Fatal(err)
	}
	if want := `{"chunks":[[0,-1]],"more":false}` + "\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := printReply(&out, chunkclient.Value{Kind: chunkclient.KindArray}, statementOptions{}); err != nil || out.String() != "(empty)\n" {
		t.Fatalf("got %q, %v", out.String(), err)
	}
}

func TestLoginErrorNextStep(t *testing.T) {
	failed := &chunkclient.ServerError{Code: "AUTH_FAILED", Message: "invalid user or password", Keys: map[string]string{"reason": "auth_failed"}}
	bound := &chunkclient.ServerError{Code: "AUTH_FAILED", Message: "the login is bound to another TLS connection", Keys: map[string]string{"reason": "channel_binding"}}
	lastBound := &chunkclient.ServerError{Code: "AUTH_FAILED", Message: "the login is bound to another TLS connection", Keys: map[string]string{"reason": "auth_failure_limit", "login_reason": "channel_binding"}}
	lastFailed := &chunkclient.ServerError{Code: "AUTH_FAILED", Message: "invalid user or password", Keys: map[string]string{"reason": "auth_failure_limit", "login_reason": "auth_failed"}}
	required := &chunkclient.ServerError{Code: "AUTH_REQUIRED", Message: "log in", Keys: map[string]string{"reason": "auth_required"}}
	for _, tc := range []struct {
		login chunkclient.Login
		err   error
		want  string
	}{
		{chunkclient.Login{User: "admin"}, failed, "connecting failed: " + failed.Error() + " (check the password from --password-file, the URI or CHUNKDB_PASSWORD)"},
		{chunkclient.Login{User: "admin"}, bound, "connecting failed: " + bound.Error()},
		{chunkclient.Login{User: "admin"}, lastBound, "connecting failed: " + lastBound.Error()},
		{chunkclient.Login{User: "admin"}, lastFailed, "connecting failed: " + lastFailed.Error() + " (check the password from --password-file, the URI or CHUNKDB_PASSWORD)"},
		{chunkclient.Login{}, required, "connecting failed: " + required.Error() + " (log in with --user or chunk://user:password@host/)"},
	} {
		if got := loginError(tc.login, tc.err); got.Error() != tc.want || !errors.Is(got, tc.err) {
			t.Fatalf("loginError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestShellSelfKillReply(t *testing.T) {
	const statement = "KILL CONNECTION 1"
	reply := watchWireMap("killed", "#t\r\n", "reason", watchWireBulk("self_kill"))
	uri, done := retryFixture(t, [][]retryExchange{{{statement, reply}}})
	var out, stderr bytes.Buffer
	code := run([]string{"--uri", uri, "shell"}, strings.NewReader(statement+"\nPING\n"), &out, &stderr)
	waitSlotServer(t, done)
	if code != 0 || stderr.Len() != 0 || out.String() != "chunk> killed = true\nreason = self_kill\n" {
		t.Fatal(code, out.String(), stderr.String())
	}
}
