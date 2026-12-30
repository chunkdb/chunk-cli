package integration

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestCLIApplyProgress(t *testing.T) {
	s := startServerWith(t, false, false)
	s.ok(t, "CREATE TABLE copy (n u8) CHUNK 2 x 2 WITH follower = '"+testwire.Epoch+"'")
	input := filepath.Join(t.TempDir(), "progress.resp")
	if err := os.WriteFile(input, []byte(">3\r\n"+testwire.Bulk("progress")+testwire.Bulk(testwire.Epoch)+":7\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.ok(t, "--in", input, "APPLY $1"); got != "applied\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", "--in", input, "APPLY $1"); got != "\"skipped\"\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", "DESCRIBE copy"); !strings.Contains(got, `"revision":7`) {
		t.Fatal(got)
	}
}

func TestCLIConditionsAndWhere(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE wallet (coins u16, kind u8) CHUNK 2 x 2")
	s.ok(t, "SET BLOCK 0 0 IN wallet coins = 5, kind = 1")
	s.ok(t, "SET BLOCK 6 0 IN wallet coins = 1, kind = 4")
	two := filepath.Join(t.TempDir(), "two.bin")
	if err := os.WriteFile(two, binary.LittleEndian.AppendUint64(nil, 2), 0600); err != nil {
		t.Fatal(err)
	}

	s.ok(t, "--in", two, "SET BLOCK 0 0 IN wallet coins = coins + $1 IF kind = 1")
	if got := s.ok(t, "GET BLOCK 0 0 FROM wallet COLUMNS coins"); !strings.Contains(got, "7") {
		t.Fatalf("computed value not written: %q", got)
	}
	s.failsCode(t, 2, "CONDITION_FAILED current=", "SET BLOCK 0 0 IN wallet coins = 0 IF coins > 100")
	s.fails(t, "OUT_OF_RANGE", "SET BLOCK 0 0 IN wallet coins = coins - 8")
	s.failsCode(t, 2, "CONDITION_FAILED", "DELETE BLOCK 6 0 FROM wallet IF kind = 9")

	if got := s.ok(t, "--in", two, "AGGREGATE AREA 0 0 TO 3 0 FROM wallet COUNT(*), SUM(coins) WHERE kind > $1"); got != "count(*) = 1\nsum(coins) = 1\n" {
		t.Fatalf("%q", got)
	}
	if got := s.ok(t, "--json", "SCAN CHUNKS FROM wallet LIMIT 1 WHERE kind > 2"); !strings.Contains(got, `"chunks":[]`) || !strings.Contains(got, `"more":true`) || !strings.Contains(got, `"after":[0,0]`) {
		t.Fatalf("%q", got)
	}
	got := s.ok(t, "--json", "SCAN CHUNKS FROM wallet LIMIT 1 WHERE kind > 2 WITH DATA")
	if !strings.Contains(got, `"chunks":[]`) || !strings.Contains(got, `"more":true,"after":[0,0]`) {
		t.Fatalf("%q", got)
	}
	got = s.ok(t, "SCAN CHUNKS FROM wallet AFTER 0 0 WHERE kind > 2 WITH DATA")
	if !strings.Contains(got, "chunk 3 0\n") || !strings.Contains(got, "after = NULL\n") {
		t.Fatalf("%q", got)
	}
	got = s.ok(t, "--blocks", "SCAN CHUNKS FROM wallet WITH DATA WHERE kind > 2 COLUMNS (kind) AFTER 0 0 LIMIT 1")
	if !strings.Contains(got, "chunk 3 0\n") || !strings.Contains(got, "  projected = true\n") ||
		!strings.Contains(got, "    kind = 4\n") || strings.Contains(got, "coins =") {
		t.Fatalf("scan projection: %q", got)
	}
	s.ok(t, "DELETE BLOCK 6 0 FROM wallet IF kind = 4")

	if strings.Contains(s.ok(t, "--json", "hello"), `"area_copy"`) {
		s.ok(t, "CREATE TABLE safe (kind u8, owner u8 DEFAULT 3, coins u16) CHUNK 4 x 4")
		got = s.ok(t, "--json", "--in", two, "COPY BLOCKS 0 0 TO 1 0 FROM wallet INTO safe AT -5 6 CLEAR ABSENT WHERE coins > $1 RETURNING owner, coins")
		if !strings.Contains(got, `"chunks":1,"blocks":1,"versions":[[-2,1,`) || !strings.Contains(got, `"rows":[{"x":-5,"y":6,"values":{"owner":3,"coins":7}}]`) {
			t.Fatalf("COPY: %q", got)
		}
		s.fails(t, "reason=incompatible_columns", "COPY AREA 0 0 TO 0 0 FROM safe INTO wallet AT 0 0")
		if got = s.ok(t, "MOVE BLOCKS -5 6 TO -5 6 IN safe AT 0 0"); !strings.HasPrefix(got, "chunks = 2\nblocks = 2\nversions:\n") {
			t.Fatalf("MOVE: %q", got)
		}
		s.ok(t, "GET BLOCK 0 0 FROM safe COLUMNS coins")
	}
}

func TestCLITablesAndAlter(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE t (a u8, label text(8) NULL) CHUNK 2 x 2 WITH durability_mode = 'fsync-wal', feed_buffer_bytes = 2097152, slot_max_bytes = 4194304")
	out := s.ok(t, "DESCRIBE t")
	if !strings.HasPrefix(out, "table = t\nversion = 1\nchunk = 2 x 2\nlarge = ") ||
		!strings.Contains(out, "columns:\n  a u8\n  label text(8) NULL\noptions:\n  durability_mode = fsync-wal\n") {
		t.Fatalf("DESCRIBE: %q", out)
	}
	s.ok(t, "SET BLOCK 0 0 IN t a = 1, label = 'one'")

	// A column added after the block (which takes its DEFAULT): the next
	// reads decode with the new schema.
	s.ok(t, "ALTER TABLE t ADD COLUMN extra i16 NULL DEFAULT -2")
	if out := s.ok(t, "GET BLOCK 0 0 FROM t"); out != "a = 1\nlabel = 'one'\nextra = -2\n" {
		t.Fatalf("after ADD COLUMN: %q", out)
	}
	s.ok(t, "SET BLOCK 1 1 IN t a = 2")
	if out := s.ok(t, "--blocks", "GET CHUNK 0 0 FROM t"); !strings.HasSuffix(out, "block 0 0\n  a = 1\n  label = 'one'\n  extra = -2\n"+
		"block 1 1\n  a = 2\n  label = NULL\n  extra = -2\n") {
		t.Fatalf("GET CHUNK after ADD COLUMN: %q", out)
	}
	if out := s.ok(t, "DESCRIBE t"); !strings.Contains(out, "version = 2\n") || !strings.Contains(out, "  extra i16 NULL DEFAULT -2\n") {
		t.Fatalf("DESCRIBE after ADD COLUMN: %q", out)
	}
	s.ok(t, "ALTER TABLE t RENAME COLUMN label TO name")
	s.ok(t, "ALTER TABLE t DROP COLUMN extra")
	if out := s.ok(t, "GET BLOCK 1 1 FROM t"); out != "a = 2\nname = NULL\n" {
		t.Fatalf("after DROP COLUMN: %q", out)
	}
	// One text column: its values are decoded although the schema changed.
	if out := s.ok(t, "--blocks", "GET CHUNK 0 0 FROM t COLUMNS name"); !strings.HasSuffix(out, "block 0 0\n  name = 'one'\nblock 1 1\n  name = NULL\n") {
		t.Fatalf("GET CHUNK after RENAME: %q", out)
	}
	s.fails(t, "out of range 0..255", "SET BLOCK 0 0 IN t a = 300, name = 'x'")
	s.ok(t, "ALTER TABLE t ALTER COLUMN a TYPE u4 USING CLAMP")
	if out := s.ok(t, "GET BLOCK 1 1 FROM t COLUMNS a"); out != "a = 2\n" {
		t.Fatalf("after ALTER COLUMN TYPE: %q", out)
	}
	s.ok(t, "ALTER TABLE t SET checkpoint_updates = 10")
	s.ok(t, "ALTER TABLE t SET feed_buffer_bytes = 3145728")
	s.ok(t, "ALTER TABLE t SET slot_max_bytes = 5242880")
	if out := s.ok(t, "--json", "DESCRIBE t"); !strings.Contains(out, `"checkpoint_updates":10`) || !strings.Contains(out, `"feed_buffer_bytes":3145728`) || !strings.Contains(out, `"slot_max_bytes":5242880`) || !strings.Contains(out, `{"id":1,"name":"a","type":"u4","null":false,"required":false,"default":null}`) {
		t.Fatalf("DESCRIBE --json: %q", out)
	}
	s.ok(t, "DROP TABLE t")
	s.fails(t, "NO_TABLE", "DESCRIBE t")

	if out := s.ok(t, "FLUSH WAL"); out != "OK\n" {
		t.Fatalf("FLUSH WAL: %q", out)
	}
	if out := s.ok(t, "SHOW METRICS"); !strings.Contains(out, "# TYPE chunkdb_commands_total counter\n") {
		t.Fatalf("SHOW METRICS: %q", out)
	}
}

func TestCLITextColumnsAfterAlter(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE v (a u4, old text(4) NULL, b bytes(4)) CHUNK 2 x 2")
	s.ok(t, "SET BLOCK 0 0 IN v a = 1, old = 'gone', b = x'0102'")
	s.ok(t, "ALTER TABLE v DROP COLUMN old")
	s.ok(t, "ALTER TABLE v ADD COLUMN label text(8) NULL")
	s.ok(t, "ALTER TABLE v ADD COLUMN raw bytes(4) NULL")
	s.ok(t, "SET BLOCK 1 0 IN v a = 2, label = 'new', raw = x'0d0a'")
	s.ok(t, "SET BLOCK 0 1 IN v a = 3, b = x'ff', label = 'l3'")

	want := "schema_version = 4\npresent = 3 of 4 blocks\n" +
		"block 0 0\n  a = 1\n  b = x'0102'\n  label = NULL\n  raw = NULL\n" +
		"block 1 0\n  a = 2\n  b = x''\n  label = 'new'\n  raw = x'0d0a'\n" +
		"block 0 1\n  a = 3\n  b = x'ff'\n  label = 'l3'\n  raw = NULL\n"
	if out := s.ok(t, "--blocks", "GET CHUNK 0 0 FROM v"); !strings.HasSuffix(withoutChunkTimes(t, out), want) {
		t.Fatalf("GET CHUNK after ADD/DROP: got %q, want suffix %q", out, want)
	}
	want = "block 0 0\n  raw = NULL\n  label = NULL\nblock 1 0\n  raw = x'0d0a'\n  label = 'new'\nblock 0 1\n  raw = NULL\n  label = 'l3'\n"
	if out := s.ok(t, "--blocks", "GET CHUNK 0 0 FROM v COLUMNS raw, label"); !strings.HasSuffix(out, want) {
		t.Fatalf("GET CHUNK COLUMNS after ADD/DROP: got %q, want suffix %q", out, want)
	}
	if out := s.ok(t, "--json", "GET CHUNK 0 0 FROM v"); !strings.Contains(out, `,"schema_version":4,"present":3,`) {
		t.Fatalf("GET CHUNK --json: %q", out)
	}
	if out := s.ok(t, "--blocks", "GET AREA 0 0 TO 0 0 FROM v COLUMNS label"); !strings.Contains(out, "  schema_version = 4\n") ||
		!strings.Contains(out, "  block 1 0\n    label = 'new'\n") {
		t.Fatalf("GET AREA after ADD/DROP: %q", out)
	}
}

// TestCLIServerStatementFields reads the fields 2.0 added to DESCRIBE,
// SHOW STATUS and SHOW TABLE STATS through the CLI.
func TestCLIServerStatementFields(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE units (hp i16 CHECK (hp >= 0), max_hp i16 NULL) CHUNK 2 x 2 CHECK hp_max (hp <= max_hp)")
	out := s.ok(t, "DESCRIBE units")
	if !strings.Contains(out, "\nchecks:\n  hp_check (") || !strings.Contains(out, "\n  hp_max (") || strings.Contains(out, "fenced") {
		t.Fatalf("DESCRIBE: %q", out)
	}
	if out := s.ok(t, "--json", "DESCRIBE units"); !strings.Contains(out, `"checks":[{"name":`) || !strings.Contains(out, `{"name":"hp_check","expression":`) {
		t.Fatalf("DESCRIBE --json: %q", out)
	}

	out = s.ok(t, "SHOW STATUS")
	for _, part := range []string{"version = ", "\nuptime_ms = ", "\nread_only = false\n", "\n    name = units\n    state = ok\n    reason = NULL\n", "\nfenced = []\n", "\nactivation_pending = "} {
		if !strings.Contains(out, part) {
			t.Fatalf("SHOW STATUS lacks %q:\n%s", part, out)
		}
	}

	s.ok(t, "SET BLOCK 0 0 IN units hp = 5")
	s.ok(t, "SET BLOCK 0 1 IN units hp = 0, max_hp = NULL")
	s.ok(t, "CREATE SLOT 'consumer' ON units")
	var stats map[string]any
	if err := json.Unmarshal([]byte(s.ok(t, "--json", "SHOW TABLE STATS units")), &stats); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"dims": 2, "chunks": 1, "present_blocks": 2, "tombstones": 0, "slots": 1, "watches": 0} {
		if stats[key] != want {
			t.Fatalf("SHOW TABLE STATS %s = %v, want %v: %v", key, stats[key], want, stats)
		}
	}
	if files, ok := stats["files"].(float64); !ok || files < 1 {
		t.Fatalf("SHOW TABLE STATS files: %v", stats)
	}
	out = s.ok(t, "SHOW TABLE STATS units")
	if !strings.HasPrefix(out, "epoch = ") || !strings.Contains(out, "\nchunks = 1\npresent_blocks = 2\n") || !strings.Contains(out, "\nslots = 1\n") {
		t.Fatalf("SHOW TABLE STATS: %q", out)
	}
}

