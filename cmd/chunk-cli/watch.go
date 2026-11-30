package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

type watchPosition struct {
	Epoch    string `json:"epoch"`
	Revision uint64 `json:"revision"`
}

func (p watchPosition) MarshalJSON() ([]byte, error) {
	return json.Marshal(orderedMap{{"epoch", p.Epoch}, {"revision", p.Revision}})
}

type watchOptions struct {
	table       string
	statement   string
	columns     []string
	json        bool
	slot        string
	member      string
	takeover    bool
	ackEvery    uint64
	noReconnect bool
	delivered   *watchPosition
	initialArea string
	areaInput   bool
	areas       *watchAreaInput
	replication bool
	// catalog streams WATCH CATALOG instead of a table.
	catalog bool
	after   watchPosition
}

// wantsCatalog reports whether watch arguments ask for WATCH CATALOG.
func wantsCatalog(args []string) bool {
	for _, arg := range args {
		if arg == "--catalog" || arg == "-catalog" {
			return true
		}
	}
	return false
}

// parseCatalogWatchArgs reads the catalog watch options.
func parseCatalogWatchArgs(args []string, json bool) (watchOptions, error) {
	opts := watchOptions{statement: "WATCH CATALOG", json: json, catalog: true}
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("catalog", true, "stream catalog changes")
	var after string
	fs.StringVar(&after, "after", "", "epoch:revision")
	fs.BoolVar(&opts.json, "json", json, "one JSON object per event")
	fs.BoolVar(&opts.noReconnect, "no-reconnect", false, "stop after losing the connection")
	if err := fs.Parse(args); err != nil {
		return watchOptions{}, fmt.Errorf("watch --catalog takes only --after, --json and --no-reconnect: %w", err)
	}
	if fs.NArg() != 0 {
		return watchOptions{}, fmt.Errorf("watch --catalog takes no table, got %q", fs.Arg(0))
	}
	var afterSet bool
	fs.Visit(func(f *flag.Flag) { afterSet = afterSet || f.Name == "after" })
	if afterSet {
		position, err := parseWatchPosition(after)
		if err != nil {
			return watchOptions{}, err
		}
		opts.after = position
		opts.statement = resumeWatchStatement(opts.statement, position)
	}
	return opts, nil
}

func parseWatchPosition(text string) (watchPosition, error) {
	epoch, digits, ok := strings.Cut(text, ":")
	if !ok || len(epoch) != 32 || strings.Trim(epoch, "0123456789abcdefABCDEF") != "" || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return watchPosition{}, fmt.Errorf("invalid position %q: expected 32 hex digits:revision", text)
	}
	rev, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return watchPosition{}, fmt.Errorf("invalid revision: %w", err)
	}
	return watchPosition{strings.ToLower(epoch), rev}, nil
}

// withURITable puts the URI path table in front of watch arguments that do not
// start with a table, so `watch --slot s` follows chunk://host:4242/world.
func withURITable(args []string, uriTable string) []string {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args
	}
	if uriTable == "" {
		return nil
	}
	return append([]string{uriTable}, args...)
}

