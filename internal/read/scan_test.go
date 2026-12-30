package read

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func modelScanFixture(t *testing.T) (*chunkclient.Schema, chunkclient.Value) {
	t.Helper()
	chunk := testwire.ModelChunk(t)
	schema := &chunkclient.Schema{Version: 7, Epoch: strings.Repeat("a", 32), Dims: 3, ChunkWidth: 2, ChunkHeight: 1, ChunkDepth: 1, Columns: chunk.Columns, ChunkColumns: chunk.MetadataColumns}
	integer := func(n string) chunkclient.Value { return chunkclient.Value{Kind: chunkclient.KindInteger, Text: n} }
	reply := chunkclient.Value{Kind: chunkclient.KindMap}
	for _, pair := range []struct {
		key   string
		value chunkclient.Value
	}{
		{"chunks", chunkclient.Value{Kind: chunkclient.KindArray, Items: []chunkclient.Value{
			{Kind: chunkclient.KindArray, Items: []chunkclient.Value{integer("-1"), integer("2"), integer("0"), integer("9"), {Kind: chunkclient.KindBulk, Bulk: testwire.ModelForm(t)}}},
			{Kind: chunkclient.KindArray, Items: []chunkclient.Value{integer("0"), integer("0"), integer("-1"), integer("18446744073709551615"), {Kind: chunkclient.KindNull}}},
		}}},
		{"more", chunkclient.Value{Kind: chunkclient.KindBool}},
		{"epoch", chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(schema.Epoch)}},
		{"position", chunkclient.Value{Kind: chunkclient.KindNull}},
		{"retained_deletion_floor", integer("3")},
	} {
		reply.Map = append(reply.Map, chunkclient.MapEntry{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(pair.key)}, Value: pair.value})
	}
	return schema, reply
}

