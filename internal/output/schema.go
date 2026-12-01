package output

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"unicode/utf8"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// PrintSchema writes DESCRIBE with the columns as CREATE TABLE writes them.
func PrintSchema(w io.Writer, schema *chunkclient.Schema) error {
	var out bytes.Buffer
	fmt.Fprintf(&out, "table = %s\nversion = %d\nchunk = %d x %d", schema.Table, schema.Version, schema.ChunkWidth, schema.ChunkHeight)
	if schema.Dims == 3 {
		fmt.Fprintf(&out, " x %d", schema.ChunkDepth)
	}
	fmt.Fprintf(&out, "\nlarge = %d x %d", schema.LargeWidth, schema.LargeHeight)
	if schema.Dims == 3 {
		fmt.Fprintf(&out, " x %d", schema.LargeDepth)
	}
	out.WriteByte('\n')
	if schema.Epoch != "" {
		fmt.Fprintf(&out, "epoch = %s\nrevision = ", schema.Epoch)
		if schema.Revision == nil {
			out.WriteString("NULL\n")
		} else {
			fmt.Fprintf(&out, "%d\n", *schema.Revision)
		}
		fmt.Fprintf(&out, "dims = %d\n", schema.Dims)
	} else if schema.Dims == 3 {
		out.WriteString("dims = 3\n")
	}
	out.WriteString("columns:\n")
	for _, column := range schema.Columns {
		fmt.Fprintf(&out, "  %s %s", column.Name, column.Type)
		if column.Null {
			out.WriteString(" NULL")
		}
		if column.Required {
			out.WriteString(" REQUIRED")
		}
		if column.HasCommitTimeDefault() {
			out.WriteString(" DEFAULT COMMIT_TIME")
		} else if column.Default.Kind != chunkclient.KindNull {
			fmt.Fprintf(&out, " DEFAULT %s", FormatValue(column.Default, &column.Type))
		}
		out.WriteByte('\n')
	}
	if len(schema.ChunkColumns) > 0 {
		out.WriteString("chunk_columns:\n")
		for _, column := range schema.ChunkColumns {
			fmt.Fprintf(&out, "  %s %s", column.Name, column.Type)
			if column.Null {
				out.WriteString(" NULL")
			}
			if column.Required {
				out.WriteString(" REQUIRED")
			}
			if column.Default.Kind != chunkclient.KindNull {
				fmt.Fprintf(&out, " DEFAULT %s", FormatValue(column.Default, &column.Type))
			}
			out.WriteByte('\n')
		}
	}
	if len(schema.Checks) > 0 {
		out.WriteString("checks:\n")
		for _, check := range schema.Checks {
			fmt.Fprintf(&out, "  %s (%s)\n", check.Name, check.Expression)
		}
	}
	PrintIndexes(&out, schema.Indexes, "")
	out.WriteString("options:\n")
	WriteHuman(&out, chunkclient.Value{Kind: chunkclient.KindMap, Map: schema.Options}, "  ")
	if schema.Fenced != "" {
		fmt.Fprintf(&out, "fenced = %s\n", FormatValue(chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(schema.Fenced)}, nil))
	}
	_, err := w.Write(out.Bytes())
	return err
}

func PrintIndexes(out *bytes.Buffer, indexes []chunkclient.Index, indent string) {
	if len(indexes) == 0 {
		return
	}
	fmt.Fprintf(out, "%sindexes:\n", indent)
	for _, index := range indexes {
		fmt.Fprintf(out, "%s  %s (%s", indent, index.Name, index.Column)
		if index.Prefix != 0 {
			fmt.Fprintf(out, " PREFIX %d", index.Prefix)
		}
		fmt.Fprintf(out, ") %s", index.State)
		if index.State == "building" {
			fmt.Fprintf(out, " (%d/%d chunks)", index.ChunksDone, index.ChunksTotal)
		}
		out.WriteByte('\n')
	}
}

func ValidateColumnDefaults(statement string, columns []chunkclient.Column, allowCommitTime bool) error {
	for _, column := range columns {
		if column.Default.Kind == chunkclient.KindNull || allowCommitTime && column.HasCommitTimeDefault() {
			continue
		}
		if err := ValidateColumnValue(column.Default, column); err != nil {
			return fmt.Errorf("%s: invalid default for column %s (%s)", statement, column.Name, column.Type)
		}
	}
	return nil
}

func ValidateSchema(statement string, reply chunkclient.Value, schema *chunkclient.Schema) error {
	var BlockColumns, chunkColumns bool
	for _, entry := range reply.Map {
		switch FormatValue(entry.Key, nil) {
		case "columns":
			if BlockColumns {
				return fmt.Errorf("%s: duplicate columns", statement)
			}
			BlockColumns = true
		case "chunk_columns":
			if chunkColumns {
				return fmt.Errorf("%s: duplicate chunk_columns", statement)
			}
			chunkColumns = true
		}
	}
	if err := ValidateColumnDefaults(statement, schema.Columns, true); err != nil {
		return err
	}
	return ValidateColumnDefaults(statement, schema.ChunkColumns, false)
}

func SchemaJSON(reply chunkclient.Value, schema *chunkclient.Schema) OrderedMap {
	fields := make(OrderedMap, 0, len(reply.Map))
	for _, entry := range reply.Map {
		key := FormatValue(entry.Key, nil)
		switch key {
		case "columns":
			fields = append(fields, Field{Key: key, Value: SchemaColumnsJSON(entry.Value, schema.Columns)})
		case "chunk_columns":
			fields = append(fields, Field{Key: key, Value: SchemaColumnsJSON(entry.Value, schema.ChunkColumns)})
		case "block_schema", "chunk_schema":
			if entry.Value.Kind == chunkclient.KindBulk {
				fields = append(fields, Field{Key: key, Value: hex.EncodeToString(entry.Value.Bulk)})
			} else {
				fields = append(fields, Field{Key: key, Value: JSONValue(entry.Value, nil)})
			}
		default:
			fields = append(fields, Field{Key: key, Value: JSONValue(entry.Value, nil)})
		}
	}
	return fields
}

func SchemaColumnsJSON(reply chunkclient.Value, columns []chunkclient.Column) []any {
	rows := make([]any, len(columns))
	for i, column := range columns {
		record := JSONValue(reply.Items[i], nil).(OrderedMap)
		for j := range record {
			if record[j].Key == "default" {
				if column.HasCommitTimeDefault() {
					record[j].Value = "COMMIT_TIME"
				} else {
					record[j].Value = JSONValue(column.Default, &column.Type)
				}
			}
		}
		rows[i] = record
	}
	return rows
}

// BlockColumns returns the columns of a GET BLOCK reply: the COLUMNS, else every
// column in schema order.
func BlockColumns(schema *chunkclient.Schema, names []string) ([]chunkclient.Column, error) {
	if len(names) == 0 {
		return schema.Columns, nil
	}
	columns := make([]chunkclient.Column, 0, len(names))
	for _, name := range names {
		column, ok := schema.Column(name)
		if !ok {
			return nil, fmt.Errorf("table %s has no column %s", schema.Table, name)
		}
		columns = append(columns, column)
	}
	return columns, nil
}

func ValidateColumnValue(v chunkclient.Value, column chunkclient.Column) error {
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
