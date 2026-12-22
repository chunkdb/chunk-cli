package watch

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

func printReplicationEvent(w io.Writer, push chunkclient.Value, json bool) (Position, error) {
	if chunkclient.UnknownPush(push) {
		return Position{}, nil
	}
	items := push.Items
	if push.Kind != chunkclient.KindPush || len(items) == 0 || items[0].Kind != chunkclient.KindBulk {
		return Position{}, errors.New("WATCH REPLICATION: invalid push")
	}
	kind := string(items[0].Bulk)
	var position Position
	payload := chunkclient.Value{Kind: chunkclient.KindMap}
	if kind == "schema" {
		if len(items) < 2 {
			return position, errors.New("WATCH REPLICATION: invalid schema push")
		}
		epoch, revision, err := chunkclient.WatchPositionMap(items[1])
		if err != nil {
			return position, err
		}
		position = Position{epoch, revision}
		if payload.Map, err = replicationSchema(push, json); err != nil {
			return position, err
		}
	} else {
		if len(items) < 3 || items[1].Kind != chunkclient.KindBulk || !chunkclient.ValidEpoch(string(items[1].Bulk)) {
			return position, errors.New("WATCH REPLICATION: invalid position")
		}
		revision, err := items[2].Uint64()
		if err != nil {
			return position, err
		}
		position = Position{string(items[1].Bulk), revision}
		if payload.Map, err = replicationPayload(kind, revision, items[3:], json); err != nil {
			return position, err
		}
	}
	var err error
	if json {
		fields := output.OrderedMap{{Key: "type", Value: kind}, {Key: "position", Value: position}}
		fields = append(fields, output.JSONValue(payload, nil).(output.OrderedMap)...)
		err = output.WriteJSON(w, fields)
	} else {
		var out bytes.Buffer
		fmt.Fprintf(&out, "%s %s:%d\n", kind, position.Epoch, position.Revision)
		output.WriteHuman(&out, payload, "  ")
		var n int
		n, err = w.Write(out.Bytes())
		if err == nil && n != out.Len() {
			err = io.ErrShortWrite
		}
	}
	if err == nil && kind == "resync" {
		err = errors.New("WATCH REPLICATION: retained history is unavailable; rebuild the mirror from a new copy")
	}
	return position, err
}

func replicationPayload(kind string, revision uint64, fields []chunkclient.Value, json bool) ([]chunkclient.MapEntry, error) {
	var names []string
	switch kind {
	case "replication":
		names = []string{"commit_time_ms", "user", "schema_version", "chunks", "tag", "txn", "txn_tables"}
	case "collect":
		names = []string{"chunks"}
	case "compact":
		names = []string{"before"}
	case "progress":
	case "resync":
		names = []string{"parent_epoch", "fork_revision"}
	default:
		return nil, fmt.Errorf("WATCH REPLICATION: unexpected %q event", kind)
	}
	if len(fields) < len(names) {
		return nil, fmt.Errorf("WATCH REPLICATION: invalid %s push length", kind)
	}
	fields = fields[:len(names)]
	result := make([]chunkclient.MapEntry, len(fields))
	for i, name := range names {
		value := fields[i]
		var err error
		switch name {
		case "commit_time_ms", "schema_version", "before":
			_, err = value.Uint64()
		case "user":
			if value.Kind != chunkclient.KindNull && value.Kind != chunkclient.KindBulk {
				err = errors.New("expected a bulk string or null")
			}
		case "chunks":
			value, err = replicationChunks(kind, revision, value, json)
		case "tag":
			value, err = replicationBytes(value, json)
		case "txn":
			if value.Kind != chunkclient.KindNull {
				_, err = value.Uint64()
			}
		case "txn_tables":
			if value.Kind != chunkclient.KindNull {
				value.Items, err = transactionTables(fields[i-1], value)
			}
		case "parent_epoch":
			if value.Kind != chunkclient.KindNull && (value.Kind != chunkclient.KindBulk || !chunkclient.ValidEpoch(string(value.Bulk))) {
				err = errors.New("expected an epoch or null")
			}
		case "fork_revision":
			if (value.Kind == chunkclient.KindNull) != (fields[0].Kind == chunkclient.KindNull) {
				err = errors.New("incomplete lineage")
			} else if value.Kind != chunkclient.KindNull {
				_, err = value.Uint64()
			}
		}
		if err != nil {
			return nil, fmt.Errorf("WATCH REPLICATION: invalid %s %s: %w", kind, name, err)
		}
		result[i] = chunkclient.MapEntry{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(name)}, Value: value}
	}
	return result, nil
}

