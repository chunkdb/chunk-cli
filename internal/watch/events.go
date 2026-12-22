package watch

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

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
	values := output.OrderedMap{}
	literals := make([]string, len(columns))
	for i, column := range columns {
		v := row.Items[i]
		if err := output.ValidateColumnValue(v, column); err != nil {
			return nil, "", err
		}
		values = append(values, output.Field{Key: column.Name, Value: output.JSONValue(v, &column.Type)})
		literals[i] = column.Name + " = " + output.FormatValue(v, &column.Type)
	}
	return values, "{" + strings.Join(literals, ", ") + "}", nil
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
	position, err := ParsePosition(fmt.Sprintf("%s:%d", epoch, revision))
	if err != nil {
		return err
	}
	fields := output.OrderedMap{{Key: "type", Value: kind}, {Key: "position", Value: position}}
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
		fields = append(fields, output.Field{Key: "parent_epoch", Value: parent}, output.Field{Key: "fork_revision", Value: fork})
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
		if err := output.ValidateColumnDefaults("WATCH", columns, true); err != nil {
			return err
		}
		key := watchSchemaKey{position.Epoch, version}
		cacheWatchSchema(schemas, metadata, key, columns, schemaMetadata)
		if json {
			fields = append(fields, output.Field{Key: "version", Value: version}, output.Field{Key: "columns", Value: output.SchemaColumnsJSON(items[4], columns)})
		}
		fields = append(fields, output.Field{Key: "dims", Value: schemaMetadata.dims})
		fields = append(fields, output.Field{Key: "chunk_columns", Value: columnsJSON(schemaMetadata.chunkColumns)})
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
			cacheWatchSchema(schemas, metadata, key, columns, schemaMetadataOf(schema))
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
			fields = append(fields, output.Field{Key: "commit_time_ms", Value: timestamp}, output.Field{Key: "user", Value: user}, output.Field{Key: "schema_version", Value: version}, output.Field{Key: "chunks", Value: chunks}, output.Field{Key: "tag", Value: tag}, output.Field{Key: "txn", Value: txn})
			trailer, err := watchTrailer(&out, items, 9)
			if err != nil {
				return err
			}
			fields = append(fields, trailer...)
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
			blockFields := output.OrderedMap{{Key: "x", Value: x}, {Key: "y", Value: y}}
			coordinateText := xText + " " + yText
			if info.dims == 3 {
				z, zText, err := watchCoordinate(block.Items[2])
				if err != nil {
					return err
				}
				blockFields = append(blockFields, output.Field{Key: "z", Value: z})
				coordinateText += " " + zText
			}
			blocks = append(blocks, append(blockFields, output.Field{Key: "before", Value: before}, output.Field{Key: "after", Value: after}))
			fmt.Fprintf(&out, "  block %s: %s -> %s\n", coordinateText, beforeText, afterText)
		}
		fields = append(fields, output.Field{Key: "commit_time_ms", Value: timestamp}, output.Field{Key: "user", Value: user}, output.Field{Key: "schema_version", Value: version}, output.Field{Key: "blocks", Value: blocks})
		changes := []any{}
		if len(items) >= 10 {
			changes, err = chunkChangesJSON(&out, items[9], info)
			if err != nil {
				return err
			}
		}
		fields = append(fields, output.Field{Key: "tag", Value: tag}, output.Field{Key: "txn", Value: txn}, output.Field{Key: "chunk_changes", Value: changes})
		trailer, err := watchTrailer(&out, items, 10)
		if err != nil {
			return err
		}
		fields = append(fields, trailer...)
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
		inventory, err := catalogInventory(&out, items[7:])
		if err != nil {
			return err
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
				words = append(words, output.FormatValue(value, nil))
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
				if err := output.ValidateSchema("WATCH CATALOG", data, schema); err != nil {
					return err
				}
			}
			if json {
				record := output.JSONValue(event, nil).(output.OrderedMap)
				if schema != nil {
					for i := range record {
						if record[i].Key == "data" {
							record[i].Value = output.SchemaJSON(data, schema)
						}
					}
				}
				events = append(events, record)
			}
			fmt.Fprintf(&out, "  %s\n", strings.Join(words, " "))
			if schema != nil {
				output.PrintIndexes(&out, schema.Indexes, "    ")
			}
		}
		fields = append(fields, output.Field{Key: "commit_time_ms", Value: timestamp}, output.Field{Key: "user", Value: user}, output.Field{Key: "events", Value: events}, output.Field{Key: "txn", Value: txn})
		fields = append(fields, inventory...)
	default:
		return fmt.Errorf("WATCH: unknown event %q", kind)
	}
	if json {
		return output.WriteJSON(w, fields)
	}
	n, err := w.Write(out.Bytes())
	if err == nil && n != out.Len() {
		return io.ErrShortWrite
	}
	return err
}