func parseWatchArgs(args []string, json bool) (watchOptions, error) {
	if wantsCatalog(args) {
		return parseCatalogWatchArgs(args, json)
	}
	if len(args) == 0 {
		return watchOptions{}, errors.New("watch needs a table; name one, or select it with the URI path as in chunk://user@host:4242/world")
	}
	table := args[0]
	if table == "" || (table[0] != '_' && (table[0] < 'a' || table[0] > 'z')) || strings.Trim(table, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return watchOptions{}, fmt.Errorf("invalid table %q", table)
	}
	opts := watchOptions{table: table, statement: "WATCH " + table, json: json, ackEvery: 1}
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var areas areaFlags
	var after string
	var columns string
	var partitions string
	var noBefore, chunks bool
	var ackTimeout uint64
	var channels []string
	fs.Var(&areas, "area", "inclusive chunk rectangle; repeat for several")
	fs.BoolVar(&opts.areaInput, "area-input", false, "read WATCH AREA lines from stdin")
	fs.StringVar(&after, "after", "", "epoch:revision")
	fs.StringVar(&opts.slot, "slot", "", "durable slot name")
	fs.StringVar(&partitions, "partition", "", "comma-separated slot partition numbers")
	fs.StringVar(&opts.member, "member", "", "member name for server-assigned slot partitions")
	fs.BoolVar(&opts.replication, "replication", false, "stream single-table replication events")
	fs.StringVar(&columns, "columns", "", "comma-separated projected column names")
	fs.Func("channel", "only commits published on this channel; repeat for several", func(name string) error {
		if !chunkclient.ValidFeedChannel([]byte(name)) {
			return errors.New("channel names must match [a-z_][a-z0-9_.]* and have 1 to 63 bytes")
		}
		if len(channels) == chunkclient.MaxFeedChannels {
			return fmt.Errorf("watch takes at most %d channels", chunkclient.MaxFeedChannels)
		}
		channels = append(channels, "'"+name+"'")
		return nil
	})
	fs.BoolVar(&noBefore, "no-before", false, "omit before rows")
	fs.BoolVar(&chunks, "chunks", false, "stream committed chunk forms")
	fs.BoolVar(&opts.takeover, "takeover", false, "replace a slot's active consumer")
	fs.Uint64Var(&ackTimeout, "ack-timeout-ms", 0, "mutation acknowledgement deadline (requires --slot)")
	fs.Uint64Var(&opts.ackEvery, "ack-every", 1, "acknowledge every n printed changes (requires --slot)")
	fs.BoolVar(&opts.json, "json", json, "one JSON object per event")
	fs.BoolVar(&opts.noReconnect, "no-reconnect", false, "stop after losing the connection")
	if err := fs.Parse(args[1:]); err != nil {
		return watchOptions{}, err
	}
	var emptyFlag string
	var ackEverySet, ackTimeoutSet bool
	fs.Visit(func(f *flag.Flag) {
		if (f.Name == "after" || f.Name == "slot" || f.Name == "columns" || f.Name == "partition" || f.Name == "member") && f.Value.String() == "" {
			emptyFlag = f.Name
		}
		if f.Name == "ack-every" {
			ackEverySet = true
		}
		if f.Name == "ack-timeout-ms" {
			ackTimeoutSet = true
		}
	})
	if emptyFlag != "" {
		return watchOptions{}, fmt.Errorf("--%s needs a value", emptyFlag)
	}
	if opts.replication && (opts.slot != "" || partitions != "" || opts.member != "" || len(areas) != 0 || opts.areaInput || columns != "" || len(channels) != 0 || noBefore || chunks || opts.takeover || ackEverySet || ackTimeoutSet) {
		return watchOptions{}, errors.New("watch --replication takes only --after, --json and --no-reconnect")
	}
	if opts.member != "" {
		if !watchColumnName(opts.member) || len(opts.member) > 63 {
			return watchOptions{}, fmt.Errorf("invalid member %q: expected [a-z_][a-z0-9_]*, 1-63 bytes", opts.member)
		}
		if opts.slot == "" || ackTimeout == 0 || ackTimeout > math.MaxInt32 {
			return watchOptions{}, errors.New("--member requires --slot and --ack-timeout-ms from 1 to 2147483647")
		}
		if partitions != "" || after != "" || opts.takeover {
			return watchOptions{}, errors.New("--member cannot be combined with --partition, --after or --takeover")
		}
	}
	if partitions != "" && opts.slot == "" {
		return watchOptions{}, errors.New("--partition requires --slot")
	}
	if ackEverySet && opts.slot == "" {
		return watchOptions{}, errors.New("--ack-every requires --slot")
	}
	if (opts.takeover || ackTimeoutSet) && opts.slot == "" {
		return watchOptions{}, errors.New("--takeover and --ack-timeout-ms require --slot")
	}
	if ackTimeoutSet && ackTimeout == 0 {
		return watchOptions{}, errors.New("--ack-timeout-ms must be positive")
	}
	if fs.NArg() != 0 {
		return watchOptions{}, fmt.Errorf("unexpected watch argument %q", fs.Arg(0))
	}
	if opts.ackEvery == 0 {
		return watchOptions{}, errors.New("--ack-every must be positive")
	}
	if len(areas) > 64 {
		return watchOptions{}, errors.New("watch takes at most 64 areas")
	}
	if opts.replication {
		opts.statement += " REPLICATION"
	}
	if opts.slot != "" {
		if opts.areaInput {
			return watchOptions{}, errors.New("--area-input requires a watch without --slot")
		}
		name := opts.slot
		if len(name) > 63 || (name[0] != '_' && (name[0] < 'a' || name[0] > 'z')) || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
			return watchOptions{}, fmt.Errorf("invalid slot %q: expected [a-z_][a-z0-9_]*, 1-63 bytes", name)
		}
		opts.statement += " SLOT '" + name + "'"
		if opts.member != "" {
			opts.statement += " MEMBER '" + opts.member + "'"
		}
		if partitions != "" {
			clause, err := watchPartitionClause(partitions)
			if err != nil {
				return watchOptions{}, err
			}
			opts.statement += clause
		}
	}
	var areaClause strings.Builder
	for i, area := range areas {
		if len(area) != len(areas[0]) {
			return watchOptions{}, errors.New("--area values need the same axes")
		}
		axes := len(area) / 2
		if i > 0 {
			areaClause.WriteByte(',')
		}
		areaClause.WriteString(" AREA " + strings.Join(area[:axes], " ") + " TO " + strings.Join(area[axes:], " "))
	}
	opts.initialArea = areaClause.String()
	opts.statement += opts.initialArea
	if after != "" {
		p, err := parseWatchPosition(after)
		if err != nil {
			return watchOptions{}, err
		}
		opts.after = p
		opts.statement += fmt.Sprintf(" AFTER %s %d", p.Epoch, p.Revision)
	}
	if columns != "" {
		names := strings.Split(columns, ",")
		for _, name := range names {
			if !watchColumnName(name) {
				return watchOptions{}, fmt.Errorf("invalid column %q", name)
			}
		}
		opts.statement += " COLUMNS " + strings.Join(names, ", ")
		opts.columns = names
	}
	if noBefore {
		opts.statement += " NO BEFORE"
	}
	if chunks {
		opts.statement += " CHUNKS"
	}
	if opts.takeover {
		opts.statement += " TAKEOVER"
	}
	if ackTimeoutSet {
		opts.statement += fmt.Sprintf(" ACK TIMEOUT %d", ackTimeout)
	}
	if len(channels) > 0 {
		opts.statement += " CHANNEL " + strings.Join(channels, ", ")
	}
	return opts, nil
}

func watchPartitionClause(partitions string) (string, error) {
	numbers := strings.Split(partitions, ",")
	var seen [256]bool
	for i, number := range numbers {
		id, err := strconv.ParseUint(number, 10, 8)
		if err != nil {
			return "", fmt.Errorf("--partition: expected a number from 0 to 255, got %q", number)
		}
		if seen[id] {
			return "", fmt.Errorf("--partition: duplicate partition %d", id)
		}
		seen[id] = true
		numbers[i] = strconv.FormatUint(id, 10)
	}
	return " PARTITION " + strings.Join(numbers, ", "), nil
}

