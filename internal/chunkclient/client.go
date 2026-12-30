package chunkclient

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

type Config struct {
	URI           chunkuri.Parsed
	Timeout       time.Duration
	TLSInsecure   bool
	TLSServerName string
	// TLSRootCAs verifies the server certificate instead of the system roots.
	TLSRootCAs *x509.CertPool
	// TLSMaxVersion caps the TLS version offered; zero offers the newest.
	TLSMaxVersion uint16
	// ChannelBinding binds logins to the TLS connection; the zero value is
	// ChannelBindingAuto.
	ChannelBinding ChannelBinding
	SessionOptions map[string]Value
	// HelloReply optionally receives the raw map after the greeting is accepted.
	HelloReply *Value
}

// ProtocolVersion is the chunkdb protocol this client speaks.
const ProtocolVersion = 3

// ServerInfo is the HELLO reply: the protocol, the server's limits and the
// login's server signature.
type ServerInfo struct {
	ConnectionID     uint64
	Features         []string
	Options          map[string]Value
	NotApplied       map[string]string
	IdleTimeoutMS    uint64
	Limits           map[string]uint64
	Replication      *ReplicationInfo
	Protocol         uint64
	ServerVersion    string
	MaxLineBytes     uint64
	MaxParameters    uint64
	MaxAreaChunks    uint64
	MaxResponseBytes uint64
	MaxScanLimit     uint64
	// ServerSignature is the SCRAM server-final message of a login
	// (v=<signature>), empty without a user.
	ServerSignature string
	// LoginUser is the user the connection logged in as, and LoginSalt and
	// LoginIterations the salt and iteration count of the verifier its
	// password matched; empty without a user.
	LoginUser       string
	LoginSalt       []byte
	LoginIterations int
}

// ReplicationInfo describes the server's local role and access mode.
type ReplicationInfo struct {
	Role     string
	ReadOnly bool
	Group    *ReplicationGroup
}

// Request is one statement and its parameter frames ($1 … $n). A nil
// parameter is sent as NULL.
type Request struct {
	// After is an AFTER clause to send before the statement, with a space at
	// its end, or empty.
	After       string
	Statement   string
	Parameters  [][]byte
	ReplyLimits *ReplyLimits
	// MinTimeout raises the timeout of the connection for a statement that the
	// server can work on for longer.
	MinTimeout time.Duration
}

// Reply is the outcome of one pipelined request: a value, or the server's
// error for that statement.
type Reply struct {
	Value Value
	Err   *ServerError
	// Deadline is the original exchange deadline, retained for typed decoding.
	Deadline time.Time
}

type Client struct {
	conn    net.Conn
	reader  *bufio.Reader
	writer  *bufio.Writer
	timeout time.Duration
	info    *ServerInfo

	helloReply *Value
	position   ReadPosition
	// broken is the transport or framing error that left the connection
	// unusable.
	broken error
	// inTransaction is whether a BEGIN succeeded and no COMMIT or ROLLBACK
	// has ended it since.
	inTransaction  bool
	sessionOptions map[string]Value
	channelBinding ChannelBinding
}

func Dial(cfg Config) (*Client, error) {
	return DialContext(context.Background(), cfg)
}

// DialContext opens a connection, including TLS, with cancellation.
func DialContext(ctx context.Context, cfg Config) (*Client, error) {
	options, optionErr := normalizeSessionOptions(cfg.SessionOptions)
	if optionErr != nil {
		return nil, optionErr
	}
	if cfg.ChannelBinding == "" {
		cfg.ChannelBinding = ChannelBindingAuto
	}
	if _, err := ParseChannelBinding(string(cfg.ChannelBinding)); err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}

	dialer := net.Dialer{Timeout: cfg.Timeout}
	address := cfg.URI.Address()

	var (
		conn net.Conn
		err  error
	)

	if cfg.URI.Secure {
		tlsCfg := &tls.Config{
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         cfg.TLSMaxVersion,
			InsecureSkipVerify: cfg.TLSInsecure,
			RootCAs:            cfg.TLSRootCAs,
		}
		if cfg.TLSServerName != "" {
			tlsCfg.ServerName = cfg.TLSServerName
		} else {
			tlsCfg.ServerName = cfg.URI.Host
		}

		conn, err = (&tls.Dialer{NetDialer: &dialer, Config: tlsCfg}).DialContext(ctx, "tcp", address)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", address)
	}

	if err != nil {
		return nil, connectionError("connect", address, cfg.URI.Secure, err)
	}

	return &Client{
		sessionOptions: options,
		channelBinding: cfg.ChannelBinding,
		conn:           conn,
		reader:         bufio.NewReader(conn),
		writer:         bufio.NewWriter(conn),
		timeout:        cfg.Timeout,
		helloReply:     cfg.HelloReply,
	}, nil
}

