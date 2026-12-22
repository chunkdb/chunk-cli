package integration

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestManagedLeaderHintTLS(t *testing.T) {
	certPath, keyPath := writeTLSFixture(t)
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(hello testwire.Exchange, leader bool) (string, <-chan error) {
		t.Helper()
		listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		done := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			reader := bufio.NewReader(conn)
			if err = testwire.ExpectLine(reader, hello.Command); err == nil {
				_, err = io.WriteString(conn, hello.Reply)
			}
			if leader && err == nil {
				if err = testwire.ExpectLine(reader, testwire.FirstWrite); err == nil {
					_, err = io.WriteString(conn, ":9\r\n")
				}
			}
			done <- err
		}()
		return "chunks://" + listener.Addr().String() + "/", done
	}
	leader, ld := serve(testwire.GroupHello("b", "leader", "b", 8), true)
	hello := testwire.GroupHello("a", "follower", "b", 8)
	hello.Reply = strings.Replace(hello.Reply, testwire.Bulk("chunks://b.example:4242/"), testwire.Bulk(leader), 1)
	seed, sd := serve(hello, false)
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--tls-ca", certPath, "--uri", seed, testwire.FirstWrite}, nil, &out, &stderr)
	if code != 0 || out.String() != "9\n" || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, ld)
	testwire.Wait(t, sd)
}

const otherConnection = "AUTH_FAILED reason=channel_binding the login is bound to another TLS connection"

// startRelay ends the TLS connections it accepts with a certificate of its
// own and passes their bytes on over TLS connections it opens to target: what
// stands between a client that accepts a wrong certificate and the server.
// It returns the relay's address.
func startRelay(t *testing.T, target string) string {
	t.Helper()
	certPath, keyPath := writeTLSFixture(t)
	certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("load the relay certificate: %v", err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			near, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer near.Close()
				far, err := tls.Dial("tcp", target, &tls.Config{InsecureSkipVerify: true})
				if err != nil {
					return
				}
				defer far.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(far, near); done <- struct{}{} }()
				go func() { _, _ = io.Copy(near, far); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return listener.Addr().String()
}

// A login over TLS is bound to its connection: it passes a server that takes
// only bound logins, and does not pass a relay that ends TLS itself.
func TestCLIChannelBinding(t *testing.T) {
	t.Setenv("CHUNKDB_PASSWORD", "")
	strict := startServerConfigured(t, true, true, 4, "--auth-channel-binding", "require")
	if out := strict.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("bound login: %q", out)
	}
	if out := strict.ok(t, "--channel-binding", "require", "PING"); out != "PONG\n" {
		t.Fatalf("--channel-binding require: %q", out)
	}
	strict.fails(t, "AUTH_REQUIRED reason=channel_binding", "--channel-binding", "off", "PING")
	strict.fails(t, "channel binding is auto, off or require", "--channel-binding", "on", "PING")

	// Capped at TLS 1.2 the login binds to the server certificate.
	uri, err := chunkuri.Parse(strict.uri)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []chunkclient.ChannelBinding{chunkclient.ChannelBindingAuto, chunkclient.ChannelBindingOff} {
		client, err := chunkclient.Dial(chunkclient.Config{
			URI: uri, Timeout: 5 * time.Second, TLSInsecure: true, TLSMaxVersion: tls.VersionTLS12, ChannelBinding: mode,
		})
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_, err = client.Hello(chunkclient.Login{User: adminUser, Password: adminPassword})
		_ = client.Close()
		if mode == chunkclient.ChannelBindingAuto && err != nil {
			t.Fatalf("TLS 1.2 bound login: %v", err)
		}
		if mode == chunkclient.ChannelBindingOff && (err == nil || !strings.Contains(err.Error(), "AUTH_REQUIRED reason=channel_binding")) {
			t.Fatalf("TLS 1.2 unbound login: %v", err)
		}
	}

	// Through a relay the bound login fails and the unbound one passes.
	s := startServer(t, true)
	relayed := *s
	relayed.address = startRelay(t, s.address)
	relayed.uri = relayed.uriFor(adminUser, adminPassword)
	relayed.fails(t, otherConnection, "PING")
	relayed.fails(t, otherConnection, "--channel-binding", "require", "PING")
	if out := relayed.ok(t, "--channel-binding", "off", "PING"); out != "PONG\n" {
		t.Fatalf("unbound login through the relay: %q", out)
	}
	if out := s.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("bound login without the relay: %q", out)
	}

	// A user that takes only bound logins.
	if out := s.ok(t, "--new-password-file", writePasswordFile(t, "bot"), "CREATE USER bot PASSWORD REQUIRE CHANNEL BINDING"); out != "OK\n" {
		t.Fatalf("CREATE USER: %q", out)
	}
	assertShownUser(t, s.ok(t, "--json", "SHOW USERS"), "bot", false, true, map[string]string{})
	bot := func(args ...string) (int, string, string) {
		t.Helper()
		return s.cliAt(t, s.uriFor("bot", "bot"), "", args...)
	}
	if code, out, errOut := bot("PING"); code != 0 || out != "PONG\n" {
		t.Fatalf("bot bound: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := bot("--channel-binding", "off", "PING"); code != 1 || !strings.Contains(errOut, "AUTH_FAILED reason=auth_failed") {
		t.Fatalf("bot unbound: %d %q", code, errOut)
	}
	s.ok(t, "ALTER USER bot NO REQUIRE CHANNEL BINDING")
	if code, out, errOut := bot("--channel-binding", "off", "PING"); code != 0 || out != "PONG\n" {
		t.Fatalf("bot unbound after NO REQUIRE: %d %q %q", code, out, errOut)
	}

	// Without TLS there is nothing to bind to.
	plain := startServer(t, false)
	if out := plain.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("plain auto: %q", out)
	}
	plain.fails(t, "channel binding is required, and this connection is not TLS", "--channel-binding", "require", "PING")

	// Without a user there is no login to bind.
	open := startServerWith(t, true, false)
	if out := open.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("--auth none over TLS: %q", out)
	}
	open.fails(t, "channel binding is required, and there is no user to log in as", "--channel-binding", "require", "PING")
}

