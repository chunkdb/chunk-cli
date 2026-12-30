package read

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

var areaReadPrefix = regexp.MustCompile(`(?i)^[ \t]*GET[ \t]+(?:AREA|BLOCKS)\b`)

func isAreaReadStatement(statement string) bool { return areaReadPrefix.MatchString(statement) }

// areaPageRequest selects the chunks of the box from first to last. With
// around only those within radius of center: the box is then WITHIN, or every
// coordinate without it.
type areaPageRequest struct {
	dims      int
	first     [3]int64
	last      [3]int64
	around    bool
	center    [3]int64
	radius    uint64
	limit     uint64
	after     *[3]int64
	maxChunks uint64
}

// BLOCKS selects by block position, but page cursors are chunk coordinates.
func (r areaPageRequest) coveringChunks(schema *chunkclient.Schema) areaPageRequest {
	for axis, side := range []int{schema.ChunkWidth, schema.ChunkHeight, schema.ChunkDepth}[:r.dims] {
		divisor := int64(side)
		for _, point := range []*[3]int64{&r.first, &r.last} {
			value := point[axis]
			point[axis] = value / divisor
			if value%divisor < 0 {
				point[axis]--
			}
		}
	}
	return r
}

type areaReplyError struct{ err error }

func (e *areaReplyError) Error() string { return e.err.Error() }

func (e *areaReplyError) Unwrap() error { return e.err }

func malformedAreaReply(err error) error {
	var server *chunkclient.ServerError
	var limit *chunkclient.DecodeLimitError
	if err == nil || errors.As(err, &server) || errors.As(err, &limit) {
		return err
	}
	return &areaReplyError{err: err}
}

func ReplyLimits(server *chunkclient.ServerInfo, statement string, info Info) (*chunkclient.ReplyLimits, error) {
	if info.Kind == statementGetBlockValues || info.allowScan {
		if server == nil || !server.Supports("block_value_lookup") {
			return nil, errors.New("GET BLOCKS: server does not support block_value_lookup")
		}
	}
	if info.areaPage != nil {
		if server == nil || !server.Supports("area_paging") {
			return nil, errors.New("GET AREA: server does not support area_paging")
		}
		info.areaPage.maxChunks = server.MaxAreaChunks
	}
	if !isAreaReadStatement(statement) {
		return nil, nil
	}
	if server == nil || server.MaxAreaChunks == 0 || server.MaxResponseBytes == 0 {
		return nil, fmt.Errorf("GET AREA: negotiated reply limits must be positive")
	}
	for name, advertised := range map[string]uint64{"max_area_chunks": server.MaxAreaChunks, "max_area_response_bytes": server.MaxResponseBytes} {
		if value, exists := server.Limits[name]; exists && value != advertised {
			return nil, fmt.Errorf("GET AREA: inconsistent negotiated %s", name)
		}
	}
	limit := server.MaxAreaChunks
	if info.areaPage != nil && info.areaPage.limit != 0 && info.areaPage.limit < limit {
		limit = info.areaPage.limit
	}
	if info.Kind == statementGetBlockValues {
		columns := len(info.Columns)
		if columns == 0 {
			columns = chunkclient.MaxBlockColumns
		}
		return &chunkclient.ReplyLimits{MaxBytes: server.MaxResponseBytes, MaxAreaChunks: info.lookupLimit, BlockValueColumns: columns}, nil
	}
	return &chunkclient.ReplyLimits{MaxBytes: server.MaxResponseBytes, MaxAreaChunks: limit,
		Page: info.areaPage != nil, WithSchema: info.withSchema, UnknownShape: info.Kind != statementGetArea}, nil
}

func parseAreaSelector(tokens []string) *areaPageRequest {
	request := &areaPageRequest{}
	if len(tokens) > 0 && strings.EqualFold(tokens[0], "AROUND") {
		at := 1
		for at < len(tokens) && !strings.EqualFold(tokens[at], "RADIUS") {
			at++
		}
		request.dims = at - 1
		if request.dims != 2 && request.dims != 3 || at+1 >= len(tokens) {
			return nil
		}
		request.around = true
		for axis := range request.dims {
			value, err := strconv.ParseInt(tokens[axis+1], 10, 64)
			if err != nil {
				return nil
			}
			request.center[axis] = value
			request.first[axis], request.last[axis] = math.MinInt64, math.MaxInt64
		}
		radius, err := strconv.ParseUint(tokens[at+1], 10, 63)
		if err != nil {
			return nil
		}
		request.radius = radius
		if clip := tokens[at+2:]; len(clip) != 0 {
			if !strings.EqualFold(clip[0], "WITHIN") {
				return nil
			}
			box := parseAreaSelector(clip[1:])
			if box == nil || box.around || box.dims != request.dims {
				return nil
			}
			request.first, request.last = box.first, box.last
		}
		return request
	}
	request.dims = (len(tokens) - 1) / 2
	if request.dims != 2 && request.dims != 3 || len(tokens) != request.dims*2+1 || !strings.EqualFold(tokens[request.dims], "TO") {
		return nil
	}
	for axis := range request.dims {
		first, err := strconv.ParseInt(tokens[axis], 10, 64)
		if err != nil {
			return nil
		}
		last, err := strconv.ParseInt(tokens[request.dims+axis+1], 10, 64)
		if err != nil || first > last {
			return nil
		}
		request.first[axis], request.last[axis] = first, last
	}
	return request
}