func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Broken returns the error that left the connection unusable, or nil.
func (c *Client) Broken() error {
	return c.broken
}

// RejectReply closes a connection after a terminal or invalid response.
func (c *Client) RejectReply(err error) {
	if err == nil {
		return
	}
	if c.broken == nil {
		c.broken = err
	}
	_ = c.Close()
}

// Info returns the HELLO reply, or nil before Hello.
func (c *Client) Info() *ServerInfo {
	return c.info
}

// Login is the user a connection logs in as; an empty User logs in without
// one (a server started with --auth none).
type Login struct {
	User     string
	Password string
}

// Hello sends HELLO 3, the first line of a connection, and returns the
// server's limits. With a user it logs in with SCRAM-SHA-256: `HELLO 3 USER
// <name> $1` with the client-first message, then `AUTH $1` with the proof;
// the password never crosses the network, and the server must prove that it
// holds the user's verifier. Over TLS the login is bound to the connection
// (Config.ChannelBinding).
func (c *Client) Hello(login Login) (*ServerInfo, error) {
	line := "HELLO " + strconv.Itoa(ProtocolVersion)
	if login.User == "" {
		if c.channelBinding == ChannelBindingRequire {
			return nil, errors.New("channel binding is required, and there is no user to log in as: only a login with a user can be bound")
		}
		reply, err := c.helloStep(c.helloRequest(line, nil), false)
		if err != nil {
			return nil, err
		}
		return c.acceptHello(reply, "")
	}

	bindingType, bindingData, err := loginBinding(c.conn, c.channelBinding)
	if err != nil {
		return nil, err
	}
	scram, err := startLogin(login.User, login.Password, bindingType, bindingData)
	if err != nil {
		return nil, err
	}
	reply, err := c.helloStep(c.helloRequest(line+" USER "+login.User+" $1", [][]byte{[]byte(scram.first)}), true)
	if err != nil {
		return nil, err
	}
	serverFirst, ok := strings.CutPrefix(reply.Text, "SCRAM ")
	if reply.Kind != KindSimple || !ok {
		return nil, fmt.Errorf("HELLO reply: expected +SCRAM <server-first message>, got a %s", reply.Kind)
	}
	clientFinal, signature, err := scram.finish(serverFirst)
	if err != nil {
		return nil, err
	}
	reply, err = c.helloStep(Request{Statement: "AUTH $1", Parameters: [][]byte{[]byte(clientFinal)}}, true)
	if err != nil {
		return nil, err
	}
	info, err := c.acceptHello(reply, signature)
	if err != nil {
		return nil, err
	}
	info.LoginUser, info.LoginSalt, info.LoginIterations = login.User, scram.salt, scram.iterations
	return info, nil
}

// helloStep sends one line of the login and returns its reply; a server
// error is returned as a *ServerError, explained when it comes from a server
// of another protocol.
func (c *Client) helloStep(request Request, withUser bool) (Value, error) {
	replies, err := c.roundTrip([]Request{request}, false)
	if err != nil {
		return Value{}, err
	}
	serverErr := replies[0].Err
	if serverErr == nil {
		return replies[0].Value, nil
	}
	switch {
	case serverErr.Code == "PROTOCOL" && serverErr.Keys["reason"] == "":
		return Value{}, fmt.Errorf("the server rejected HELLO without a protocol reason; this chunk-cli needs protocol %d: %w", ProtocolVersion, serverErr)
	// A 1.x server does not know HELLO; one that requires a token answers
	// AUTH_REQUIRED without a reason, which a protocol 3 server never
	// answers to a login.
	case serverErr.Code == "UNKNOWN_COMMAND" || (serverErr.Code == "AUTH_REQUIRED" && withUser && serverErr.Keys["reason"] == ""):
		return Value{}, fmt.Errorf("the server does not speak protocol %d (chunkdb 1.x); this chunk-cli needs a server with protocol %d", ProtocolVersion, ProtocolVersion)
	}
	return Value{}, serverErr
}

