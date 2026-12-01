package read

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

const maxBlockLookupRows = 1024

func classifyBlockValues(tokens []string) Info {
	if len(tokens) < 5 {
		return Info{}
	}
	info := Info{Kind: statementGetBlockValues, Table: tokens[3], lookupLimit: maxBlockLookupRows}
	var where, limit, after bool
	for i := 4; i < len(tokens); {
		switch {
		case cql.TokenIs(tokens, i, "COLUMNS") && info.Columns == nil:
			start := i + 1
			i = start
			for i < len(tokens) {
				i++
				if i == len(tokens) || tokens[i] != "," {
					break
				}
				i++
			}
			var ok bool
			info.Columns, ok = readColumnNames(tokens[start:i])
			if !ok {
				return Info{}
			}
		case cql.TokenIs(tokens, i, "WHERE") && !where && i+1 < len(tokens):
			where = true
			i = conditionEnd(tokens, i+1, blockLookupOptionAt)
		case cql.TokenIs(tokens, i, "LIMIT") && !limit && i+1 < len(tokens):
			n, err := strconv.ParseUint(tokens[i+1], 10, 64)
			if err != nil || n == 0 || n > maxBlockLookupRows {
				return Info{}
			}
			info.lookupLimit, limit = n, true
			i += 2
		case cql.TokenIs(tokens, i, "AFTER") && !after && i+1 < len(tokens) &&
			len(tokens[i+1]) >= 2 && strings.HasPrefix(tokens[i+1], "'") && strings.HasSuffix(tokens[i+1], "'"):
			after = true
			i += 2
		case cql.TokenIs(tokens, i, "ALLOW") && cql.TokenIs(tokens, i+1, "SCAN") && !info.allowScan:
			info.allowScan = true
			i += 2
		default:
			return Info{}
		}
	}
	if !where {
		return Info{}
	}
	return info
}

func blockLookupOptionAt(tokens []string, i int) bool {
	return cql.TokenIs(tokens, i, "COLUMNS") || cql.TokenIs(tokens, i, "WHERE") ||
		cql.TokenIs(tokens, i, "LIMIT") || cql.TokenIs(tokens, i, "AFTER") ||
		cql.TokenIs(tokens, i, "ALLOW") && cql.TokenIs(tokens, i+1, "SCAN")
}

func printBlockValues(w io.Writer, schema *chunkclient.Schema, info Info, reply chunkclient.Value, opts Options) error {
	var rows, more, after chunkclient.Value
	for _, entry := range reply.Map {
		key := output.FormatValue(entry.Key, nil)
		var field *chunkclient.Value
		switch key {
		case "rows":
			field = &rows
		case "more":
			field = &more
		case "after":
			field = &after
		default:
			continue
		}
		if field.Kind != 0 {
			return fmt.Errorf("GET BLOCKS: duplicate %s in value lookup page", key)
		}
		*field = entry.Value
	}
	if reply.Kind != chunkclient.KindMap || rows.Kind != chunkclient.KindArray || uint64(len(rows.Items)) > info.lookupLimit ||
		more.Kind != chunkclient.KindBool ||
		more.Bool && (after.Kind != chunkclient.KindBulk || len(after.Bulk) == 0 || !output.Printable(after.Bulk, false)) ||
		!more.Bool && after.Kind != chunkclient.KindNull {
		return fmt.Errorf("GET BLOCKS: invalid rows, more or after in value lookup page")
	}
	columns, err := output.BlockColumns(schema, info.Columns)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	var entries []any
	if opts.JSON {
		entries = make([]any, len(rows.Items))
	}
	width := schema.Dims + len(columns)
	for i, row := range rows.Items {
		if row.Kind != chunkclient.KindArray || len(row.Items) < width {
			return fmt.Errorf("GET BLOCKS: row %d does not match its dimensions and columns", i+1)
		}
		var values []any
		var literals []string
		if opts.JSON {
			values = make([]any, width)
		} else {
			literals = make([]string, width)
		}
		for axis, value := range row.Items[:schema.Dims] {
			coordinate, err := value.Int64()
			if err != nil {
				return fmt.Errorf("GET BLOCKS: row %d has an invalid coordinate: %w", i+1, err)
			}
			if opts.JSON {
				values[axis] = coordinate
			} else {
				literals[axis] = value.Text
			}
		}
		for j, column := range columns {
			index := schema.Dims + j
			value := row.Items[index]
			if err := output.ValidateColumnValue(value, column); err != nil {
				return fmt.Errorf("GET BLOCKS: row %d: %w", i+1, err)
			}
			if opts.JSON {
				values[index] = output.JSONValue(value, &column.Type)
			} else {
				literals[index] = output.FormatValue(value, &column.Type)
			}
		}
		if opts.JSON {
			entries[i] = values
		} else {
			fmt.Fprintf(&out, "%d) [%s]\n", i+1, strings.Join(literals, ", "))
		}
	}
	if opts.JSON {
		fields := make(output.OrderedMap, 0, len(reply.Map))
		for _, entry := range reply.Map {
			key := output.FormatValue(entry.Key, nil)
			if key == "rows" {
				fields = append(fields, output.Field{Key: key, Value: entries})
			} else {
				fields = append(fields, output.Field{Key: key, Value: output.JSONValue(entry.Value, nil)})
			}
		}
		return output.WriteJSON(w, fields)
	}
	cursor := "NULL"
	if more.Bool {
		cursor = output.TextLiteral(after.Bulk)
	}
	fmt.Fprintf(&out, "more = %t\nafter = %s\n", more.Bool, cursor)
	_, err = out.WriteTo(w)
	return err
}
