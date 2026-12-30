package integration

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestCLIAggregateReplies(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (h i64, u u64 NULL, d f64 NULL) CHUNK 2 x 2")
	s.ok(t, "SET BLOCK 0 0 IN world h = 9223372036854775807, u = 18446744073709551615")
	s.ok(t, "SET BLOCK 1 0 IN world h = 9223372036854775807, d = 2.5")
	s.ok(t, "SET BLOCK 2 2 IN world h = 1")
	const total = "AGGREGATE AREA 0 0 TO 1 1 FROM world COUNT(*), SUM(h), MAX(u), AVG(d)"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{total}, "count(*) = 3\nsum(h) = 18446744073709551615\nmax(u) = 18446744073709551615\navg(d) = 2.5\n"},
		{[]string{"--json", total}, `{"count(*)":3,"sum(h)":"18446744073709551615","max(u)":"18446744073709551615","avg(d)":2.5}` + "\n"},
		{[]string{"AGGREGATE AREA 0 0 TO 1 1 FROM world COUNT(*), SUM(h), MAX(u) BY CHUNK"}, "1) [0, 0, 2, 18446744073709551614, 18446744073709551615]\n2) [1, 1, 1, 1, NULL]\n"},
		{[]string{"--json", "AGGREGATE AREA 0 0 TO 1 1 FROM world COUNT(*), SUM(h), MAX(u) BY CHUNK"}, `[[0,0,2,"18446744073709551614","18446744073709551615"],[1,1,1,1,null]]` + "\n"},
		{[]string{"AGGREGATE CHUNK 5 5 FROM world COUNT(*), SUM(h)"}, "count(*) = 0\nsum(h) = NULL\n"},
		{[]string{"AGGREGATE CHUNK 5 5 FROM world COUNT(*) BY CHUNK"}, "(empty)\n"},
		{[]string{"--json", "AGGREGATE CHUNK 5 5 FROM world COUNT(*) BY CHUNK"}, "[]\n"},
	} {
		if got := s.ok(t, c.args...); got != c.want {
			t.Errorf("%v:\ngot  %q\nwant %q", c.args, got, c.want)
		}
	}
}

func TestCLIAreaPages(t *testing.T) {
	for _, tls := range []bool{false, true} {
		for _, dims := range []int{2, 3} {
			t.Run(fmt.Sprintf("TLS=%t/dims=%d", tls, dims), func(t *testing.T) {
				s := startServerConfigured(t, tls, false, 2, "--max-area-chunks", "2", "--max-area-response-bytes", "256", "--txn-max-written-chunks", "1", "--txn-max-read-chunks", "2")
				third, depth := "", ""
				if dims == 3 {
					third, depth = " 0", " x 1"
				}
				s.ok(t, "CREATE TABLE t (v u8 DEFAULT 0) CHUNK 1 x 1"+depth+" CHUNK COLUMNS (tag u8 DEFAULT 7)")
				s.ok(t, "SET BLOCK 5 0"+third+" IN t v=9")
				selector := "GET AREA 0 0" + third + " TO 5 0" + third + " FROM t"
				read := func(statement string) map[string]any {
					t.Helper()
					var page map[string]any
					decoder := json.NewDecoder(strings.NewReader(s.ok(t, "--json", statement)))
					decoder.UseNumber()
					if err := decoder.Decode(&page); err != nil {
						t.Fatal(err)
					}
					return page
				}
				first := read(selector + " LIMIT 2")
				if first["more"] != true || len(first["chunks"].([]any)) != 0 || first["after"].([]any)[0] != json.Number("1") || len(first["after"].([]any)) != dims {
					t.Fatal(first)
				}
				compressed := "GET AREA-1-2 TO 0 0 FROM t LIMIT 1"
				if dims == 3 {
					compressed = "GET AREA-1-2-3 TO 0 0 0 FROM t LIMIT 1"
				}
				compact := read(compressed)
				if compact["more"] != true || len(compact["after"].([]any)) != dims || compact["after"].([]any)[0] != json.Number("-1") || compact["after"].([]any)[1] != json.Number("-2") {
					t.Fatal("compressed area prefix", compact)
				}
				last := read(selector + " COLUMNS v WITH SCHEMA AFTER 3 0" + third + " LIMIT 2")
				page := last["page"].(map[string]any)
				chunk := page["chunks"].([]any)[0].(map[string]any)
				if last["schema_version"] != json.Number("1") || page["more"] != false || page["after"] != nil || chunk["cx"] != json.Number("5") || chunk["projected"] != true || chunk["chunk_columns"].(map[string]any)["tag"] != json.Number("7") {
					t.Fatal(last)
				}
				if dims == 3 && chunk["cz"] != json.Number("0") {
					t.Fatal(chunk)
				}
				completed := read(selector + " AFTER 5 0" + third)
				if completed["more"] != false || completed["after"] != nil || len(completed["chunks"].([]any)) != 0 {
					t.Fatal(completed)
				}
				s.fails(t, "INVALID_ARGUMENT", selector)
				s.fails(t, "INVALID_ARGUMENT", selector+" LIMIT 3")
				if hasAreaWithin(t, s) {
					if past := read(selector + " LIMIT 1 AFTER 6 0" + third); past["more"] != false || past["after"] != nil || len(past["chunks"].([]any)) != 0 {
						t.Fatal(past)
					}
					before := read(selector + " LIMIT 1 AFTER -5 9" + third)
					if before["more"] != true || before["after"].([]any)[0] != json.Number("0") || len(before["chunks"].([]any)) != 0 {
						t.Fatal(before)
					}
				} else {
					s.fails(t, "INVALID_ARGUMENT", selector+" LIMIT 1 AFTER 6 0"+third)
				}
				for x := 0; x < 2; x++ {
					s.ok(t, fmt.Sprintf("SET BLOCK %d 0%s IN t v=8", x, third))
				}
				short := read(selector + " LIMIT 2")
				if short["more"] != true || short["after"].([]any)[0] != json.Number("0") || len(short["chunks"].([]any)) != 1 {
					t.Fatal(short)
				}
				if output := s.ok(t, selector+" LIMIT 2 AFTER 0 0"+third); !strings.HasPrefix(output, "more = true\nafter = [2, 0") || !strings.Contains(output, "chunk 1 0") {
					t.Fatal(output)
				}
			})
		}
	}
}

