package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestRunLocalCommands(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		code       int
		out, error string
	}{
		{[]string{"help"}, 0, "Usage:", ""},
		{[]string{"--help"}, 0, "Usage:", ""},
		{nil, 1, "", "Usage:"},
		{[]string{"--uri", "http://x/", "PING"}, 1, "", "error: unsupported scheme"},
		// An error of a URI repeats no part of it.
		{[]string{"--uri", "chunk://bot:s3cret%zz@h:1/", "PING"}, 1, "", "error: invalid uri; use chunk://user@host:4242/"},
		{[]string{"--json", "--uri", "chunk://bot:s3cret%zz@h:1/", "PING"}, 1, "", "invalid uri; use chunk://user@host:4242/"},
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

func TestVersionAndHelpMatchModule(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	_, major, ok := strings.Cut(strings.Fields(string(mod))[1], "/v")
	var out, help, failure bytes.Buffer
	if !ok || Run([]string{"version"}, nil, &out, &failure) != 0 || Run([]string{"help"}, nil, &help, &failure) != 0 ||
		!strings.HasPrefix(out.String(), major+".") || !strings.HasPrefix(help.String(), "chunk-cli "+out.String()) {
		t.Fatal(out.String(), help.String(), failure.String())
	}
	for tag, want := range map[string]string{"v2.3.4": "2.3.4", "v2.1.0-rc.1": "2.1.0-rc.1", "(devel)": "2.0.0-dev", "": "2.0.0-dev"} {
		if got := moduleVersion(tag); got != want {
			t.Errorf("build %q: got %q, want %q", tag, got, want)
		}
	}
}

func TestWatchURIPathTableErrors(t *testing.T) {
	var out, failure bytes.Buffer
	if code := Run([]string{"--uri", "chunk://127.0.0.1:1/World", "watch"}, strings.NewReader(""), &out, &failure); code != 1 ||
		!strings.Contains(failure.String(), "invalid table name: names are") {
		t.Fatalf("invalid path table: code %d, stderr %q", code, failure.String())
	}
	out.Reset()
	failure.Reset()
	if code := Run([]string{"--uri", "chunk://127.0.0.1:1/", "--json", "watch"}, strings.NewReader(""), &out, &failure); code != 1 ||
		!strings.Contains(failure.String(), "select it with the URI path") {
		t.Fatalf("empty path: code %d, stderr %q", code, failure.String())
	}
}
