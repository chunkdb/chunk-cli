package connect

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

type Options struct {
	URI            string
	Endpoints      []chunkuri.Endpoint
	Managed        bool
	Table          string
	User           string
	PasswordFile   string
	Timeout        time.Duration
	TLSInsecure    bool
	TLSServerName  string
	TLSRootCAs     *x509.CertPool
	ChannelBinding chunkclient.ChannelBinding
	SessionOptions map[string]chunkclient.Value
	HelloReply     *chunkclient.Value
}

type Target struct {
	opts      Options
	endpoints []chunkuri.Parsed
	table     string
	group     *groupRoute
}

func NewTarget(opts Options, statements ...string) (Target, error) {
	return newTarget(opts, "", false, statements...)
}

func NewWatchTarget(opts Options, table string, catalog bool) (Target, error) {
	return newTarget(opts, table, catalog)
}

func newTarget(opts Options, watchTable string, catalog bool, statements ...string) (Target, error) {
	for _, statement := range statements {
		if err := CheckAvailable(statement); err != nil {
			return Target{}, err
		}
	}
	uri, err := chunkuri.Parse(opts.URI)
	if err != nil {
		return Target{}, err
	}
	target := Target{opts: opts, endpoints: []chunkuri.Parsed{uri}}
	if !opts.Managed && len(uri.Alternates) == 0 && len(opts.Endpoints) == 0 {
		return target, nil
	}
	if catalog && !opts.Managed {
		return Target{}, errors.New("watch --catalog requires one endpoint because its position belongs to that server")
	}
	if 1+len(uri.Alternates)+len(opts.Endpoints) > chunkuri.MaxEndpoints {
		return Target{}, fmt.Errorf("a connection target takes at most %d endpoints", chunkuri.MaxEndpoints)
	}
	seen := map[string]bool{strings.ToLower(uri.Address()): true}
	for i, endpoint := range append(uri.Alternates, opts.Endpoints...) {
		candidate := uri
		candidate.Host, candidate.Port = endpoint.Host, endpoint.Port
		candidate.Alternates = nil
		key := strings.ToLower(candidate.Address())
		if seen[key] {
			return Target{}, fmt.Errorf("duplicate connection endpoint at position %d", i+2)
		}
		seen[key] = true
		target.endpoints = append(target.endpoints, candidate)
	}

	if opts.Managed {
		target.group = &groupRoute{}
		for _, statement := range statements {
			if err := target.CheckStatement(statement); err != nil {
				return Target{}, err
			}
		}
		return target, nil
	}

	target.table = watchTable
	if target.table == "" {
		target.table = opts.Table
	}
	if target.table == "" {
		target.table = uri.Table
	}
	for _, statement := range statements {
		table, local := routingPrefix(statement)
		if local != "" {
			return Target{}, directEndpointRequired(local)
		}
		if target.table == "" {
			target.table = table
		} else if table != "" && table != target.table {
			return Target{}, routingTableMismatch(table)
		}
	}
	if target.table == "" {
		return Target{}, errors.New("a multi-address connection needs a table; use --table or put the table in the URI path")
	}
	if !cql.ValidIdentifier(target.table) || target.table[0] == '_' || len(target.table) > 64 {
		return Target{}, errors.New("invalid routing table from --table or the URI path: names are [a-z][a-z0-9_]*, at most 64 characters")
	}
	return target, nil
}

func (t Target) FirstEndpoint() chunkuri.Parsed { return t.endpoints[0] }

func (t Target) Routed() bool { return t.group != nil || len(t.endpoints) > 1 }

func (t Target) CheckStatement(statement string) error {
	table, local := routingPrefix(statement)
	// Members of one verified group share epochs, versions and request IDs,
	// and any of them can report the group.
	if t.group != nil && (local == versionGuard || local == showGroup || local == showCommit) {
		return nil
	}
	if local != "" {
		return directEndpointRequired(local)
	}
	if t.group == nil && table != "" && table != t.table {
		return routingTableMismatch(table)
	}
	return nil
}