func TestCLISchemaBinaryDefaults(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE defaults (kind u8, payload bytes(8) DEFAULT x'6162') CHUNK 2 x 2 CHUNK COLUMNS (flags bits(3) DEFAULT b'101')")
	if out := s.ok(t, "DESCRIBE defaults"); !strings.Contains(out, "payload bytes(8) DEFAULT x'6162'\n") ||
		!strings.Contains(out, "flags bits(3) DEFAULT b'101'\n") {
		t.Fatalf("text defaults: %q", out)
	}
	if out := s.ok(t, "--json", "DESCRIBE defaults"); !strings.Contains(out, `"type":"bytes(8)","null":false,"required":false,"default":"6162"`) ||
		!strings.Contains(out, `"type":"bits(3)","null":false,"required":false,"default":"101"`) {
		t.Fatalf("JSON defaults: %q", out)
	}
}

// TestCLIWatchCatalog streams WATCH CATALOG: the whole catalog first, then
// each change with the user that made it.
func TestCLIWatchCatalog(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")

	p := startWatchCommand(t, s.uri, "", "--catalog")
	if line := p.line(t); !strings.HasPrefix(line, "start ") {
		t.Fatalf("start: %q", line)
	}
	if line := p.line(t); !strings.HasPrefix(line, "catalog revision ") || strings.Contains(line, " user ") {
		t.Fatalf("whole catalog: %q", line)
	}
	s.ok(t, "CREATE TABLE second (kind u8) CHUNK 2 x 2")
	var lines []string
	for {
		line := p.line(t)
		lines = append(lines, line)
		if line == "  create table second" {
			break
		}
	}
	if !containsLine(lines, "  create table world") {
		t.Fatalf("whole catalog lacks world: %q", lines)
	}
	if header := lines[len(lines)-2]; !strings.HasPrefix(header, "catalog revision ") || !strings.HasSuffix(header, " user "+adminUser) {
		t.Fatalf("change header: %q", lines)
	}
	p.interrupt(t)

	j := startWatchCommand(t, s.uri, "", "--catalog", "--json")
	var start struct {
		Type     string
		Position struct{ Epoch string }
	}
	if err := json.Unmarshal([]byte(j.line(t)), &start); err != nil || start.Type != "start" || len(start.Position.Epoch) != 32 {
		t.Fatalf("JSON start: %+v %v", start, err)
	}
	var whole struct {
		Type   string
		User   *string
		Events []struct{ Kind, Action, Name string }
	}
	if err := json.Unmarshal([]byte(j.line(t)), &whole); err != nil || whole.Type != "catalog" || whole.User != nil {
		t.Fatalf("JSON catalog: %+v %v", whole, err)
	}
	var tables []string
	for _, event := range whole.Events {
		if event.Kind == "table" && event.Action == "create" {
			tables = append(tables, event.Name)
		}
	}
	if strings.Join(tables, ",") != "second,world" && strings.Join(tables, ",") != "world,second" {
		t.Fatalf("JSON catalog tables: %+v", whole.Events)
	}
	j.interrupt(t)

	s.fails(t, "takes no table", "watch", "--catalog", "world")
}

