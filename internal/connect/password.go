package connect

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

// passwordEnv names the environment variable with the login password.
const passwordEnv = "CHUNKDB_PASSWORD"

// Login selects --user or the URI user. It checks --password-file, the URI
// password for that same user, then CHUNKDB_PASSWORD. With no password it
// prompts on a supported terminal. With no user it skips authentication.
func Login(opts Options, URI chunkuri.Parsed, term output.Console) (chunkclient.Login, error) {
	user := URI.User
	if opts.User != "" {
		user = opts.User
	}
	if user == "" {
		if opts.PasswordFile != "" {
			return chunkclient.Login{}, errors.New("--password-file needs a user (--user or chunk://user@host/)")
		}
		return chunkclient.Login{}, nil
	}
	// HELLO carries the name unquoted, so a name outside the grammar would
	// change the statement. Errors do not show the name: in a mistyped URI it
	// can hold a part of the password.
	if !cql.ValidIdentifier(user) {
		return chunkclient.Login{}, errors.New("invalid user name: names are [a-z_][a-z0-9_]*")
	}
	login := chunkclient.Login{User: user}
	switch {
	case opts.PasswordFile != "":
		password, err := readPasswordFile(opts.PasswordFile)
		if err != nil {
			return chunkclient.Login{}, err
		}
		login.Password = password
	case URI.Password != "" && URI.User == user:
		login.Password = URI.Password
	case os.Getenv(passwordEnv) != "":
		login.Password = os.Getenv(passwordEnv)
	default:
		if _, ok := term.Terminal(); !ok {
			return chunkclient.Login{}, fmt.Errorf("no password for the user: give --password-file, %s or chunk://user:password@host/", passwordEnv)
		}
		prompt := "Password for the URI user: "
		if opts.User != "" {
			prompt = "Password for " + user + ": "
		}
		password, err := term.AskPassword(prompt)
		if err != nil {
			return chunkclient.Login{}, err
		}
		login.Password = password
	}
	return login, nil
}

// readPasswordFile returns the first line of the file, without its line end.
func readPasswordFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the password: %w", err)
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password from %s: %w", path, err)
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return "", fmt.Errorf("the password file %s is empty", path)
	}
	return line, nil
}

// PasswordStatement rewrites `CREATE USER [IF NOT EXISTS] <name> PASSWORD`
// with its trailing clauses, `ALTER USER <name> PASSWORD` and `ALTER USER
// <name> ADD PASSWORD` into the VERIFIER statements the server takes, with
// the verifier as $1; add reports ADD PASSWORD, whose verifier reuses the
// salt of the user's current one. ok is false for any other statement. IF
// is the keyword only when NOT follows, since a user may be named if.
func PasswordStatement(statement string) (rewritten, user string, add, ok bool) {
	words := strings.Fields(statement)
	word := func(i int) string {
		if i < len(words) {
			return strings.ToUpper(words[i])
		}
		return ""
	}
	if word(1) != "USER" {
		return "", "", false, false
	}
	name := 2
	switch word(0) {
	case "CREATE":
		if word(2) == "IF" && word(3) == "NOT" && word(4) == "EXISTS" {
			name = 5
		}
	case "ALTER":
		if word(3) == "ADD" && word(4) == "PASSWORD" {
			words[4] = "VERIFIER $1"
			return strings.Join(words, " "), words[2], true, true
		}
	default:
		return "", "", false, false
	}
	if word(name+1) != "PASSWORD" {
		return "", "", false, false
	}
	words[name+1] = "VERIFIER $1"
	return strings.Join(words, " "), words[name], false, true
}

// PasswordVerifier reuses the login's SCRAM parameters for ADD PASSWORD.
func PasswordVerifier(password string, add bool, info *chunkclient.ServerInfo) (string, error) {
	if add {
		return chunkclient.VerifierWithSalt(password, info.LoginSalt, info.LoginIterations)
	}
	return chunkclient.Verifier(password, chunkclient.MinIterations)
}

// NewPassword returns the password of a PASSWORD statement: the first line of
// --new-password-file, or asked for twice on the terminal.
func NewPassword(file, user string, term output.Console) (string, error) {
	if file != "" {
		return readPasswordFile(file)
	}
	if _, ok := term.Terminal(); !ok {
		return "", errors.New("PASSWORD needs --new-password-file <file>, or a terminal to ask for the password on")
	}
	password, err := term.AskPassword("New password for " + user + ": ")
	if err != nil {
		return "", err
	}
	again, err := term.AskPassword("Repeat the password: ")
	if err != nil {
		return "", err
	}
	if again != password {
		return "", errors.New("the passwords do not match")
	}
	return password, nil
}

// loginError adds the next step for a refused login.
func loginError(login chunkclient.Login, err error) error {
	var serverErr *chunkclient.ServerError
	switch {
	case login.User == "" && errors.Is(err, chunkclient.ErrAuthRequired):
		return fmt.Errorf("connecting failed: %w (log in with --user or chunk://user:password@host/)", err)
	case errors.Is(err, chunkclient.ErrAuthFailed) && errors.As(err, &serverErr) && serverErr.LoginReason() == chunkclient.ReasonNoGroupUsers:
		return fmt.Errorf("connecting failed: %w (this server has not checked the password)", err)
	case errors.Is(err, chunkclient.ErrAuthFailed) && errors.As(err, &serverErr) && serverErr.LoginReason() != "channel_binding":
		return fmt.Errorf("connecting failed: %w (check the password from --password-file, the URI or %s)", err, passwordEnv)
	}
	return fmt.Errorf("connecting failed: %w", err)
}
