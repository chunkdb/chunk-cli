package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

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

// slotMoveLimit is how long a slot watch looks for a leader that delivers the
// slot. An election takes one to two seconds. Tests replace it and the clock.
var (
	slotMoveLimit = 30 * time.Second
	clock         = time.Now
)

// steadyWatch is how long a connection lasts that did not fail at once.
const steadyWatch = time.Minute

type watchSetup struct {
	attached   bool            // A slot was attached before, so the next attach is a move.
	opening    context.Context // Bounds what precedes the first event of a connection.
	dial       func() (*chunkclient.Client, error)
	lookup     func(*chunkclient.Client, bool) (*chunkclient.Schema, error)
	schemas    map[watchSchemaKey][]chunkclient.Column
	metadata   map[watchSchemaKey]watchSchemaMetadata
	projection watchSchemaKey
	claim      slotClaim
}

func (setup *watchSetup) rememberSchema(schema *chunkclient.Schema) {
	setup.projection = watchSchemaKey{schema.Epoch, schema.Version}
	cacheWatchSchema(setup.schemas, setup.metadata, setup.projection, schema.Columns, schemaMetadataOf(schema))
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
	setup := watchSetup{
		opening:  ctx,
		schemas:  map[watchSchemaKey][]chunkclient.Column{},
		metadata: map[watchSchemaKey]watchSchemaMetadata{},
	}
	setup.dial = func() (*chunkclient.Client, error) { return target.DialRelated(setup.opening, primary, login) }
	setup.lookup = func(describe *chunkclient.Client, rejoining bool) (*chunkclient.Schema, error) {
		var err error
		if describe == nil {
			describe, err = setup.dial()
			if err != nil {
				return nil, err
			}
			defer describe.Close()
		}
		var schema *chunkclient.Schema
		err = connect.Call(setup.opening, describe, func() error {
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
			for key, known := range setup.schemas {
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
	initialSchema := func(stream *chunkclient.Client) error {
		initial, err := setup.lookup(stream, false)
		if err != nil {
			return err
		}
		setup.rememberSchema(initial)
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
		watch.areas = &watchAreaInput{commands: readWatchAreaCommands(inputCtx, term.In)}
	}
	position := watch.after
	watch.delivered = &position
	watch.stderr = term.Out
	watch.moves = opts.Managed && watch.slot != ""
	if watch.moves && watch.member == "" {
		watch.acked = new(uint64)
	}
	var giveUp time.Time
	var loss error
	release := func() {}
	defer func() { release() }()
	reconnecting := false
	named := watch.columns
	var failedSlot error
	var failedPrimary connect.PrimaryLocation
	for attempt := 0; ; attempt++ {
		before, began := position, clock()
		err = nil
		if !giveUp.IsZero() {
			// A host that drops packets must not hold one attempt for longer
			// than the search can take.
			opening, cancel := context.WithDeadline(ctx, giveUp)
			setup.opening, release = opening, cancel
		}
		var stream *chunkclient.Client
		if target.Routed() {
			stream, primary, err = target.Open(setup.opening, login)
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
			if current, err = setup.lookup(stream, false); err != nil {
				err = &watchConnectionError{err}
			} else {
				setup.rememberSchema(current)
				watch.statement, named, err = renameWatchColumns(watch.statement, named, current)
			}
		}
		if err == nil {
			connection := watch
			connection.columns = named
			if watch.areas != nil {
				connection.statement = watch.areas.withCurrentArea(watch.statement, watch.initialArea)
			}
			if !target.Routed() {
				stream, err = setup.dial()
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
				err = setup.runWatchConnection(ctx, connection, stream, stdout)
				stream = nil // runWatchConnection closed it.
			}
		}
		if stream != nil {
			_ = stream.Close()
		}
		release()
		if err == nil || ctx.Err() != nil {
			return err
		}
		if setup.opening != ctx && setup.opening.Err() == context.DeadlineExceeded {
			err = loss // It says more than an attempt that was cut short.
		}
		setup.opening = ctx
		if watch.areas != nil && !watch.areas.coveredBy(position) && watchCanReconnect(err, target) {
			cut := watch.areas.cut
			return fmt.Errorf("WATCH AREA: disconnected before covering %s:%d, rebuild the affected areas: %w", cut.Epoch, cut.Revision, err)
		}
		// The slot is known to be there, so a leader that delivers it will come.
		moving := watch.moves && setup.attached
		slotFailed := !moving && (primary.Epoch != "" || primary.Identity != "") && watch.slot != "" && connect.HasServerReason(err, "INTERNAL", "slot_watch_failed")
		if watch.noReconnect || !slotFailed && !watchCanReconnect(err, target) && !(moving && slotCanMove(err)) {
			return err
		}
		if slotFailed {
			failedSlot, failedPrimary = err, primary
		}
		reconnecting = true
		if position != before {
			attempt = 0
		}
		if moving {
			// The same leader keeps the place of a lost member for one ACK
			// timeout, and an election takes longer than a few attempts.
			if attempt == 0 || giveUp.IsZero() || clock().Sub(began) > steadyWatch {
				attempt, giveUp = 0, clock().Add(slotMoveLimit+watch.memberReservation())
			}
			if clock().After(giveUp) {
				return fmt.Errorf("watch found no leader that delivers slot %s: %w", watch.slot, err)
			}
			loss = err
			// The next leader knows what was acknowledged.
			watch.statement = withoutAfter(watch.statement)
			if connect.SlotRetryPause(ctx, attempt, err) != nil {
				return nil
			}
			continue
		}
		if attempt >= connect.MaxRetries {
			if failedSlot != nil {
				return fmt.Errorf("watch could not confirm a new primary after %d reconnect attempts (%v): %w", connect.MaxRetries, err, failedSlot)
			}
			return fmt.Errorf("watch gave up after %d reconnect attempts: %w", connect.MaxRetries, err)
		}
		if watch.catalog {
			watch.statement = "WATCH CATALOG"
			watch.rebuildCatalog = true
		} else if position.Epoch != "" && watch.member == "" {
			watch.statement = resumeWatchStatement(watch.statement, position)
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

// slotCanMove reports an answer to WATCH SLOT, or the end of one, that another
// leader or a later attempt can change.
func slotCanMove(err error) bool {
	var lost *watchConnectionError
	var server *chunkclient.ServerError
	if !errors.As(err, &lost) || !errors.As(lost.error, &server) {
		return false
	}
	reason := server.Keys["reason"]
	switch server.Code {
	case "INTERNAL":
		return reason == "slot_watch_failed"
	case "OUTCOME_UNKNOWN":
		// The first owner of a slot is an entry of the log. Asking again for
		// the same watch changes nothing else.
		return server.Keys["stage"] == "replication_quorum"
	case "SLOT_BUSY":
		// The server can still hold the claim of the lost connection.
		return reason == "slot_attached" || reason == "takeover_pending" || reason == "member_busy" || reason == "group_full"
	}
	return server.RetryClass() == "backoff"
}

func (watch Options) memberReservation() time.Duration {
	if watch.member == "" {
		return 0
	}
	return watch.ackTimeout
}

func withoutAfter(statement string) string {
	words := strings.Fields(statement)
	for i, word := range words {
		if word == "AFTER" && i+2 < len(words) {
			if _, err := ParsePosition(words[i+1] + ":" + words[i+2]); err == nil {
				return strings.Join(append(words[:i], words[i+3:]...), " ")
			}
		}
	}
	return statement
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

func (setup *watchSetup) runWatchConnection(ctx context.Context, watch Options, stream *chunkclient.Client, stdout io.Writer) error {
	defer stream.Close()
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) {
		schema, err := setup.lookup(nil, false)
		var moved *connect.DiscoveryError
		if err != nil && (connect.TransportFailure(err) || errors.As(err, &moved)) {
			return nil, &watchConnectionError{err}
		}
		return schema, err
	}
	for rejoining := false; ; rejoining = true {
		position, reader, err := setup.startWatch(setup.opening, watch, stream, stdout, rejoining)
		if err != nil {
			return err
		}
		setup.opening = ctx
		if watch.moves && setup.attached && !rejoining {
			if err := printResumed(stdout, position, stream.Info(), watch.json); err != nil {
				return err
			}
		}
		setup.attached = true
		if watch.rebuildCatalog {
			if err := printCatalogPosition(stdout, "resync", position, watch.json); err != nil {
				return err
			}
			*watch.delivered = Position{}
		} else if !watch.catalog && watch.slot == "" && watch.delivered.Epoch == "" {
			*watch.delivered = position
		}
		err = consumeWatch(ctx, watch, reader, stdout, setup.schemas, fetch, setup.metadata)
		if !errors.Is(err, errWatchRebalance) {
			return err
		}
		if watch.noReconnect || ctx.Err() != nil {
			return nil
		}
		// The server returns this socket to ordinary requests after releasing
		// the old generation. Rejoin at the slot's saved partition positions.
		if len(watch.columns) != 0 {
			current, err := setup.lookup(stream, true)
			if err != nil {
				return &watchConnectionError{err}
			}
			setup.rememberSchema(current)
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
	if watch.stderr == nil {
		watch.stderr = io.Discard
	}
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	if len(contexts) > 0 {
		metadata = contexts[0]
	}
	done := make(chan struct{})
	stopped := make(chan error, 1)
	// Acknowledgements and UNWATCH share the writer. Keep pending state under
	// the same lock so cancellation flushes only changes printed beforehand.
	var sendMu sync.Mutex
	var pending, lastRevision, sentACKs uint64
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
		if watch.acked != nil {
			*watch.acked = max(*watch.acked, lastRevision)
		}
		sentACKs++
		pending = 0
		return nil
	}
	// A leader that has lost the last ACK sends its changes again.
	repeated := func(push chunkclient.Value) (bool, error) {
		if watch.acked == nil || len(push.Items) < 3 {
			return false, nil
		}
		kind := string(push.Items[0].Bulk)
		revision, err := push.Items[2].Uint64()
		if err != nil || kind != "change" && kind != "chunks" {
			return false, nil
		}
		sendMu.Lock()
		defer sendMu.Unlock()
		if revision > *watch.acked || ending {
			return false, nil
		}
		lastRevision = revision
		pending++
		return true, ackPending()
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
					output.PrintError(watch.stderr, command.err, watch.json)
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
			if errors.As(err, &server) && (server.Code == "INVALID_ARGUMENT" && !connect.IsLeaderRefusal(err) || server.AdmissionRefused()) {
				sendMu.Lock()
				if pendingArea != "" {
					if ctx.Err() == nil {
						output.PrintError(watch.stderr, err, watch.json)
					}
					finishArea()
					sendMu.Unlock()
					continue
				}
				// ACK success is silent. Only a previously sent ACK can be
				// refused here, and a later ACK covers the earlier output.
				if !ending && sentACKs > 0 && server.AdmissionRefused() {
					sentACKs--
					output.PrintError(watch.stderr, fmt.Errorf("ACK: %w", err), watch.json)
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
				if watch.areas.cut.Epoch == position.Epoch && position.Revision < watch.areas.cut.Revision {
					return errors.New("WATCH AREA: replacement position moved backwards, rebuild the affected areas")
				}
				watch.areas.cut = position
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
		if skip, err := repeated(push); err != nil {
			return &watchConnectionError{err}
		} else if skip {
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
				next := Position{Epoch: string(push.Items[1].Bulk), Revision: revision}
				if watch.moves && kind == "resync" && watch.acked != nil {
					*watch.acked = 0 // The slot repeats it until a later revision is acknowledged.
				}
				// A repeated change does not take back what was printed.
				if !watch.moves || kind == "resync" || next.Epoch != watch.delivered.Epoch || next.Revision > watch.delivered.Revision {
					*watch.delivered = next
				}
				if watch.areas != nil && (kind == "resync" || watch.areas.coveredBy(*watch.delivered)) {
					watch.areas.cut = Position{}
				}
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