func TestChunkModelScanOutput(t *testing.T) {
	schema, reply := modelScanFixture(t)
	info := Classify(`SCAN CHUNKS FROM world AFTER -2 0 0 SINCE 3 LIMIT 4 WITH DATA`)
	if info.Kind != statementScanChunks || info.scanSince == nil || *info.scanSince != 3 {
		t.Fatal(info)
	}
	var out bytes.Buffer
	if err := printChunkScan(&out, schema, info, reply, Options{Blocks: true, JSON: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"cx":-1,"cy":2,"cz":0`, `"chunk_columns":{"flag":true,"label":null}`, `"z":0`, `"version":"18446744073709551615","deleted":true,"chunk":null`, `"position":null`, `"retained_deletion_floor":3`} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	out.Reset()
	if err := printChunkScan(&out, schema, info, reply, Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "chunk -1 2 0\n") || !strings.Contains(out.String(), "chunk 0 0 -1\n  version = 18446744073709551615\n  deleted = true\n") {
		t.Fatal(out.String())
	}
}

func TestChunkModelScanRejectsInvalidIdentity(t *testing.T) {
	for _, mode := range []string{"ordinary tombstone", "version", "zero version", "epoch", "floor", "order", "more empty", "frontier"} {
		t.Run(mode, func(t *testing.T) {
			schema, reply := modelScanFixture(t)
			info := Classify(`SCAN CHUNKS FROM world SINCE 3 WITH DATA`)
			switch mode {
			case "ordinary tombstone":
				info.scanSince = nil
			case "version":
				reply.Map[0].Value.Items[0].Items[3].Text = "8"
			case "zero version":
				reply.Map[0].Value.Items[0].Items[3].Text = "0"
			case "epoch":
				reply.Map[2].Value.Bulk = []byte(strings.Repeat("b", 32))
			case "floor":
				reply.Map[4].Value.Text = "4"
			case "order":
				reply.Map[0].Value.Items[1].Items[0].Text = "-2"
			case "more empty":
				reply.Map[0].Value.Items = nil
				reply.Map[1].Value.Bool = true
			case "frontier":
				reply.Map[3].Value = chunkclient.Value{Kind: chunkclient.KindInteger, Text: "-1"}
			}
			var out bytes.Buffer
			if err := printChunkScan(&out, schema, info, reply, Options{JSON: true}); err == nil || out.Len() != 0 {
				t.Fatal("invalid page emitted", err, out.String())
			}
		})
	}
}

func TestFilteredScanReadsAfter(t *testing.T) {
	schema, reply := modelScanFixture(t)
	info := Classify(`SCAN CHUNKS FROM world AREA 0 0 0 TO 2 3 0 LIMIT 4 WHERE kind > 2 AND POS_X < 9 WITH DATA COLUMNS kind`)
	if info.Kind != statementScanChunks || !info.scanWhere || len(info.Columns) != 1 {
		t.Fatal(info)
	}
	if Classify(`SCAN CHUNKS FROM world WHERE kind > 2`).Kind == statementScanChunks {
		t.Fatal("a scan without data took the data renderer")
	}
	empty := chunkclient.Value{Kind: chunkclient.KindArray}
	set := func(key string, value chunkclient.Value) chunkclient.Value {
		out := chunkclient.Value{Kind: chunkclient.KindMap}
		found := false
		for _, entry := range reply.Map {
			if string(entry.Key.Bulk) == key {
				entry.Value, found = value, true
			}
			out.Map = append(out.Map, entry)
		}
		if !found {
			out.Map = append(out.Map, chunkclient.MapEntry{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(key)}, Value: value})
		}
		return out
	}
	integer := func(n string) chunkclient.Value { return chunkclient.Value{Kind: chunkclient.KindInteger, Text: n} }
	point := chunkclient.Value{Kind: chunkclient.KindArray, Items: []chunkclient.Value{integer("1"), integer("2"), integer("0")}}
	reply = set("chunks", empty)
	reply = set("more", chunkclient.Value{Kind: chunkclient.KindBool, Bool: true})
	page := set("after", point)
	var out bytes.Buffer
	if err := printChunkScan(&out, schema, info, page, Options{JSON: true}); err != nil || !strings.Contains(out.String(), `"chunks":[],"more":true,"after":[1,2,0]`) {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	if err := printChunkScan(&out, schema, info, page, Options{}); err != nil || !strings.Contains(out.String(), "after = 1 2 0\n") {
		t.Fatal(out.String(), err)
	}
	outside := chunkclient.Value{Kind: chunkclient.KindArray, Items: []chunkclient.Value{integer("3"), integer("2"), integer("0")}}
	for _, broken := range []chunkclient.Value{reply, set("after", chunkclient.Value{Kind: chunkclient.KindNull}), set("after", empty), set("after", outside)} {
		if err := printChunkScan(&out, schema, info, broken, Options{}); err == nil {
			t.Fatal("accepted a broken filtered page")
		}
	}
}

func TestScanAreaSelector(t *testing.T) {
	schema, reply := modelScanFixture(t)
	info := Classify(`SCAN CHUNKS FROM world AREA -1 0 -1 TO 0 2 0 WITH DATA SINCE 3`)
	if info.Kind != statementScanChunks || info.scanArea == nil || info.scanArea.dims != 3 || info.scanArea.around || info.scanSince == nil || *info.scanSince != 3 {
		t.Fatal(info)
	}
	var out bytes.Buffer
	if err := printChunkScan(&out, schema, info, reply, Options{}); err != nil || !strings.Contains(out.String(), "chunk -1 2 0\n") {
		t.Fatal(out.String(), err)
	}
	ball := Classify(`SCAN CHUNKS FROM world AREA AROUND 0 1 0 RADIUS 1 AFTER -2 0 0 LIMIT 2 SINCE 3 WITH DATA COLUMNS kind`)
	if ball.Kind != statementScanChunks || ball.scanArea == nil || !ball.scanArea.around || ball.scanArea.radius != 1 || len(ball.Columns) != 1 {
		t.Fatal(ball)
	}
	clipped := Classify(`SCAN CHUNKS FROM world AREA AROUND 0 2 0 RADIUS 3 WITHIN -9 0 -9 TO 0 9 9 SINCE 3 WITH DATA`)
	if clipped.Kind != statementScanChunks || clipped.scanArea == nil || !clipped.scanArea.around {
		t.Fatal(clipped)
	}
	out.Reset()
	if err := printChunkScan(&out, schema, clipped, reply, Options{}); err != nil || !strings.Contains(out.String(), "chunk -1 2 0\n") {
		t.Fatal(out.String(), err)
	}
	// The page holds -1 2 0, which lies outside each of these areas.
	for _, statement := range []string{
		`SCAN CHUNKS FROM world AREA AROUND 0 2 0 RADIUS 3 WITHIN 0 0 -9 TO 9 9 9 SINCE 3 WITH DATA`,
		`SCAN CHUNKS FROM world AREA AROUND 0 1 0 RADIUS 1 SINCE 3 WITH DATA`,
		`SCAN CHUNKS FROM world AREA 0 0 -1 TO 0 0 0 SINCE 3 WITH DATA`,
		`SCAN CHUNKS FROM world AREA -5 -5 TO 5 5 SINCE 3 WITH DATA`,
	} {
		out.Reset()
		if err := printChunkScan(&out, schema, Classify(statement), reply, Options{JSON: true}); err == nil || out.Len() != 0 {
			t.Error("printed a chunk outside the area", statement, out.String())
		}
	}
	// Metadata rows omit the form but must still lie inside the selector.
	info = Classify(`SCAN CHUNKS FROM world AREA 0 0 -1 TO 0 0 0 SINCE 3`)
	for i := range reply.Map[0].Value.Items {
		entry := &reply.Map[0].Value.Items[i]
		entry.Items = entry.Items[:4]
	}
	if _, err := validateScanPage(info, reply, nil); info.Kind != ScanIndex || err == nil || !strings.Contains(err.Error(), "chunk outside the scanned area") {
		t.Fatalf("metadata scan outside the area: %+v, %v", info, err)
	}
	for _, statement := range []string{
		`SCAN CHUNKS FROM world AREA 1 0 TO 0 0 WITH DATA`,
		`SCAN CHUNKS FROM world AREA 0 0 WITH DATA`,
		`SCAN CHUNKS FROM world AREA 0 0 TO 1 WITH DATA`,
		`SCAN CHUNKS FROM world AREA AROUND 0 0 WITH DATA`,
		`SCAN CHUNKS FROM world LIMIT 2 AREA 0 0 TO 1 1 WITH DATA`,
	} {
		if Classify(statement).Kind == statementScanChunks {
			t.Error("took a malformed AREA for the data renderer:", statement)
		}
	}
}