// areaFlags collects repeated --area values as decimal bounds.

// watchTrailer reads the messages and txn_tables that end a change or chunks
// push. A cross-table transaction always sends both, the messages perhaps empty.
func watchTrailer(out *bytes.Buffer, push []chunkclient.Value, index int) (output.OrderedMap, error) {
	if len(push) < 9 {
		return nil, nil
	}
	var fields output.OrderedMap
	messages, err := watchMessages(out, push, index)
	if err != nil {
		return nil, err
	}
	if len(messages) != 0 {
		fields = append(fields, output.Field{Key: "messages", Value: messages})
	}
	var tables []chunkclient.Value
	if len(push) > index+1 {
		if tables, err = transactionTables(push[8], push[index+1]); err != nil {
			return nil, fmt.Errorf("WATCH: invalid txn_tables: %w", err)
		}
	}
	if push[8].Kind != chunkclient.KindNull {
		fmt.Fprintf(out, "  txn = %s\n", push[8].Text)
	}
	if len(tables) != 0 {
		list := make([]any, len(tables))
		for i, table := range tables {
			list[i] = output.JSONValue(table, nil)
			fmt.Fprintf(out, "  txn table %s epoch %s\n", table.Map[0].Value.Bulk, table.Map[1].Value.Bulk)
		}
		fields = append(fields, output.Field{Key: "txn_tables", Value: list})
	}
	return fields, nil
}

// transactionTables turns the [table, epoch] pairs of a push into maps.
func transactionTables(txn, tables chunkclient.Value) ([]chunkclient.Value, error) {
	if tables.Kind == chunkclient.KindNull {
		return nil, nil
	}
	if tables.Kind != chunkclient.KindArray || txn.Kind == chunkclient.KindNull {
		return nil, errors.New("expected table and epoch pairs of a transaction")
	}
	result := make([]chunkclient.Value, len(tables.Items))
	for i, pair := range tables.Items {
		if pair.Kind != chunkclient.KindArray || len(pair.Items) != 2 || pair.Items[0].Kind != chunkclient.KindBulk ||
			pair.Items[1].Kind != chunkclient.KindBulk || !chunkclient.ValidEpoch(string(pair.Items[1].Bulk)) {
			return nil, errors.New("expected table and epoch pairs of a transaction")
		}
		key := func(name string) chunkclient.Value {
			return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(name)}
		}
		result[i] = chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{
			{Key: key("table"), Value: pair.Items[0]}, {Key: key("epoch"), Value: pair.Items[1]}}}
	}
	return result, nil
}

