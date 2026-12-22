package integration

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
)

// The administrator the test servers create; the password needs escaping in
// a URI.
const (
	adminUser     = "admin"
	adminPassword = "admin pw:/@%"
)

type testServer struct {
	// uri logs in as the administrator (or without a user with --auth none).
	uri             string
	scheme          string
	address         string
	tlsCert, tlsKey string
	dataDirectory   string
}

// uriFor returns the server's URI with the login of user (none when empty).
func (s *testServer) uriFor(user, password string) string {
	u := neturl.URL{Scheme: s.scheme, Host: s.address, Path: "/"}
	switch {
	case user != "" && password != "":
		u.User = neturl.UserPassword(user, password)
	case user != "":
		u.User = neturl.User(user)
	}
	return u.String()
}

// startServer starts a server with an administrator.
func startServer(t *testing.T, tls bool) *testServer {
	return startServerWith(t, tls, true)
}

// startServerWith starts a server with an administrator, or with --auth none
// when users is false.
func startServerWith(t *testing.T, tls, users bool) *testServer {
	return startServerConfigured(t, tls, users, 4)
}

func startServerConfigured(t *testing.T, tls, users bool, workers int, extraArgs ...string) *testServer {
	t.Helper()
	binary := os.Getenv("CHUNKDB_SERVER_BIN")
	if binary == "" {
		if os.Getenv("CHUNKDB_REQUIRE_SERVER") == "1" {
			t.Fatal("CHUNKDB_SERVER_BIN is required for integration tests")
		}
		t.Skip("set CHUNKDB_SERVER_BIN to a chunkdb server binary to run the integration tests")
	}

	s := &testServer{scheme: "chunk", address: "127.0.0.1:0"}
	if tls {
		s.scheme = "chunks"
	}
	dataDirectory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.dataDirectory = dataDirectory
	// The server reports its bound port in an INFO line.
	args := []string{"--listen-uri", s.uriFor("", ""), "--data-dir", dataDirectory, "--durability", "relaxed", "--workers", strconv.Itoa(workers), "--log-level", "info"}
	args = append(args, extraArgs...)
	if users {
		args = append(args, "--admin-user", adminUser, "--admin-password-file", writePasswordFile(t, adminPassword))
	} else {
		args = append(args, "--auth", "none")
	}
	if tls {
		cert, key := writeTLSFixture(t)
		s.tlsCert, s.tlsKey = cert, key
		args = append(args, "--tls-cert", cert, "--tls-key", key)
	}
	command := exec.Command(binary, args...)
	ready := make(chan int, 1)
	output := serverStartupLog{ready: ready}
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatalf("start %s: %v", binary, err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = command.Process.Kill()
			<-exited
		}
	})

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case port := <-ready:
		s.address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	case <-exited:
		t.Fatalf("server exited before it was ready: %v\n%s", waitErr, output.String())
	case <-timer.C:
		t.Fatalf("server did not report readiness: %s", output.String())
	}
	if users {
		s.uri = s.uriFor(adminUser, adminPassword)
	} else {
		s.uri = s.uriFor("", "")
	}
	if code, _, errOut := s.cli(t, "", "--timeout", "5s", "hello"); code != 0 {
		t.Fatalf("server did not answer HELLO: %s\n%s", errOut, output.String())
	}
	return s
}

// serverStartupLog captures startup diagnostics and reports the first complete
// readiness line. The channel holds one port so the output copier never waits.
type serverStartupLog struct {
	lockedBuffer
	ready   chan<- int
	scanned int
}

func (log *serverStartupLog) Write(p []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.ready == nil {
		return len(p), nil
	}
	n, err := log.buf.Write(p)
	for log.ready != nil {
		pending := log.buf.Bytes()[log.scanned:]
		end := bytes.IndexByte(pending, '\n')
		if end < 0 {
			break
		}
		log.scanned += end + 1
		if port := readinessPort(string(pending[:end])); port != 0 {
			log.ready <- port
			log.ready = nil
		}
	}
	return n, err
}

