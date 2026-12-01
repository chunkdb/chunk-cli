package main

import (
	"context"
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
)

type connectionTarget struct {
	opts      globalOptions
	endpoints []chunkuri.Parsed
	table     string
}

func newConnectionTarget(opts globalOptions, watch *watchOptions, statements ...string) (connectionTarget, error) {
	uri, err := chunkuri.Parse(opts.URI)
	if err != nil {
		return connectionTarget{}, err
	}
	target := connectionTarget{opts: opts, endpoints: []chunkuri.Parsed{uri}}
	if len(uri.Alternates) == 0 && len(opts.Endpoints) == 0 {
		return target, nil
	}
	if watch != nil && watch.catalog {
		return connectionTarget{}, errors.New("watch --catalog requires one endpoint because its position belongs to that server")
	}
	if 1+len(uri.Alternates)+len(opts.Endpoints) > chunkuri.MaxEndpoints {
		return connectionTarget{}, fmt.Errorf("a connection target takes at most %d endpoints", chunkuri.MaxEndpoints)
	}
	seen := map[string]bool{strings.ToLower(uri.Address()): true}
	for _, endpoint := range append(uri.Alternates, opts.Endpoints...) {
		candidate := uri
		candidate.Host, candidate.Port = endpoint.Host, endpoint.Port
		candidate.Alternates = nil
		key := strings.ToLower(candidate.Address())
		if seen[key] {
			return connectionTarget{}, fmt.Errorf("duplicate connection endpoint %s", candidate.Address())
		}
		seen[key] = true
		target.endpoints = append(target.endpoints, candidate)
	}

	if watch != nil {
		target.table = watch.table
	}
	if target.table == "" {
		target.table = opts.Table
	}
	if target.table == "" {
		target.table = uri.Table
	}
	for _, statement := range statements {
		table, local := routingPrefix(statement)
		if local != "" {
			return connectionTarget{}, directEndpointRequired(local)
		}
		if target.table == "" {
			target.table = table
		} else if table != "" && table != target.table {
			return connectionTarget{}, routingTableMismatch(table, target.table)
		}
	}
	if target.table == "" {
		return connectionTarget{}, errors.New("a multi-address connection needs a table; use --table or put the table in the URI path")
	}
	if !watchColumnName(target.table) || target.table[0] == '_' || len(target.table) > 64 {
		return connectionTarget{}, fmt.Errorf("invalid routing table %q", target.table)
	}
	return target, nil
}

func (t connectionTarget) multi() bool { return len(t.endpoints) > 1 }

func (t connectionTarget) checkStatement(statement string) error {
	table, local := routingPrefix(statement)
	if local != "" {
		return directEndpointRequired(local)
	}
	if table != "" && table != t.table {
		return routingTableMismatch(table, t.table)
	}
	return nil
}

func directEndpointRequired(command string) error {
	return fmt.Errorf("%s requires a single endpoint", command)
}

func routingTableMismatch(table, route string) error {
	return fmt.Errorf("statement names table %s; this connection routes by table %s", table, route)
}

// primaryDiscoveryError reports a sweep that could not establish a unique
// writable primary. The next sweep starts from the first endpoint again.
type primaryDiscoveryError struct{ message string }

func (e *primaryDiscoveryError) Error() string { return e.message }

type primaryLocation struct {
	uri   chunkuri.Parsed
	epoch string
}

func (p primaryLocation) same(other primaryLocation) bool {
	return p.uri.Host == other.uri.Host && p.uri.Port == other.uri.Port && p.epoch == other.epoch
}

// open tries each address in list order, retaining the authenticated
// connection that reported the writable table. Ambiguous or incomplete role
// observations require another sweep before sending any user statement.
func (t connectionTarget) open(ctx context.Context, login chunkclient.Login) (*chunkclient.Client, primaryLocation, error) {
	if !t.multi() {
		endpoint := t.endpoints[0]
		client, err := connectEndpoint(ctx, t.opts, endpoint, login)
		return client, primaryLocation{uri: endpoint}, err
	}
	var selected *chunkclient.Client
	defer func() {
		if selected != nil {
			_ = selected.Close()
		}
	}()
	var primary primaryLocation
	var refusals []string
	inconclusive := false
	for _, endpoint := range t.endpoints {
		client, epoch, refusal, err := t.probe(ctx, endpoint, login)
		if ctx.Err() != nil {
			if client != nil {
				_ = client.Close()
			}
			return nil, primaryLocation{}, ctx.Err()
		}
		if err != nil {
			switch {
			case discoveryAdmissionLimited(err):
				inconclusive = true
			case transportFailure(err), errors.Is(err, context.DeadlineExceeded):
			default:
				return nil, primaryLocation{}, fmt.Errorf("discover primary at %s: %w", endpoint.Address(), err)
			}
			refusal = err.Error()
		}
		if client == nil {
			refusals = append(refusals, endpoint.Address()+": "+refusal)
			continue
		}
		if selected != nil {
			_ = client.Close()
			return nil, primaryLocation{}, &primaryDiscoveryError{fmt.Sprintf("multiple writable primaries for table %s: %s and %s", t.table, primary.uri.Address(), endpoint.Address())}
		}
		selected, primary = client, primaryLocation{uri: endpoint, epoch: epoch}
	}
	if inconclusive {
		return nil, primaryLocation{}, &primaryDiscoveryError{fmt.Sprintf("discovery inconclusive for table %s (%s)", t.table, strings.Join(refusals, "; "))}
	}
	if selected == nil {
		return nil, primaryLocation{}, &primaryDiscoveryError{fmt.Sprintf("no writable primary for table %s (%s)", t.table, strings.Join(refusals, "; "))}
	}
	client := selected
	selected = nil
	return client, primary, nil
}