func watchMessages(out *bytes.Buffer, push []chunkclient.Value, index int) ([]any, error) {
	if len(push) <= index {
		return nil, nil
	}
	messages := push[index]
	if messages.Kind != chunkclient.KindArray || len(messages.Items) == 0 && len(push) == index+1 {
		return nil, errors.New("WATCH: invalid messages")
	}
	result := make([]any, 0, len(messages.Items))
	for _, pair := range messages.Items {
		if pair.Kind != chunkclient.KindArray || len(pair.Items) != 2 ||
			pair.Items[0].Kind != chunkclient.KindBulk || !chunkclient.ValidFeedChannel(pair.Items[0].Bulk) ||
			pair.Items[1].Kind != chunkclient.KindBulk || len(pair.Items[1].Bulk) > write.MaxMessageBytes {
			return nil, errors.New("WATCH: invalid message")
		}
		channel, payload := pair.Items[0], pair.Items[1]
		fmt.Fprintf(out, "  message %s: %s\n", channel.Bulk, output.HexLiteral(payload.Bulk))
		typ := chunkclient.ColumnType{Kind: chunkclient.ColumnBytes}
		result = append(result, output.OrderedMap{{Key: "channel", Value: string(channel.Bulk)}, {Key: "message", Value: output.JSONValue(payload, &typ)}})
	}
	return result, nil
}

// watchSchemaKey identifies a layout within its table incarnation. Empty
// epoch is reserved for explicitly legacy descriptions without identity.
type watchSchemaKey struct {
	epoch   string
	version uint64
}

// Keep recent layouts for replay. On a miss, the event decoder requires
// DESCRIBE to match the requested epoch and version before printing a row.
const watchSchemaLimit = 8

func cacheWatchSchema(schemas map[watchSchemaKey][]chunkclient.Column, metadata map[watchSchemaKey]watchSchemaMetadata, key watchSchemaKey, columns []chunkclient.Column, info watchSchemaMetadata) {
	if _, known := schemas[key]; !known && len(schemas) >= watchSchemaLimit {
		var oldest watchSchemaKey
		first := true
		for candidate := range schemas {
			if candidate.epoch != key.epoch {
				oldest = candidate
				break
			}
			if first || candidate.version < oldest.version {
				oldest, first = candidate, false
			}
		}
		delete(schemas, oldest)
		delete(metadata, oldest)
	}
	schemas[key], metadata[key] = columns, info
}

func schemaMetadataOf(schema *chunkclient.Schema) watchSchemaMetadata {
	dims := schema.Dims
	if dims == 0 {
		dims = 2
	} // Legacy descriptions omit dimensions.
	return watchSchemaMetadata{dims: dims, chunkColumns: schema.ChunkColumns}
}

type watchSchemaMetadata struct {
	dims         int
	chunkColumns []chunkclient.Column
}

func normalizeSchemaPush(push chunkclient.Value) (chunkclient.Value, watchSchemaMetadata, error) {
	metadata := watchSchemaMetadata{dims: 2}
	if len(push.Items) < 2 || push.Items[1].Kind != chunkclient.KindMap {
		return push, metadata, nil
	}
	m := push.Items[1]
	known := map[string]chunkclient.Value{}
	for _, key := range []string{"epoch", "revision", "schema_version", "dims", "columns", "chunk_columns"} {
		value, found := m.Lookup(key)
		if !found {
			return push, metadata, fmt.Errorf("WATCH: schema has no %s", key)
		}
		known[key] = value
	}
	dims, err := known["dims"].Uint64()
	switch {
	case err == nil && dims == 2:
		metadata.dims = 2
	case err == nil && dims == 3:
		metadata.dims = 3
	default:
		return push, metadata, errors.New("WATCH: invalid schema dimensions")
	}
	metadata.chunkColumns, err = chunkclient.ParseColumns(known["chunk_columns"])
	if err != nil {
		return push, metadata, err
	}
	push.Items = []chunkclient.Value{push.Items[0], known["epoch"], known["revision"], known["schema_version"], known["columns"]}
	return push, metadata, nil
}

func nullableTxn(value chunkclient.Value) (any, error) {
	if value.Kind == chunkclient.KindNull {
		return nil, nil
	}
	n, err := value.Uint64()
	if err != nil {
		return nil, errors.New("WATCH: invalid transaction id")
	}
	return n, nil
}

