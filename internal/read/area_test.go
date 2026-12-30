package read

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func areaPageFixture(t *testing.T) (*chunkclient.Schema, Info, chunkclient.Value) {
	t.Helper()
	chunk := testwire.ModelChunk(t)
	schema := &chunkclient.Schema{Version: 7, Dims: 3, ChunkWidth: 2, ChunkHeight: 1, ChunkDepth: 1,
		Columns: chunk.Columns, ChunkColumns: chunk.MetadataColumns}
	info := Classify("GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2")
	if info.areaPage == nil {
		t.Fatal(info)
	}
	info.areaPage.maxChunks = 4096
	page := testwire.MapValue(testwire.BulkValue("chunks"), testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("-1"), testwire.IntValue("2"), testwire.IntValue("0"), chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: testwire.ModelForm(t)})),
		testwire.BulkValue("more"), chunkclient.Value{Kind: chunkclient.KindBool, Bool: true}, testwire.BulkValue("after"), testwire.ArrayValue(testwire.IntValue("-1"), testwire.IntValue("2"), testwire.IntValue("1")))
	return schema, info, page
}

func TestAreaPageClassificationAndOutput(t *testing.T) {
	schema, info, page := areaPageFixture(t)
	for _, asJSON := range []bool{false, true} {
		var out bytes.Buffer
		if err := printAreaPage(&out, schema, info, page, Options{JSON: asJSON, Blocks: true}); err != nil {
			t.Fatal(err)
		}
		if asJSON {
			if !strings.Contains(out.String(), `"more":true,"after":[-1,2,1]`) || !strings.Contains(out.String(), `"chunk_columns":{"flag":true,"label":null}`) {
				t.Fatal(out.String())
			}
		} else if !strings.HasPrefix(out.String(), "more = true\nafter = [-1, 2, 1]\nchunk -1 2 0\n") || !strings.Contains(out.String(), "chunk_columns:\n    flag = true\n") {
			t.Fatal(out.String())
		}
		info.withSchema = true
		out.Reset()
		if err := printReadMetadata(&out, schema, info, testwire.ArrayValue(testwire.IntValue("7"), page), Options{JSON: asJSON}); err != nil {
			t.Fatal(err)
		}
		if asJSON {
			var value struct {
				SchemaVersion uint64 `json:"schema_version"`
				Page          struct {
					Chunks []json.RawMessage `json:"chunks"`
					More   bool              `json:"more"`
					After  []int64           `json:"after"`
				} `json:"page"`
			}
			if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.SchemaVersion != 7 || !value.Page.More || len(value.Page.Chunks) != 1 || fmt.Sprint(value.Page.After) != "[-1 2 1]" {
				t.Fatal(out.String(), err)
			}
		} else if !strings.HasPrefix(out.String(), "schema_version = 7\nmore = true\n") {
			t.Fatal(out.String())
		}
	}
	classified := Classify(`GET AREA AROUND 1 2 0 RADIUS 3 FROM after COLUMNS limit,after WITH SCHEMA AFTER 0 2 0 LIMIT 2`)
	if classified.areaPage == nil || classified.areaPage.dims != 3 || classified.areaPage.limit != 2 || classified.areaPage.after == nil || *classified.areaPage.after != [3]int64{0, 2, 0} || !classified.withSchema || classified.Table != "after" || strings.Join(classified.Columns, ",") != "limit,after" {
		t.Fatal(classified)
	}
	clipped := Classify(`GET AREA AROUND 1 2RADIUS 3WITHIN-1 0TO 5 6FROM within COLUMNS within WHERE within > 1 LIMIT 2 AFTER 9 9`)
	if clipped.areaPage == nil || !clipped.areaPage.around || clipped.areaPage.first != [3]int64{-1} || clipped.areaPage.last != [3]int64{5, 6} || clipped.areaPage.limit != 2 || clipped.Table != "within" || strings.Join(clipped.Columns, ",") != "within" {
		t.Fatal(clipped)
	}
	compressed := Classify("GET AREA-1-2 TO 0 0 FROM after COLUMNS limit,after LIMIT 1AFTER-1-2 WITH SCHEMA")
	if compressed.areaPage == nil || compressed.areaPage.dims != 2 || compressed.Table != "after" || strings.Join(compressed.Columns, ",") != "limit,after" || !compressed.withSchema || compressed.areaPage.after == nil || *compressed.areaPage.after != ([3]int64{-1, -2, 0}) {
		t.Fatal(compressed)
	}
	if isAreaReadStatement("GET AREAS-1-2 FROM t") {
		t.Fatal("unrelated verb matched area budget")
	}
	for _, statement := range []string{"GET AREA 0 0 TO 1 1 FROM t LIMIT 0", "GET AREA 0 0 TO 1 1 FROM t AFTER 0 0 0", "GET AREA 0 0 TO 1 1 FROM t LIMIT 1 LIMIT 2", "GET AREA 0 0 0 TO 1 1 1 FROM t AFTER 0 0", "GET AREA 0 0 TO 1 1 FROM t AFTER 0 0 AFTER 0 1"} {
		if Classify(statement).areaPage != nil {
			t.Fatal(statement)
		}
	}
}

