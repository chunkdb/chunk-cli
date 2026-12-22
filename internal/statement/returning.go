package statement

import (
	"bytes"
	"fmt"
	"io"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
)

// printReturning prints {applied, version, rows} with typed values. The rows
// are null when a request ID answers a write that an earlier request committed.
func printReturning(w io.Writer, schema *chunkclient.Schema, info read.Info, reply chunkclient.Value, opts Options) error {
	bad := badReturning
	applied, haveApplied := reply.Lookup("applied")
	version, haveVersion := reply.Lookup("version")
	rows, haveRows := reply.Lookup("rows")
	if reply.Kind != chunkclient.KindMap || !haveApplied || applied.Kind != chunkclient.KindBool || !haveVersion || !haveRows || rows.Kind != chunkclient.KindArray && rows.Kind != chunkclient.KindNull {
		return bad("expected applied, version and rows")
	}
	var versionValue any
	if version.Kind != chunkclient.KindNull {
		n, err := version.Uint64()
		if err != nil {
			return bad("invalid version")
		}
		versionValue = n
	}
	if !applied.Bool && (rows.Kind == chunkclient.KindNull || len(rows.Items) != 0) {
		return bad("a refused write returned rows")
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "applied = %t\nversion = ", applied.Bool)
	if versionValue == nil {
		out.WriteString("NULL\n")
	} else {
		fmt.Fprintf(&out, "%d\n", versionValue)
	}
	list, err := returningRows(&out, schema, info, rows)
	if err != nil {
		return err
	}
	if opts.JSON {
		return output.WriteJSON(w, output.OrderedMap{{Key: "applied", Value: applied.Bool}, {Key: "version", Value: versionValue}, {Key: "rows", Value: list}})
	}
	_, err = w.Write(out.Bytes())
	return err
}

// printAreaReturning prints {chunks, blocks, versions, rows} of an area write.
func printAreaReturning(w io.Writer, schema *chunkclient.Schema, info read.Info, reply chunkclient.Value, staged bool, opts Options) error {
	if err := chunkclient.ValidateAreaWrite("RETURNING", reply, staged, true); err != nil {
		return err
	}
	var out bytes.Buffer
	counts := chunkclient.Value{Kind: chunkclient.KindMap}
	for _, entry := range reply.Map {
		if string(entry.Key.Bulk) != "rows" {
			counts.Map = append(counts.Map, entry)
		}
	}
	output.WriteHuman(&out, counts, "")
	rows, _ := reply.Lookup("rows")
	list, err := returningRows(&out, schema, info, rows)
	if err != nil {
		return err
	}
	if opts.JSON {
		fields := output.JSONValue(counts, nil).(output.OrderedMap)
		return output.WriteJSON(w, append(fields, output.Field{Key: "rows", Value: list}))
	}
	_, err = w.Write(out.Bytes())
	return err
}

func badReturning(why string) error { return fmt.Errorf("RETURNING: %s", why) }

// returningRows writes the rows as text and returns them for JSON.
func returningRows(out *bytes.Buffer, schema *chunkclient.Schema, info read.Info, rows chunkclient.Value) (any, error) {
	if rows.Kind == chunkclient.KindNull {
		out.WriteString("rows = NULL\n")
		return nil, nil
	}
	bad := badReturning
	columns, err := output.BlockColumns(schema, info.Columns)
	if err != nil {
		return nil, err
	}
	dims := schema.Dims
	if dims == 0 {
		dims = 2
	}
	list := make([]any, 0, len(rows.Items))
	for _, row := range rows.Items {
		if row.Kind != chunkclient.KindArray || len(row.Items) != dims+len(columns) {
			return nil, bad("a row does not match the columns (the table may have changed)")
		}
		fields := output.OrderedMap{}
		out.WriteString("row")
		for axis := range dims {
			n, err := row.Items[axis].Int64()
			if err != nil {
				return nil, bad("invalid coordinate")
			}
			fields = append(fields, output.Field{Key: []string{"x", "y", "z"}[axis], Value: n})
			fmt.Fprintf(out, " %d", n)
		}
		out.WriteByte('\n')
		values := make(output.OrderedMap, 0, len(columns))
		for i, column := range columns {
			value := row.Items[dims+i]
			if err := output.ValidateColumnValue(value, column); err != nil {
				return nil, bad(err.Error())
			}
			values = append(values, output.Field{Key: column.Name, Value: output.JSONValue(value, &column.Type)})
			fmt.Fprintf(out, "  %s = %s\n", column.Name, output.FormatValue(value, &column.Type))
		}
		list = append(list, append(fields, output.Field{Key: "values", Value: values}))
	}
	return list, nil
}