func watchColumnName(name string) bool {
	return name != "" && (name[0] < '0' || name[0] > '9') && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// renameWatchColumns names the projected column IDs as the current description
// does. The server resolves COLUMNS by name on every attach, so a resumed
// statement must not use names that a rename has moved to another column.
func renameWatchColumns(statement string, from []string, schema *chunkclient.Schema) (string, []string, error) {
	names := make([]string, len(schema.Columns))
	for i, column := range schema.Columns {
		if !watchColumnName(column.Name) {
			return "", nil, fmt.Errorf("WATCH: projected column %d has name %q", column.ID, column.Name)
		}
		names[i] = column.Name
	}
	clause := " COLUMNS " + strings.Join(from, ", ")
	if !strings.Contains(statement, clause) {
		return "", nil, errors.New("WATCH: statement has no COLUMNS clause")
	}
	return strings.Replace(statement, clause, " COLUMNS "+strings.Join(names, ", "), 1), names, nil
}

// runWatch owns the stream reader. Cancellation sends UNWATCH concurrently;
// this reader drains every preceding push before consuming its acknowledgement.
func runWatch(ctx context.Context, opts globalOptions, watch watchOptions, term console, stdout io.Writer) error {
	if opts.Statement.blocks || opts.Statement.hasIn() || opts.Statement.out != "" || opts.Statement.newPasswordFile != "" {
		return errors.New("watch supports --json; statement file and --blocks options do not apply")
	}
	target, err := newConnectionTarget(opts, &watch)
	if err != nil {
		return err
	}
	endpoint := target.endpoints[0]
	login, err := loginFor(opts, endpoint, term)
	if err != nil {
		return err
	}
	var projectedIDs []uint32
	var projectionEpoch string
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	lookup := func(describe *chunkclient.Client, rejoining bool) (*chunkclient.Schema, error) {
		var err error
		if describe == nil {
			describe, err = connectEndpoint(ctx, opts, endpoint, login)
			if err != nil {
				return nil, err
			}
			defer describe.Close()
		}
		var schema *chunkclient.Schema
		err = connectionCall(ctx, describe, func() error {
			if rejoining {
				schema, err = describe.DescribeAfterMemberWatch(watch.table)
			} else {
				schema, err = describe.Describe(watch.table)
			}
			return err
		})
		if err != nil || len(watch.columns) == 0 {
			return schema, err
		}
		if projectedIDs == nil || projectionEpoch != schema.Epoch {
			// An accepted schema push owns the projection in its epoch, even
			// if a later description has renamed the requested columns.
			var columns []chunkclient.Column
			var latest uint64
			for key, known := range schemas {
				if key.epoch == schema.Epoch && (columns == nil || key.version > latest) {
					columns, latest = known, key.version
				}
			}
			if columns == nil {
				columns, err = blockColumns(schema, watch.columns)
				if err != nil {
					return nil, err
				}
			}
			projectedIDs = make([]uint32, len(columns))
			for i, column := range columns {
				projectedIDs[i] = column.ID
			}
			projectionEpoch = schema.Epoch
		}
		columns := make([]chunkclient.Column, 0, len(projectedIDs))
		for _, id := range projectedIDs {
			var found bool
			for _, column := range schema.Columns {
				if column.ID == id {
					columns = append(columns, column)
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("WATCH: projected column %d no longer exists", id)
			}
		}
		schema.Columns = columns
		return schema, nil
	}
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	initialSchema := func(stream *chunkclient.Client) error {
		initial, err := lookup(stream, false)
		if err != nil {
			return err
		}
		initialKey := watchSchemaKey{initial.Epoch, initial.Version}
		schemas[initialKey] = initial.Columns
		metadata[initialKey] = schemaMetadataOf(initial)
		return nil
	}
	// Replication carries parameter bytes and needs no schema lookup.
	needsSchema := !watch.catalog && !watch.replication
	if needsSchema && !target.multi() {
		if err := initialSchema(nil); err != nil {
			return err
		}
		needsSchema = false
	}
	if watch.areaInput {
		inputCtx, stopInput := context.WithCancel(ctx)
		defer stopInput()
		watch.areas = &watchAreaInput{commands: readWatchAreaCommands(inputCtx, term.in), stderr: term.out}
	}
	position := watch.after
	watch.delivered = &position
	reconnecting := false
	named := watch.columns
	var failedSlot error
	var failedPrimary primaryLocation
	for attempt := 0; ; attempt++ {
		before := position
		err = nil
		var stream *chunkclient.Client
		var primary primaryLocation
		if target.multi() {
			stream, primary, err = target.open(ctx, login)
			if err != nil {
				err = &watchConnectionError{err}
			} else {
				if failedSlot != nil && primary.same(failedPrimary) {
					_ = stream.Close()
					return failedSlot
				}
				endpoint = primary.uri
				failedSlot = nil
			}
		}
		if err == nil && needsSchema {
			err = initialSchema(stream)
			needsSchema = err != nil
			if err != nil {
				err = &watchConnectionError{err}
			}
		} else if err == nil && reconnecting && len(named) != 0 {
			var current *chunkclient.Schema
			if current, err = lookup(stream, false); err != nil {
				err = &watchConnectionError{err}
			} else {
				watch.statement, named, err = renameWatchColumns(watch.statement, named, current)
			}
		}
		if err == nil {
			connection := watch
			if watch.areas != nil {
				connection.statement = watch.areas.withCurrentArea(watch.statement, watch.initialArea)
			}
			if !target.multi() {
				stream, err = connectEndpoint(ctx, opts, endpoint, login)
			}
			if err != nil {
				err = &watchConnectionError{err}
			} else {
				// Once handed to the transport, TAKEOVER may have reached the
				// server. Discovery and schema lookup leave it available.
				if watch.takeover {
					watch.statement = withoutTakeover(watch.statement)
					watch.takeover = false
				}
				err = runWatchConnection(ctx, connection, stream, stdout, schemas, lookup, metadata)
				stream = nil // runWatchConnection closed it.
			}
		}
		if stream != nil {
			_ = stream.Close()
		}
		if err == nil || ctx.Err() != nil {
			return err
		}
		slotFailed := primary.epoch != "" && watch.slot != "" && hasServerReason(err, "INTERNAL", "slot_watch_failed")
		if watch.noReconnect || !slotFailed && !watchCanReconnect(err, target.multi()) {
			return err
		}
		if slotFailed {
			failedSlot, failedPrimary = err, primary
		}
		reconnecting = true
		if position != before {
			attempt = 0
		}
		if attempt >= maxRetries {
			if failedSlot != nil {
				return fmt.Errorf("watch could not confirm a new primary after %d reconnect attempts (%v): %w", maxRetries, err, failedSlot)
			}
			return fmt.Errorf("watch gave up after %d reconnect attempts: %w", maxRetries, err)
		}
		if position.Epoch != "" && watch.member == "" {
			watch.statement = resumeWatchStatement(watch.statement, position)
		} else if watch.catalog {
			watch.statement = "WATCH CATALOG"
		}
		if err := retryPause(ctx, attempt); err != nil {
			return nil
		}
	}
}

// withoutTakeover drops the TAKEOVER keyword. Names in generated watch
// statements are lowercase, and slot and channel names have no spaces.
func withoutTakeover(statement string) string {
	words := strings.Fields(statement)
	kept := words[:0]
	for _, word := range words {
		if word != "TAKEOVER" {
			kept = append(kept, word)
		}
	}
	return strings.Join(kept, " ")
}

type watchConnectionError struct{ error }

func (e *watchConnectionError) Unwrap() error { return e.error }

func watchCanReconnect(err error, multi bool) bool {
	var lost *watchConnectionError
	if !errors.As(err, &lost) {
		return false
	}
	var unavailable *primaryDiscoveryError
	return transportFailure(lost.error) || multi &&
		(errors.As(lost.error, &unavailable) || hasServerReason(lost.error, "INTERNAL", "watch_feed_failed"))
}

func resumeWatchStatement(statement string, position watchPosition) string {
	words := strings.Fields(statement)
	for i, word := range words {
		if strings.EqualFold(word, "AFTER") && i+2 < len(words) {
			if _, err := parseWatchPosition(words[i+1] + ":" + words[i+2]); err != nil {
				continue
			}
			words = append(words[:i], words[i+3:]...)
			break
		}
	}
	return fmt.Sprintf("%s AFTER %s %d", strings.Join(words, " "), position.Epoch, position.Revision)
}

func runWatchConnection(ctx context.Context, watch watchOptions, stream *chunkclient.Client, stdout io.Writer, schemas map[watchSchemaKey][]chunkclient.Column, lookup func(*chunkclient.Client, bool) (*chunkclient.Schema, error), metadata map[watchSchemaKey]watchSchemaMetadata) error {
	defer stream.Close()
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) {
		schema, err := lookup(nil, false)
		if err != nil && transportFailure(err) {
			return nil, &watchConnectionError{err}
		}
		return schema, err
	}
	for rejoining := false; ; rejoining = true {
		position, reader, err := startWatch(ctx, watch, stream, stdout, rejoining)
		if err != nil {
			return err
		}
		if !watch.catalog && watch.delivered != nil && (watch.member != "" || watch.delivered.Epoch == "") {
			*watch.delivered = position
		}
		err = consumeWatch(ctx, watch, reader, stdout, schemas, fetch, metadata)
		if !errors.Is(err, errWatchRebalance) {
			return err
		}
		if watch.noReconnect || ctx.Err() != nil {
			return nil
		}
		// The server returns this socket to ordinary requests after releasing
		// the old generation. Rejoin at the slot's saved partition positions.
		if len(watch.columns) != 0 {
			current, err := lookup(stream, true)
			if err != nil {
				return &watchConnectionError{err}
			}
			watch.statement, watch.columns, err = renameWatchColumns(watch.statement, watch.columns, current)
			if err != nil {
				return err
			}
		}
	}
}

// watchStream is the dedicated connection after WATCH has started.
type watchStream interface {
	ReadWatch() (chunkclient.Value, error)
	AckWatch(uint64) error
	EndWatch() error
	Close() error
}

func consumeWatch(ctx context.Context, watch watchOptions, stream watchStream, stdout io.Writer, schemas map[watchSchemaKey][]chunkclient.Column, fetch func(watchSchemaKey) (*chunkclient.Schema, error), contexts ...map[watchSchemaKey]watchSchemaMetadata) (resultErr error) {
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	if len(contexts) > 0 {
		metadata = contexts[0]
	}
	done := make(chan struct{})
	stopped := make(chan error, 1)
	// Acknowledgements and UNWATCH share the writer. Keep pending state under
	// the same lock so cancellation flushes only changes printed beforehand.
	var sendMu sync.Mutex
	var pending, lastRevision uint64
	var pendingArea string
	var areaHandled chan struct{}
	var areaCommands <-chan watchAreaCommand
	var areaSender interface{ ReplaceWatchAreas(string) error }
	if watch.areas != nil {
		var ok bool
		areaSender, ok = stream.(interface{ ReplaceWatchAreas(string) error })
		if !ok {
			return errors.New("WATCH: area controls need a streaming connection")
		}
		areaCommands = watch.areas.commands
		areaHandled = make(chan struct{}, 1)
	}
	finishArea := func() {
		pendingArea = ""
		areaHandled <- struct{}{}
	}
	ending := false
	ackPending := func() error {
		if pending == 0 {
			return nil
		}
		if err := stream.AckWatch(lastRevision); err != nil {
			return fmt.Errorf("ACK: %w", err)
		}
		pending = 0
		return nil
	}
	go func() {
	controls:
		for {
			select {
			case <-ctx.Done():
				break controls
			case <-done:
				if ctx.Err() == nil {
					stopped <- nil
					return
				}
				break controls
			case <-areaHandled:
				areaCommands = watch.areas.commands
			case command, ok := <-areaCommands:
				if !ok {
					areaCommands = nil
					continue
				}
				if ctx.Err() != nil {
					break controls
				}
				sendMu.Lock()
				if command.err != nil {
					printError(watch.areas.stderr, command.err, watch.json)
					sendMu.Unlock()
					continue
				}
				pendingArea = command.clause
				err := areaSender.ReplaceWatchAreas("WATCH" + pendingArea)
				sendMu.Unlock()
				if err != nil {
					_ = stream.Close()
					stopped <- &watchConnectionError{fmt.Errorf("WATCH AREA: %w", err)}
					return
				}
				areaCommands = nil
			}
		}
		sendMu.Lock()
		if ending {
			sendMu.Unlock()
			stopped <- nil
			return
		}
		ending = true
		err := ackPending()
		if err == nil {
			if err = stream.EndWatch(); err != nil {
				err = fmt.Errorf("UNWATCH: %w", err)
			}
		} else {
			_ = stream.Close()
		}
		sendMu.Unlock()
		stopped <- err
	}()
	readFailed := false
	defer func() {
		close(done)
		if stopErr := <-stopped; stopErr != nil && (resultErr == nil || readFailed) {
			resultErr = stopErr
		}
	}()
	for {
		push, err := stream.ReadWatch()
		if err != nil {
			var server *chunkclient.ServerError
			if areaHandled != nil && errors.As(err, &server) && server.Code == "INVALID_ARGUMENT" {
				sendMu.Lock()
				if pendingArea != "" {
					if ctx.Err() == nil {
						printError(watch.areas.stderr, err, watch.json)
					}
					finishArea()
					sendMu.Unlock()
					continue
				}
				sendMu.Unlock()
			}
			readFailed = true
			return &watchConnectionError{err}
		}

		if push.Kind == chunkclient.KindSimple && push.Text == "OK" && ctx.Err() != nil {
			return nil
		}
		if push.Kind == chunkclient.KindMap && areaHandled != nil {
			sendMu.Lock()
			clause := pendingArea
			sendMu.Unlock()
			if clause == "" {
				return errors.New("WATCH: unexpected area reply")
			}
			if ctx.Err() == nil {
				position, err := printWatchAreaReply(stdout, push, watch.json)
				if err != nil {
					return err
				}
				watch.areas.current = clause
				if watch.delivered != nil {
					*watch.delivered = position
				}
			}
			sendMu.Lock()
			finishArea()
			sendMu.Unlock()
			continue
		}
		if push.Kind != chunkclient.KindPush {
			return fmt.Errorf("WATCH: expected a push, got %s", push.Kind)
		}
		if watch.member != "" && len(push.Items) != 0 && string(push.Items[0].Bulk) == "rebalance" {
			sendMu.Lock()
			ending = true
			pending = 0
			sendMu.Unlock()
			if ctx.Err() == nil {
				if err := printWatchRebalance(stdout, push, watch.json); err != nil {
					return err
				}
			}
			return errWatchRebalance
		}
		if ctx.Err() != nil {
			continue
		} // UNWATCH drains without decoding or printing.
		if watch.replication {
			position, err := printReplicationEvent(stdout, push, watch.json)
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return err
			}
			if watch.delivered != nil && position.Epoch != "" {
				*watch.delivered = position
			}
			continue
		}
		show := func() error { return printWatchEvent(stdout, push, watch.json, schemas, fetch, metadata) }
		if watch.catalog {
			show = func() error { return printCatalogEvent(stdout, push, watch.json) }
		}
		if err := show(); err != nil {
			if ctx.Err() != nil {
				continue
			}
			return err
		}
		// Printing and schema lookup must not block cancellation. Register
		// only changes whose output completed before cancellation began.
		sendMu.Lock()
		if ending || ctx.Err() != nil {
			sendMu.Unlock()
			continue
		}
		kind := string(push.Items[0].Bulk)
		if watch.delivered != nil && watch.catalog && kind == "resync" {
			// The next catalog push is the snapshot. Resume only once it was printed.
			*watch.delivered = watchPosition{}
		} else if watch.delivered != nil && (kind == "change" || kind == "chunks" || kind == "progress" || kind == "resync" || watch.catalog && kind == "catalog") {
			revision, _ := push.Items[2].Uint64()
			*watch.delivered = watchPosition{Epoch: string(push.Items[1].Bulk), Revision: revision}
		}
		if watch.slot != "" && (kind == "change" || kind == "chunks" || kind == "progress") {
			lastRevision, _ = push.Items[2].Uint64() // validated by printWatchEvent
			pending++
			if pending >= watch.ackEvery {
				err = ackPending()
			}
		}
		sendMu.Unlock()
		if err != nil {
			return &watchConnectionError{err}
		}
	}
}