func TestCLIConnection(t *testing.T) {
	t.Setenv("CHUNKDB_PASSWORD", "")
	s := startServer(t, false)
	expect := func(name, uri string, code int, out, errText string, args ...string) {
		t.Helper()
		gotCode, gotOut, gotErr := s.cliAt(t, uri, "", args...)
		if gotCode != code || gotOut != out || !strings.Contains(gotErr, errText) {
			t.Fatalf("%s: got exit %d, stdout %q, stderr %q", name, gotCode, gotOut, gotErr)
		}
	}
	expect("URI login", s.uri, 0, "PONG\n", "", "PING")
	expect("--user and --password-file", s.uriFor("", ""), 0, "PONG\n", "", "--user", adminUser, "--password-file", writePasswordFile(t, adminPassword), "PING")
	expect("--password-file over the URI", s.uriFor(adminUser, "wrong"), 0, "PONG\n", "", "--password-file", writePasswordFile(t, adminPassword), "PING")
	// The server owns the text after the code; the CLI adds the bracketed step.
	for _, login := range [][2]string{{adminUser, "wrong"}, {"nobody", adminPassword}} {
		expect("refused login", s.uriFor(login[0], login[1]), 1, "", "error: connecting failed: AUTH_FAILED reason=auth_failed ", "PING")
		expect("refused login", s.uriFor(login[0], login[1]), 1, "", " (check the password from --password-file, the URI or CHUNKDB_PASSWORD)\n", "PING")
	}
	expect("no user", s.uriFor("", ""), 1, "", "error: connecting failed: AUTH_REQUIRED reason=auth_required ", "PING")
	expect("no user", s.uriFor("", ""), 1, "", "(log in with --user or chunk://user:password@host/)", "PING")
	expect("no password", s.uriFor(adminUser, ""), 1, "", "error: no password for user admin", "PING")
	t.Setenv("CHUNKDB_PASSWORD", adminPassword)
	expect("CHUNKDB_PASSWORD", s.uriFor(adminUser, ""), 0, "PONG\n", "", "PING")
	t.Setenv("CHUNKDB_PASSWORD", "")

	secure := startServer(t, true)
	if out := secure.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("TLS PING: %q", out)
	}
	secure.ok(t, createWorld)
	secure.ok(t, "SET BLOCK 0 0 IN world id = 1, blob = x'0d0a00'")
	if out := secure.ok(t, "GET BLOCK 0 0 FROM world COLUMNS blob"); out != "blob = x'0d0a00'\n" {
		t.Fatalf("TLS GET BLOCK: %q", out)
	}
	if code, _, errOut := secure.cliAt(t, secure.uriFor(adminUser, "wrong"), "", "PING"); code != 1 || !strings.Contains(errOut, "AUTH_FAILED") {
		t.Fatalf("TLS wrong password: %d %q", code, errOut)
	}
	var stdout, stderr bytes.Buffer
	if code := cli.Run([]string{"--uri", secure.uri, "PING"}, strings.NewReader(""), &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "certificate") {
		t.Fatalf("TLS without --tls-insecure: %d %q", code, stderr.String())
	}
	// The TLS server closes a plain connection with EOF or a reset.
	stdout.Reset()
	stderr.Reset()
	plain := "chunk://" + strings.TrimPrefix(secure.uri, "chunks://")
	if code := cli.Run([]string{"--uri", plain, "PING"}, strings.NewReader(""), &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "; check chunk:// versus chunks:// and the server logs: ") {
		t.Fatalf("chunk:// against a TLS server: %d %q", code, stderr.String())
	}

	// A server without users logs in without a user.
	open := startServerWith(t, false, false)
	if out := open.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("--auth none PING: %q", out)
	}
	if code, _, errOut := open.cliAt(t, open.uriFor(adminUser, adminPassword), "", "PING"); code != 1 || !strings.Contains(errOut, "runs without users") {
		t.Fatalf("--auth none with a user: %d %q", code, errOut)
	}
}