func readinessPort(line string) int {
	header, fields, found := strings.Cut(line, " ready to accept connections ")
	if !found {
		return 0
	}
	prefix := strings.Fields(header)
	if len(prefix) != 4 || prefix[1] != "INFO" || prefix[2] != "server" || !strings.HasPrefix(prefix[3], "pid=") {
		return 0
	}
	for _, field := range strings.Fields(fields) {
		if value, ok := strings.CutPrefix(field, "port="); ok {
			port, err := strconv.ParseUint(value, 10, 16)
			if err == nil {
				return int(port)
			}
			break
		}
	}
	return 0
}

func TestServerStartupWaitsForReadyLine(t *testing.T) {
	const prefix = "2026-12-02T00:00:00.000Z INFO server pid=42 "
	ready := make(chan int, 1)
	log := serverStartupLog{ready: ready}
	for _, part := range []string{
		prefix + "loading state port=40120\n",
		strings.Replace(prefix, "INFO server", "INFO store", 1) + "ready to accept connections port=40121\n",
		prefix + "ready to accept connections protocol=tcp host=127.0.0.1 port=0\n",
		prefix + "ready to accept ",
		"connections protocol=tls host=127.0.0.1 port=401",
		"22 tls=on workers=4",
	} {
		_, _ = log.Write([]byte(part))
		select {
		case port := <-ready:
			t.Fatalf("reported port %d before a complete readiness line", port)
		default:
		}
	}
	_, _ = log.Write([]byte("\n"))
	select {
	case port := <-ready:
		if port != 40122 {
			t.Fatalf("reported port %d, want 40122", port)
		}
	default:
		t.Fatal("missing readiness port")
	}
	_, _ = log.Write([]byte(prefix + "ready to accept connections port=40123\n"))
	select {
	case port := <-ready:
		t.Fatalf("reported a second port %d", port)
	default:
	}
}

func TestServerStartupLogConcurrentSnapshot(t *testing.T) {
	const diagnostic = "server loading state\n"
	const count = 64
	log := serverStartupLog{ready: make(chan int, 1)}
	start := make(chan struct{})
	written := make(chan struct{})
	go func() {
		<-start
		for range count {
			_, _ = log.Write([]byte(diagnostic))
		}
		close(written)
	}()
	close(start)
	for range count {
		snapshot := log.String()
		if len(snapshot)%len(diagnostic) != 0 || strings.Repeat(diagnostic, len(snapshot)/len(diagnostic)) != snapshot {
			t.Errorf("incomplete diagnostic snapshot %q", snapshot)
		}
	}
	<-written
	if got := log.String(); got != strings.Repeat(diagnostic, count) {
		t.Fatalf("startup diagnostics = %q", got)
	}
}

func writePasswordFile(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func writeTLSFixture(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "chunkdb-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

// cli runs chunk-cli with the server's URI and returns its exit status,
// stdout and stderr.
func (s *testServer) cli(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	return s.cliAt(t, s.uri, stdin, args...)
}

// cliAt runs chunk-cli with the URI.
func (s *testServer) cliAt(t *testing.T, uri, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Run(append([]string{"--uri", uri, "--tls-insecure"}, args...), strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// ok runs a statement that must succeed and returns its output.
func (s *testServer) ok(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := s.cli(t, "", args...)
	if code != 0 || errOut != "" {
		t.Fatalf("%v: exit %d, stderr %q", args, code, errOut)
	}
	return out
}

func (s *testServer) fails(t *testing.T, want string, args ...string) {
	t.Helper()
	s.failsCode(t, 1, want, args...)
}

func (s *testServer) failsCode(t *testing.T, expected int, want string, args ...string) {
	t.Helper()
	code, out, errOut := s.cli(t, "", args...)
	if code != expected || out != "" || !strings.Contains(errOut, want) {
		t.Fatalf("%v: got exit %d, stdout %q, stderr %q; want an error with %q", args, code, out, errOut, want)
	}
}