func nullableTag(value chunkclient.Value) (any, error) {
	if value.Kind == chunkclient.KindNull {
		return nil, nil
	}
	if value.Kind != chunkclient.KindBulk || len(value.Bulk) > write.MaxTagBytes {
		return nil, errors.New("WATCH: invalid tag")
	}
	typ := chunkclient.ColumnType{Kind: chunkclient.ColumnBytes}
	return output.JSONValue(value, &typ), nil
}

func printChunkPush(out *bytes.Buffer, entries chunkclient.Value, dims int) ([]any, error) {
	if entries.Kind != chunkclient.KindArray {
		return nil, errors.New("WATCH: invalid chunks")
	}
	result := make([]any, 0, len(entries.Items))
	for _, entry := range entries.Items {
		if entry.Kind != chunkclient.KindArray || len(entry.Items) < dims+2 {
			return nil, errors.New("WATCH: invalid chunk entry")
		}
		fields := output.OrderedMap{}
		fmt.Fprint(out, "  chunk")
		for axis, key := range []string{"cx", "cy", "cz"}[:dims] {
			coordinate, err := entry.Items[axis].Int64()
			if err != nil {
				return nil, errors.New("WATCH: invalid chunk coordinate")
			}
			fields = append(fields, output.Field{Key: key, Value: coordinate})
			fmt.Fprintf(out, " %d", coordinate)
		}
		version, err := entry.Items[dims].Uint64()
		if err != nil {
			return nil, errors.New("WATCH: invalid chunk version")
		}
		form := entry.Items[dims+1]
		if form.Kind != chunkclient.KindBulk && form.Kind != chunkclient.KindNull {
			return nil, errors.New("WATCH: invalid chunk form")
		}
		typ := chunkclient.ColumnType{Kind: chunkclient.ColumnBytes}
		fields = append(fields, output.Field{Key: "version", Value: version}, output.Field{Key: "form", Value: output.JSONValue(form, &typ)})
		fmt.Fprintf(out, " version %d form %s\n", version, output.FormatValue(form, &typ))
		result = append(result, fields)
	}
	return result, nil
}

func chunkChangesJSON(out *bytes.Buffer, entries chunkclient.Value, metadata watchSchemaMetadata) ([]any, error) {
	if entries.Kind != chunkclient.KindArray {
		return nil, errors.New("WATCH: invalid chunk changes")
	}
	result := make([]any, 0, len(entries.Items))
	for _, entry := range entries.Items {
		if entry.Kind != chunkclient.KindArray || len(entry.Items) < metadata.dims+2 {
			return nil, errors.New("WATCH: invalid chunk change")
		}
		fields := output.OrderedMap{}
		var coordinateText bytes.Buffer
		for axis, key := range []string{"cx", "cy", "cz"}[:metadata.dims] {
			coordinate, err := entry.Items[axis].Int64()
			if err != nil {
				return nil, errors.New("WATCH: invalid chunk-change coordinate")
			}
			fields = append(fields, output.Field{Key: key, Value: coordinate})
			fmt.Fprintf(&coordinateText, " %d", coordinate)
		}
		before, beforeText, err := watchRow(entry.Items[metadata.dims], metadata.chunkColumns)
		if err != nil {
			return nil, err
		}
		after, afterText, err := watchRow(entry.Items[metadata.dims+1], metadata.chunkColumns)
		if err != nil {
			return nil, err
		}
		result = append(result, append(fields, output.Field{Key: "before", Value: before}, output.Field{Key: "after", Value: after}))
		fmt.Fprintf(out, "  chunk metadata%s: %s -> %s\n", coordinateText.String(), beforeText, afterText)
	}
	return result, nil
}

func columnsJSON(columns []chunkclient.Column) []any {
	result := make([]any, 0, len(columns))
	for _, column := range columns {
		result = append(result, output.OrderedMap{{Key: "id", Value: column.ID}, {Key: "name", Value: column.Name}, {Key: "type", Value: column.Type.String()}, {Key: "null", Value: column.Null}, {Key: "required", Value: column.Required}, {Key: "default", Value: output.JSONValue(column.Default, &column.Type)}})
	}
	return result
}
