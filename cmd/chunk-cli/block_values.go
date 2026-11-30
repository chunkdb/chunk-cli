package main

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

const maxBlockLookupRows = 1024

func classifyBlockValues(tokens []string) statementInfo {
	if len(tokens) < 5 {
		return statementInfo{}
	}
	info := statementInfo{kind: statementGetBlockValues, table: tokens[3], lookupLimit: maxBlockLookupRows}
	var where, limit, after bool
	for i := 4; i < len(tokens); {
		switch {
		case tokenIs(tokens, i, "COLUMNS") && info.columns == nil:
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
			info.columns, ok = readColumnNames(tokens[start:i])
			if !ok {
				return statementInfo{}
			}
		case tokenIs(tokens, i, "WHERE") && !where && i+1 < len(tokens):
			where = true
			i = conditionEnd(tokens, i+1, blockLookupOptionAt)
		case tokenIs(tokens, i, "LIMIT") && !limit && i+1 < len(tokens):
			n, err := strconv.ParseUint(tokens[i+1], 10, 64)
			if err != nil || n == 0 || n > maxBlockLookupRows {
				return statementInfo{}
			}
			info.lookupLimit, limit = n, true
			i += 2
		case tokenIs(tokens, i, "AFTER") && !after && i+1 < len(tokens) &&
			len(tokens[i+1]) >= 2 && strings.HasPrefix(tokens[i+1], "'") && strings.HasSuffix(tokens[i+1], "'"):
			after = true
			i += 2
		case tokenIs(tokens, i, "ALLOW") && tokenIs(tokens, i+1, "SCAN") && !info.allowScan:
			info.allowScan = true
			i += 2
		default:
			return statementInfo{}
		}
	}
	if !where {
		return statementInfo{}
	}
	return info
}

func blockLookupOptionAt(tokens []string, i int) bool {
	return tokenIs(tokens, i, "COLUMNS") || tokenIs(tokens, i, "WHERE") ||
		tokenIs(tokens, i, "LIMIT") || tokenIs(tokens, i, "AFTER") ||
		tokenIs(tokens, i, "ALLOW") && tokenIs(tokens, i+1, "SCAN")
}

func printBlockValues(w io.Writer, schema *chunkclient.Schema, info statementInfo, reply chunkclient.Value, opts statementOptions) error {
	var rows, more, after chunkclient.Value
	for _, entry := range reply.Map {
		key := formatValue(entry.Key, nil)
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
		more.Bool && (after.Kind != chunkclient.KindBulk || len(after.Bulk) == 0 || !printable(after.Bulk, false)) ||
		!more.Bool && after.Kind != chunkclient.KindNull {
		return fmt.Errorf("GET BLOCKS: invalid rows, more or after in value lookup page")
	}
	columns, err := blockColumns(schema, info.columns)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	var entries []any
	if opts.json {
		entries = make([]any, len(rows.Items))
	}
	width := schema.Dims + len(columns)
	for i, row := range rows.Items {
		if row.Kind != chunkclient.KindArray || len(row.Items) < width {
			return fmt.Errorf("GET BLOCKS: row %d does not match its dimensions and columns", i+1)
		}
		var values []any
		var literals []string
		if opts.json {
			values = make([]any, width)
		} else {
			literals = make([]string, width)
		}
		for axis, value := range row.Items[:schema.Dims] {
			coordinate, err := value.Int64()
			if err != nil {
				return fmt.Errorf("GET BLOCKS: row %d has an invalid coordinate: %w", i+1, err)
			}
			if opts.json {
				values[axis] = coordinate
			} else {
				literals[axis] = value.Text
			}
		}
		for j, column := range columns {
			index := schema.Dims + j
			value := row.Items[index]
			if err := validateWatchValue(value, column); err != nil {
				return fmt.Errorf("GET BLOCKS: row %d: %w", i+1, err)
			}
			if opts.json {
				values[index] = jsonValue(value, &column.Type)
			} else {
				literals[index] = formatValue(value, &column.Type)
			}
		}
		if opts.json {
			entries[i] = values
		} else {
			fmt.Fprintf(&out, "%d) [%s]\n", i+1, strings.Join(literals, ", "))
		}
	}
	if opts.json {
		fields := make(orderedMap, 0, len(reply.Map))
		for _, entry := range reply.Map {
			key := formatValue(entry.Key, nil)
			if key == "rows" {
				fields = append(fields, jsonField{key, entries})
			} else {
				fields = append(fields, jsonField{key, jsonValue(entry.Value, nil)})
			}
		}
		return writeJSON(w, fields)
	}
	cursor := "NULL"
	if more.Bool {
		cursor = textLiteral(after.Bulk)
	}
	fmt.Fprintf(&out, "more = %t\nafter = %s\n", more.Bool, cursor)
	_, err = out.WriteTo(w)
	return err
}