func TestAreaPageRejectsMalformedWithoutOutput(t *testing.T) {
	for _, defect := range []string{"missing", "duplicate", "cursor-arity", "cursor-null", "cursor-overflow", "cursor-outside", "cursor-no-progress", "cursor-skip", "completed-cursor", "completed-early", "order", "row-outside", "row-after-cursor", "limit", "table-arity", "entry", "ball-z"} {
		t.Run(defect, func(t *testing.T) {
			schema, info, page := areaPageFixture(t)
			switch defect {
			case "missing":
				page.Map = page.Map[:2]
			case "duplicate":
				page.Map = append(page.Map, page.Map[2])
			case "cursor-arity":
				page.Map[2].Value.Items = page.Map[2].Value.Items[:2]
			case "cursor-null":
				page.Map[2].Value = chunkclient.Value{Kind: chunkclient.KindNull}
			case "cursor-overflow":
				page.Map[2].Value.Items[0] = testwire.IntValue("9223372036854775808")
			case "cursor-outside":
				page.Map[2].Value.Items[0] = testwire.IntValue("3")
			case "cursor-no-progress":
				info.areaPage.after = &[3]int64{-1, 2, 1}
			case "cursor-skip":
				page.Map[2].Value.Items[0] = testwire.IntValue("0")
			case "completed-cursor":
				page.Map[1].Value.Bool = false
			case "completed-early":
				page.Map[1].Value.Bool = false
				page.Map[2].Value = chunkclient.Value{Kind: chunkclient.KindNull}
			case "order":
				page.Map[0].Value.Items = append(page.Map[0].Value.Items, page.Map[0].Value.Items[0])
			case "row-outside":
				page.Map[0].Value.Items[0].Items[0] = testwire.IntValue("-2")
			case "row-after-cursor":
				page.Map[0].Value.Items[0].Items[0] = testwire.IntValue("0")
			case "limit":
				info.areaPage.limit = 4097
			case "table-arity":
				schema.Dims = 2
			case "entry":
				page.Map[0].Value.Items[0].Items[3] = chunkclient.Value{Kind: chunkclient.KindNull}
			case "ball-z":
				info.areaPage = parseAreaSelector([]string{"AROUND", "0", "0", "0", "RADIUS", "1"})
				info.areaPage.maxChunks = 4096
				page.Map[0].Value.Items = nil
				page.Map[2].Value = testwire.ArrayValue(testwire.IntValue("1"), testwire.IntValue("0"), testwire.IntValue("1"))
			}
			var out bytes.Buffer
			if err := printAreaPage(&out, schema, info, page, Options{Blocks: true}); err == nil || out.Len() != 0 {
				t.Fatal(out.String(), err)
			}
		})
	}
}

