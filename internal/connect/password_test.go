package connect

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
)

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

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestReadPasswordFile(t *testing.T) {
	for content, want := range map[string]string{
		"pw\n":           "pw",
		"pw":             "pw",
		"p w:@/\r\nnext": "p w:@/",
	} {
		if got, err := readPasswordFile(writeFile(t, content)); err != nil || got != want {
			t.Errorf("%q: got %q, %v", content, got, err)
		}
	}
	for _, content := range []string{"", "\n", "\r\nx"} {
		if _, err := readPasswordFile(writeFile(t, content)); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("%q: got %v", content, err)
		}
	}
	if _, err := readPasswordFile(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestLoginFor(t *testing.T) {
	t.Setenv(passwordEnv, "")
	file := writeFile(t, "from-file\n")
	notTerminal := cliout.Console{In: strings.NewReader(""), Out: &bytes.Buffer{}}
	parse := func(raw string) chunkuri.Parsed {
		parsed, err := chunkuri.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	cases := []struct {
		opts Options
		uri  string
		env  string
		want chunkclient.Login
	}{
		{Options{}, "chunk://h/", "ignored", chunkclient.Login{}},
		{Options{}, "chunk://bot:p%40ss@h/", "", chunkclient.Login{User: "bot", Password: "p@ss"}},
		{Options{PasswordFile: file}, "chunk://bot:uri@h/", "env", chunkclient.Login{User: "bot", Password: "from-file"}},
		{Options{}, "chunk://bot:uri@h/", "env", chunkclient.Login{User: "bot", Password: "uri"}},
		{Options{User: "bot"}, "chunk://bot:uri@h/", "env", chunkclient.Login{User: "bot", Password: "uri"}},
		{Options{}, "chunk://bot@h/", "env", chunkclient.Login{User: "bot", Password: "env"}},
		{Options{User: "admin"}, "chunk://bot:uri@h/", "env", chunkclient.Login{User: "admin", Password: "env"}},
		{Options{User: "admin", PasswordFile: file}, "chunk://h/", "", chunkclient.Login{User: "admin", Password: "from-file"}},
	}
	for _, tc := range cases {
		t.Setenv(passwordEnv, tc.env)
		got, err := Login(tc.opts, parse(tc.uri), notTerminal)
		if err != nil || got != tc.want {
			t.Errorf("%+v %s %q: got %+v, %v", tc.opts, tc.uri, tc.env, got, err)
		}
	}

	t.Setenv(passwordEnv, "")
	for _, tc := range []struct {
		opts Options
		uri  string
		want string
	}{
		{Options{}, "chunk://bot@h/", "no password for the user: give --password-file"},
		{Options{User: "admin"}, "chunk://bot:uri@h/", "no password for the user"},
		{Options{User: "admin"}, "chunk://h/", "no password for the user"},
		{Options{PasswordFile: file}, "chunk://h/", "--password-file needs a user"},
		{Options{User: "bot", PasswordFile: filepath.Join(t.TempDir(), "missing")}, "chunk://h/", "read the password"},
		// HELLO carries the name unquoted.
		{Options{User: "a$b"}, "chunk://h/", `invalid user name: names are [a-z_][a-z0-9_]*`},
		{Options{User: "bot\"x"}, "chunk://h/", "invalid user name"},
		{Options{}, "chunk://o%27neil:pw@h/", "invalid user name"},
		{Options{}, "chunk://Bot:pw@h/", "invalid user name"},
		{Options{User: "1bot"}, "chunk://h/", "invalid user name"},
	} {
		if _, err := Login(tc.opts, parse(tc.uri), notTerminal); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v %s: got %v, want %q", tc.opts, tc.uri, err, tc.want)
		}
	}
}

func TestPasswordStatement(t *testing.T) {
	for statement, want := range map[string][2]string{
		"CREATE USER bot PASSWORD":                             {"CREATE USER bot VERIFIER $1", "bot"},
		"create  user bot password manages users":              {"create user bot VERIFIER $1 manages users", "bot"},
		"ALTER USER bot PASSWORD":                              {"ALTER USER bot VERIFIER $1", "bot"},
		"CREATE USER IF NOT EXISTS bot PASSWORD MANAGES USERS": {"CREATE USER IF NOT EXISTS bot VERIFIER $1 MANAGES USERS", "bot"},
		"create user if not exists if password":                {"create user if not exists if VERIFIER $1", "if"},
		"CREATE USER if PASSWORD":                              {"CREATE USER if VERIFIER $1", "if"},
	} {
		rewritten, user, add, ok := PasswordStatement(statement)
		if !ok || add || rewritten != want[0] || user != want[1] {
			t.Errorf("%q: got %q, %q, %v", statement, rewritten, user, ok)
		}
	}
	for _, statement := range []string{
		"CREATE USER bot VERIFIER $1", "ALTER USER bot MANAGES USERS", "CREATE TABLE password (a u8) CHUNK 2 x 2",
		"DROP USER bot", "CREATE USER bot", "GRANT READ ON * TO bot", "", "CREATE USER IF NOT EXISTS bot", "ALTER USER bot ADD VERIFIER $1",
	} {
		if _, _, _, ok := PasswordStatement(statement); ok {
			t.Errorf("%q was rewritten", statement)
		}
	}
	if _, err := NewPassword("", "bot", cliout.Console{In: strings.NewReader("pw\n"), Out: &bytes.Buffer{}}); err == nil ||
		!strings.Contains(err.Error(), "--new-password-file") {
		t.Fatalf("without a file or terminal: %v", err)
	}
	if got, err := NewPassword(writeFile(t, "new\n"), "bot", cliout.Console{}); err != nil || got != "new" {
		t.Fatalf("from a file: %q, %v", got, err)
	}
}

func TestAddPasswordStatement(t *testing.T) {
	rewritten, user, add, ok := PasswordStatement("alter user bot add password")
	if !ok || !add || user != "bot" || rewritten != "alter user bot add VERIFIER $1" {
		t.Fatalf("%q %q %v %v", rewritten, user, add, ok)
	}
}

func TestPasswordVerifier(t *testing.T) {
	info := &chunkclient.ServerInfo{
		LoginSalt:       []byte("fixed login salt"),
		LoginIterations: chunkclient.MinIterations + 1,
	}
	for _, tc := range []struct {
		name   string
		add    bool
		prefix string
	}{
		{
			name:   "ADD PASSWORD",
			add:    true,
			prefix: fmt.Sprintf("SCRAM-SHA-256$%d:%s$", info.LoginIterations, base64.StdEncoding.EncodeToString(info.LoginSalt)),
		},
		{
			name:   "PASSWORD",
			prefix: fmt.Sprintf("SCRAM-SHA-256$%d:", chunkclient.MinIterations),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier, err := PasswordVerifier("new password", tc.add, info)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(verifier, tc.prefix) {
				t.Errorf("verifier %q does not start with %q", verifier, tc.prefix)
			}
		})
	}
}
