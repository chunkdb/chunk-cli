package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

func TestCLIApplyProgress(t *testing.T) {
	s := startServerWith(t, false, false)
	s.ok(t, "CREATE TABLE copy (n u8) CHUNK 2 x 2 WITH follower = '"+watchEpoch+"'")
	input := filepath.Join(t.TempDir(), "progress.resp")
	if err := os.WriteFile(input, []byte(">3\r\n"+watchWireBulk("progress")+watchWireBulk(watchEpoch)+":7\r\n"), 0600); err != nil {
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

func TestCLIPublishMessages(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")
	change := startWatchProcess(t, s.uri, "--json")
	chunks := startWatchProcess(t, s.uri, "--json", "--chunks")
	for _, watch := range []*watchProcess{change, chunks} {
		if line := watch.line(t); !strings.Contains(line, `"type":"start"`) {
			t.Fatal(line)
		}
	}
	file := filepath.Join(t.TempDir(), "message.bin")
	if err := os.WriteFile(file, []byte{0, 255}, 0600); err != nil {
		t.Fatal(err)
	}
	out := s.ok(t, "--json", "--in", file, "SET BLOCK 0 0 IN world kind = 1 RETURNING NEW kind PUBLISH 'world.updated' $1")
	if !strings.Contains(out, `"rows":[{"x":0,"y":0,"kind":1}]`) {
		t.Fatal(out)
	}
	for kind, watch := range map[string]*watchProcess{"change": change, "chunks": chunks} {
		for {
			line := watch.line(t)
			if strings.Contains(line, `"type":"`+kind+`"`) {
				if !strings.Contains(line, `"messages":[{"channel":"world.updated","message":"00ff"}]`) {
					t.Fatal(line)
				}
				break
			}
		}
		watch.interrupt(t)
	}
}

func TestCLIMigrationUnit(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (n u8) CHUNK 2 x 2")
	const first = "ALTER TABLE world ADD COLUMN label text(16) NULL"
	const second = "ALTER TABLE world ADD COLUMN rank u8"
	bad := migrationFile(t, "-- migrate: columns\n"+first+";\n"+first+"\n")
	code, out, stderr := s.cli(t, "", "migrate", bad)
	if code != 1 || out != "" || !strings.Contains(stderr, "migration \"columns\"") {
		t.Fatal(code, out, stderr)
	}
	if strings.Contains(s.ok(t, "DESCRIBE world"), "label") || s.ok(t, "--json", "migrations") != "[]\n" {
		t.Fatal("refused unit changed the schema or ledger")
	}
	good := migrationFile(t, "-- migrate: columns\n"+first+";\n"+second+"\n")
	if got := s.ok(t, "migrate", good); got != "columns applied\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "migrate", good); got != "columns skipped\n" {
		t.Fatal(got)
	}
	var records []struct{ Name, Statement string }
	got := s.ok(t, "--json", "migrations")
	if err := json.Unmarshal([]byte(got), &records); err != nil || len(records) != 1 || records[0].Name != "columns" ||
		records[0].Statement != first+"; "+second {
		t.Fatal(got, err)
	}
}

func TestCLIDiskFloorError(t *testing.T) {
	s := startServerConfigured(t, false, false, 2, "--min-free-disk-bytes", "1152921504606846976")
	s.failsCode(t, 4, "DISK_FULL available=", "CREATE TABLE world (n u8)")
	s.failsCode(t, 4, `"limit":"1152921504606846976","reason":"min_free_disk"`,
		"--json", "CREATE TABLE world (n u8)")
	if got := s.ok(t, "SHOW TABLES"); got != "(empty)\n" {
		t.Fatal(got)
	}
}

func TestCLIBackupStream(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (n u8) CHUNK 2 x 2")
	s.ok(t, "SET BLOCK 0 0 IN world n = 7")
	target := filepath.Join(t.TempDir(), "backup.ckst")
	var reply struct {
		File                 string
		Bytes, Tables, Files uint64
	}
	got := s.ok(t, "--json", "backup", "--stream", target)
	if err := json.Unmarshal([]byte(got), &reply); err != nil || reply.File != target || reply.Tables != 1 || reply.Files == 0 {
		t.Fatal(got, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || uint64(len(data)) != reply.Bytes || len(data) < 32 ||
		string(data[:4]) != "CKST" || string(data[len(data)-8:len(data)-4]) != "CKBE" {
		t.Fatal("archive framing", reply, err)
	}
	code, out, stderr := s.cli(t, "--out "+target+" BACKUP STREAM\nPING\nquit\n", "shell")
	if code != 0 || stderr != "" || !strings.Contains(out, "chunk> wrote ") || !strings.Contains(out, "chunk> PONG\n") {
		t.Fatal(code, out, stderr)
	}
}