// acceptHello reads the HELLO map; after a login its server_signature must
// be the one computed from the password.
func (c *Client) acceptHello(reply Value, wantSignature string) (*ServerInfo, error) {
	info, err := parseServerInfo(reply)
	if err != nil {
		return nil, fmt.Errorf("HELLO reply: %w", err)
	}
	if wantSignature != "" && !hmac.Equal([]byte(info.ServerSignature), []byte(wantSignature)) {
		err := errors.New("the server could not prove it knows the password (wrong SCRAM server signature)")
		c.broken = err
		return nil, err
	}
	c.info = info
	if c.helloReply != nil {
		*c.helloReply = reply
	}
	return info, nil
}

func parseServerInfo(reply Value) (*ServerInfo, error) {
	if reply.Kind != KindMap {
		return nil, fmt.Errorf("expected a map, got %s", reply.Kind)
	}
	info := &ServerInfo{}
	version, ok := reply.Lookup("server_version")
	if !ok || version.Kind != KindBulk {
		return nil, errors.New("no server_version")
	}
	info.ServerVersion = string(version.Bulk)
	signature, ok := reply.Lookup("server_signature")
	switch {
	case !ok:
		return nil, errors.New("no server_signature")
	case signature.Kind == KindBulk:
		info.ServerSignature = string(signature.Bulk)
	case signature.Kind != KindNull:
		return nil, fmt.Errorf("server_signature: expected a bulk string or null, got %s", signature.Kind)
	}
	for _, field := range []struct {
		key string
		dst *uint64
	}{
		{"protocol", &info.Protocol},
		{"max_line_bytes", &info.MaxLineBytes},
		{"max_parameters", &info.MaxParameters},
		{"max_area_chunks", &info.MaxAreaChunks},
		{"max_response_bytes", &info.MaxResponseBytes},
		{"max_scan_limit", &info.MaxScanLimit},
	} {
		value, ok := reply.Lookup(field.key)
		if !ok {
			return nil, fmt.Errorf("no %s", field.key)
		}
		number, err := value.Uint64()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field.key, err)
		}
		*field.dst = number
	}
	if info.Protocol != ProtocolVersion {
		return nil, fmt.Errorf("server replied with protocol %d, expected %d", info.Protocol, ProtocolVersion)
	}
	if err := parseHelloExtensions(reply, info); err != nil {
		return nil, err
	}
	return info, nil
}

// Do sends one statement with its parameter frames and returns its reply;
// a server error is returned as a *ServerError.
func (c *Client) Do(statement string, parameters ...[]byte) (Value, error) {
	replies, err := c.Pipeline([]Request{{Statement: statement, Parameters: parameters}})
	if err != nil {
		return Value{}, err
	}
	if replies[0].Err != nil {
		return Value{}, replies[0].Err
	}
	return replies[0].Value, nil
}

// Pipeline sends every request before reading the replies, which come back
// in request order. Ordinary server errors fail only their own requests.
// A terminal reply closes the connection. If more replies were expected,
// Pipeline returns the terminal cause because the remaining commands did not run.
func (c *Client) Pipeline(requests []Request) ([]Reply, error) {
	for _, request := range requests {
		if err := c.checkRequest(request); err != nil {
			return nil, err
		}
	}
	return c.roundTrip(requests, c.mayApply(requests))
}

// mayApply reports whether a lost reply could leave the requests applied:
// a COMMIT, or a statement outside a transaction. The server rolls back a
// transaction's statements before COMMIT when the connection closes.
func (c *Client) mayApply(requests []Request) bool {
	inTransaction := c.inTransaction
	for _, request := range requests {
		switch statementWord(request.Statement) {
		case "COMMIT":
			return true
		case "BEGIN":
			inTransaction = true
		case "ROLLBACK":
			inTransaction = false
		default:
			if !inTransaction {
				return true
			}
		}
	}
	return false
}

// InTransaction reports whether this connection has an open transaction.
func (c *Client) InTransaction() bool { return c.inTransaction && c.broken == nil }