func replicationChunks(kind string, revision uint64, chunks chunkclient.Value, json bool) (chunkclient.Value, error) {
	if chunks.Kind != chunkclient.KindArray {
		return chunks, errors.New("expected an array")
	}
	trailing := 3 // version, kind, data
	if kind == "collect" {
		trailing = 2 // version, commit_time_ms
	}
	chunks.Items = append([]chunkclient.Value(nil), chunks.Items...)
	dims := 0
	for i, chunk := range chunks.Items {
		axes := len(chunk.Items) - trailing
		if chunk.Kind != chunkclient.KindArray || axes != 2 && axes != 3 || dims != 0 && axes != dims {
			return chunks, errors.New("invalid chunk dimensions")
		}
		dims = axes
		for _, coord := range chunk.Items[:dims] {
			if _, err := coord.Int64(); err != nil {
				return chunks, err
			}
		}
		version, err := chunk.Items[dims].Uint64()
		if err != nil {
			return chunks, err
		}
		if kind == "collect" {
			if _, err := chunk.Items[dims+1].Uint64(); err != nil {
				return chunks, err
			}
			continue
		}
		if version != revision || chunk.Items[dims+1].Kind != chunkclient.KindBulk {
			return chunks, errors.New("invalid chunk version or kind")
		}
		data := chunk.Items[dims+2]
		switch string(chunk.Items[dims+1].Bulk) {
		case "form":
			data, err = replicationBytes(data, json)
		case "rows":
			data, err = replicationRows(data, dims, json)
		default:
			err = errors.New("unknown replication chunk kind")
		}
		if err != nil {
			return chunks, err
		}
		chunk.Items = append([]chunkclient.Value(nil), chunk.Items...)
		chunk.Items[dims+2] = data
		chunks.Items[i] = chunk
	}
	return chunks, nil
}

func replicationRows(data chunkclient.Value, dims int, json bool) (chunkclient.Value, error) {
	if data.Kind != chunkclient.KindArray || len(data.Items) != 2 || data.Items[0].Kind != chunkclient.KindArray {
		return data, errors.New("expected block rows and a chunk row")
	}
	blocks := data.Items[0]
	blocks.Items = append([]chunkclient.Value(nil), blocks.Items...)
	for i, block := range blocks.Items {
		if block.Kind != chunkclient.KindArray || len(block.Items) != dims+1 {
			return data, errors.New("invalid block dimensions")
		}
		for _, coord := range block.Items[:dims] {
			if _, err := coord.Int64(); err != nil {
				return data, err
			}
		}
		row, err := replicationRow(block.Items[dims], json)
		if err != nil {
			return data, err
		}
		block.Items = append([]chunkclient.Value(nil), block.Items...)
		block.Items[dims] = row
		blocks.Items[i] = block
	}
	chunkRow, err := replicationRow(data.Items[1], json)
	if err != nil {
		return data, err
	}
	data.Items = []chunkclient.Value{blocks, chunkRow}
	return data, nil
}

func replicationRow(row chunkclient.Value, json bool) (chunkclient.Value, error) {
	if row.Kind == chunkclient.KindNull {
		return row, nil
	}
	if row.Kind != chunkclient.KindArray {
		return row, errors.New("expected a parameter row or null")
	}
	row.Items = append([]chunkclient.Value(nil), row.Items...)
	for i, value := range row.Items {
		encoded, err := replicationBytes(value, json)
		if err != nil {
			return row, err
		}
		row.Items[i] = encoded
	}
	return row, nil
}

func replicationBytes(value chunkclient.Value, json bool) (chunkclient.Value, error) {
	switch value.Kind {
	case chunkclient.KindNull:
		return value, nil
	case chunkclient.KindBulk:
		if json {
			return chunkclient.Value{Kind: chunkclient.KindSimple, Text: hex.EncodeToString(value.Bulk)}, nil
		}
		return chunkclient.Value{Kind: chunkclient.KindSimple, Text: output.HexLiteral(value.Bulk)}, nil
	default:
		return value, errors.New("expected parameter bytes or null")
	}
}