func watchString(v chunkclient.Value) (string, error) {
	if v.Kind != chunkclient.KindBulk {
		return "", fmt.Errorf("WATCH: expected bulk string, got %s", v.Kind)
	}
	return string(v.Bulk), nil
}

// watchCoordinate preserves the protocol's [chunk, offset] representation
// when an absolute block coordinate does not fit int64.
func watchCoordinate(v chunkclient.Value) (any, string, error) {
	if v.Kind == chunkclient.KindInteger || v.Kind == chunkclient.KindBigNumber {
		n, err := v.Int64()
		return n, v.Text, err
	}
	if v.Kind != chunkclient.KindArray || len(v.Items) < 2 {
		return nil, "", errors.New("WATCH: invalid block coordinate")
	}
	chunk, err := v.Items[0].Int64()
	if err != nil {
		return nil, "", err
	}
	offset, err := v.Items[1].Uint64()
	if err != nil || offset > math.MaxUint32 {
		return nil, "", errors.New("WATCH: invalid block offset")
	}
	return []any{chunk, offset}, fmt.Sprintf("[%d,%d]", chunk, offset), nil
}

func watchRow(row chunkclient.Value, columns []chunkclient.Column) (any, string, error) {
	if row.Kind == chunkclient.KindNull {
		return nil, "(absent)", nil
	}
	if row.Kind != chunkclient.KindArray || len(row.Items) < len(columns) {
		return nil, "", errors.New("WATCH: row does not match its schema")
	}
	values := orderedMap{}
	literals := make([]string, len(columns))
	for i, column := range columns {
		v := row.Items[i]
		if err := validateWatchValue(v, column); err != nil {
			return nil, "", err
		}
		values = append(values, jsonField{column.Name, jsonValue(v, &column.Type)})
		literals[i] = column.Name + " = " + formatValue(v, &column.Type)
	}
	return values, "{" + strings.Join(literals, ", ") + "}", nil
}