func TestBlockSelectionPageUsesChunkCoordinates(t *testing.T) {
	schema, _, page := areaPageFixture(t)
	info := Classify(`GET BLOCKS -1 2 0 TO 4 2 1 FROM world WHERE (flag = true) LIMIT 2`)
	if info.areaPage == nil || !info.blockSelection {
		t.Fatal(info)
	}
	info.areaPage.maxChunks = 4096
	for _, json := range []bool{false, true} {
		var out bytes.Buffer
		if err := printAreaPage(&out, schema, info, page, Options{JSON: json}); err != nil {
			t.Fatal(err)
		}
		want := "after = [-1, 2, 1]"
		if json {
			want = `"after":[-1,2,1]`
		}
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
	page.Map[2].Value.Items[0] = testwire.IntValue("-2")
	var out bytes.Buffer
	if err := printAreaPage(&out, schema, info, page, Options{}); err == nil || out.Len() != 0 {
		t.Fatal(err, out.String())
	}
	if info := Classify(`GET BLOCKS 0 0 TO 1 1 FROM world COLUMNS "`); info.Kind != Other {
		t.Fatal(info)
	}
}

func TestAreaPageEmptyAndExactCursor(t *testing.T) {
	schema, info, page := areaPageFixture(t)
	page.Map[0].Value.Items = nil
	info.areaPage = parseAreaSelector([]string{strconv.FormatInt(math.MinInt64, 10), "0", "0", "TO", strconv.FormatInt(math.MaxInt64, 10), "0", "0"})
	info.areaPage.maxChunks = 4096
	page.Map[2].Value = testwire.ArrayValue(testwire.IntValue(strconv.FormatInt(math.MinInt64, 10)), testwire.IntValue("0"), testwire.IntValue("0"))
	var out bytes.Buffer
	if err := printAreaPage(&out, schema, info, page, Options{JSON: true}); err != nil || !strings.Contains(out.String(), `"after":["-9223372036854775808",0,0]`) {
		t.Fatal(out.String(), err)
	}
	page.Map[1].Value.Bool = false
	page.Map[2].Value = chunkclient.Value{Kind: chunkclient.KindNull}
	info.areaPage.after = &[3]int64{math.MaxInt64, 0, 0}
	out.Reset()
	if err := printAreaPage(&out, schema, info, page, Options{}); err != nil || out.String() != "more = false\nafter = NULL\n(empty)\n" {
		t.Fatal(out.String(), err)
	}
	request := parseAreaSelector([]string{"AROUND", "0", "0", "0", "RADIUS", strconv.FormatInt(math.MaxInt64, 10)})
	if !request.contains([3]int64{math.MaxInt64, 0, 0}) || request.contains([3]int64{math.MaxInt64, 0, 1}) {
		t.Fatal("wide Euclidean boundary")
	}
}

func TestAreaAggregateDecodeBudget(t *testing.T) {
	columns := make([]chunkclient.Value, 1024)
	names := make([]string, len(columns))
	for i := range columns {
		names[i] = fmt.Sprintf("v%d", i)
		columns[i] = testwire.MapValue(testwire.BulkValue("id"), testwire.IntValue(strconv.Itoa(i+1)), testwire.BulkValue("name"), testwire.BulkValue(names[i]), testwire.BulkValue("type"), testwire.BulkValue("text(1)"), testwire.BulkValue("null"), chunkclient.Value{Kind: chunkclient.KindBool, Bool: true}, testwire.BulkValue("required"), chunkclient.Value{Kind: chunkclient.KindBool}, testwire.BulkValue("default"), chunkclient.Value{Kind: chunkclient.KindNull})
	}
	schema, err := chunkclient.ParseDescribe(testwire.MapValue(testwire.BulkValue("table"), testwire.BulkValue("t"), testwire.BulkValue("version"), testwire.IntValue("7"), testwire.BulkValue("chunk"), testwire.ArrayValue(testwire.IntValue("1024"), testwire.IntValue("1")), testwire.BulkValue("large"), testwire.ArrayValue(testwire.IntValue("1"), testwire.IntValue("1")), testwire.BulkValue("options"), testwire.MapValue(), testwire.BulkValue("columns"), testwire.ArrayValue(columns...)))
	if err != nil {
		t.Fatal(err)
	}
	form := testwire.SparseAreaForm(1024)
	cost, err := chunkclient.ChunkDecodeArrayBytes(schema, names, form, true)
	if err != nil {
		t.Fatal(err)
	}
	count := int((64*1024*1024)/cost) + 1
	if count > 4096 || cost >= 64*1024*1024 {
		t.Fatal(cost, count)
	}
	rows := make([]chunkclient.Value, count)
	for i := range rows {
		rows[i] = testwire.ArrayValue(testwire.IntValue(strconv.Itoa(i)), testwire.IntValue("0"), chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: form})
	}
	var out bytes.Buffer
	if err := printArea(&out, schema, names, testwire.ArrayValue(rows...), Options{Blocks: true}); err == nil || !strings.Contains(err.Error(), "decoded arrays") || out.Len() != 0 {
		t.Fatal(out.Len(), err)
	}
	if err := printArea(&out, schema, names[:1], testwire.ArrayValue(rows...), Options{Blocks: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "v0 = NULL") {
		t.Fatal("narrow projection was not decoded")
	}
}

// TestAreaProgressExactPrefixes compares every page end with a plain list of
// cells, for cursors inside and outside the area.
func TestAreaProgressExactPrefixes(t *testing.T) {
	for _, selector := range []string{
		"-1 -1 TO 1 1", "-1 -1 -1 TO 0 1 0", "AROUND 0 0 RADIUS 2", "AROUND 0 0 0 RADIUS 1",
		"AROUND 0 0 RADIUS 2 WITHIN 0 -1 TO 9 1", "AROUND 0 0 RADIUS 2 WITHIN 1 1 TO 2 2", "AROUND 0 0 RADIUS 1 WITHIN 1 1 TO 2 2",
		"AROUND 0 0 0 RADIUS 2 WITHIN -2 0 1 TO 0 2 2", "AROUND 0 0 0 RADIUS 2 WITHIN 1 1 1 TO 2 2 2",
	} {
		request := parseAreaSelector(strings.Fields(selector))
		if request == nil {
			t.Fatal(selector)
		}
		var all, points [][3]int64
		for x := int64(-3); x <= 3; x++ {
			for y := int64(-3); y <= 3; y++ {
				for z := int64(-3); z <= 3; z++ {
					if request.dims == 2 && z != 0 {
						continue
					}
					point := [3]int64{x, y, z}
					all = append(all, point)
					inside := true
					for axis := range request.dims {
						inside = inside && point[axis] >= request.first[axis] && point[axis] <= request.last[axis]
					}
					if request.around {
						inside = inside && x*x+y*y+z*z <= int64(request.radius*request.radius)
					}
					if inside != request.contains(point) {
						t.Fatal(selector, point, inside)
					}
					if inside {
						points = append(points, point)
					}
				}
			}
		}
		for from := -1; from < len(all); from++ {
			start := 0
			request.after = nil
			if from >= 0 {
				request.after = &all[from]
				for start < len(points) && !CoordLess(all[from], points[start], 3) {
					start++
				}
			}
			for limit := 1; limit <= len(points)+1; limit++ {
				if got, err := request.validProgressChecked(nil, uint64(limit), nil); err != nil || got != (len(points)-start <= limit) {
					t.Fatalf("%s after=%v limit=%d: completed %t %v", selector, request.after, limit, got, err)
				}
				for end := range points {
					want := end >= start && end-start < limit && end != len(points)-1
					if got, err := request.validProgressChecked(&points[end], uint64(limit), nil); err != nil || got != want {
						t.Fatalf("%s after=%v cursor=%v limit=%d: %t %v, want %t", selector, request.after, points[end], limit, got, err, want)
					}
				}
			}
			if outside := (&[3]int64{3, 3, 3}); request.validProgress(outside, 1000) {
				t.Fatal(selector, "cursor outside the area")
			}
		}
	}
}

func TestClippedBallAtTheEndsOfTheCoordinates(t *testing.T) {
	low, high := strconv.FormatInt(math.MinInt64, 10), strconv.FormatInt(math.MaxInt64, 10)
	for _, tc := range []struct {
		selector string
		cells    uint64
	}{
		{"AROUND 0 0 0 RADIUS " + high + " WITHIN " + high + " -1 -1 TO " + high + " 1 1", 1},
		{"AROUND " + low + " " + low + " RADIUS " + high + " WITHIN -1 " + low + " TO " + high + " " + low, 1},
		{"AROUND " + low + " " + low + " RADIUS " + high + " WITHIN 0 " + low + " TO " + high + " " + high, 0},
		{"AROUND " + high + " " + high + " RADIUS 1 WITHIN " + low + " " + low + " TO " + high + " " + high, 3},
	} {
		request := parseAreaSelector(strings.Fields(tc.selector))
		if request == nil {
			t.Fatal(tc.selector)
		}
		if !request.validProgress(nil, max(tc.cells, 1)) || tc.cells > 1 && request.validProgress(nil, tc.cells-1) || (request.firstPoint() == nil) != (tc.cells == 0) {
			t.Fatal(tc.selector)
		}
	}
	for _, malformed := range []string{
		"AROUND 0 0 RADIUS 1 WITHIN", "AROUND 0 0 RADIUS 1 WITHIN 0 0", "AROUND 0 0 RADIUS 1 WITHIN 1 0 TO 0 0", "AROUND 0 0 RADIUS 1 0 0 TO 1 1",
		"AROUND 0 0 RADIUS 1 WITHIN 0 0 0 TO 1 1 1", "AROUND 0 0 RADIUS 1 WITHIN AROUND 0 0 RADIUS 1", "0 0 TO 1 1 WITHIN 0 0 TO 1 1", "AROUND 0 0 RADIUS",
	} {
		if parseAreaSelector(strings.Fields(malformed)) != nil {
			t.Error("accepted", malformed)
		}
	}
}

// TestAreaPageAfterOutsideCursor checks whole pages that start at a cursor
// outside their area.
func TestAreaPageAfterOutsideCursor(t *testing.T) {
	schema, _, page := areaPageFixture(t)
	form := page.Map[0].Value.Items[0].Items[3]
	coordinates := func(point string) []chunkclient.Value {
		var values []chunkclient.Value
		for _, axis := range strings.Fields(point) {
			values = append(values, testwire.IntValue(axis))
		}
		return values
	}
	for _, tc := range []struct {
		statement, cursor string
		rows              []string
		valid             bool
	}{
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER -5 9 9", "-1 2 1", []string{"-1 2 0"}, true},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 0 1 7", "0 2 1", []string{"0 2 0", "0 2 1"}, true},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 0 2 7", "1 2 1", []string{"1 2 0"}, true},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 2 3 0", "", nil, true},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 1 9 9", "", []string{"2 2 1"}, true},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 0 1 7", "1 2 0", nil, false},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 0 2 7", "1 2 1", []string{"0 2 1"}, false},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER 2 3 0", "", []string{"2 2 1"}, false},
		{"GET AREA -1 2 0 TO 2 2 1 FROM world LIMIT 2 AFTER -5 9 9", "", nil, false},
		{"GET BLOCKS -1 2 0 TO 4 2 1 FROM world LIMIT 2 AFTER 0 0 0", "0 2 1", []string{"0 2 0"}, true},
		{"GET AREA AROUND 0 0 0 RADIUS 1 FROM world LIMIT 3 AFTER -1 5 5", "0 0 0", []string{"0 -1 0", "0 0 0"}, true},
		{"GET AREA AROUND 0 0 0 RADIUS 1 FROM world LIMIT 3 AFTER 0 0 7", "", []string{"0 1 0", "1 0 0"}, true},
		{"GET AREA AROUND 0 0 0 RADIUS 1 WITHIN 0 0 0 TO 9 9 9 FROM world LIMIT 3 AFTER -1 5 5", "0 1 0", []string{"0 0 1"}, true},
		{"GET AREA AROUND 0 0 0 RADIUS 1 WITHIN 0 0 0 TO 9 9 9 FROM world LIMIT 3 AFTER -1 5 5", "0 1 0", []string{"0 -1 0"}, false},
		{"GET AREA AROUND 0 0 0 RADIUS 1 WITHIN 0 0 0 TO 9 9 9 FROM world LIMIT 3 AFTER -1 5 5", "", nil, false},
		{"GET AREA AROUND 0 0 0 RADIUS 1 WITHIN 1 1 0 TO 9 9 9 FROM world LIMIT 3", "", nil, true},
	} {
		info := Classify(tc.statement)
		if info.areaPage == nil {
			t.Fatal(tc.statement)
		}
		info.areaPage.maxChunks = 4096
		rows := []chunkclient.Value{}
		for _, row := range tc.rows {
			rows = append(rows, testwire.ArrayValue(append(coordinates(row), form)...))
		}
		page.Map[0].Value.Items = rows
		page.Map[1].Value.Bool = tc.cursor != ""
		page.Map[2].Value = chunkclient.Value{Kind: chunkclient.KindNull}
		if tc.cursor != "" {
			page.Map[2].Value = testwire.ArrayValue(coordinates(tc.cursor)...)
		}
		var out bytes.Buffer
		if err := printAreaPage(&out, schema, info, page, Options{}); (err == nil) != tc.valid || strings.Count(out.String(), "chunk ") != len(tc.rows) && tc.valid {
			t.Errorf("%s: cursor %q rows %q: %v %q", tc.statement, tc.cursor, tc.rows, err, out.String())
		}
	}
}