func (c *Client) trackTransaction(requests []Request, replies []Reply) {
	for i, reply := range replies {
		switch verb := statementWord(requests[i].Statement); verb {
		case "BEGIN":
			if reply.Err == nil {
				c.inTransaction = true
			}
		case "COMMIT", "ROLLBACK":
			switch err := reply.Err; {
			case err == nil, verb == "COMMIT" && (err.Code == "CONFLICT" || err.Code == "DISK_FULL" || err.Code == "OUTCOME_UNKNOWN" || err.commitEnded()):
				c.inTransaction = false
			case err.Code == "SYNTAX", err.Code == "RATE_LIMITED", err.AdmissionRefused():
				// The server refused the command before taking the transaction.
			case c.inTransaction:
				// Cancellation and other failures can occur on either side of
				// the point where COMMIT takes ownership of the transaction.
				c.RejectReply(err)
				return
			}
		}
	}
}

func statementWord(statement string) string {
	words := strings.Fields(statement)
	if len(words) == 0 {
		return ""
	}
	return strings.ToUpper(words[0])
}

// checkRequest refuses a request the server could not frame: a statement is
// one line, and the parameter frames must be exactly the `$` parameters the
// statement names, or the server would read the frames as statements.
func (c *Client) checkRequest(request Request) error {
	if request.ReplyLimits != nil && (request.ReplyLimits.MaxBytes == 0 || request.ReplyLimits.MaxAreaChunks == 0) {
		return errors.New("GET AREA: negotiated reply limits must be positive")
	}
	statement := request.Statement
	if strings.ContainsAny(request.After+statement, "\r\n") {
		return errors.New("a statement must be a single line (it contains CR or LF)")
	}
	if strings.TrimSpace(statement) == "" {
		return errors.New("empty statement")
	}
	if line := len(request.After) + len(statement) + 2; c.info != nil && uint64(line) > c.info.MaxLineBytes {
		return fmt.Errorf("the statement is %d bytes, the server takes lines of at most %d bytes", line, c.info.MaxLineBytes)
	}
	want := ParameterCount(statement)
	if want != len(request.Parameters) {
		return fmt.Errorf("the statement names %d parameter(s) ($1 … $n), %d value(s) given", want, len(request.Parameters))
	}
	if c.info != nil && uint64(want) > c.info.MaxParameters {
		return fmt.Errorf("the statement has %d parameters, the server takes at most %d", want, c.info.MaxParameters)
	}
	return nil
}

