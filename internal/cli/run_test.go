package cli

import (
	"bytes"
	"strings"
	"testing"
)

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
		code := Run(tc.args, strings.NewReader(""), &stdout, &stderr)
		if code != tc.code || !strings.Contains(stdout.String(), tc.out) || !strings.Contains(stderr.String(), tc.error) ||
			strings.Contains(stdout.String()+stderr.String(), "s3cret") {
			t.Errorf("%v: got %d, %q, %q", tc.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestWatchURIPathTableErrors(t *testing.T) {
	var out, failure bytes.Buffer
	if code := Run([]string{"--uri", "chunk://127.0.0.1:1/World", "watch"}, strings.NewReader(""), &out, &failure); code != 1 ||
		!strings.Contains(failure.String(), `invalid table "World"`) {
		t.Fatalf("invalid path table: code %d, stderr %q", code, failure.String())
	}
	out.Reset()
	failure.Reset()
	if code := Run([]string{"--uri", "chunk://127.0.0.1:1/", "--json", "watch"}, strings.NewReader(""), &out, &failure); code != 1 ||
		!strings.Contains(failure.String(), "select it with the URI path") {
		t.Fatalf("empty path: code %d, stderr %q", code, failure.String())
	}
}