func directEndpointRequired(command string) error {
	return fmt.Errorf("%s requires a single endpoint", command)
}

// The route can come from the URI path, so the error does not name it.
func routingTableMismatch(table string) error {
	return fmt.Errorf("statement names table %s; this connection routes by another table, from --table, the URI path or an earlier statement", table)
}

// DiscoveryError reports a sweep that could not establish a unique
// writable primary. The next sweep starts from the first endpoint again.
type DiscoveryError struct {
	message string
	refusal error // A refused login, if no server accepted one.
}

func (e *DiscoveryError) Error() string { return e.message }

func (e *DiscoveryError) Unwrap() error { return e.refusal }

// PrimaryLocation names the server behind a connection. Identity is that of the
// group member, which a member ID alone does not give after a replacement.
type PrimaryLocation struct {
	URI      chunkuri.Parsed
	Epoch    string
	Identity string
	Term     uint64
	group    chunkclient.GroupIdentity
}

// DialMember opens a second socket to the member that serves location,
// for CANCEL. The member can lose leadership while a statement still waits.
func (t Target) DialMember(ctx context.Context, location PrimaryLocation, login chunkclient.Login) (*chunkclient.Client, error) {
	client, err := Dial(ctx, t.opts, location.URI, login)
	if err != nil || t.group == nil {
		return client, err
	}
	info := client.Info()
	if !info.Supports("quorum_failover") || info.Replication == nil || info.Replication.Group == nil ||
		info.Replication.Group.GroupIdentity != location.group || info.Replication.Group.Identity != location.Identity {
		_ = client.Close()
		return nil, errors.New("replication member changed during reconnect")
	}
	return client, nil
}

// DialRelated opens a second socket for a watch schema lookup, which must
// read from the leader that serves the stream.
func (t Target) DialRelated(ctx context.Context, location PrimaryLocation, login chunkclient.Login) (*chunkclient.Client, error) {
	client, err := t.DialMember(ctx, location, login)
	if err != nil || t.group == nil {
		return client, err
	}
	if group := client.Info().Replication.Group; !group.Serving() || group.Term != location.Term {
		_ = client.Close()
		return nil, &DiscoveryError{message: "replication leadership changed during reconnect"}
	}
	return client, nil
}

func (p PrimaryLocation) Same(other PrimaryLocation) bool {
	return p.URI.Host == other.URI.Host && p.URI.Port == other.URI.Port && p.Epoch == other.Epoch &&
		p.Identity == other.Identity && p.Term == other.Term
}

// Open tries each address in list order, retaining the authenticated
// connection that reported the writable table. Ambiguous or incomplete role
// observations require another sweep before sending any user statement.
func (t Target) Open(ctx context.Context, login chunkclient.Login) (*chunkclient.Client, PrimaryLocation, error) {
	if t.group != nil {
		return t.openGroup(ctx, login, nil)
	}
	if !t.Routed() {
		endpoint := t.endpoints[0]
		client, err := Dial(ctx, t.opts, endpoint, login)
		return client, PrimaryLocation{URI: endpoint}, err
	}
	var selected *chunkclient.Client
	defer func() {
		if selected != nil {
			_ = selected.Close()
		}
	}()
	var primary PrimaryLocation
	var refusals []string
	inconclusive := false
	for _, endpoint := range t.endpoints {
		client, epoch, refusal, err := t.probe(ctx, endpoint, login)
		if ctx.Err() != nil {
			if client != nil {
				_ = client.Close()
			}
			return nil, PrimaryLocation{}, ctx.Err()
		}
		if err != nil {
			switch {
			case discoveryAdmissionLimited(err):
				inconclusive = true
			case TransportFailure(err), errors.Is(err, context.DeadlineExceeded):
			default:
				return nil, PrimaryLocation{}, fmt.Errorf("discover primary at %s: %w", endpoint.Address(), err)
			}
			refusal = err.Error()
		}
		if client == nil {
			refusals = append(refusals, endpoint.Address()+": "+refusal)
			continue
		}
		if selected != nil {
			_ = client.Close()
			return nil, PrimaryLocation{}, &DiscoveryError{message: fmt.Sprintf("multiple writable primaries for the table: %s and %s", primary.URI.Address(), endpoint.Address())}
		}
		selected, primary = client, PrimaryLocation{URI: endpoint, Epoch: epoch}
	}
	if inconclusive {
		return nil, PrimaryLocation{}, &DiscoveryError{message: fmt.Sprintf("discovery inconclusive for the table (%s)", strings.Join(refusals, "; "))}
	}
	if selected == nil {
		return nil, PrimaryLocation{}, &DiscoveryError{message: fmt.Sprintf("no writable primary for the table (%s)", strings.Join(refusals, "; "))}
	}
	client := selected
	selected = nil
	return client, primary, nil
}