// ParameterCount counts the `$` outside quoted values, as the server does to
// decide whether parameter frames follow a line; CQL numbers parameters
// without gaps and uses each once.
func ParameterCount(statement string) int {
	var quote byte
	count := 0
	for i := 0; i < len(statement); i++ {
		if quote != 0 {
			if statement[i] == quote {
				if i+1 < len(statement) && statement[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		if statement[i] == '\'' || statement[i] == '"' {
			quote = statement[i]
			continue
		}
		if statement[i] == '$' && i+1 < len(statement) && statement[i+1] >= '0' && statement[i+1] <= '9' {
			count++
			for i+1 < len(statement) && statement[i+1] >= '0' && statement[i+1] <= '9' {
				i++
			}
		}
	}
	return count
}

// roundTrip sends the requests and reads their replies. When the connection
// is lost after writing began and `mayApply`, the error is an
// *OutcomeUnknownError.
func (c *Client) roundTrip(requests []Request, mayApply bool) ([]Reply, error) {
	if c.conn == nil {
		return nil, errors.New("connection is closed")
	}
	if c.broken != nil {
		return nil, fmt.Errorf("connection is unusable after an earlier error: %w", c.broken)
	}
	replies, written, err := c.exchange(requests)
	if err != nil {
		if c.broken != nil {
			return nil, err
		}
		err = connectionError("request", c.conn.RemoteAddr().String(), false, err)
		c.broken = err
		if written && mayApply && transportFailure(err) {
			return nil, &OutcomeUnknownError{Err: err}
		}
		return nil, err
	}
	c.trackTransaction(requests, replies)
	return replies, nil
}

// transportFailure reports a lost or timed-out connection, as opposed to a
// reply that does not parse.
func transportFailure(err error) bool {
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// exchange reports whether writing began: from then on the requests may
// have reached the server, partly or fully.
func (c *Client) exchange(requests []Request) ([]Reply, bool, error) {
	timeout := c.timeout
	for _, request := range requests {
		timeout = max(timeout, request.MinTimeout)
	}
	deadline := time.Now().Add(timeout)
	if err := c.conn.SetDeadline(deadline); err != nil {
		return nil, false, fmt.Errorf("set deadline: %w", err)
	}
	for _, request := range requests {
		if err := writeRequest(c.writer, request); err != nil {
			return nil, true, err
		}
	}
	if err := c.writer.Flush(); err != nil {
		return nil, true, fmt.Errorf("send statement: %w", err)
	}
	replies := make([]Reply, 0, len(requests))
	for len(replies) < len(requests) {
		position, value, err := readMessage(c.reader, requests[len(replies)].ReplyLimits)
		if position.Text != "" && (c.position.Text == "" || position.Index > c.position.Index) {
			c.position = position
		}
		if err == nil && value.Kind == KindPush {
			if !UnknownPush(value) {
				return nil, true, errors.New("unexpected known push outside WATCH")
			}
			continue
		}
		var serverErr *ServerError
		var terminal error
		switch {
		case errors.As(err, &serverErr):
			replies = append(replies, Reply{Err: serverErr})
			if serverErr.ClosesConnection() {
				terminal = serverErr
			}
		case err != nil:
			if requests[len(replies)].ReplyLimits != nil {
				_ = c.conn.Close()
			}
			return nil, true, err
		default:
			replies = append(replies, Reply{Value: value, Deadline: deadline})
			if value.Kind == KindMap {
				reason, _ := value.Lookup("reason")
				if reason.Kind == KindBulk && string(reason.Bulk) == "self_kill" {
					killed, _ := value.Lookup("killed")
					if killed.Kind == KindBool && killed.Bool && statementWord(requests[len(replies)-1].Statement) == "KILL" {
						terminal = ErrSelfKilled
					}
				}
			}
		}
		if terminal != nil {
			c.RejectReply(terminal)
			if len(replies) < len(requests) {
				return nil, true, terminal
			}
		}
	}
	return replies, true, nil
}

func writeRequest(w *bufio.Writer, request Request) error {
	if _, err := w.WriteString(request.After + request.Statement + "\r\n"); err != nil {
		return fmt.Errorf("send statement: %w", err)
	}
	for _, frame := range request.Parameters {
		if _, err := w.WriteString(frameHeader(frame)); err != nil {
			return fmt.Errorf("send parameter: %w", err)
		}
		if frame == nil {
			continue
		}
		if _, err := w.Write(frame); err != nil {
			return fmt.Errorf("send parameter: %w", err)
		}
		if _, err := w.WriteString("\r\n"); err != nil {
			return fmt.Errorf("send parameter: %w", err)
		}
	}
	return nil
}

// frameHeader is `$<length>\r\n`, or `$-1\r\n` for NULL (a nil frame).
func frameHeader(frame []byte) string {
	if frame == nil {
		return "$-1\r\n"
	}
	return "$" + strconv.Itoa(len(frame)) + "\r\n"
}

// connectionError keeps the transport cause available to errors.Is/As.
func connectionError(operation, address string, secure bool, err error) error {
	var netErr net.Error
	var tlsRecord tls.RecordHeaderError
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("%s %s: connection refused; start the server and check the host and port: %w", operation, address, err)
	case errors.As(err, &netErr) && netErr.Timeout():
		return fmt.Errorf("%s %s: timed out; check server availability or increase --timeout; a sent write may already have applied: %w", operation, address, err)
	case errors.As(err, &tlsRecord):
		return fmt.Errorf("%s %s: TLS handshake failed; use chunks:// for a TLS server or chunk:// for a plain server: %w", operation, address, err)
	case secure && !errors.Is(err, context.Canceled):
		return fmt.Errorf("%s %s: TLS connection failed; check the server certificate and chunks:// endpoint: %w", operation, address, err)
	case errors.Is(err, io.EOF):
		return fmt.Errorf("%s %s: connection closed before the reply; check chunk:// versus chunks:// and the server logs: %w", operation, address, err)
	case errors.Is(err, syscall.ECONNRESET):
		return fmt.Errorf("%s %s: connection reset by the server; check chunk:// versus chunks:// and the server logs: %w", operation, address, err)
	default:
		return fmt.Errorf("%s %s: %w", operation, address, err)
	}
}
