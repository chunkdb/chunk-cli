package read

import (
	"bytes"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

func printBlock(w io.Writer, schema *chunkclient.Schema, names []string, reply chunkclient.Value, opts Options) error {
	if reply.Kind == chunkclient.KindNull {
		if opts.JSON {
			return output.WriteJSON(w, nil)
		}
		_, err := fmt.Fprintln(w, "NULL")
		return err
	}
	columns, err := output.BlockColumns(schema, names)
	if err != nil {
		return err
	}
	if reply.Kind != chunkclient.KindArray || len(reply.Items) < len(columns) || len(names) == 0 && len(reply.Items) != len(columns) {
		return fmt.Errorf("GET BLOCK: expected %d values, got a %s of %d (the table may have changed)", len(columns), reply.Kind, len(reply.Items))
	}
	for i, column := range columns {
		if err := output.ValidateColumnValue(reply.Items[i], column); err != nil {
			return fmt.Errorf("GET BLOCK: %w", err)
		}
	}
	if opts.JSON {
		values := make(output.OrderedMap, len(columns))
		for i, column := range columns {
			values[i] = output.Field{Key: column.Name, Value: output.JSONValue(reply.Items[i], &column.Type)}
		}
		return output.WriteJSON(w, values)
	}
	var out bytes.Buffer
	for i, column := range columns {
		fmt.Fprintf(&out, "%s = %s\n", column.Name, output.FormatValue(reply.Items[i], &column.Type))
	}
	_, err = w.Write(out.Bytes())
	return err
}

func PrintChunk(w io.Writer, chunk *chunkclient.Chunk, cx, cy int64, opts Options, z ...int64) error {
	if opts.JSON {
		return output.WriteJSON(w, chunkJSON(chunk, cx, cy, opts.Blocks, z...))
	}
	var out bytes.Buffer
	writeChunk(&out, chunk, cx, cy, opts.Blocks, "", z...)
	_, err := w.Write(out.Bytes())
	return err
}

func printArea(w io.Writer, schema *chunkclient.Schema, names []string, reply chunkclient.Value, opts Options) error {
	if err := opts.areaCheckpoint(); err != nil {
		return err
	}
	if reply.Kind != chunkclient.KindArray {
		return malformedAreaReply(fmt.Errorf("GET AREA: expected an array, got a %s", reply.Kind))
	}
	const maxDecodedAreaArrayBytes = 64 * 1024 * 1024
	var decodedBytes uint64
	for _, item := range reply.Items {
		if err := opts.areaCheckpoint(); err != nil {
			return err
		}
		dims := schema.Dims
		if dims == 0 {
			dims = 2
		}
		if item.Kind != chunkclient.KindArray || len(item.Items) < dims+1 || item.Items[dims].Kind != chunkclient.KindBulk {
			return malformedAreaReply(fmt.Errorf("GET AREA: invalid %d-axis chunk entry", dims))
		}
		bytes, err := chunkclient.ChunkDecodeArrayBytes(schema, names, item.Items[dims].Bulk, opts.Blocks)
		if err != nil {
			return malformedAreaReply(err)
		}
		if bytes > maxDecodedAreaArrayBytes-decodedBytes {
			return &chunkclient.DecodeLimitError{Detail: "GET AREA: decoded arrays exceed 64 MiB; use a smaller page or fewer columns"}
		}
		decodedBytes += bytes
	}
	type entry struct {
		coordinates []int64
		chunk       *chunkclient.Chunk
	}
	dims := schema.Dims
	if dims == 0 {
		dims = 2
	}
	entries := make([]entry, 0, len(reply.Items))
	for _, item := range reply.Items {
		if err := opts.areaCheckpoint(); err != nil {
			return err
		}
		if item.Kind != chunkclient.KindArray || len(item.Items) < dims+1 || item.Items[dims].Kind != chunkclient.KindBulk {
			return malformedAreaReply(fmt.Errorf("GET AREA: invalid %d-axis chunk entry", dims))
		}
		coordinates := make([]int64, dims)
		for axis := range coordinates {
			var err error
			coordinates[axis], err = item.Items[axis].Int64()
			if err != nil {
				return malformedAreaReply(fmt.Errorf("GET AREA: invalid chunk coordinate"))
			}
		}
		chunk, err := decodeOutputChunk(schema, names, item.Items[dims].Bulk, opts.Blocks)
		if err != nil {
			return malformedAreaReply(fmt.Errorf("GET AREA: chunk %v: %w", coordinates, err))
		}
		entries = append(entries, entry{coordinates, chunk})
	}
	if opts.JSON {
		list := make([]any, len(entries))
		for i, e := range entries {
			if err := opts.areaCheckpoint(); err != nil {
				return err
			}
			fields := output.OrderedMap{}
			for axis, value := range e.coordinates {
				fields = append(fields, output.Field{Key: []string{"cx", "cy", "cz"}[axis], Value: value})
			}
			list[i] = append(fields, chunkJSON(e.chunk, e.coordinates[0], e.coordinates[1], opts.Blocks, e.coordinates[2:]...)...)
		}
		return output.WriteJSON(w, list)
	}
	var out bytes.Buffer
	if len(entries) == 0 {
		out.WriteString("(empty)\n")
	}
	for _, e := range entries {
		if err := opts.areaCheckpoint(); err != nil {
			return err
		}
		out.WriteString("chunk")
		for _, coordinate := range e.coordinates {
			fmt.Fprintf(&out, " %d", coordinate)
		}
		out.WriteByte('\n')
		writeChunk(&out, e.chunk, e.coordinates[0], e.coordinates[1], opts.Blocks, "  ", e.coordinates[2:]...)
	}
	_, err := w.Write(out.Bytes())
	return err
}

func decodeOutputChunk(schema *chunkclient.Schema, names []string, data []byte, blocks bool) (*chunkclient.Chunk, error) {
	if blocks {
		return chunkclient.DecodeChunkForm(schema, names, data)
	}
	return chunkclient.DecodeSectionedChunkSummary(schema, names, data)
}

func blockAxes(chunk *chunkclient.Chunk, cx, cy int64, i int, z []int64) ([]any, []string) {
	coordinates := []int64{cx, cy}
	widths := []int{chunk.Width, chunk.Height}
	local := []int{i % chunk.Width, i / chunk.Width % chunk.Height}
	if len(z) != 0 {
		coordinates = append(coordinates, z[0])
		widths = append(widths, chunk.Depth)
		local = append(local, i/(chunk.Width*chunk.Height))
	}
	// Sample dimensions and offsets are measured in groups of scale blocks.
	if chunk.Scale != 0 {
		for axis := range widths {
			widths[axis] *= chunk.Scale
			local[axis] *= chunk.Scale
		}
	}
	values, text := make([]any, len(coordinates)), make([]string, len(coordinates))
	for axis, coordinate := range coordinates {
		absolute := new(big.Int).Mul(big.NewInt(coordinate), big.NewInt(int64(widths[axis])))
		absolute.Add(absolute, big.NewInt(int64(local[axis])))
		if absolute.IsInt64() {
			values[axis], text[axis] = absolute.Int64(), absolute.String()
		} else {
			values[axis], text[axis] = []any{coordinate, local[axis]}, fmt.Sprintf("[%d,%d]", coordinate, local[axis])
		}
	}
	return values, text
}

func chunkBlockCount(chunk *chunkclient.Chunk) int {
	depth := chunk.Depth
	if depth == 0 {
		depth = 1
	}
	return chunk.Width * chunk.Height * depth
}

func unknownChunkSections(chunk *chunkclient.Chunk) []int {
	kinds := make([]int, 0, len(chunk.UnknownSections))
	for kind := range chunk.UnknownSections {
		kinds = append(kinds, int(kind))
	}
	sort.Ints(kinds)
	return kinds
}

func writeChunk(out *bytes.Buffer, chunk *chunkclient.Chunk, cx, cy int64, blocks bool, indent string, z ...int64) {
	version := strconv.FormatUint(chunk.Version, 10)
	if chunk.Private {
		version = "NULL"
	}
	fmt.Fprintf(out, "%sversion = %s\n%sschema_version = %d\n", indent, version, indent, chunk.SchemaVersion)
	if chunk.Depth != 0 {
		timestamp := strconv.FormatUint(chunk.CommitTimeMS, 10)
		if chunk.Private {
			timestamp = "NULL"
		}
		fmt.Fprintf(out, "%scommit_time_ms = %s\n", indent, timestamp)
	}
	if chunk.Scale != 0 {
		fmt.Fprintf(out, "%sscale = %d USING %s\n", indent, chunk.Scale, chunk.Reduction)
	}
	fmt.Fprintf(out, "%spresent = %d of %d blocks\n", indent, chunk.PresentCount(), chunkBlockCount(chunk))
	if chunk.Projected {
		fmt.Fprintf(out, "%sprojected = true\n", indent)
	}
	if chunk.Private {
		fmt.Fprintf(out, "%sprivate = true\n", indent)
	}
	if len(chunk.MetadataColumns) != 0 {
		fmt.Fprintf(out, "%schunk_columns:\n", indent)
		for i, column := range chunk.MetadataColumns {
			fmt.Fprintf(out, "%s  %s = %s\n", indent, column.Name, output.FormatValue(chunk.MetadataValues[i], &column.Type))
		}
	}
	if len(chunk.UnknownSections) != 0 {
		fmt.Fprintf(out, "%sunknown_sections = %v\n", indent, unknownChunkSections(chunk))
	}
	if !blocks {
		return
	}
	for i, present := range chunk.Present {
		if !present {
			continue
		}
		_, coordinates := blockAxes(chunk, cx, cy, i, z)
		fmt.Fprintf(out, "%sblock %s\n", indent, strings.Join(coordinates, " "))
		for c, column := range chunk.Columns {
			fmt.Fprintf(out, "%s  %s = %s\n", indent, column.Name, output.FormatValue(chunk.ValueAt(c, i), &column.Type))
		}
	}
}

func chunkJSON(chunk *chunkclient.Chunk, cx, cy int64, blocks bool, z ...int64) output.OrderedMap {
	var version any = chunk.Version
	if chunk.Private {
		version = nil
	}
	fields := output.OrderedMap{
		{Key: "version", Value: version},
		{Key: "schema_version", Value: chunk.SchemaVersion},
		{Key: "present", Value: chunk.PresentCount()},
		{Key: "block_count", Value: chunkBlockCount(chunk)},
	}
	if chunk.Scale != 0 {
		fields = append(fields, output.Field{Key: "scale", Value: chunk.Scale}, output.Field{Key: "reduction", Value: chunk.Reduction})
	}
	if chunk.Depth != 0 {
		var timestamp any = chunk.CommitTimeMS
		if chunk.Private {
			timestamp = nil
		}
		metadata := output.OrderedMap{}
		for i, column := range chunk.MetadataColumns {
			metadata = append(metadata, output.Field{Key: column.Name, Value: output.JSONValue(chunk.MetadataValues[i], &column.Type)})
		}
		fields = append(fields, output.Field{Key: "commit_time_ms", Value: timestamp}, output.Field{Key: "chunk_columns", Value: metadata})
	}
	if chunk.Projected {
		fields = append(fields, output.Field{Key: "projected", Value: true})
	}
	if chunk.Private {
		fields = append(fields, output.Field{Key: "private", Value: true})
	}
	if len(chunk.UnknownSections) != 0 {
		fields = append(fields, output.Field{Key: "unknown_sections", Value: unknownChunkSections(chunk)})
	}
	if !blocks {
		return fields
	}
	list := []any{}
	for i, present := range chunk.Present {
		if !present {
			continue
		}
		coordinates, _ := blockAxes(chunk, cx, cy, i, z)
		values := output.OrderedMap{}
		for c, column := range chunk.Columns {
			values = append(values, output.Field{Key: column.Name, Value: output.JSONValue(chunk.ValueAt(c, i), &column.Type)})
		}
		row := output.OrderedMap{}
		for axis, value := range coordinates {
			row = append(row, output.Field{Key: []string{"x", "y", "z"}[axis], Value: value})
		}
		list = append(list, append(row, output.Field{Key: "values", Value: values}))
	}
	return append(fields, output.Field{Key: "blocks", Value: list})
}

// Print validates and renders a typed read reply.
func Print(stdout io.Writer, schema *chunkclient.Schema, info Info, response chunkclient.Reply, opts Options) error {
	reply := response.Value
	if info.Kind == statementGetArea {
		return printAreaResponse(stdout, schema, info, response, opts)
	}
	if info.Kind == statementGetBlockPoints {
		return printBlockPoints(stdout, schema, info, reply, opts)
	}
	if info.withVersion || info.withSchema {
		return printReadMetadata(stdout, schema, info, reply, opts)
	}
	switch info.Kind {
	case statementGetBlockValues:
		return printBlockValues(stdout, schema, info, reply, opts)
	case statementScanChunks:
		return printChunkScan(stdout, schema, info, reply, opts)
	case statementGetBlock:
		return printBlock(stdout, schema, info.Columns, reply, opts)
	case statementGetChunk:
		if reply.Kind == chunkclient.KindNull {
			if opts.JSON {
				return output.WriteJSON(stdout, nil)
			}
			_, err := fmt.Fprintln(stdout, "(null)")
			return err
		}
		if reply.Kind != chunkclient.KindBulk {
			return fmt.Errorf("GET CHUNK: expected a chunk form, got a %s", reply.Kind)
		}
		chunk, err := decodeOutputChunk(schema, info.Columns, reply.Bulk, opts.Blocks)
		if err != nil {
			return err
		}
		if info.dims == 3 {
			return PrintChunk(stdout, chunk, info.cx, info.cy, opts, info.cz)
		}
		return PrintChunk(stdout, chunk, info.cx, info.cy, opts)
	default:
		if info.areaPage != nil {
			return printAreaPage(stdout, schema, info, reply, opts)
		}
		return printArea(stdout, schema, info.Columns, reply, opts)
	}
}