func (t connectionTarget) probe(ctx context.Context, endpoint chunkuri.Parsed, login chunkclient.Login) (*chunkclient.Client, string, string, error) {
	timeout := t.opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, err := connectEndpoint(ctx, t.opts, endpoint, login)
	if err != nil {
		return nil, "", "", err
	}
	var epoch, refusal string
	err = connectionCall(ctx, client, func() error {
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

func (t connectionTarget) openWithRetry(ctx context.Context, login chunkclient.Login) (*chunkclient.Client, primaryLocation, error) {
	for attempt := 0; ; attempt++ {
		client, endpoint, err := t.open(ctx, login)
		var unavailable *primaryDiscoveryError
		if attempt >= maxRetries || !errors.As(err, &unavailable) {
			return client, endpoint, err
		}
		if err := retryPause(ctx, attempt); err != nil {
			return nil, primaryLocation{}, err
		}
	}
}

// rediscover checks the topology after a failed one-shot command. Preserve
// the original error and keep all user statements off the new connection.
func (t connectionTarget) rediscover(ctx context.Context, login chunkclient.Login) {
	if current, _, err := t.open(ctx, login); err == nil {
		_ = current.Close()
	}
}

func needsRediscovery(client *chunkclient.Client, err error) bool {
	return transportFailure(client.Broken()) || hasServerReason(err, "INVALID_ARGUMENT", "follower")
}

func hasServerReason(err error, code, reason string) bool {
	var server *chunkclient.ServerError
	return errors.As(err, &server) && server.Code == code && server.Keys["reason"] == reason
}

func (t connectionTarget) openCommand(login chunkclient.Login) (*chunkclient.Client, primaryLocation, error) {
	if !t.multi() {
		return t.open(context.Background(), login)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return t.openWithRetry(ctx, login)
}

func connectEndpoint(ctx context.Context, opts globalOptions, endpoint chunkuri.Parsed, login chunkclient.Login) (*chunkclient.Client, error) {
	client, err := chunkclient.DialContext(ctx, chunkclient.Config{
		URI: endpoint, Timeout: opts.Timeout, TLSInsecure: opts.TLSInsecure,
		TLSServerName: opts.TLSServerName, TLSRootCAs: opts.TLSRootCAs,
		ChannelBinding: opts.ChannelBinding, SessionOptions: opts.SessionOptions,
		HelloReply: opts.helloReply,
	})
	if err != nil {
		return nil, err
	}
	hello := func() error { _, err := client.Hello(login); return err }
	err = connectionCall(ctx, client, hello)
	if err != nil {
		_ = client.Close()
		return nil, loginError(login, err)
	}
	// The hello command displays the negotiated result without issuing statements.
	if opts.helloReply == nil && opts.SessionOptions["block_value_lookup"].Bool {
		info := client.Info()
		if !info.Supports("block_value_lookup") || !info.Options["block_value_lookup"].Bool {
			_ = client.Close()
			return nil, errors.New("HELLO: server did not apply block_value_lookup=true")
		}
	}
	return client, nil
}

func printHelloReply(w io.Writer, reply chunkclient.Value, opts statementOptions) error {
	for _, field := range reply.Map {
		if formatValue(field.Key, nil) != "options" {
			continue
		}
		for i, option := range field.Value.Map {
			if formatValue(option.Key, nil) == "default_tag" {
				text := hexLiteral(option.Value.Bulk)
				if opts.json {
					text = hex.EncodeToString(option.Value.Bulk)
				}
				field.Value.Map[i].Value = chunkclient.Value{Kind: chunkclient.KindSimple, Text: text}
			}
		}
	}
	return printReply(w, reply, opts)
}

// connectionCall cancels a pending exchange by closing its connection.
// An established watch uses UNWATCH for cancellation.
func connectionCall(ctx context.Context, client *chunkclient.Client, call func() error) error {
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