func (t Target) probeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := t.opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func (t Target) probe(ctx context.Context, endpoint chunkuri.Parsed, login chunkclient.Login) (*chunkclient.Client, string, string, error) {
	ctx, cancel := t.probeContext(ctx)
	defer cancel()
	client, err := Dial(ctx, t.opts, endpoint, login)
	if err != nil {
		return nil, "", "", err
	}
	var epoch, refusal string
	err = Call(ctx, client, func() error {
		var err error
		epoch, refusal, err = client.PrimaryEpoch(t.table)
		return err
	})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil || refusal != "" {
		_ = client.Close()
		if discoveryRecoveryRequired(err) {
			return nil, "", err.Error(), nil
		}
		return nil, "", refusal, err
	}
	return client, epoch, "", nil
}

func discoveryAdmissionLimited(err error) bool {
	var server *chunkclient.ServerError
	if !errors.As(err, &server) {
		return false
	}
	reason := server.Keys["reason"]
	return server.Code == "RATE_LIMITED" && (reason == "max_connections" || reason == "statements_per_sec") ||
		server.Code == "BUSY" && (reason == "handshake_limit" || reason == "reply_budget")
}

func discoveryRecoveryRequired(err error) bool {
	var server *chunkclient.ServerError
	if !errors.As(err, &server) || server.Code != "INTERNAL" {
		return false
	}
	// These recovery refusals share the generic reason=internal.
	switch server.Message {
	case "migration outcome is unknown; restart the server before retrying the same named step",
		"feature activation completion failed; restart the server to recover",
		"feed cleanup failed; run RECOVER TABLE or restart server before retrying":
		return true
	}
	return false
}

func (t Target) openWithRetry(ctx context.Context, login chunkclient.Login, attempt *int) (*chunkclient.Client, PrimaryLocation, error) {
	for {
		if *attempt > 0 {
			if err := RetryPause(ctx, *attempt-1); err != nil {
				return nil, PrimaryLocation{}, err
			}
		}
		client, endpoint, err := t.Open(ctx, login)
		var unavailable *DiscoveryError
		if *attempt >= MaxRetries || !errors.As(err, &unavailable) {
			return client, endpoint, err
		}
		*attempt++
	}
}

// rediscover checks the topology after a failed one-shot command. Preserve
// the original error and keep all user statements off the new connection.
func (t Target) Rediscover(ctx context.Context, login chunkclient.Login) {
	if current, _, err := t.Open(ctx, login); err == nil {
		_ = current.Close()
	}
}

// NeedsRediscovery also covers a COMMIT refused for leadership, which leaves
// the connection unusable. A failed discovery is not repeated.
func (t Target) NeedsRediscovery(client *chunkclient.Client, err error) bool {
	broken := client.Broken()
	return t.Routed() && (TransportFailure(broken) ||
		t.group == nil && HasServerReason(err, "INVALID_ARGUMENT", "follower") ||
		(broken == nil || IsLeaderRefusal(broken)) && t.NoteLeaderRefusal(err))
}