func TestAreaBoxProgressHasConstantWork(t *testing.T) {
	request := areaPageRequest{dims: 3, first: [3]int64{math.MinInt64, math.MinInt64, math.MinInt64}, last: [3]int64{math.MaxInt64, math.MaxInt64, math.MaxInt64}}
	check := func(cursor *[3]int64, limit uint64, want bool) {
		t.Helper()
		calls := 0
		got, err := request.validProgressChecked(cursor, limit, func() error {
			calls++
			if calls > 2 {
				return errors.New("rectangle validation enumerated cells")
			}
			return nil
		})
		if err != nil || got != want || calls != 2 {
			t.Fatal(got, err, calls, want)
		}
	}
	check(nil, math.MaxUint64, false)
	request.after = &[3]int64{math.MaxInt64, math.MaxInt64, math.MaxInt64 - 1}
	check(nil, 1, true)
	request.after = &[3]int64{math.MaxInt64, math.MaxInt64, math.MaxInt64 - 2}
	check(&[3]int64{math.MaxInt64, math.MaxInt64, math.MaxInt64 - 1}, 1, true)
	request = areaPageRequest{dims: 2, first: [3]int64{math.MinInt64, 0}, last: [3]int64{math.MaxInt64, 0}}
	check(nil, math.MaxUint64, false)
	request.after = &[3]int64{math.MinInt64, 0}
	check(nil, math.MaxUint64, true)
}