func TestCLIBlockSelectionFollowups(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (n u8) CHUNK 2 x 2 x 2")
	for i, x := range []int{-2, -1, 0, 1} {
		s.ok(t, fmt.Sprintf("SET BLOCK %d 0 0 IN world n = %d", x, i+1))
	}

	page := s.ok(t, "--blocks", "GET BLOCKS -1 0 0 TO 0 0 0 FROM world WHERE n >= 2 LIMIT 1")
	if !strings.HasPrefix(page, "more = true\nafter = [-1, 0, 0]\nchunk -1 0 0\n") ||
		!strings.Contains(page, "block -1 0 0\n") || strings.Contains(page, "block -2 0 0\n") {
		t.Fatal(page)
	}
	last := s.ok(t, "--json", "--blocks", "GET BLOCKS -1 0 0 TO 0 0 0 FROM world WITH SCHEMA COLUMNS n LIMIT 1 AFTER -1 0 0")
	var completed struct {
		SchemaVersion uint64 `json:"schema_version"`
		Page          struct {
			More   bool
			After  json.RawMessage
			Chunks []struct {
				Blocks []struct {
					X, Y, Z int64
					Values  map[string]uint64
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(last), &completed); err != nil || completed.SchemaVersion != 1 ||
		completed.Page.More || string(completed.Page.After) != "null" ||
		len(completed.Page.Chunks) != 1 || len(completed.Page.Chunks[0].Blocks) != 1 {
		t.Fatal(last, err)
	}
	block := completed.Page.Chunks[0].Blocks[0]
	if block.X != 0 || block.Y != 0 || block.Z != 0 || block.Values["n"] != 3 {
		t.Fatal(block)
	}

	threshold := filepath.Join(t.TempDir(), "threshold.bin")
	if err := os.WriteFile(threshold, binary.LittleEndian.AppendUint64(nil, 3), 0600); err != nil {
		t.Fatal(err)
	}
	filtered := s.ok(t, "--blocks", "--in", threshold, "GET AREA -1 0 0 TO 0 0 0 FROM world WHERE (n >= $1) COLUMNS n")
	if strings.Contains(filtered, "chunk -1 0 0") || !strings.Contains(filtered, "block 0 0 0") || !strings.Contains(filtered, "block 1 0 0") {
		t.Fatal(filtered)
	}
	if got := s.ok(t, "--json", "AGGREGATE BLOCKS -1 0 0 TO 0 0 0 FROM world COUNT(*), SUM(n) BY CHUNK"); got != "[[-1,0,0,1,2],[0,0,0,1,3]]\n" {
		t.Fatal(got)
	}
	scan := s.ok(t, "--json", "--blocks", "SCAN CHUNKS FROM world BLOCKS -1 0 0 TO 0 0 0 LIMIT 1 WITH DATA COLUMNS n")
	if !strings.Contains(scan, `"after":[-1,0,0]`) || !strings.Contains(scan, `"x":-1,"y":0,"z":0,"values":{"n":2}`) || strings.Contains(scan, `"x":-2`) {
		t.Fatal(scan)
	}
}

func TestServerLookupAndTaggedReturningProjections(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "ENABLE FEATURE 'secondary_indexes'")
	s.ok(t, "ENABLE FEATURE 'messages'")
	s.ok(t, "ENABLE FEATURE 'write_tags'")
	s.ok(t, "CREATE TABLE world (n u8, text text(8)) CHUNK 2 x 1 x 1")
	s.ok(t, "CREATE INDEX by_n ON world (n)")
	s.ok(t, "SET BLOCK 0 0 0 IN world n = 2, text = 'wet'")
	if got := s.ok(t, "--json", testwire.ProjectedBlockLookup); got != `{"rows":[[0,0,0,"wet",2]],"more":false,"after":null}`+"\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", testwire.RectangularBlockPage); got != `{"chunks":[],"more":true,"after":[-1,0,0]}`+"\n" {
		t.Fatal(got)
	}
	if strings.Contains(s.ok(t, "hello"), "explain") {
		const lookup = "EXPLAIN GET BLOCKS FROM world WHERE n >= 2 AND text = 'wet'"
		if got := s.ok(t, "--json", lookup); got != `{"statement":"GET BLOCKS","table":"world","access":"index","index":{"name":"by_n","column":"n","prefix":null,"ranges":[{"low":2,"include_low":true,"high":null,"include_high":true}]},"residual":"text = 'wet'","reason":null,"detail":null,"allow_scan":"not_needed","refused":false}`+"\n" {
			t.Fatal(got)
		}
		if got := s.ok(t, "EXPLAIN GET BLOCKS FROM world WHERE text = 'wet'"); !strings.Contains(got, "access = scan\nindex = NULL\nresidual = text = 'wet'\nreason = no_index\n") || !strings.HasSuffix(got, "allow_scan = needed\nrefused = true\n") {
			t.Fatal(got)
		}
		for _, read := range []string{"GET AREA 0 0 0 TO 0 0 0 FROM world", "SCAN CHUNKS FROM world", "AGGREGATE CHUNK 0 0 0 FROM world COUNT(*)"} {
			if got := s.ok(t, "EXPLAIN "+read); !strings.Contains(got, "reason = statement_scans\n") || !strings.HasSuffix(got, "allow_scan = not_needed\nrefused = false\n") {
				t.Fatal(got)
			}
		}
		s.fails(t, "NO_TABLE", "EXPLAIN SCAN CHUNKS FROM missing")
	}
	tagFile := filepath.Join(t.TempDir(), "tag")
	if err := os.WriteFile(tagFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.ok(t, "--json", "--in", tagFile, testwire.TaggedDeleteReturning)
	if !strings.HasPrefix(got, `{"applied":true,"version":`) || !strings.HasSuffix(got, `,"rows":[{"x":0,"y":0,"z":0,"values":{"text":"wet"}}]}`+"\n") {
		t.Fatal(got)
	}
}

const createWorld = "CREATE TABLE world (id u64 REQUIRED, light u4 DEFAULT 15, s i8, f f32 NULL, ok bool, " +
	"flags bits(5), name text(16) NULL, blob bytes(8)) CHUNK 2 x 2"

func TestCLIBlocks(t *testing.T) {
	s := startServer(t, false)
	if out := s.ok(t, "PING"); out != "PONG\n" {
		t.Fatalf("PING: %q", out)
	}
	if out := s.ok(t, "SHOW TABLES"); out != "(empty)\n" {
		t.Fatalf("fresh SHOW TABLES: %q", out)
	}
	s.fails(t, "NO_TABLE", "DESCRIBE default")
	if out := s.ok(t, createWorld); out != "OK\n" {
		t.Fatalf("CREATE TABLE: %q", out)
	}
	if out := s.ok(t, "SHOW", "TABLES"); out != "1) world\n" {
		t.Fatalf("SHOW TABLES: %q", out)
	}
	version := strings.TrimSpace(s.ok(t, "SET BLOCK 1 0 IN world id = 18446744073709551615, s = -3, f = 1.5, ok = TRUE, "+
		"flags = b'10110', name = 'it''s', blob = x'000d0a'"))
	if _, err := strconv.ParseUint(version, 10, 64); err != nil {
		t.Fatalf("SET BLOCK printed %q", version)
	}
	want := "id = 18446744073709551615\nlight = 15\ns = -3\nf = 1.5\nok = true\nflags = b'10110'\nname = 'it''s'\nblob = x'000d0a'\n"
	if out := s.ok(t, "GET BLOCK 1 0 FROM world"); out != want {
		t.Fatalf("GET BLOCK: got %q, want %q", out, want)
	}
	if out := s.ok(t, "GET BLOCK 1 0 FROM world COLUMNS blob, id"); out != "blob = x'000d0a'\nid = 18446744073709551615\n" {
		t.Fatalf("GET BLOCK COLUMNS: %q", out)
	}
	wantJSON := `{"id":"18446744073709551615","light":15,"s":-3,"f":1.5,"ok":true,"flags":"10110","name":"it's","blob":"000d0a"}` + "\n"
	if out := s.ok(t, "--json", "GET BLOCK 1 0 FROM world"); out != wantJSON {
		t.Fatalf("GET BLOCK --json: got %q, want %q", out, wantJSON)
	}
	if out := s.ok(t, "GET BLOCK 5 5 FROM world"); out != "NULL\n" {
		t.Fatalf("absent block: %q", out)
	}
	if out := s.ok(t, "--json", "GET BLOCK 5 5 FROM world"); out != "null\n" {
		t.Fatalf("absent block --json: %q", out)
	}
	// NULL, inf and defaults of a new block.
	s.ok(t, "SET BLOCK 0 1 IN world id = 1, f = -inf, name = NULL")
	if out := s.ok(t, "GET BLOCK 0 1 FROM world COLUMNS f, name, light, blob"); out != "f = -inf\nname = NULL\nlight = 15\nblob = x''\n" {
		t.Fatalf("GET BLOCK 0 1: %q", out)
	}

	// IF VERSION: a stale version fails with the current one and changes
	// nothing.
	current := strings.TrimSpace(s.ok(t, "SET BLOCK 1 0 IN world light = 3"))
	s.failsCode(t, 2, "VERSION_MISMATCH current="+current, "SET BLOCK 1 0 IN world light = 4 IF VERSION "+version)
	if out := s.ok(t, "GET BLOCK 1 0 FROM world COLUMNS light"); out != "light = 3\n" {
		t.Fatalf("after the mismatch: %q", out)
	}
	s.ok(t, "SET BLOCK 1 0 IN world light = 4 IF VERSION "+current)
	deleted := strings.TrimSpace(s.ok(t, "DELETE BLOCK 1 0 FROM world"))
	if deleted == current {
		t.Fatalf("DELETE BLOCK kept the version %s", deleted)
	}
	if out := s.ok(t, "GET BLOCK 1 0 FROM world"); out != "NULL\n" {
		t.Fatalf("deleted block: %q", out)
	}

	s.fails(t, "UNKNOWN_COMMAND reason=unknown_command column 1: unknown statement 'BOGUS'", "BOGUS")
	s.fails(t, "INVALID_ARGUMENT", "SET BLOCK 0 0 IN world id = 1, light = 16")
	s.fails(t, "NO_TABLE", "GET BLOCK 0 0 FROM missing")
	s.fails(t, "1 parameter(s)", "SET BLOCK 0 0 IN world name = $1")
}

func TestCLIChunkNull(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, createWorld)
	if out := s.ok(t, "GET CHUNK 0 0 FROM world"); out != "(null)\n" {
		t.Fatalf("never-written chunk: %q", out)
	}
	if out := s.ok(t, "--json", "GET CHUNK 0 0 FROM world COLUMNS id"); out != "null\n" {
		t.Fatalf("never-written projected chunk: %q", out)
	}
	if out := s.ok(t, "--json", "GET AREA 0 0 TO 0 0 FROM world"); strings.TrimSpace(out) != "[]" {
		t.Fatalf("never-written area: %q", out)
	}
	s.ok(t, "SET BLOCK 0 0 IN world id = 1")
	version := strings.TrimSpace(s.ok(t, "DELETE BLOCK 0 0 FROM world"))
	out := s.ok(t, "GET CHUNK 0 0 FROM world")
	if !strings.HasPrefix(out, "version = "+version+"\n") || !strings.Contains(out, "present = 0 of 4 blocks") {
		t.Fatalf("written empty chunk: %q", out)
	}
	if out := s.ok(t, "--json", "GET AREA 0 0 TO 0 0 FROM world"); strings.TrimSpace(out) != "[]" {
		t.Fatalf("written empty area: %q", out)
	}
}

func TestCLINameFloorAndScanRevision(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE first_grid (v u8) CHUNK 1 x 1")
	s.ok(t, "CREATE TABLE second_grid (v u8) CHUNK 1 x 1")
	first := strings.TrimSpace(s.ok(t, "SET BLOCK 0 0 IN first_grid v = 1"))
	second := strings.TrimSpace(s.ok(t, "SET BLOCK 1 0 IN first_grid v = 2"))
	s.ok(t, "SWAP TABLES first_grid, second_grid")
	var firstFloor string
	for _, point := range []string{"0 0", "1 0"} {
		out := s.ok(t, "--json", "GET BLOCK "+point+" FROM second_grid WITH VERSION")
		var row struct{ Version uint64 }
		if err := json.Unmarshal([]byte(out), &row); err != nil || row.Version == 0 {
			t.Fatalf("invalid block: %q", out)
		}
		version := strconv.FormatUint(row.Version, 10)
		if version == first || version == second {
			t.Fatalf("expected a new name floor, got %s", version)
		}
		if point == "0 0" {
			firstFloor = version
		} else if version != firstFloor {
			t.Fatalf("different name floors: %s and %s", firstFloor, version)
		}
	}
	out := s.ok(t, "--json", "SCAN CHUNKS FROM second_grid SINCE "+first)
	var page struct{ Chunks [][]uint64 }
	if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Chunks) != 1 || len(page.Chunks[0]) != 3 || page.Chunks[0][0] != 1 {
		t.Fatalf("SINCE must filter by stored revision: %q", out)
	}
}