func CoordLess(first, last [3]int64, dims int) bool {
	for axis := range dims {
		if first[axis] != last[axis] {
			return first[axis] < last[axis]
		}
	}
	return false
}

func (r *areaPageRequest) contains(point [3]int64) bool {
	for axis := range r.dims {
		if point[axis] < r.first[axis] || point[axis] > r.last[axis] {
			return false
		}
	}
	return !r.around || r.radiusLeft(point, r.dims).Sign() >= 0
}

// radiusLeft is the square of the radius without the squared distances of
// every axis but except. It is negative if they already exceed the radius.
func (r *areaPageRequest) radiusLeft(point [3]int64, except int) *big.Int {
	left := new(big.Int).SetUint64(r.radius)
	left.Mul(left, left)
	var distance, center big.Int
	for axis := range r.dims {
		if axis == except {
			continue
		}
		distance.SetInt64(point[axis])
		center.SetInt64(r.center[axis])
		distance.Sub(&distance, &center)
		left.Sub(left, distance.Mul(&distance, &distance))
	}
	return left
}

// nearest is the cell of the box closest to the center of a ball. The ball has
// a cell in the box only if it has this one.
func (r *areaPageRequest) nearest() [3]int64 {
	var point [3]int64
	for axis := range r.dims {
		point[axis] = min(max(r.center[axis], r.first[axis]), r.last[axis])
	}
	return point
}

// bounds returns the lowest and highest value of axis among the cells that
// share the earlier axes of point. Such a cell must exist.
func (r *areaPageRequest) bounds(point [3]int64, axis int) (int64, int64) {
	first, last := r.first[axis], r.last[axis]
	if !r.around {
		return first, last
	}
	closest := r.nearest()
	copy(closest[:axis], point[:axis])
	reach := r.radiusLeft(closest, axis)
	reach.Sqrt(reach)
	center := big.NewInt(r.center[axis])
	if low := new(big.Int).Sub(center, reach); low.IsInt64() {
		first = max(first, low.Int64())
	}
	if high := new(big.Int).Add(center, reach); high.IsInt64() {
		last = min(last, high.Int64())
	}
	return first, last
}

// lowest sets the axes of point from axis on to its first cell.
func (r *areaPageRequest) lowest(point [3]int64, axis int) *[3]int64 {
	for ; axis < r.dims; axis++ {
		point[axis], _ = r.bounds(point, axis)
	}
	return &point
}

// firstPoint returns the first requested cell, or nil without one.
func (r *areaPageRequest) firstPoint() *[3]int64 {
	if !r.contains(r.nearest()) {
		return nil
	}
	if r.after != nil {
		return r.nextPoint(*r.after)
	}
	return r.lowest([3]int64{}, 0)
}

// nextPoint returns the first cell after point, which can lie outside the
// area, or nil without one. The area must have a cell.
func (r *areaPageRequest) nextPoint(point [3]int64) *[3]int64 {
	var last [3]int64
	axis := 0
	for ; axis < r.dims; axis++ {
		var first int64
		first, last[axis] = r.bounds(point, axis)
		if point[axis] < first {
			return r.lowest(point, axis)
		}
		if point[axis] > last[axis] {
			break
		}
	}
	for axis--; axis >= 0; axis-- {
		if point[axis] < last[axis] {
			point[axis]++
			return r.lowest(point, axis+1)
		}
	}
	return nil
}

func (r *areaPageRequest) validProgress(cursor *[3]int64, limit uint64) bool {
	valid, _ := r.validProgressChecked(cursor, limit, nil)
	return valid
}