func TestAreaBallProgressChecksWholeRowsAndDeadline(t *testing.T) {
	for _, dims := range []int{2, 3} {
		request := *parseAreaSelector(strings.Fields("AROUND" + strings.Repeat(" 0", dims) + " RADIUS 2"))
		rows, cells := 5, 13
		if dims == 3 {
			rows, cells = 13, 33
		}
		calls := 0
		valid, err := request.validProgressChecked(nil, uint64(cells), func() error { calls++; return nil })
		if err != nil || !valid || calls != rows+2 {
			t.Fatal(dims, valid, err, calls)
		}
		calls = 0
		_, err = request.validProgressChecked(nil, uint64(cells), func() error {
			calls++
			if calls == 3 {
				return context.DeadlineExceeded
			}
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 3 {
			t.Fatal(err, calls)
		}
	}
}

func TestAreaBallProgressInterruptsBetweenRows(t *testing.T) {
	request := parseAreaSelector(strings.Fields("AROUND 0 0 0 RADIUS 2"))
	calls := 0
	valid, err := request.validProgressChecked(nil, 33, func() error {
		calls++
		if calls == 3 {
			return context.DeadlineExceeded
		}
		return nil
	})
	if valid || !errors.Is(err, context.DeadlineExceeded) || calls != 3 {
		t.Fatal(valid, err, calls)
	}
}

func TestAreaResponseRetainsOriginalDeadline(t *testing.T) {
	schema, info, page := areaPageFixture(t)
	for _, metadata := range []bool{false, true} {
		info.withSchema = metadata
		value := page
		if metadata {
			value = testwire.ArrayValue(testwire.IntValue("7"), page)
		}
		var out bytes.Buffer
		err := printAreaResponse(&out, schema, info, chunkclient.Reply{Value: value, Deadline: time.Unix(1, 0)}, Options{})
		var rejected *areaReplyError
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &rejected) || out.Len() != 0 {
			t.Fatal(err, out.String())
		}
		if err = printAreaResponse(&out, schema, info, chunkclient.Reply{Value: value, Deadline: time.Now().Add(time.Hour)}, Options{}); err != nil || out.Len() == 0 {
			t.Fatal(err, out.String())
		}
	}
}

func TestAreaDeadlineExpiresDuringDecodePreparation(t *testing.T) {
	schema, info, page := areaPageFixture(t)
	start := time.Unix(10, 0)
	for _, metadata := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "schema"}[metadata], func(t *testing.T) {
			info.withSchema = metadata
			value := page
			if metadata {
				value = testwire.ArrayValue(testwire.IntValue("7"), page)
			}
			response := chunkclient.Reply{Value: value, Deadline: start.Add(time.Second)}
			var output bytes.Buffer
			// Initial guard, page/map/progress/row checks and area formatting use
			// twelve checks; only the thirteenth is the final preparation guard.
			const finalCheck = 13
			observed := 0
			err := printAreaResponseWithClock(&output, schema, info, response, Options{}, func() time.Time {
				observed++
				if observed == finalCheck {
					return response.Deadline
				}
				return start
			})
			var rejected *areaReplyError
			if observed != finalCheck || output.Len() != 0 || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &rejected) {
				t.Fatal(observed, finalCheck, output.String(), err)
			}
		})
	}

}

type areaAdvancingOutput struct {
	clock    *time.Time
	deadline time.Time
	err      error
	output   bytes.Buffer
}

func (w *areaAdvancingOutput) Write(data []byte) (int, error) {
	*w.clock = w.deadline
	if w.err != nil {
		return 0, w.err
	}
	return w.output.Write(data)
}

func TestAreaPublicationPreservesLocalOutputErrors(t *testing.T) {
	schema, info, page := areaPageFixture(t)
	start := time.Unix(10, 0)
	for _, localErr := range []error{nil, io.ErrClosedPipe} {
		clock := start
		response := chunkclient.Reply{Value: page, Deadline: start.Add(time.Second)}
		output := &areaAdvancingOutput{clock: &clock, deadline: response.Deadline, err: localErr}
		err := printAreaResponseWithClock(output, schema, info, response, Options{}, func() time.Time { return clock })
		var rejected *areaReplyError
		if !errors.Is(err, localErr) || errors.As(err, &rejected) || errors.Is(err, context.DeadlineExceeded) || clock != response.Deadline {
			t.Fatal(err, localErr, clock)
		}
		if localErr == nil && output.output.Len() == 0 {
			t.Fatal("successful publication emitted no output")
		}
	}
}