func TestCLIChunksAndAreas(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, createWorld)
	s.ok(t, "SET BLOCK 1 0 IN world id = 5, name = 'hi', blob = x'00ff0d0a'")
	firstVersion := strings.TrimSpace(s.ok(t, "SET BLOCK 0 1 IN world id = 6, f = 0.5"))
	secondVersion := strings.TrimSpace(s.ok(t, "SET BLOCK 4 4 IN world id = 7"))

	out := s.ok(t, "GET CHUNK 0 0 FROM world")
	if withoutChunkTimes(t, out) != "version = "+firstVersion+"\nschema_version = 1\npresent = 2 of 4 blocks\n" {
		t.Fatalf("GET CHUNK: %q", out)
	}
	out = s.ok(t, "--blocks", "GET CHUNK 0 0 FROM world COLUMNS name, id, blob")
	want := "present = 2 of 4 blocks\nprojected = true\nblock 1 0\n  name = 'hi'\n  id = 5\n  blob = x'00ff0d0a'\n" +
		"block 0 1\n  name = NULL\n  id = 6\n  blob = x''\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("GET CHUNK --blocks: got %q, want suffix %q", out, want)
	}
	out = s.ok(t, "--json", "--blocks", "GET CHUNK 0 0 FROM world COLUMNS f")
	var chunk struct {
		Version    uint64 `json:"version"`
		Present    int    `json:"present"`
		BlockCount int    `json:"block_count"`
		Blocks     []struct {
			X, Y   int64
			Values map[string]any
		} `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(out), &chunk); err != nil {
		t.Fatalf("GET CHUNK --json: %v in %q", err, out)
	}
	if chunk.Version == 0 || chunk.Present != 2 || chunk.BlockCount != 4 || len(chunk.Blocks) != 2 ||
		chunk.Blocks[1].X != 0 || chunk.Blocks[1].Y != 1 || chunk.Blocks[1].Values["f"] != 0.5 || chunk.Blocks[0].Values["f"] != nil {
		t.Fatalf("GET CHUNK --json: %+v", chunk)
	}

	out = s.ok(t, "--blocks", "GET AREA 0 0 TO 2 2 FROM world COLUMNS id")
	want = "chunk 0 0\n  version = "
	if !strings.HasPrefix(out, want) || !strings.Contains(out, "  present = 2 of 4 blocks\n  projected = true\n  block 1 0\n    id = 5\n  block 0 1\n    id = 6\n") ||
		!strings.Contains(out, "chunk 2 2\n") || !strings.HasSuffix(out, "  block 4 4\n    id = 7\n") {
		t.Fatalf("GET AREA: %q", out)
	}
	if out := s.ok(t, "GET AREA AROUND 20 20 RADIUS 1 FROM world"); out != "(empty)\n" {
		t.Fatalf("empty area: %q", out)
	}
	out = s.ok(t, "--json", "GET AREA AROUND 2 2 RADIUS 0 FROM world")
	var area []struct {
		CX, CY       int64
		Version      uint64
		Present      int
		BlockCount   int    `json:"block_count"`
		CommitTimeMS uint64 `json:"commit_time_ms"`
	}
	if err := json.Unmarshal([]byte(out), &area); err != nil || len(area) != 1 || area[0].CX != 2 || area[0].CY != 2 ||
		strconv.FormatUint(area[0].Version, 10) != secondVersion || area[0].Present != 1 || area[0].BlockCount != 4 || area[0].CommitTimeMS == 0 {
		t.Fatalf("GET AREA --json: %q", out)
	}

	var scan struct {
		Chunks                [][]int64
		More                  bool
		Epoch                 string
		Position              uint64
		RetainedDeletionFloor uint64 `json:"retained_deletion_floor"`
	}
	encodedScan := s.ok(t, "--json", "SCAN CHUNKS FROM world AFTER 0 0")
	if err := json.Unmarshal([]byte(encodedScan), &scan); err != nil || len(scan.Chunks) != 1 || len(scan.Chunks[0]) != 3 ||
		scan.Chunks[0][0] != 2 || scan.Chunks[0][1] != 2 || strconv.FormatInt(scan.Chunks[0][2], 10) != secondVersion ||
		scan.More || len(scan.Epoch) != 32 || strconv.FormatUint(scan.Position, 10) != secondVersion || scan.RetainedDeletionFloor != 0 {
		t.Fatalf("SCAN CHUNKS --json: %q", encodedScan)
	}
	wantScan := "chunks:\n  1) [0, 0, " + firstVersion + "]\nmore = true\nepoch = " + scan.Epoch +
		"\nposition = " + secondVersion + "\nretained_deletion_floor = 0\n"
	if out := s.ok(t, "SCAN CHUNKS FROM world LIMIT 1"); out != wantScan {
		t.Fatalf("SCAN CHUNKS: %q", out)
	}

	// Dump a chunk to a file and write it back elsewhere, its text and
	// bytes values included.
	file := filepath.Join(t.TempDir(), "chunk.bin")
	out = s.ok(t, "--out", file, "GET CHUNK 0 0 FROM world")
	if !strings.HasPrefix(out, "wrote ") || !strings.HasSuffix(out, " bytes to "+file+"\n") {
		t.Fatalf("--out: %q", out)
	}
	written := strings.TrimSpace(s.ok(t, "--in", file, "SET CHUNK 5 5 IN world $1 IF ABSENT"))
	s.failsCode(t, 2, "VERSION_MISMATCH current="+written, "--in", file, "SET CHUNK 5 5 IN world $1 IF VERSION 1")
	if out := s.ok(t, "GET BLOCK 11 10 FROM world COLUMNS id, name, blob"); out != "id = 5\nname = 'hi'\nblob = x'00ff0d0a'\n" {
		t.Fatalf("block of the loaded chunk: %q", out)
	}
	// Another writer populated a different block after the destination read.
	if out := s.ok(t, "--json", "GET CHUNK 7 7 FROM world"); out != "null\n" {
		t.Fatalf("destination was already present: %q", out)
	}
	s.ok(t, "SET BLOCK 14 14 IN world id = 99")
	s.failsCode(t, 2, "VERSION_MISMATCH", "--in", file, "SET CHUNK 7 7 IN world $1 IF ABSENT")
	if out := s.ok(t, "GET BLOCK 14 14 FROM world COLUMNS id"); out != "id = 99\n" {
		t.Fatalf("lost concurrent write: %q", out)
	}
	s.fails(t, "reply of bytes", "--out", file, "PING")
	s.fails(t, "no such file", "--in", filepath.Join(t.TempDir(), "missing"), "SET CHUNK 5 5 IN world $1")
	s.fails(t, "0 parameter(s)", "--in", file, "PING")

	// After the table's columns changed, the dumped form no longer fits.
	s.ok(t, "ALTER TABLE world ADD COLUMN extra u8")
	s.failsCode(t, 2, "SCHEMA_MISMATCH actual=1 current=2 reason=schema_mismatch table=world", "--in", file, "SET CHUNK 6 6 IN world $1")
}

func withoutChunkTimes(t *testing.T, output string) string {
	t.Helper()
	var result strings.Builder
	count := 0
	for _, line := range strings.SplitAfter(output, "\n") {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "commit_time_ms = ") {
			value, err := strconv.ParseUint(strings.TrimPrefix(text, "commit_time_ms = "), 10, 64)
			if err != nil || value == 0 {
				t.Fatalf("invalid producing time in %q", output)
			}
			count++
			continue
		}
		result.WriteString(line)
	}
	if count == 0 {
		t.Fatalf("missing producing time in %q", output)
	}
	return result.String()
}

func TestCLIScaleReturningAndReadOnlyTransactions(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE terrain (h u8, kind u8 NULL) CHUNK 4 x 4")
	for _, statement := range []string{"SET BLOCK 0 0 IN terrain h = 3", "SET BLOCK 1 1 IN terrain h = 7", "SET BLOCK 2 0 IN terrain h = 5"} {
		s.ok(t, statement)
	}

	text := s.ok(t, "--blocks", "GET AREA 0 0 TO 0 0 FROM terrain COLUMNS h SCALE 2 USING MAX")
	if !strings.Contains(text, "scale = 2 USING MAX\n") || !strings.Contains(text, "present = 2 of 4 blocks\n") {
		t.Fatalf("%q", text)
	}
	json := s.ok(t, "--json", "--blocks", "GET AREA 0 0 TO 0 0 FROM terrain SCALE 4 USING MIN")
	if !strings.Contains(json, `"scale":4,"reduction":"MIN"`) || !strings.Contains(json, `"block_count":1`) {
		t.Fatalf("%q", json)
	}

	if got := s.ok(t, "SET BLOCK 0 0 IN terrain h = h + 1 RETURNING OLD h"); got != "applied = true\nversion = 4\nrow 0 0\n  h = 3\n" {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "--json", "SET BLOCK 0 0 IN terrain h = 9 IF h > 100 RETURNING *"); !strings.HasPrefix(got, `{"applied":false,"version":4,"rows":[]}`) {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "--json", "DELETE BLOCK 2 0 FROM terrain RETURNING h, kind"); got != `{"applied":true,"version":5,"rows":[{"x":2,"y":0,"values":{"h":5,"kind":null}}]}`+"\n" {
		t.Fatalf("%q", got)
	}

	file := filepath.Join(t.TempDir(), "read.cql")
	if err := os.WriteFile(file, []byte("BEGIN READ ONLY\nGET BLOCK 0 0 FROM terrain COLUMNS h\nCOMMIT\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.ok(t, "transaction", file); !strings.Contains(got, "h = 4\n") {
		t.Fatalf("%q", got)
	}
	if err := os.WriteFile(file, []byte("BEGIN READ ONLY\nSET BLOCK 0 0 IN terrain h = 1\nCOMMIT\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := s.cli(t, "", "transaction", file); code == 0 {
		t.Fatal("a read-only transaction wrote")
	}
}

// hasAreaWithin reports whether the server takes WITHIN and a cursor outside
// the area.
func hasAreaWithin(t *testing.T, s *testServer) bool {
	t.Helper()
	return strings.Contains(s.ok(t, "--json", "hello"), `"area_within"`)
}

// TestCLIAreaWithin divides a round area into two boxes. The parts together
// hold the chunks of the whole one.
func TestCLIAreaWithin(t *testing.T) {
	s := startServer(t, false)
	if !hasAreaWithin(t, s) {
		t.Skip("the server does not report area_within")
	}
	const ball = "AREA AROUND 0 0 RADIUS 1"
	const left, right = ball + " WITHIN -9 -9 TO -1 9", ball + " WITHIN 0 -9 TO 9 9"
	s.ok(t, "CREATE TABLE field (kind u8) CHUNK 2 x 2")
	s.ok(t, "SET BLOCKS -4 -4 TO 3 3 IN field kind = 1 WHERE NOT EXISTS")
	for area, want := range map[string]string{ball: "20", left: "4", right: "16", ball + " WITHIN 1 1 TO 9 9": "0"} {
		if got := s.ok(t, "AGGREGATE "+area+" FROM field COUNT(*)"); got != "count(*) = "+want+"\n" {
			t.Fatalf("%s: %q", area, got)
		}
	}
	if got := s.ok(t, "GET "+left+" FROM field"); !strings.HasPrefix(got, "chunk -1 0\n") || strings.Count(got, "chunk ") != 1 {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "SCAN CHUNKS FROM field "+right+" WITH DATA"); strings.Count(got, "\nchunk ") != 4 || strings.Contains(got, "chunk -1 0\n") {
		t.Fatalf("%q", got)
	}
	// One cursor continues both parts.
	if got := s.ok(t, "GET "+left+" FROM field LIMIT 2 AFTER 0 -1"); got != "more = false\nafter = NULL\n(empty)\n" {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "GET "+right+" FROM field LIMIT 2 AFTER -1 0"); !strings.HasPrefix(got, "more = true\nafter = [0, 0]\nchunk 0 -1\n") {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "GET BLOCKS 0 0 TO 3 3 FROM field LIMIT 1 AFTER -1 7"); !strings.HasPrefix(got, "more = true\nafter = [0, 0]\nchunk 0 0\n") {
		t.Fatalf("%q", got)
	}
	s.ok(t, "CHECK TABLE field "+left)
	if got := s.ok(t, "SET "+left+" IN field kind = 2"); !strings.HasPrefix(got, "chunks = 1\nblocks = 4\n") {
		t.Fatalf("%q", got)
	}
	// AT names the corner of the whole ball, so both parts use the same one.
	if got := s.ok(t, "COPY "+left+" FROM field INTO field AT 98 98"); !strings.HasPrefix(got, "chunks = 1\nblocks = 4\n") {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "GET BLOCK 98 100 FROM field"); got != "kind = 2\n" {
		t.Fatalf("%q", got)
	}
	s.fails(t, "INVALID_ARGUMENT", "GET "+ball+" WITHIN 1 0 TO 0 0 FROM field")
}

// TestCLIScanArea lists the chunks of an AREA or AREA AROUND selector.
func TestCLIScanArea(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE field (kind u8) CHUNK 2 x 2")
	// Chunks 0 0, 1 0, 0 2 and 3 3 at versions 1 to 4.
	for _, block := range []string{"0 0", "2 0", "0 4", "6 6"} {
		s.ok(t, "SET BLOCK "+block+" IN field kind = 1")
	}
	if got := s.ok(t, "SCAN CHUNKS FROM field AREA 0 0 TO 0 3"); !strings.HasPrefix(got, "chunks:\n  1) [0, 0, 1]\n  2) [0, 2, 3]\nmore = false\n") {
		t.Fatalf("%q", got)
	}
	got := s.ok(t, "--json", "SCAN CHUNKS FROM field AREA 0 0 TO 1 2 WITH DATA")
	if !strings.Contains(got, `"chunks":[{"cx":0,"cy":0,"version":1,`) || !strings.Contains(got, `{"cx":0,"cy":2,"version":3,`) || !strings.Contains(got, `{"cx":1,"cy":0,"version":2,`) || strings.Contains(got, `"cx":3`) {
		t.Fatalf("%q", got)
	}
	got = s.ok(t, "SCAN CHUNKS FROM field AREA AROUND 0 0 RADIUS 1 WITH DATA")
	if !strings.Contains(got, "chunk 0 0\n") || !strings.Contains(got, "chunk 1 0\n") || strings.Contains(got, "chunk 0 2\n") || !strings.Contains(got, "more = false\n") {
		t.Fatalf("%q", got)
	}
	got = s.ok(t, "--json", "SCAN CHUNKS FROM field AREA 0 1 TO 3 3 WITH DATA AFTER 0 0 WHERE kind > 0 LIMIT 1")
	if !strings.Contains(got, `"chunks":[{"cx":0,"cy":2,"version":3,`) || !strings.Contains(got, `"more":true,"after":[0,2]`) {
		t.Fatalf("%q", got)
	}
	s.fails(t, "INVALID_ARGUMENT", "SCAN CHUNKS FROM field AREA 0 0 0 TO 1 1 1 WITH DATA")
}
