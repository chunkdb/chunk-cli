package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

// renameWatchColumns names the projected column IDs as the current description
// does. The server resolves COLUMNS by name on every attach, so a resumed
// statement must not use names that a rename has moved to another column.
func renameWatchColumns(statement string, from []string, schema *chunkclient.Schema) (string, []string, error) {
	names := make([]string, len(schema.Columns))
	for i, column := range schema.Columns {
		if !cql.ValidIdentifier(column.Name) {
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

// Run owns the stream reader. Cancellation sends UNWATCH concurrently;
// this reader drains every preceding push before consuming its acknowledgement.
func Run(ctx context.Context, opts connect.Options, watch Options, term output.Console, stdout io.Writer) error {
	target, err := connect.NewWatchTarget(opts, watch.table, watch.catalog)
	if err != nil {
		return err
	}
	endpoint := target.FirstEndpoint()
	primary := connect.PrimaryLocation{URI: endpoint}
	login, err := connect.Login(opts, endpoint, term)
	if err != nil {
		return err
	}
	var projectedIDs []uint32
	var projectionEpoch string
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	lookup := func(describe *chunkclient.Client, rejoining bool) (*chunkclient.Schema, error) {
		var err error
		if describe == nil {
			describe, err = target.DialRelated(ctx, primary, login)
			if err != nil {
				return nil, err
			}
			defer describe.Close()
		}
		var schema *chunkclient.Schema
		err = connect.Call(ctx, describe, func() error {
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
				columns, err = output.BlockColumns(schema, watch.columns)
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
	if needsSchema && !target.Routed() {
		if err := initialSchema(nil); err != nil {
			return err
		}
		needsSchema = false
	}
	if watch.areaInput {
		inputCtx, stopInput := context.WithCancel(ctx)
		defer stopInput()
		watch.areas = &watchAreaInput{commands: readWatchAreaCommands(inputCtx, term.In), stderr: term.Out}
	}
	position := watch.after
	watch.delivered = &position
	reconnecting := false
	named := watch.columns
	var failedSlot error
	var failedPrimary connect.PrimaryLocation
	for attempt := 0; ; attempt++ {
		before := position
		err = nil
		var stream *chunkclient.Client
		if target.Routed() {
			stream, primary, err = target.Open(ctx, login)
			if err != nil {
				err = &watchConnectionError{err}
			} else {
				if failedSlot != nil && primary.Same(failedPrimary) {
					_ = stream.Close()
					return failedSlot
				}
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
			if !target.Routed() {
				stream, err = connect.Dial(ctx, opts, endpoint, login)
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
		slotFailed := (primary.Epoch != "" || primary.MemberID != "") && watch.slot != "" && connect.HasServerReason(err, "INTERNAL", "slot_watch_failed")
		if watch.noReconnect || !slotFailed && !watchCanReconnect(err, target) {
			return err
		}
		if slotFailed {
			failedSlot, failedPrimary = err, primary
		}
		reconnecting = true
		if position != before {
			attempt = 0
		}
		if attempt >= connect.MaxRetries {
			if failedSlot != nil {
				return fmt.Errorf("watch could not confirm a new primary after %d reconnect attempts (%v): %w", connect.MaxRetries, err, failedSlot)
			}
			return fmt.Errorf("watch gave up after %d reconnect attempts: %w", connect.MaxRetries, err)
		}
		if position.Epoch != "" && watch.member == "" {
			watch.statement = resumeWatchStatement(watch.statement, position)
		} else if watch.catalog {
			watch.statement = "WATCH CATALOG"
		}
		if err := connect.RetryPause(ctx, attempt); err != nil {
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

func watchCanReconnect(err error, target connect.Target) bool {
	var lost *watchConnectionError
	if !errors.As(err, &lost) {
		return false
	}
	var unavailable *connect.DiscoveryError
	return connect.TransportFailure(lost.error) || target.NoteLeaderRefusal(lost.error) || target.Routed() &&
		(errors.As(lost.error, &unavailable) || connect.HasServerReason(lost.error, "INTERNAL", "watch_feed_failed"))
}

func resumeWatchStatement(statement string, position Position) string {
	words := strings.Fields(statement)
	for i, word := range words {
		if strings.EqualFold(word, "AFTER") && i+2 < len(words) {
			if _, err := ParsePosition(words[i+1] + ":" + words[i+2]); err != nil {
				continue
			}
			words = append(words[:i], words[i+3:]...)
			break
		}
	}
	return fmt.Sprintf("%s AFTER %s %d", strings.Join(words, " "), position.Epoch, position.Revision)
}

func runWatchConnection(ctx context.Context, watch Options, stream *chunkclient.Client, stdout io.Writer, schemas map[watchSchemaKey][]chunkclient.Column, lookup func(*chunkclient.Client, bool) (*chunkclient.Schema, error), metadata map[watchSchemaKey]watchSchemaMetadata) error {
	defer stream.Close()
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) {
		schema, err := lookup(nil, false)
		if err != nil {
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

func consumeWatch(ctx context.Context, watch Options, stream watchStream, stdout io.Writer, schemas map[watchSchemaKey][]chunkclient.Column, fetch func(watchSchemaKey) (*chunkclient.Schema, error), contexts ...map[watchSchemaKey]watchSchemaMetadata) (resultErr error) {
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
					output.PrintError(watch.areas.stderr, command.err, watch.json)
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
			if areaHandled != nil && errors.As(err, &server) && server.Code == "INVALID_ARGUMENT" && !connect.IsLeaderRefusal(err) {
				sendMu.Lock()
				if pendingArea != "" {
					if ctx.Err() == nil {
						output.PrintError(watch.areas.stderr, err, watch.json)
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
		if watch.delivered != nil {
			if watch.catalog {
				advanceCatalogPosition(watch.delivered, push)
			} else if kind == "change" || kind == "chunks" || kind == "progress" || kind == "resync" {
				revision, _ := push.Items[2].Uint64()
				*watch.delivered = Position{Epoch: string(push.Items[1].Bulk), Revision: revision}
			}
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