func validateWatchValue(v chunkclient.Value, column chunkclient.Column) error {
	valid := false
	typ := column.Type
	switch {
	case v.Kind == chunkclient.KindNull:
		valid = column.Null
	case typ.Kind == chunkclient.ColumnUnsigned:
		n, err := v.Uint64()
		valid = err == nil && (typ.Size == 64 || n < uint64(1)<<typ.Size)
	case typ.Kind == chunkclient.ColumnSigned:
		n, err := v.Int64()
		valid = err == nil && (typ.Size == 64 || n >= -(int64(1)<<(typ.Size-1)) && n < int64(1)<<(typ.Size-1))
	case typ.Kind == chunkclient.ColumnBool:
		valid = v.Kind == chunkclient.KindBool
	case typ.Kind == chunkclient.ColumnFloat32 || typ.Kind == chunkclient.ColumnFloat64:
		n, err := v.Float64()
		// The server prints f32 with its shortest round-tripping decimal.
		// That decimal can lie above MaxFloat32 when parsed as f64.
		valid = err == nil && (typ.Kind == chunkclient.ColumnFloat64 || math.IsInf(n, 0) || !math.IsInf(float64(float32(n)), 0))
	case typ.Kind == chunkclient.ColumnBits:
		valid = v.Kind == chunkclient.KindBulk && len(v.Bulk) == (typ.Size+7)/8
		if valid && typ.Size%8 != 0 {
			valid = v.Bulk[len(v.Bulk)-1]>>uint(typ.Size%8) == 0
		}
	case typ.Kind == chunkclient.ColumnText:
		valid = v.Kind == chunkclient.KindBulk && len(v.Bulk) <= typ.Size && utf8.Valid(v.Bulk)
	case typ.Kind == chunkclient.ColumnBytes:
		valid = v.Kind == chunkclient.KindBulk && len(v.Bulk) <= typ.Size
	case typ.Kind == chunkclient.ColumnUnknown:
		valid = v.Kind == chunkclient.KindBulk
	}
	if !valid {
		return fmt.Errorf("WATCH: invalid value for column %s (%s)", column.Name, typ)
	}
	return nil
}