func TestCLIUsers(t *testing.T) {
	t.Setenv("CHUNKDB_PASSWORD", "")
	s := startServer(t, false)
	s.ok(t, createWorld)
	s.ok(t, "SET BLOCK 0 0 IN world id = 3")

	botPassword := writePasswordFile(t, "bot: first@")
	if out := s.ok(t, "--new-password-file", botPassword, "CREATE USER bot PASSWORD"); out != "OK\n" {
		t.Fatalf("CREATE USER: %q", out)
	}
	if out := s.ok(t, "GRANT READ ON world TO bot"); out != "OK\n" {
		t.Fatalf("GRANT: %q", out)
	}
	assertShownUser(t, s.ok(t, "--json", "SHOW USERS"), "bot", false, false, map[string]string{"world": "READ"})

	bot := func(password string, args ...string) (int, string, string) {
		t.Helper()
		return s.cliAt(t, s.uriFor("bot", password), "", args...)
	}
	if code, out, errOut := bot("bot: first@", "GET BLOCK 0 0 FROM world COLUMNS id"); code != 0 || out != "id = 3\n" {
		t.Fatalf("bot reads: %d %q %q", code, out, errOut)
	}
	for _, tc := range []struct{ statement, right, table, guidance string }{
		{"SET BLOCK 0 0 IN world id = 4", "WRITE", "world", "WRITE on world"},
		{"GRANT WRITE ON world TO bot", "MANAGES USERS", "", "MANAGES USERS"},
		{"SHOW METRICS", "MONITOR or ADMIN", "*", "MONITOR or ADMIN on *"},
	} {
		code, out, stderr := bot("bot: first@", "--json", tc.statement)
		var diagnostic struct {
			Error struct {
				Code, Class, Reason, Message string
				Keys                         map[string]any
			}
		}
		if err := json.Unmarshal([]byte(stderr), &diagnostic); err != nil || code != 1 || out != "" {
			t.Fatalf("bot %s: %d %q %q (%v)", tc.statement, code, out, stderr, err)
		}
		details := diagnostic.Error
		table, haveTable := details.Keys["table"]
		if details.Code != "PERMISSION_DENIED" || details.Class != "fatal" || details.Reason != "permission_denied" ||
			details.Keys["reason"] != details.Reason || details.Keys["right"] != tc.right || !haveTable || table != tc.table ||
			details.Message != tc.guidance+"; ask an administrator to grant this right" {
			t.Fatalf("bot %s: %s", tc.statement, stderr)
		}
	}

	// A user changes their own password.
	if code, out, errOut := bot("bot: first@", "--new-password-file", writePasswordFile(t, "second"), "ALTER USER bot PASSWORD"); code != 0 || out != "OK\n" {
		t.Fatalf("own ALTER USER: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := bot("bot: first@", "PING"); code != 1 || !strings.Contains(errOut, "AUTH_FAILED") {
		t.Fatalf("old password: %d %q", code, errOut)
	}
	if code, out, _ := bot("second", "PING"); code != 0 || out != "PONG\n" {
		t.Fatalf("new password: %d %q", code, out)
	}

	// Without the right the table reads as missing.
	s.ok(t, "REVOKE READ ON world FROM bot")
	if code, _, errOut := bot("second", "GET BLOCK 0 0 FROM world"); code != 1 || !strings.Contains(errOut, "NO_TABLE") {
		t.Fatalf("after REVOKE: %d %q", code, errOut)
	}

	s.fails(t, "PASSWORD needs --new-password-file", "CREATE USER carol PASSWORD")
	s.fails(t, "--in cannot be used with PASSWORD", "--in", botPassword, "--new-password-file", botPassword, "CREATE USER carol PASSWORD")
	s.fails(t, "empty", "--new-password-file", writePasswordFile(t, ""), "CREATE USER carol PASSWORD")

	// In the shell, with a line option; a user who manages users.
	script := "--new-password-file " + writePasswordFile(t, "carol") + " CREATE USER carol PASSWORD MANAGES USERS\nDROP USER bot\nexit\n"
	if code, out, errOut := s.cli(t, script, "shell"); code != 0 || out != "chunk> OK\nchunk> OK\nchunk> " || errOut != "" {
		t.Fatalf("shell: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := s.cliAt(t, s.uriFor("carol", "carol"), "", "--json", "SHOW USERS"); code != 0 || strings.Contains(out, `"bot"`) {
		t.Fatalf("carol SHOW USERS: %d %q %q", code, out, errOut)
	} else {
		assertShownUser(t, out, "carol", true, false, map[string]string{})
	}
	if code, _, errOut := bot("second", "PING"); code != 1 || !strings.Contains(errOut, "AUTH_FAILED") {
		t.Fatalf("dropped user: %d %q", code, errOut)
	}
}

// assertShownUser checks the fields of one user in SHOW USERS --json output
// and ignores fields a newer server adds.
func assertShownUser(t *testing.T, out, name string, managesUsers, channelBinding bool, grants map[string]string) {
	t.Helper()
	var users []struct {
		Name                   string            `json:"name"`
		ManagesUsers           bool              `json:"manages_users"`
		RequiresChannelBinding bool              `json:"requires_channel_binding"`
		Grants                 map[string]string `json:"grants"`
	}
	if err := json.Unmarshal([]byte(out), &users); err != nil {
		t.Fatalf("SHOW USERS: %v: %q", err, out)
	}
	for _, user := range users {
		if user.Name != name {
			continue
		}
		if user.ManagesUsers != managesUsers || user.RequiresChannelBinding != channelBinding || len(user.Grants) != len(grants) {
			t.Fatalf("SHOW USERS %s: %+v", name, user)
		}
		for table, right := range grants {
			if user.Grants[table] != right {
				t.Fatalf("SHOW USERS %s grants: %+v", name, user.Grants)
			}
		}
		return
	}
	t.Fatalf("SHOW USERS has no %s: %q", name, out)
}

func TestCLIPasswordRotation(t *testing.T) {
	s := startServerWith(t, false, true)
	first := writePasswordFile(t, "first-pass")
	for range 2 {
		if out := s.ok(t, "--new-password-file", first, "CREATE USER IF NOT EXISTS bot PASSWORD"); out != "OK\n" {
			t.Fatalf("CREATE USER IF NOT EXISTS: %q", out)
		}
	}
	second := writePasswordFile(t, "second-pass")
	s.fails(t, "ADD PASSWORD reuses the salt", "--new-password-file", second, "ALTER USER bot ADD PASSWORD")
	if code, out, errOut := s.cliAt(t, s.uriFor("bot", "first-pass"), "", "--new-password-file", second, "ALTER USER bot ADD PASSWORD"); code != 0 || out != "OK\n" {
		t.Fatalf("ADD PASSWORD: %d %q %q", code, out, errOut)
	}
	for _, password := range []string{"first-pass", "second-pass"} {
		if code, out, errOut := s.cliAt(t, s.uriFor("bot", password), "", "PING"); code != 0 || out != "PONG\n" {
			t.Fatalf("login with %s: %d %q %q", password, code, out, errOut)
		}
	}
	if code, out, errOut := s.cliAt(t, s.uriFor("bot", "second-pass"), "", "ALTER USER bot DROP OLD VERIFIER"); code != 0 || out != "OK\n" {
		t.Fatalf("DROP OLD VERIFIER: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := s.cliAt(t, s.uriFor("bot", "first-pass"), "", "PING"); code == 0 || !strings.Contains(errOut, "AUTH_FAILED") {
		t.Fatalf("the old password still logs in: %d %q", code, errOut)
	}
}