func TestCLIWatchCatalogAfter(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")
	watch := startWatchCommand(t, s.uri, "", "--catalog", "--json")
	var start struct {
		Type     string
		Position struct {
			Epoch    string
			Revision uint64
		}
	}
	if err := json.Unmarshal([]byte(watch.line(t)), &start); err != nil || start.Type != "start" {
		t.Fatal(start, err)
	}
	if line := watch.line(t); !strings.Contains(line, `"name":"world"`) {
		t.Fatal(line)
	}
	s.ok(t, "CREATE TABLE newer (kind u8) CHUNK 2 x 2")
	for !strings.Contains(watch.line(t), `"name":"newer"`) {
	}
	position := fmt.Sprintf("%s:%d", start.Position.Epoch, start.Position.Revision)
	resumed := startWatchCommand(t, s.uri, "", "--catalog", "--json", "--after", position)
	if line := resumed.line(t); !strings.Contains(line, `"type":"start"`) {
		t.Fatal(line)
	}
	for {
		line := resumed.line(t)
		if strings.Contains(line, `"type":"resync"`) || strings.Contains(line, `"name":"world"`) {
			t.Fatal("resumed watch replayed a snapshot", line)
		}
		if strings.Contains(line, `"name":"newer"`) {
			break
		}
	}
	resumed.interrupt(t)
	watch.interrupt(t)
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}
