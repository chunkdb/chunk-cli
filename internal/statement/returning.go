package statement

import (
	"bytes"
	"fmt"
	"io"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
)

// printReturning prints {applied, version, rows} with typed values.
func printReturning(w io.Writer, schema *chunkclient.Schema, info read.Info, reply chunkclient.Value, opts Options) error {
	bad := func(why string) error { return fmt.Errorf("RETURNING: %s", why) }
	columns, err := output.BlockColumns(schema, info.Columns)
	if err != nil {
		return err
	}
	applied, haveApplied := reply.Lookup("applied")
	version, haveVersion := reply.Lookup("version")
	rows, haveRows := reply.Lookup("rows")
	if reply.Kind != chunkclient.KindMap || !haveApplied || applied.Kind != chunkclient.KindBool || !haveVersion || !haveRows || rows.Kind != chunkclient.KindArray {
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
	if !applied.Bool && len(rows.Items) != 0 {
		return bad("a refused write returned rows")
	}
	dims := schema.Dims
	if dims == 0 {
		dims = 2
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "applied = %t\nversion = ", applied.Bool)
	if versionValue == nil {
		out.WriteString("NULL\n")
	} else {
		fmt.Fprintf(&out, "%d\n", versionValue)
	}
	list := make([]any, 0, len(rows.Items))
	for _, row := range rows.Items {
		if row.Kind != chunkclient.KindArray || len(row.Items) != dims+len(columns) {
			return bad("a row does not match the columns (the table may have changed)")
		}
		fields := output.OrderedMap{}
		out.WriteString("row")
		for axis := range dims {
			n, err := row.Items[axis].Int64()
			if err != nil {
				return bad("invalid coordinate")
			}
			fields = append(fields, output.Field{Key: []string{"x", "y", "z"}[axis], Value: n})
			fmt.Fprintf(&out, " %d", n)
		}
		out.WriteByte('\n')
		values := make(output.OrderedMap, 0, len(columns))
		for i, column := range columns {
			value := row.Items[dims+i]
			if err := output.ValidateColumnValue(value, column); err != nil {
				return bad(err.Error())
			}
			values = append(values, output.Field{Key: column.Name, Value: output.JSONValue(value, &column.Type)})
			fmt.Fprintf(&out, "  %s = %s\n", column.Name, output.FormatValue(value, &column.Type))
		}
		list = append(list, append(fields, output.Field{Key: "values", Value: values}))
	}
	if opts.JSON {
		return output.WriteJSON(w, output.OrderedMap{{Key: "applied", Value: applied.Bool}, {Key: "version", Value: versionValue}, {Key: "rows", Value: list}})
	}
	_, err = w.Write(out.Bytes())
	return err
}