func printAreaPage(w io.Writer, schema *chunkclient.Schema, info Info, reply chunkclient.Value, opts Options) error {
	if err := opts.areaCheckpoint(); err != nil {
		return err
	}
	bad := func(why string) error { return malformedAreaReply(fmt.Errorf("GET AREA: %s", why)) }
	request := info.areaPage
	dims := schema.Dims
	if dims == 0 {
		dims = 2
	}
	if request == nil || request.dims != dims || request.maxChunks == 0 {
		return bad("missing or inconsistent area page bounds")
	}
	if info.blockSelection {
		cover := request.coveringChunks(schema)
		request = &cover
	}
	limit := request.limit
	if limit == 0 {
		limit = request.maxChunks
	}
	if limit > request.maxChunks {
		return bad("page limit exceeds the negotiated bound")
	}
	chunks, haveChunks := reply.Lookup("chunks")
	more, haveMore := reply.Lookup("more")
	after, haveAfter := reply.Lookup("after")
	if reply.Kind != chunkclient.KindMap || !haveChunks || chunks.Kind != chunkclient.KindArray || !haveMore || more.Kind != chunkclient.KindBool || !haveAfter || uint64(len(chunks.Items)) > limit {
		return bad("expected a bounded chunks, more and after page")
	}
	seen := map[string]bool{}
	for _, field := range reply.Map {
		if err := opts.areaCheckpoint(); err != nil {
			return err
		}
		if field.Key.Kind != chunkclient.KindBulk {
			return bad("page keys must be bulk strings")
		}
		name := string(field.Key.Bulk)
		if name == "chunks" || name == "more" || name == "after" {
			if seen[name] {
				return bad("duplicate page field " + name)
			}
			seen[name] = true
		}
	}
	var cursor *[3]int64
	if more.Bool {
		if after.Kind != chunkclient.KindArray || len(after.Items) != dims {
			return bad("invalid continuation cursor arity")
		}
		cursor = &[3]int64{}
		for axis := range dims {
			value, err := after.Items[axis].Int64()
			if err != nil {
				return bad("invalid continuation coordinate")
			}
			cursor[axis] = value
		}
		if !request.contains(*cursor) || request.after != nil && !CoordLess(*request.after, *cursor, dims) {
			return bad("continuation cursor does not advance inside the selector")
		}
	} else if after.Kind != chunkclient.KindNull {
		return bad("a completed page must have a null cursor")
	}
	valid, err := request.validProgressChecked(cursor, limit, opts.areaCheckpoint)
	if err != nil {
		return err
	}
	if !valid {
		return bad("continuation or completion exceeds the requested cell limit")
	}
	var previous *[3]int64
	for _, entry := range chunks.Items {
		if err := opts.areaCheckpoint(); err != nil {
			return err
		}
		if entry.Kind != chunkclient.KindArray || len(entry.Items) < dims+1 || entry.Items[dims].Kind != chunkclient.KindBulk {
			return bad("invalid chunk entry arity")
		}
		var point [3]int64
		for axis := range dims {
			value, err := entry.Items[axis].Int64()
			if err != nil {
				return bad("invalid chunk coordinate")
			}
			point[axis] = value
		}
		if !request.contains(point) || previous != nil && !CoordLess(*previous, point, dims) ||
			request.after != nil && !CoordLess(*request.after, point, dims) || cursor != nil && CoordLess(*cursor, point, dims) {
			return bad("chunk coordinates are outside the ordered page")
		}
		copy := point
		previous = &copy
	}
	var entries bytes.Buffer
	if err := printArea(&entries, schema, info.Columns, chunks, opts); err != nil {
		return err
	}
	var out bytes.Buffer
	var next any
	if cursor != nil {
		coordinates := make([]any, dims)
		for axis := range dims {
			coordinates[axis] = cursor[axis]
		}
		next = coordinates
	}
	if opts.JSON {
		decoder := json.NewDecoder(&entries)
		decoder.UseNumber()
		var values any
		if err := decoder.Decode(&values); err != nil {
			return err
		}
		return output.WriteJSON(w, output.OrderedMap{{Key: "chunks", Value: values}, {Key: "more", Value: more.Bool}, {Key: "after", Value: next}})
	}
	fmt.Fprintf(&out, "more = %t\nafter = ", more.Bool)
	if cursor == nil {
		out.WriteString("NULL\n")
	} else {
		out.WriteByte('[')
		for axis := range dims {
			if axis != 0 {
				out.WriteString(", ")
			}
			fmt.Fprintf(&out, "%d", cursor[axis])
		}
		out.WriteString("]\n")
	}
	out.Write(entries.Bytes())
	_, err = w.Write(out.Bytes())
	return err
}

// AreaRangeDimensions returns the arity of an ordered rectangle or cuboid.
func AreaRangeDimensions(tokens []string) int {
	area := parseAreaSelector(tokens)
	if area == nil || area.around {
		return 0
	}
	return area.dims
}

// IsMalformedAreaReply reports whether a consumed area reply broke the protocol.
func IsMalformedAreaReply(err error) bool {
	var malformed *areaReplyError
	return errors.As(err, &malformed)
}