func HasServerReason(err error, code, reason string) bool {
	var server *chunkclient.ServerError
	return errors.As(err, &server) && server.Code == code && server.Keys["reason"] == reason
}

// OpenCommand opens the connection of a one-shot command or a shell. See
// OpenUnsent for search.
func (t Target) OpenCommand(login chunkclient.Login, search time.Duration) (*chunkclient.Client, PrimaryLocation, error) {
	if !t.Routed() {
		return t.Open(context.Background(), login)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return t.OpenUnsent(ctx, login, search)
}

// OpenUnsent opens the connection for a request that no server has got yet, so
// waiting for one cannot apply it twice. A managed group has no leader during
// an election: when the usual attempts find none, they go on for up to search.
func (t Target) OpenUnsent(ctx context.Context, login chunkclient.Login, search time.Duration) (*chunkclient.Client, PrimaryLocation, error) {
	deadline := time.Now().Add(search)
	attempt := 0
	client, location, err := t.openWithRetry(ctx, login, &attempt)
	if t.group == nil || search <= 0 {
		return client, location, err
	}
	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var unavailable *DiscoveryError
	for errors.As(err, &unavailable) && RetryPause(limited, attempt) == nil {
		next, found, failure := t.Open(limited, login)
		if failure != nil && limited.Err() != nil {
			break // The sweep was cut short. The one before says more.
		}
		client, location, err = next, found, failure
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return client, location, err
}

func Dial(ctx context.Context, opts Options, endpoint chunkuri.Parsed, login chunkclient.Login) (*chunkclient.Client, error) {
	client, err := chunkclient.DialContext(ctx, chunkclient.Config{
		URI: endpoint, Timeout: opts.Timeout, TLSInsecure: opts.TLSInsecure,
		TLSServerName: opts.TLSServerName, TLSRootCAs: opts.TLSRootCAs,
		ChannelBinding: opts.ChannelBinding, SessionOptions: opts.SessionOptions,
		HelloReply: opts.HelloReply,
	})
	if err != nil {
		return nil, err
	}
	hello := func() error { _, err := client.Hello(login); return err }
	err = Call(ctx, client, hello)
	if err != nil {
		_ = client.Close()
		return nil, loginError(login, err)
	}
	// The hello command displays the negotiated result without issuing statements.
	if opts.HelloReply == nil && opts.SessionOptions["block_value_lookup"].Bool {
		info := client.Info()
		if !info.Supports("block_value_lookup") || !info.Options["block_value_lookup"].Bool {
			_ = client.Close()
			return nil, errors.New("HELLO: server did not apply block_value_lookup=true")
		}
	}
	// In a managed group only the member that serves the session counts.
	if !opts.Managed {
		if err := checkPositions(opts, client.Info()); err != nil {
			_ = client.Close()
			return nil, err
		}
	}
	return client, nil
}

func PrintHelloReply(w io.Writer, reply chunkclient.Value, json bool) error {
	for _, field := range reply.Map {
		if output.FormatValue(field.Key, nil) != "options" {
			continue
		}
		for i, option := range field.Value.Map {
			if output.FormatValue(option.Key, nil) == "default_tag" {
				text := output.HexLiteral(option.Value.Bulk)
				if json {
					text = hex.EncodeToString(option.Value.Bulk)
				}
				field.Value.Map[i].Value = chunkclient.Value{Kind: chunkclient.KindSimple, Text: text}
			}
		}
	}
	return output.PrintReply(w, reply, json)
}

// Call cancels a pending exchange by closing its connection.
// An established watch uses UNWATCH for cancellation.
func Call(ctx context.Context, client *chunkclient.Client, call func() error) error {
	if ctx.Done() == nil {
		return call()
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-done:
		}
	}()
	defer func() { close(done); <-finished }()
	return call()
}