func replicationSchema(push chunkclient.Value, json bool) ([]chunkclient.MapEntry, error) {
	normalized, metadata, err := normalizeSchemaPush(push)
	if err != nil {
		return nil, err
	}
	if _, err := normalized.Items[3].Uint64(); err != nil {
		return nil, err
	}
	columns, err := chunkclient.ParseColumns(normalized.Items[4])
	if err != nil {
		return nil, err
	}
	schema := push.Items[1]
	if err := output.ValidateSchema("WATCH REPLICATION", schema,
		&chunkclient.Schema{Columns: columns, ChunkColumns: metadata.chunkColumns}); err != nil {
		return nil, err
	}
	checks, _ := schema.Lookup("checks")
	steps, _ := schema.Lookup("step")
	if checks.Kind != chunkclient.KindArray || steps.Kind != chunkclient.KindArray {
		return nil, errors.New("WATCH REPLICATION: schema requires checks and step arrays")
	}
	for _, check := range checks.Items {
		if !replicationCheck(check) {
			return nil, errors.New("WATCH REPLICATION: invalid schema check")
		}
	}
	steps.Items = append([]chunkclient.Value(nil), steps.Items...)
	for i, step := range steps.Items {
		kind, _ := step.Lookup("kind")
		if step.Kind != chunkclient.KindMap || kind.Kind != chunkclient.KindBulk {
			return nil, errors.New("WATCH REPLICATION: invalid schema step")
		}
		switch string(kind.Bulk) {
		case "add_check", "drop_check":
			check, _ := step.Lookup("check")
			if !replicationCheck(check) {
				return nil, errors.New("WATCH REPLICATION: invalid schema step check")
			}
		case "retype", "chunk_retype", "add", "chunk_add", "drop", "chunk_drop",
			"rename", "chunk_rename", "attributes", "chunk_attributes":
			steps.Items[i], err = replicationColumnStep(step, string(kind.Bulk), json)
			if err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("WATCH REPLICATION: unknown schema step kind")
		}
	}
	result := make([]chunkclient.MapEntry, 0, len(schema.Map))
	for _, field := range schema.Map {
		switch string(field.Key.Bulk) {
		case "epoch", "revision":
			continue
		case "columns":
			field.Value = replicationColumnDefaults(field.Value, columns, json)
		case "chunk_columns":
			field.Value = replicationColumnDefaults(field.Value, metadata.chunkColumns, json)
		case "step":
			field.Value = steps
		case "block_schema", "chunk_schema":
			if field.Value, err = replicationBytes(field.Value, json); err != nil {
				return nil, fmt.Errorf("WATCH REPLICATION: invalid %s: %w", field.Key.Bulk, err)
			}
		}
		result = append(result, field)
	}
	return result, nil
}

// The column maps use typed reply values. Only step defaults and mutation
// rows use parameter encoding.
func replicationColumnDefaults(value chunkclient.Value, columns []chunkclient.Column, json bool) chunkclient.Value {
	value.Items = append([]chunkclient.Value(nil), value.Items...)
	for i, column := range columns {
		if column.Default.Kind != chunkclient.KindBulk || column.HasCommitTimeDefault() {
			continue
		}
		row := value.Items[i]
		row.Map = append([]chunkclient.MapEntry(nil), row.Map...)
		for j, field := range row.Map {
			if string(field.Key.Bulk) != "default" {
				continue
			}
			text := output.FormatValue(column.Default, &column.Type)
			if json {
				text = output.JSONValue(column.Default, &column.Type).(string)
			}
			row.Map[j].Value = chunkclient.Value{Kind: chunkclient.KindSimple, Text: text}
			break
		}
		value.Items[i] = row
	}
	return value
}

func replicationCheck(check chunkclient.Value) bool {
	name, _ := check.Lookup("name")
	expression, _ := check.Lookup("expression")
	return check.Kind == chunkclient.KindMap && name.Kind == chunkclient.KindBulk && expression.Kind == chunkclient.KindBulk
}

func replicationColumnStep(step chunkclient.Value, kind string, json bool) (chunkclient.Value, error) {
	id, _ := step.Lookup("column_id")
	if _, err := id.Uint64(); err != nil {
		return step, fmt.Errorf("WATCH REPLICATION: invalid schema step column_id: %w", err)
	}
	if kind == "retype" || kind == "chunk_retype" {
		conversion, _ := step.Lookup("conversion")
		if conversion.Kind != chunkclient.KindBulk {
			return step, errors.New("WATCH REPLICATION: missing schema step conversion")
		}
		switch string(conversion.Bulk) {
		case "exact", "clamp", "default", "truncate":
		default:
			return step, errors.New("WATCH REPLICATION: invalid schema step conversion")
		}
	}
	value, _ := step.Lookup("default")
	encoded, err := replicationBytes(value, json)
	if err != nil {
		return step, fmt.Errorf("WATCH REPLICATION: invalid schema step default: %w", err)
	}
	step.Map = append([]chunkclient.MapEntry(nil), step.Map...)
	for i, field := range step.Map {
		if field.Key.Kind != chunkclient.KindBulk {
			return step, errors.New("WATCH REPLICATION: expected a bulk string schema step key")
		}
		if string(field.Key.Bulk) == "default" {
			step.Map[i].Value = encoded
		}
	}
	return step, nil
}
