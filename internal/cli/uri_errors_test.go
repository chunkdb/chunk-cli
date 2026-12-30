package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/watch"
)

var memoryAddress = regexp.MustCompile(`0x[0-9a-f]+`)

// An error of a URI must not show any part of the password, whatever is wrong
// with the URI: a log can keep the error. The steps below run before a dial.
func TestURIErrorsHidePassword(t *testing.T) {
	t.Setenv("CHUNKDB_PASSWORD", "")
	forms := []string{
		"chunk://admin:%s@127.0.0.1:4242/world", "chunks://admin:%s@a.example,b.example:1/world", "chunk://admin:%s@/world",
		"chunk://admin:%s@127.0.0.1:88888/world", "chunk://admin:%s@127.0.0.1/a/b", "chunk://admin:%s@127.0.0.1/Bad-Table",
		"admin:%s@127.0.0.1:4242", "http://admin:%s@127.0.0.1", "chunk:/admin:%s@127.0.0.1", "%s://admin@127.0.0.1", "chunk://:%s@127.0.0.1",
		"chunk://%s@127.0.0.1", "chunk://admin%%3A%s@127.0.0.1", "chunk://admin:%s", "chunk://admin:%s/world", "chunk://127.0.0.1/%s", "%s",
		// Several addresses add the routing table and the duplicate check.
		"chunk://a.example,b.example/%s", "chunk://%s,%[1]s/world",
	}
	flags := func(args ...string) error {
		_, _, err := parseGlobalFlags(args, io.Discard)
		return err
	}
	steps := map[string]func(raw string) error{
		"command": func(raw string) error {
			opts := connect.Options{URI: raw}
			target, err := connect.NewTarget(opts, "DESCRIBE other")
			if err != nil {
				return err
			}
			_, err = connect.Login(opts, target.FirstEndpoint(), output.Console{In: strings.NewReader("")})
			return err
		},
		"routing table": func(raw string) error { _, err := connect.NewTarget(connect.Options{URI: raw}, "PING"); return err },
		"watch":         func(raw string) error { _, err := watch.Parse(nil, raw, "", false); return err },
		"watch table":   func(raw string) error { _, err := watch.Parse([]string{raw}, "", "", false); return err },
		"watch argument": func(raw string) error {
			_, err := watch.Parse([]string{"world", "--json", raw}, "", "", false)
			return err
		},
		"watch catalog": func(raw string) error { _, err := watch.Parse([]string{"--catalog", raw}, "", "", false); return err },
		"--table": func(raw string) error {
			_, err := connect.NewTarget(connect.Options{URI: "chunk://a,b", Table: raw})
			return err
		},
		"--endpoint":   func(raw string) error { return flags("--endpoint", raw) },
		"joined --uri": func(raw string) error { return flags("--uri" + raw) },
		"bad --uri":    func(raw string) error { return flags("---uri=" + raw) },
	}
	refused := map[string]int{}
	for c := rune(1); c < 128; c++ {
		for _, password := range []string{"Se3" + string(c) + "cR8", "4711" + string(c) + "cR8", "se3" + string(c) + "cr8", "99999" + string(c) + "cR8"} {
			for _, form := range forms {
				raw := fmt.Sprintf(form, password)
				for name, step := range steps {
					err := step(raw)
					if err == nil {
						continue
					}
					refused[name]++
					var text, json bytes.Buffer
					output.PrintError(&text, err, false)
					output.PrintError(&json, err, true)
					shown := text.String() + json.String()
					for e := err; e != nil; e = errors.Unwrap(e) {
						shown += fmt.Sprintf("%v %+v %#v", e, e, e)
					}
					// An address in memory can have the same digits as the password.
					shown = memoryAddress.ReplaceAllString(shown, "")
					for _, part := range []string{"Se3", "cR8", "se3", "cr8", "4711", "99999"} {
						if strings.Contains(shown, part) {
							t.Fatalf("%s: the error of %q shows %q: %s", name, raw, part, shown)
						}
					}
				}
			}
		}
	}
	for name := range steps {
		if refused[name] < 1000 {
			t.Errorf("%s: only %d URIs were refused", name, refused[name])
		}
	}
}

func TestURIOptionErrorsGiveNextStep(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--endpoint", "h:65536", "PING"}, "error: invalid --endpoint: invalid port; use a port from 1 to 65535"},
		{[]string{"--endpoint", "bot:s3cret@h", "PING"}, "error: invalid --endpoint: expected host[:port] or [IPv6][:port]"},
		{[]string{"--urichunk://bot:s3cret@h/", "PING"}, "error: unknown option with a connection URI; use --uri <URI>"},
		{[]string{"--unknown", "PING"}, "error: flag provided but not defined: -unknown"},
		{[]string{"--uri", "chunk://a,b,A/world", "PING"}, "error: duplicate connection endpoint at position 3"},
	} {
		var out, failure bytes.Buffer
		if code := Run(tc.args, strings.NewReader(""), &out, &failure); code != 1 || !strings.HasPrefix(failure.String(), tc.want) {
			t.Errorf("%v: got %d, %q, want %q", tc.args, code, failure.String(), tc.want)
		}
	}
}
