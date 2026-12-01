package read

import (
	"bytes"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestChunkModelExplicitThirdAxisOutput(t *testing.T) {
	for _, z := range []int64{0, -3} {
		chunk := testwire.ModelChunk(t)
		var out bytes.Buffer
		if err := PrintChunk(&out, chunk, -1, 2, Options{Blocks: true}, z); err != nil {
			t.Fatal(err)
		}
		want := "block -1 2 " + strconv.FormatInt(z, 10) + "\n"
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
		out.Reset()
		if err := PrintChunk(&out, chunk, -1, 2, Options{Blocks: true, JSON: true}, z); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"z":`+strconv.FormatInt(z, 10)) {
			t.Fatal(out.String())
		}
	}
	for statement, want := range map[string]Info{
		`GET CHUNK -1 2 0 FROM world COLUMNS "with", "a""b"`:          {Kind: statementGetChunk, Table: "world", Columns: []string{"with", `a"b`}, cx: -1, cy: 2, dims: 3},
		`GET BLOCK 0 0 -1 FROM world WITH VERSION`:                    {Kind: statementGetBlock, Table: "world", cz: -1, dims: 3, withVersion: true},
		`GET CHUNK 0 0 0 FROM world COLUMNS with,version`:             {Kind: statementGetChunk, Table: "world", dims: 3, Columns: []string{"with", "version"}},
		`GET BLOCK 0 0 0 FROM world COLUMNS with,version WITH SCHEMA`: {Kind: statementGetBlock, Table: "world", dims: 3, Columns: []string{"with", "version"}, withSchema: true},
		`GET CHUNK 0 0 0 0 FROM world`:                                {},
	} {
		if got := Classify(statement); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v want %+v", statement, got, want)
		}
	}
}

func TestChunkModelMetadataOutput(t *testing.T) {
	chunk := testwire.ModelChunk(t)
	var out bytes.Buffer
	if err := PrintChunk(&out, chunk, 0, 0, Options{Blocks: true}); err != nil {
		t.Fatal(err)
	}
	want := "version = 9\nschema_version = 7\ncommit_time_ms = 11\npresent = 1 of 2 blocks\nchunk_columns:\n  flag = true\n  label = NULL\nblock 1 0\n  n = 7\n  text = ''\n"
	if out.String() != want {
		t.Fatalf("want %q got %q", want, out.String())
	}
	out.Reset()
	if err := PrintChunk(&out, chunk, 0, 0, Options{JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"commit_time_ms":11`) || !strings.Contains(out.String(), `"chunk_columns":{"flag":true,"label":null}`) {
		t.Fatal(out.String())
	}
	chunk.Private = true
	chunk.Version = 0
	chunk.CommitTimeMS = 0
	out.Reset()
	if err := PrintChunk(&out, chunk, 0, 0, Options{JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"version":null`) || !strings.Contains(out.String(), `"commit_time_ms":null`) || !strings.Contains(out.String(), `"private":true`) {
		t.Fatal(out.String())
	}
}

func TestChunkModelWorldCoordinateOverflowOutput(t *testing.T) {
	chunk := &chunkclient.Chunk{Width: 2, Height: 2, Present: []bool{false, true, false, false}, Columns: []chunkclient.Column{{Name: "n", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}}, Values: [][]chunkclient.Value{{{Kind: chunkclient.KindNull}, {Kind: chunkclient.KindInteger, Text: "7"}, {Kind: chunkclient.KindNull}, {Kind: chunkclient.KindNull}}}}
	var out bytes.Buffer
	if err := PrintChunk(&out, chunk, math.MaxInt64, 0, Options{Blocks: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "block [9223372036854775807,1] 0\n") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := PrintChunk(&out, chunk, math.MaxInt64, 0, Options{Blocks: true, JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"x":["9223372036854775807",1]`) {
		t.Fatal(out.String())
	}
	chunk.Scale, chunk.Reduction = 2, "MAX"
	out.Reset()
	if err := PrintChunk(&out, chunk, math.MaxInt64, 0, Options{Blocks: true, JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"x":["9223372036854775807",2]`) {
		t.Fatal(out.String())
	}
}
