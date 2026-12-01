package read

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

// A point list has uniform two- or three-axis coordinates. Only the count is
// kept because the reply identifies points by position in the request.
func countBlockPoints(tokens []string) int {
	count, dims := 0, 0
	for len(tokens) != 0 {
		end := 3
		if len(tokens) > end && tokens[end] != ")" {
			end++
		}
		if len(tokens) <= end || tokens[0] != "(" || tokens[end] != ")" || dims != 0 && dims != end-1 {
			return 0
		}
		dims = end - 1
		for _, coordinate := range tokens[1:end] {
			if _, err := strconv.ParseInt(coordinate, 10, 64); err != nil {
				return 0
			}
		}
		count++
		tokens = tokens[end+1:]
		if len(tokens) == 0 {
			break
		}
		if len(tokens) == 1 || tokens[0] != "," {
			return 0
		}
		tokens = tokens[1:]
	}
	return count
}

func printBlockPoints(w io.Writer, schema *chunkclient.Schema, info Info, reply chunkclient.Value, opts Options) error {
	var schemaVersion uint64
	if info.withSchema {
		if reply.Kind != chunkclient.KindArray || len(reply.Items) != 2 {
			return fmt.Errorf("GET BLOCKS: expected schema version and entries")
		}
		var err error
		schemaVersion, err = reply.Items[0].Uint64()
		if err != nil {
			return fmt.Errorf("GET BLOCKS: invalid schema version: %w", err)
		}
		if schemaVersion != schema.Version {
			return chunkclient.NewSchemaMismatch(schema.Table, schema.Version, schemaVersion)
		}
		reply = reply.Items[1]
	}
	if reply.Kind != chunkclient.KindArray || len(reply.Items) != info.pointCount {
		return fmt.Errorf("GET BLOCKS: expected %d point entries", info.pointCount)
	}
	columns, err := output.BlockColumns(schema, info.Columns)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	var entries []any
	if opts.JSON {
		entries = make([]any, len(reply.Items))
	} else if info.withSchema {
		fmt.Fprintf(&out, "schema_version = %d\n", schemaVersion)
	}
	for i, row := range reply.Items {
		var version chunkclient.Value
		if info.withVersion {
			if row.Kind != chunkclient.KindArray || len(row.Items) != 2 {
				return fmt.Errorf("GET BLOCKS: point %d needs a version and row", i+1)
			}
			version, row = row.Items[0], row.Items[1]
			if version.Kind != chunkclient.KindNull {
				if _, err := version.Uint64(); err != nil {
					return fmt.Errorf("GET BLOCKS: invalid version for point %d: %w", i+1, err)
				}
			}
		}
		if row.Kind != chunkclient.KindNull {
			if row.Kind != chunkclient.KindArray || len(row.Items) != len(columns) {
				return fmt.Errorf("GET BLOCKS: point %d does not match its columns", i+1)
			}
			for j, column := range columns {
				if err := output.ValidateColumnValue(row.Items[j], column); err != nil {
					return fmt.Errorf("GET BLOCKS: point %d: %w", i+1, err)
				}
			}
		}
		if opts.JSON {
			var values any
			if row.Kind != chunkclient.KindNull {
				typed := make([]any, len(columns))
				for j, column := range columns {
					typed[j] = output.JSONValue(row.Items[j], &column.Type)
				}
				values = typed
			}
			if info.withVersion {
				values = []any{output.JSONValue(version, nil), values}
			}
			entries[i] = values
		} else {
			values := "NULL"
			if row.Kind != chunkclient.KindNull {
				literals := make([]string, len(columns))
				for j, column := range columns {
					literals[j] = output.FormatValue(row.Items[j], &column.Type)
				}
				values = "[" + strings.Join(literals, ", ") + "]"
			}
			if info.withVersion {
				fmt.Fprintf(&out, "%d) [%s, %s]\n", i+1, output.FormatValue(version, nil), values)
			} else {
				fmt.Fprintf(&out, "%d) %s\n", i+1, values)
			}
		}
	}
	if opts.JSON {
		if info.withSchema {
			return output.WriteJSON(w, []any{schemaVersion, entries})
		}
		return output.WriteJSON(w, entries)
	}
	_, err = w.Write(out.Bytes())
	return err
}