func printWatchEvent(w io.Writer, push chunkclient.Value, json bool, schemas map[watchSchemaKey][]chunkclient.Column, fetch func(watchSchemaKey) (*chunkclient.Schema, error), contexts ...map[watchSchemaKey]watchSchemaMetadata) error {
	if chunkclient.UnknownPush(push) {
		return nil
	}
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	if len(contexts) != 0 {
		metadata = contexts[0]
	}
	var schemaMetadata watchSchemaMetadata
	if push.Kind == chunkclient.KindPush && len(push.Items) > 0 && string(push.Items[0].Bulk) == "schema" {
		var err error
		push, schemaMetadata, err = normalizeSchemaPush(push)
		if err != nil {
			return err
		}
	}
	items := push.Items
	if push.Kind != chunkclient.KindPush || len(items) < 3 {
		return errors.New("WATCH: invalid push")
	}
	kind, err := watchString(items[0])
	if err != nil {
		return err
	}
	epoch, err := watchString(items[1])
	if err != nil {
		return err
	}
	revision, err := items[2].Uint64()
	if err != nil {
		return err
	}
	position, err := parseWatchPosition(fmt.Sprintf("%s:%d", epoch, revision))
	if err != nil {
		return err
	}
	fields := orderedMap{{"type", kind}, {"position", position}}
	var out bytes.Buffer
	switch kind {
	case "progress":
		fmt.Fprintf(&out, "progress %s:%d\n", epoch, revision)
	case "resync":
		if len(items) == 4 {
			return errors.New("WATCH: resync needs three fields")
		}
		var parent, fork any
		if len(items) >= 5 {
			if items[3].Kind != chunkclient.KindNull {
				text, err := watchString(items[3])
				if err != nil || !chunkclient.ValidEpoch(text) {
					return errors.New("WATCH: invalid parent epoch")
				}
				parent = text
			}
			if items[4].Kind != chunkclient.KindNull {
				n, err := items[4].Uint64()
				if err != nil {
					return err
				}
				fork = n
			}
			if (parent == nil) != (fork == nil) {
				return errors.New("WATCH: incomplete lineage")
			}
		}
		fields = append(fields, jsonField{"parent_epoch", parent}, jsonField{"fork_revision", fork})
		fmt.Fprintf(&out, "resync %s:%d; keep reading while re-reading state on another connection; retain this frontier for --after %s:%d\n", epoch, revision, epoch, revision)
	case "schema":
		if len(items) < 5 || items[4].Kind != chunkclient.KindArray {
			return errors.New("WATCH: invalid schema push")
		}
		version, err := items[3].Uint64()
		if err != nil {
			return err
		}
		columns := make([]chunkclient.Column, len(items[4].Items))
		names := map[string]bool{}
		ids := map[uint32]bool{}
		for i, value := range items[4].Items {
			column, err := chunkclient.ParseColumn(value)
			if err != nil {
				return err
			}
			if names[column.Name] || ids[column.ID] {
				return errors.New("WATCH: duplicate schema column")
			}
			names[column.Name] = true
			ids[column.ID] = true
			columns[i] = column
		}
		if len(columns) == 0 {
			return errors.New("WATCH: empty schema")
		}
		if err := validateColumnDefaults("WATCH", columns, true); err != nil {
			return err
		}
		key := watchSchemaKey{position.Epoch, version}
		schemas[key] = columns
		metadata[key] = schemaMetadata
		if json {
			fields = append(fields, jsonField{"version", version}, jsonField{"columns", schemaColumnsJSON(items[4], columns)})
		}
		fields = append(fields, jsonField{"dims", schemaMetadata.dims})
		fields = append(fields, jsonField{"chunk_columns", columnsJSON(schemaMetadata.chunkColumns)})
		fmt.Fprintf(&out, "schema %s:%d version %d\n", epoch, revision, version)
	case "change", "chunks":
		if len(items) < 7 || items[6].Kind != chunkclient.KindArray || kind == "change" && len(items) != 7 && len(items) < 10 || kind == "chunks" && len(items) < 9 {
			return errors.New("WATCH: invalid change push")
		}
		timestamp, err := items[3].Uint64()
		if err != nil {
			return err
		}
		version, err := items[5].Uint64()
		if err != nil {
			return err
		}
		var user any
		userText := "(anonymous)"
		if items[4].Kind != chunkclient.KindNull {
			name, err := watchString(items[4])
			if err != nil {
				return err
			}
			user = name
			userText = name
		}
		key := watchSchemaKey{position.Epoch, version}
		columns, ok := schemas[key]
		if !ok {
			// Empty epochs are deliberate legacy descriptions, never evidence
			// that a layout belongs to the current event's table incarnation.
			key = watchSchemaKey{version: version}
			columns, ok = schemas[key]
		}
		if !ok {
			if fetch == nil {
				return errors.New("WATCH: no schema for event")
			}
			schema, fetchErr := fetch(watchSchemaKey{position.Epoch, version})
			if fetchErr != nil {
				return fetchErr
			}
			if schema == nil {
				return errors.New("WATCH: DESCRIBE returned no schema")
			}
			if schema.Version != version {
				return fmt.Errorf("WATCH: need schema version %d, DESCRIBE returned %d", version, schema.Version)
			}
			if schema.Epoch != "" && schema.Epoch != position.Epoch {
				return fmt.Errorf("WATCH: need schema epoch %s, DESCRIBE returned %s", position.Epoch, schema.Epoch)
			}
			key = watchSchemaKey{schema.Epoch, schema.Version}
			columns = schema.Columns
			schemas[key] = columns
			metadata[key] = schemaMetadataOf(schema)
		}
		info, found := metadata[key]
		if !found {
			info = watchSchemaMetadata{dims: 2}
		}

		var tag, txn any
		if len(items) >= 9 {
			tag, err = nullableTag(items[7])
			if err != nil {
				return err
			}
			txn, err = nullableTxn(items[8])
			if err != nil {
				return err
			}
		}
		if kind == "chunks" {
			fmt.Fprintf(&out, "chunks revision %d time_ms %d user %s\n", revision, timestamp, userText)
			if tag != nil {
				fmt.Fprintf(&out, "  tag = x'%s'\n", tag)
			}
			chunks, err := printChunkPush(&out, items[6], info.dims)
			if err != nil {
				return err
			}
			fields = append(fields, jsonField{"commit_time_ms", timestamp}, jsonField{"user", user}, jsonField{"schema_version", version}, jsonField{"chunks", chunks}, jsonField{"tag", tag}, jsonField{"txn", txn})
			messages, err := watchMessages(&out, items, 9)
			if err != nil {
				return err
			}
			if messages != nil {
				fields = append(fields, jsonField{"messages", messages})
			}
			break
		}
		fmt.Fprintf(&out, "change revision %d time_ms %d user %s\n", revision, timestamp, userText)
		if tag != nil {
			fmt.Fprintf(&out, "  tag = x'%s'\n", tag)
		}
		blocks := make([]any, 0, len(items[6].Items))
		for _, block := range items[6].Items {
			if block.Kind != chunkclient.KindArray || len(block.Items) < info.dims+2 {
				return errors.New("WATCH: invalid block")
			}
			x, xText, err := watchCoordinate(block.Items[0])
			if err != nil {
				return err
			}
			y, yText, err := watchCoordinate(block.Items[1])
			if err != nil {
				return err
			}
			before, beforeText, err := watchRow(block.Items[info.dims], columns)
			if err != nil {
				return err
			}
			after, afterText, err := watchRow(block.Items[info.dims+1], columns)
			if err != nil {
				return err
			}
			blockFields := orderedMap{{"x", x}, {"y", y}}
			coordinateText := xText + " " + yText
			if info.dims == 3 {
				z, zText, err := watchCoordinate(block.Items[2])
				if err != nil {
					return err
				}
				blockFields = append(blockFields, jsonField{"z", z})
				coordinateText += " " + zText
			}
			blocks = append(blocks, append(blockFields, jsonField{"before", before}, jsonField{"after", after}))
			fmt.Fprintf(&out, "  block %s: %s -> %s\n", coordinateText, beforeText, afterText)
		}
		fields = append(fields, jsonField{"commit_time_ms", timestamp}, jsonField{"user", user}, jsonField{"schema_version", version}, jsonField{"blocks", blocks})
		changes := []any{}
		if len(items) >= 10 {
			changes, err = chunkChangesJSON(&out, items[9], info)
			if err != nil {
				return err
			}
		}
		fields = append(fields, jsonField{"tag", tag}, jsonField{"txn", txn}, jsonField{"chunk_changes", changes})
		messages, err := watchMessages(&out, items, 10)
		if err != nil {
			return err
		}
		if messages != nil {
			fields = append(fields, jsonField{"messages", messages})
		}
	case "catalog":
		if len(items) < 7 || items[5].Kind != chunkclient.KindArray {
			return errors.New("WATCH: invalid catalog event")
		}
		timestamp, err := items[3].Uint64()
		if err != nil {
			return err
		}
		var user any
		if items[4].Kind != chunkclient.KindNull {
			user, err = watchString(items[4])
			if err != nil {
				return err
			}
		}
		txn, err := nullableTxn(items[6])
		if err != nil {
			return err
		}
		fmt.Fprintf(&out, "catalog revision %d time_ms %d", revision, timestamp)
		if len(items) >= 8 {
			if items[7].Kind != chunkclient.KindBool {
				return errors.New("WATCH CATALOG: invalid whole inventory flag")
			}
			fmt.Fprintf(&out, " whole = %t", items[7].Bool)
		}
		if user != nil {
			fmt.Fprintf(&out, " user %s", user)
		}
		out.WriteByte('\n')
		var events []any
		if json {
			events = make([]any, 0, len(items[5].Items))
		}
		for _, event := range items[5].Items {
			if event.Kind != chunkclient.KindMap {
				return errors.New("WATCH: invalid catalog entry")
			}
			// One line per entry: `create table world`, `drop slot s on world`.
			var words []string
			for _, key := range []string{"action", "kind", "name", "table"} {
				value, found := event.Lookup(key)
				if !found || value.Kind != chunkclient.KindBulk && value.Kind != chunkclient.KindNull {
					return fmt.Errorf("WATCH: invalid catalog %s", key)
				}
				if key == "table" {
					if value.Kind == chunkclient.KindNull {
						continue
					}
					words = append(words, "on")
				}
				words = append(words, formatValue(value, nil))
			}
			data, found := event.Lookup("data")
			if !found || data.Kind != chunkclient.KindMap && data.Kind != chunkclient.KindNull {
				return errors.New("WATCH: invalid catalog data")
			}
			kind, _ := event.Lookup("kind")
			action, _ := event.Lookup("action")
			name, _ := event.Lookup("name")
			table, _ := event.Lookup("table")
			schema, err := chunkclient.ParseCatalogRecord(string(kind.Bulk), string(action.Bulk), string(name.Bulk), table, data)
			if err != nil {
				return err
			}
			if schema != nil {
				if err := validateSchemaOutput("WATCH CATALOG", data, schema); err != nil {
					return err
				}
			}
			if json {
				record := jsonValue(event, nil).(orderedMap)
				if schema != nil {
					for i := range record {
						if record[i].key == "data" {
							record[i].value = schemaJSON(data, schema)
						}
					}
				}
				events = append(events, record)
			}
			fmt.Fprintf(&out, "  %s\n", strings.Join(words, " "))
			if schema != nil {
				printIndexes(&out, schema.Indexes, "    ")
			}
		}
		fields = append(fields, jsonField{"commit_time_ms", timestamp}, jsonField{"user", user}, jsonField{"events", events}, jsonField{"txn", txn})
		if len(items) >= 8 {
			fields = append(fields, jsonField{"whole", items[7].Bool})
		}
	default:
		return fmt.Errorf("WATCH: unknown event %q", kind)
	}
	if json {
		return writeJSON(w, fields)
	}
	n, err := w.Write(out.Bytes())
	if err == nil && n != out.Len() {
		return io.ErrShortWrite
	}
	return err
}

// areaFlags collects repeated --area values as decimal bounds.
type areaFlags [][]string

func (a *areaFlags) String() string {
	parts := make([]string, len(*a))
	for i, area := range *a {
		parts[i] = strings.Join(area, ",")
	}
	return strings.Join(parts, " ")
}

func (a *areaFlags) Set(value string) error {
	if value == "" {
		return errors.New("--area needs a value")
	}
	// Two-axis tables take four bounds, three-axis tables six.
	parts := strings.Split(value, ",")
	if len(parts) != 4 && len(parts) != 6 {
		return errors.New("--area needs cx0,cy0,cx1,cy1 or cx0,cy0,cz0,cx1,cy1,cz1")
	}
	bounds := make([]int64, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return fmt.Errorf("--area: %w", err)
		}
		bounds[i] = n
		parts[i] = strconv.FormatInt(n, 10)
	}
	axes := len(parts) / 2
	for axis := 0; axis < axes; axis++ {
		if bounds[axis] > bounds[axis+axes] {
			return errors.New("--area bounds are reversed")
		}
	}
	*a = append(*a, parts)
	return nil
}
