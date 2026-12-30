package statement_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const (
	unknownCommit = "-ERR OUTCOME_UNKNOWN stage=transaction_commit_sync the commit could not be confirmed\r\n"
	idWrite       = "SET BLOCK 0 0 IN world v = 7 ID $1"
)

func runSessions(t *testing.T, stdin string, sessions [][]testwire.Exchange, args ...string) (int, string, string) {
	t.Helper()
	uri, done := testwire.ServeExchanges(t, sessions)
	var out, failure bytes.Buffer
	code := cli.Run(append([]string{"--uri", uri}, args...), strings.NewReader(stdin), &out, &failure)
	testwire.Wait(t, done)
	return code, out.String(), failure.String()
}

func commitMap(txn string, versions ...string) string {
	return testwire.Map("txn", ":"+txn+"\r\n", "versions", testwire.Map(versions...))
}

func TestCommitMapWire(t *testing.T) {
	const input = "BEGIN\nSET BLOCK 0 0 IN a v = 1\nSET BLOCK 0 0 IN b v = 1\nCOMMIT\n"
	session := func(reply string) [][]testwire.Exchange {
		return [][]testwire.Exchange{testwire.Conversation(testwire.FeatureHello(),
			testwire.Sent("BEGIN", "+OK\r\n"), testwire.Sent("SET BLOCK 0 0 IN a v = 1", "_\r\n"),
			testwire.Sent("SET BLOCK 0 0 IN b v = 1", "_\r\n"), testwire.Sent("COMMIT", reply))}
	}
	good := commitMap("7", "a", ":42\r\n", "b", "_\r\n")
	code, out, failure := runSessions(t, input, session(good), "shell")
	if code != 0 || failure != "" || !strings.Contains(out, "txn = 7\nversions:\n  a = 42\n  b = NULL\n") {
		t.Fatal(code, out, failure)
	}
	file := testwire.WriteTransactionFile(t, input)
	code, out, failure = runSessions(t, "", session(good), "--json", "transaction", file)
	if code != 0 || failure != "" || !strings.HasSuffix(out, `{"txn":7,"versions":{"a":42,"b":null}}`+"\n") {
		t.Fatal(code, out, failure)
	}
	for _, bad := range []string{commitMap("0", "a", ":1\r\n"), commitMap("7", "a", testwire.Bulk("1")), testwire.Map("txn", ":7\r\n"), "+OK\r\n"} {
		code, out, failure = runSessions(t, "", session(bad), "transaction", file)
		if code != 1 || out != "" || !strings.Contains(failure, "COMMIT: ") {
			t.Fatalf("%q: %d %q %q", bad, code, out, failure)
		}
	}
}

func TestAreaWriteWire(t *testing.T) {
	hello := testwire.FeatureHello("area_writes")
	reply := func(versions string, rows ...string) string {
		return testwire.Map(append([]string{"chunks", ":2\r\n", "blocks", ":3\r\n", "versions", versions}, rows...)...)
	}
	const versions = "*2\r\n*3\r\n:-1\r\n:0\r\n:42\r\n*3\r\n:0\r\n:0\r\n:42\r\n"
	for _, statement := range []string{
		"SET AREA -1 0 TO 0 0 IN world v = 1", "DELETE AREA AROUND 0 0 RADIUS 1 FROM world WHERE v = 1",
		"SET BLOCKS -1 0 TO 1 1 IN world v = v + 1 WHERE NOT EXISTS", "DELETE BLOCKS -1 0 TO 1 1 FROM world",
	} {
		for _, json := range []bool{false, true} {
			want, args := "chunks = 2\nblocks = 3\nversions:\n  1) [-1, 0, 42]\n  2) [0, 0, 42]\n", []string{statement}
			if json {
				want, args = `{"chunks":2,"blocks":3,"versions":[[-1,0,42],[0,0,42]]}`+"\n", []string{"--json", statement}
			}
			code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(statement, reply(versions)))}, args...)
			if code != 0 || out != want || failure != "" {
				t.Fatal(statement, code, out, failure)
			}
		}
	}

	const returning = "SET AREA -1 0 TO 0 0 IN world v = 1 WHERE v = 0 RETURNING OLD v TAG $1"
	describe := testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)
	rows := "*2\r\n*3\r\n:-1\r\n:0\r\n:0\r\n*3\r\n:0\r\n:1\r\n:0\r\n"
	tag := testwire.WriteMigrationFile(t, "tag")
	for _, json := range []bool{false, true} {
		want, args := "  2) [0, 0, 42]\nrow -1 0\n  v = 0\nrow 0 1\n  v = 0\n", []string{"--in", tag, returning}
		if json {
			want, args = `"versions":[[-1,0,42],[0,0,42]],"rows":[{"x":-1,"y":0,"values":{"v":0}},{"x":0,"y":1,"values":{"v":0}}]}`+"\n", append([]string{"--json"}, args...)
		}
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent("DESCRIBE world", describe),
			testwire.Sent(returning, reply(versions, "rows", rows), "tag"))}, args...)
		if code != 0 || !strings.HasSuffix(out, want) || failure != "" {
			t.Fatal(code, out, failure)
		}
	}

	// Inside a transaction the versions wait for COMMIT.
	code, out, failure := runSessions(t, "BEGIN\nDELETE AREA 0 0 TO 1 0 FROM world\nCOMMIT\n", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent("BEGIN", "+OK\r\n"), testwire.Sent("DELETE AREA 0 0 TO 1 0 FROM world", reply("_\r\n")), testwire.Sent("COMMIT", ":43\r\n"))}, "shell")
	if code != 0 || failure != "" || !strings.Contains(out, "versions = NULL\n") || !strings.Contains(out, "43\n") {
		t.Fatal(code, out, failure)
	}
	for _, bad := range []string{":42\r\n", reply("_\r\n"), reply("*0\r\n"), reply("*2\r\n*3\r\n:0\r\n:0\r\n:1\r\n*3\r\n:1\r\n:0\r\n:2\r\n")} {
		const statement = "DELETE AREA 0 0 TO 1 0 FROM world"
		code, out, failure = runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(statement, bad))}, statement)
		if code != 1 || out != "" || failure == "" {
			t.Fatalf("%q: %d %q %q", bad, code, out, failure)
		}
	}
}

func TestAreaCopyWire(t *testing.T) {
	hello := testwire.FeatureHello("area_copy")
	reply := func(versions string, rows ...string) string {
		return testwire.Map(append([]string{"chunks", ":1\r\n", "blocks", ":2\r\n", "versions", versions}, rows...)...)
	}
	const versions = "*1\r\n*3\r\n:-1\r\n:0\r\n:42\r\n"
	for _, statement := range []string{
		"COPY AREA 0 0 TO 1 1 FROM plans INTO world AT -5 30",
		"COPY AREA AROUND 0 0 RADIUS 1 FROM plans INTO world AT 0 0 CLEAR ABSENT WHERE v > 1",
		"MOVE BLOCKS -5 30 TO 4 34 IN world AT -3 31",
	} {
		for _, json := range []bool{false, true} {
			want, args := "chunks = 1\nblocks = 2\nversions:\n  1) [-1, 0, 42]\n", []string{statement}
			if json {
				want, args = `{"chunks":1,"blocks":2,"versions":[[-1,0,42]]}`+"\n", []string{"--json", statement}
			}
			code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(statement, reply(versions)))}, args...)
			if code != 0 || out != want || failure != "" {
				t.Fatal(statement, code, out, failure)
			}
		}
	}

	// The rows have the columns of the target table.
	const copied = "COPY BLOCKS 0 0 TO 1 0 FROM plans INTO world AT -2 0 WHERE wide = $1 RETURNING * TAG $2"
	describe := testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)
	rows := "*2\r\n*3\r\n:-2\r\n:0\r\n:7\r\n*3\r\n:-1\r\n:0\r\n:8\r\n"
	value, tag := testwire.WriteMigrationFile(t, "\x01\x00\x00\x00"), testwire.WriteMigrationFile(t, "tag")
	run := func(result string) (int, string, string) {
		return runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent("DESCRIBE world", describe),
			testwire.Sent(copied, result, "\x01\x00\x00\x00", "tag"))}, "--json", "--in", value, "--in", "2="+tag, copied)
	}
	code, out, failure := run(reply(versions, "rows", rows))
	if code != 0 || failure != "" || out != `{"chunks":1,"blocks":2,"versions":[[-1,0,42]],"rows":[{"x":-2,"y":0,"values":{"v":7}},{"x":-1,"y":0,"values":{"v":8}}]}`+"\n" {
		t.Fatal(code, out, failure)
	}
	for _, bad := range []string{reply(versions), reply(versions, "rows", "*1\r\n*4\r\n:0\r\n:0\r\n:1\r\n:2\r\n")} {
		if code, out, failure := run(bad); code != 1 || out != "" || failure == "" {
			t.Fatalf("%q: %d %q %q", bad, code, out, failure)
		}
	}

	const move = "MOVE AREA 0 0 TO 0 0 IN world AT 1 0"
	for _, bad := range []string{":42\r\n", "_\r\n", reply("_\r\n"), reply("*0\r\n")} {
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(move, bad))}, move)
		if code != 1 || out != "" || !strings.Contains(failure, "MOVE") {
			t.Fatalf("%q: %d %q %q", bad, code, out, failure)
		}
	}
	code, _, failure = runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent(move, "-ERR CONFLICT reason=table_changed the table was replaced\r\n"))}, move)
	if code != 3 || !strings.Contains(failure, "reason=table_changed") {
		t.Fatal(code, failure)
	}

	// A conflict outside a transaction leaves nothing to roll back.
	code, out, failure = runSessions(t, move+"\nPING\n", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent(move, "-ERR CONFLICT reason=duration waited too long\r\n"), testwire.Sent("PING", "+PONG\r\n"))}, "shell")
	if !strings.Contains(out, "PONG\n") || !strings.Contains(failure, "reason=duration") || strings.Contains(failure, "ROLLBACK") {
		t.Fatal(code, out, failure)
	}

	code, out, failure = runSessions(t, "BEGIN\n"+move+"\nCOMMIT\n", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent("BEGIN", "+OK\r\n"), testwire.Sent(move, reply("_\r\n")), testwire.Sent("COMMIT", ":43\r\n"))}, "shell")
	if code != 0 || failure != "" || !strings.Contains(out, "versions = NULL\n") || !strings.Contains(out, "43\n") {
		t.Fatal(code, out, failure)
	}
}

func TestSetChunksWire(t *testing.T) {
	form := string(testwire.ChunkForm(1, 0, []uint16{1, 6}, [][]byte{{0}, {0, 0, 0, 0}}))
	first := testwire.WriteMigrationFile(t, form)
	const statement = "SET CHUNKS IN world (0 0 $2 IF VERSION 17), (-1 0 $1 IF ABSENT)"
	describe := testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "text(8)", 1), 1, 2)
	refusal := "-ERR VERSION_MISMATCH reason=if_absent chunk=-1,0 current=43 the chunk is populated\r\n"
	file := func(data string) string { return testwire.WriteMigrationFile(t, data) }
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{testwire.Conversation(testwire.FeatureHello("area_writes"),
		testwire.Sent("DESCRIBE world", describe), testwire.Sent(statement, refusal, form, form))})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", "--in", first, "--in", "2=" + first, statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 2 || out.Len() != 0 || !strings.Contains(failure.String(), `"chunk":"-1,0"`) || !strings.Contains(failure.String(), `"current":43`) {
		t.Fatal(code, out.String(), failure.String())
	}
	// A broken form stops the batch before it is sent.
	code, output, failed := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(testwire.FeatureHello("area_writes"),
		testwire.Sent("DESCRIBE world", describe), []testwire.Exchange{{}})}, "--in", first, "--in", "2="+file("broken"), statement)
	if code != 1 || output != "" || !strings.Contains(failed, "read ") {
		t.Fatal(code, output, failed)
	}
}

func TestUnsupportedStatementsAreNotSent(t *testing.T) {
	push := func(kind, epoch string) string {
		return testwire.WriteMigrationFile(t, ">2\r\n"+testwire.Bulk(kind)+testwire.Bulk(epoch))
	}
	id := testwire.WriteMigrationFile(t, "id")
	for _, tc := range []struct {
		feature string
		has     []string
		args    []string
	}{
		{"area_writes", nil, []string{"SET AREA 0 0 TO 1 1 IN world v = 1"}},
		{"area_writes", nil, []string{"DELETE BLOCKS 0 0 TO 1 1 FROM world RETURNING *"}},
		{"area_copy", []string{"area_writes"}, []string{"COPY AREA 0 0 TO 1 1 FROM plans INTO world AT 4 4"}},
		{"area_copy", []string{"area_writes"}, []string{"MOVE BLOCKS 0 0 TO 1 1 IN world AT 4 4 RETURNING *"}},
		{"area_within", []string{"area_paging"}, []string{"GET AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world"}},
		{"area_within", nil, []string{"SCAN CHUNKS FROM world AREA AROUND 0 0 0 RADIUS 1WITHIN 0 0 0 TO 1 1 1 WITH DATA"}},
		{"area_within", nil, []string{"AGGREGATE AREA AROUND 0 0 RADIUS 1 within 0 0 TO 1 1 FROM world COUNT(*)"}},
		{"area_within", []string{"area_writes"}, []string{"DELETE AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world"}},
		{"area_within", []string{"area_copy"}, []string{"MOVE AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 IN world AT 4 4"}},
		{"area_within", []string{"explain"}, []string{"EXPLAIN GET AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world"}},
		{"area_within", nil, []string{"CHECK TABLE world AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1"}},
		{"request_ids", nil, []string{"--in", id, idWrite}},
		{"request_ids", nil, []string{"--id", "a", "--retry-id", "1s", "DELETE BLOCK 0 0 FROM world"}},
		{"request_ids", nil, []string{"--id", "a", "SHOW COMMIT"}},
		{"request_ids", nil, []string{"--id", "a", "transaction", testwire.WriteTransactionFile(t, "SET BLOCK 0 0 IN world v = 1\n")}},
		{"explain", []string{"block_value_lookup"}, []string{"EXPLAIN GET BLOCKS FROM world WHERE id = 7"}},
		{"quorum_failover", nil, []string{"ALTER REPLICATION GROUP ADD MEMBER 'b'"}},
		{"replication_apply_group", nil, []string{"--in", push("replication", testwire.Epoch), "APPLY GROUP $1"}},
		{"replication_apply_tables", []string{"replication_apply_group"}, []string{"--in", push("replication", testwire.Epoch),
			"--in", "2=" + push("replication", testwire.SuccessorEpoch), "APPLY GROUP $1 $2"}},
		{"replication_apply_maintenance", nil, []string{"--in", push("collect", testwire.Epoch), "APPLY $1"}},
	} {
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{{testwire.FeatureHello(tc.has...), {}}}, tc.args...)
		if code != 1 || out != "" || !strings.Contains(failure, "the feature "+tc.feature+",") || !strings.Contains(failure, "nothing was sent") {
			t.Fatal(tc.args, code, out, failure)
		}
	}
}

// TestAreaWithinWire sends every statement that takes a clipped ball unchanged
// and reads its reply.
func TestAreaWithinWire(t *testing.T) {
	const ball = "AREA AROUND 0 0 RADIUS 2 WITHIN 0 0 TO 9 9"
	hello := testwire.FeatureHello("area_within", "area_writes", "area_copy", "explain", "area_paging")
	write := testwire.Map("chunks", ":1\r\n", "blocks", ":2\r\n", "versions", "*1\r\n*3\r\n:0\r\n:0\r\n:42\r\n")
	const written = "chunks = 1\nblocks = 2\nversions:\n  1) [0, 0, 42]\n"
	scan := func(chunk string) string {
		return testwire.Map("chunks", "*1\r\n*3\r\n"+chunk+":3\r\n", "more", "#f\r\n", "epoch", testwire.Bulk(testwire.Epoch), "position", ":9\r\n", "retained_deletion_floor", ":0\r\n")
	}
	for _, tc := range []struct{ statement, reply, want string }{
		{"SET " + ball + " IN world v = 1", write, written},
		{"DELETE " + ball + " FROM world", write, written},
		{"COPY " + ball + " FROM plans INTO world AT -16 -16", write, written},
		{"MOVE " + ball + " IN world AT 4 4", write, written},
		{"AGGREGATE " + ball + " FROM world COUNT(*)", testwire.Map("count(*)", ":2\r\n"), "count(*) = 2\n"},
		{"AGGREGATE " + ball + " FROM world COUNT(*) BY CHUNK", "*1\r\n*3\r\n:0\r\n:1\r\n:2\r\n", "1) [0, 1, 2]\n"},
		{"SCAN CHUNKS FROM world " + ball, scan(":0\r\n:1\r\n"), "chunks:\n  1) [0, 1, 3]\n"},
		{"SCAN CHUNKS FROM world " + ball, scan(":-1\r\n:1\r\n"), ""},
		{"EXPLAIN GET " + ball + " FROM world", planWire(), "statement = GET BLOCKS\n"},
	} {
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(tc.statement, tc.reply))}, tc.statement)
		if tc.want == "" {
			if code != 1 || out != "" || !strings.Contains(failure, "outside the scanned area") {
				t.Error(tc.statement, code, out, failure)
			}
		} else if code != 0 || failure != "" || !strings.HasPrefix(out, tc.want) {
			t.Error(tc.statement, code, out, failure)
		}
	}
	statement := "DELETE " + ball + " FROM world"
	file := testwire.WriteTransactionFile(t, "BEGIN\n"+statement+"\nCOMMIT\n")
	staged := testwire.Map("chunks", ":1\r\n", "blocks", ":2\r\n", "versions", "_\r\n")
	code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent("BEGIN", "+OK\r\n"),
		testwire.Sent(statement, staged), testwire.Sent("COMMIT", ":43\r\n"))}, "transaction", file)
	if code != 0 || failure != "" || !strings.HasSuffix(out, "43\n") {
		t.Fatal(code, out, failure)
	}
}

func TestRequestIDWire(t *testing.T) {
	hello := testwire.FeatureHello("request_ids")
	result := testwire.Map("txn", ":7\r\n", "versions", testwire.Map("world", ":42\r\n"), "durability", testwire.Bulk("synced"))
	code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent("SHOW COMMIT $1", result, "a"))}, "--json", "--id", "a", "SHOW COMMIT")
	if code != 0 || out != `{"txn":7,"versions":{"world":42},"durability":"synced"}`+"\n" {
		t.Fatal(code, out, failure)
	}
	// The ID follows the other parameters.
	tag := testwire.WriteMigrationFile(t, "tag")
	code, out, failure = runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent("SET BLOCK 0 0 IN world v = 7 TAG $1 ID $2", ":42\r\n", "tag", "a"))}, "--in", tag, "--id", "a", "SET BLOCK 0 0 IN world v = 7 TAG $1")
	if code != 0 || out != "42\n" {
		t.Fatal(code, out, failure)
	}
	// A repeat answers a RETURNING write without its rows.
	const returning = "SET BLOCK 0 0 IN world v = 7 RETURNING v ID $1"
	describe := testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)
	code, out, failure = runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent("DESCRIBE world", describe),
		testwire.Sent(returning, testwire.Map("applied", "#t\r\n", "version", ":42\r\n", "rows", "_\r\n"), "a"))}, "--json", "--id", "a", "SET BLOCK 0 0 IN world v = 7 RETURNING v")
	if code != 0 || out != `{"applied":true,"version":42,"rows":null}`+"\n" {
		t.Fatal(code, out, failure)
	}
	for _, args := range [][]string{
		{"--id", "", "SHOW COMMIT"}, {"--id", strings.Repeat("a", 65), "SHOW COMMIT"}, {"--retry-id", "0s", "PING"},
		{"--id", "a", "shell"}, {"--id", "a", "watch", "world"}, {"--id", "a", "--no-retry", "--retry-id", "1s", "transaction", tag},
	} {
		var out, failure bytes.Buffer
		if code := cli.Run(append([]string{"--uri", "chunk://127.0.0.1:1/"}, args...), strings.NewReader(""), &out, &failure); code != 1 || strings.Contains(failure.String(), "refused") {
			t.Fatal(args, code, failure.String())
		}
	}
	for _, statement := range []string{"SET AREA 0 0 TO 1 1 IN world v = 1", "MOVE AREA 0 0 TO 1 1 IN world AT 4 4", "GET BLOCK 0 0 FROM world", idWrite} {
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{{testwire.FeatureHello("request_ids", "area_writes", "area_copy"), {}}}, "--id", "a", statement)
		if code != 1 || out != "" || !strings.Contains(strings.ToLower(failure), "id") {
			t.Fatal(statement, code, out, failure)
		}
	}
}

func TestRepeatWriteByID(t *testing.T) {
	hello := testwire.FeatureHello("request_ids")
	send := func(reply string) []testwire.Exchange {
		return testwire.Conversation(hello, testwire.Sent(idWrite, reply, "a"))
	}
	const busy = "-ERR RATE_LIMITED reason=statements_per_sec retry_after_ms=1 slow down\r\n"
	const mismatch = "-ERR VERSION_MISMATCH reason=version_mismatch current=9 changed\r\n"
	const denied = "-ERR PERMISSION_DENIED reason=permission_denied right=WRITE table=world no right\r\n"
	const reused = "-ERR INVALID_ARGUMENT reason=id_reused another request\r\n"
	for _, tc := range []struct {
		name    string
		retry   bool
		replies []string
		code    int
		want    string
	}{
		{"never by default", false, []string{""}, 5, "the outcome is unknown"},
		{"never by default for a server error", false, []string{unknownCommit}, 5, "OUTCOME_UNKNOWN"},
		{"lost reply", true, []string{"", ":42\r\n"}, 0, "42\n"},
		{"server error", true, []string{unknownCommit, "", busy, ":42\r\n"}, 0, "42\n"},
		{"first refusal is final", true, []string{mismatch}, 2, "VERSION_MISMATCH"},
		{"refused repeat settles", true, []string{"", mismatch}, 2, "VERSION_MISMATCH"},
		{"reused", true, []string{"", reused}, 1, "id_reused"},
		{"unrelated refusal stays unknown", true, []string{unknownCommit, denied}, 5, "still unknown after repeating with the same ID: PERMISSION_DENIED"},
		{"lost then denied", true, []string{"", denied}, 5, "still unknown after repeating with the same ID: PERMISSION_DENIED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sessions [][]testwire.Exchange
			for _, reply := range tc.replies {
				sessions = append(sessions, send(reply))
			}
			args := []string{"--id", "a", "SET BLOCK 0 0 IN world v = 7"}
			if tc.retry {
				args = append([]string{"--retry-id", "3s"}, args...)
			}
			code, out, failure := runSessions(t, "", sessions, args...)
			if code != tc.code || !strings.Contains(out+failure, tc.want) || code != 0 && out != "" {
				t.Fatal(code, out, failure)
			}
		})
	}
	// Without a server to answer, the repeats stop at the deadline.
	started := time.Now()
	code, _, failure := runSessions(t, "", [][]testwire.Exchange{send("")}, "--json", "--retry-id", "200ms", "--id", "a", "SET BLOCK 0 0 IN world v = 7")
	if code != 5 || !strings.Contains(failure, `"class":"unknown_outcome"`) || time.Since(started) > 3*time.Second {
		t.Fatal(code, failure, time.Since(started))
	}
}

func TestRepeatTransactionByID(t *testing.T) {
	hello := testwire.FeatureHello("request_ids")
	const read, write = "PING", "SET BLOCK 0 0 IN world v = 7"
	const conflict = "-ERR CONFLICT reason=chunk_changed a block changed\r\n"
	unit := func(ping, commit string) []testwire.Exchange {
		staged := "_\r\n"
		if ping == conflict {
			staged = conflict
		}
		return testwire.Conversation(testwire.Exchange{}, testwire.Sent("BEGIN ID $1", "+OK\r\n", "a"), testwire.Sent(read, ping),
			testwire.Sent(write, staged), testwire.Sent("COMMIT", commit))[1:]
	}
	lookup := func(reply string) []testwire.Exchange { return testwire.Sent("SHOW COMMIT $1", reply, "a") }
	record := testwire.Map("txn", ":7\r\n", "versions", testwire.Map("world", ":42\r\n"), "durability", testwire.Bulk("synced"))
	committed := commitMap("7", "world", ":42\r\n")
	const done = "OK\nPONG\n(applies at COMMIT)\ntxn = 7\nversions:\n  world = 42\n"
	for _, tc := range []struct {
		name     string
		sessions [][]testwire.Exchange
		code     int
		want     string
	}{
		{"applied", [][]testwire.Exchange{testwire.Conversation(hello, unit("+PONG\r\n", "")),
			testwire.Conversation(hello, lookup(record), unit(conflict, committed))}, 0, done},
		{"not applied", [][]testwire.Exchange{testwire.Conversation(hello, unit("+PONG\r\n", unknownCommit)),
			testwire.Conversation(hello, lookup("_\r\n"), unit("+PONG\r\n", committed))}, 0, done},
		{"lookup unknown", [][]testwire.Exchange{testwire.Conversation(hello, unit("+PONG\r\n", unknownCommit)),
			testwire.Conversation(hello, lookup(unknownCommit)), testwire.Conversation(hello, lookup(record), unit("+PONG\r\n", committed))}, 0, done},
		{"another transaction", [][]testwire.Exchange{testwire.Conversation(hello, unit("+PONG\r\n", "")),
			testwire.Conversation(hello, lookup(record), unit("+PONG\r\n", "-ERR INVALID_ARGUMENT reason=id_reused other statements\r\n"))}, 1, "id_reused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := testwire.WriteTransactionFile(t, read+"\n"+write+"\n")
			code, out, failure := runSessions(t, "", tc.sessions, "--id", "a", "--retry-id", "3s", "transaction", file)
			if code != tc.code || code == 0 && out != tc.want || code != 0 && (out != "" || !strings.Contains(failure, tc.want)) {
				t.Fatal(code, out, failure)
			}
		})
	}
	// Without --retry-id the unknown commit is reported once.
	file := testwire.WriteTransactionFile(t, read+"\n"+write+"\n")
	if code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, unit("+PONG\r\n", unknownCommit))},
		"--id", "a", "transaction", file); code != 5 || out != "" {
		t.Fatal(code, out, failure)
	}
}

func TestShellTransactionID(t *testing.T) {
	const conflict = "-ERR CONFLICT reason=chunk_changed a block changed\r\n"
	// The conflict is left to COMMIT, and a refused COMMIT keeps the shell.
	code, out, failure := runSessions(t, "--id a BEGIN\nSET BLOCK 0 0 IN world v = 7\nCOMMIT\n--id a BEGIN\nCOMMIT\nPING\n",
		[][]testwire.Exchange{testwire.Conversation(testwire.FeatureHello("request_ids"),
			testwire.Sent("BEGIN ID $1", "+OK\r\n", "a"), testwire.Sent("SET BLOCK 0 0 IN world v = 7", conflict),
			testwire.Sent("COMMIT", commitMap("7", "world", ":42\r\n")), testwire.Sent("BEGIN ID $1", "+OK\r\n", "a"),
			testwire.Sent("COMMIT", "-ERR INVALID_ARGUMENT reason=id_reused other statements\r\n"), testwire.Sent("PING", "+PONG\r\n"))}, "shell")
	if code != 0 || !strings.Contains(out, "txn = 7") || !strings.HasSuffix(out, "chunk> PONG\nchunk> ") ||
		!strings.Contains(failure, "COMMIT still answers") || !strings.Contains(failure, "id_reused") {
		t.Fatal(code, out, failure)
	}
}

func TestApplyGroupWire(t *testing.T) {
	// The fake server reads lines, so the frames here hold one line each.
	hello := testwire.FeatureHello("replication_apply_group", "replication_apply_tables")
	const statement = "APPLY GROUP $1 $2"
	for reply, want := range map[string]string{"+applied\r\n": "applied\n", "+skipped\r\n": "skipped\n"} {
		a, b := testwire.WriteMigrationFile(t, "a"), testwire.WriteMigrationFile(t, "b")
		code, out, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello, testwire.Sent(statement, reply, "a", "b"))},
			"--in", a, "--in", "2="+b, statement)
		if code != 0 || out != want {
			t.Fatal(code, out, failure)
		}
	}
	a := testwire.WriteMigrationFile(t, "a")
	code, _, failure := runSessions(t, "", [][]testwire.Exchange{testwire.Conversation(hello,
		testwire.Sent("APPLY GROUP $1", "-ERR INVALID_ARGUMENT reason=group_incomplete table=b a push is missing\r\n", "a"))}, "--json", "--in", a, "APPLY GROUP $1")
	if code != 1 || !strings.Contains(failure, `"reason":"group_incomplete"`) {
		t.Fatal(code, failure)
	}
}

func TestSplitRestoreWire(t *testing.T) {
	fields := []string{"table", testwire.Bulk("w"), "epoch", testwire.Bulk(testwire.Epoch), "parent_epoch", testwire.Bulk(testwire.SuccessorEpoch),
		"fork_revision", ":9\r\n", "files", ":2\r\n", "bytes", ":10\r\n"}
	const statement = "RESTORE TABLE world FROM 'b' AS w ALLOW SPLIT"
	checkAdminReply(t, statement, testwire.Map(append(fields, "split_transactions", "*2\r\n:3\r\n:7\r\n")...), "split_transactions = [3, 7]", `"split_transactions":[3,7]`)
	checkBadAdminReply(t, statement, testwire.Map(append(fields, "split_transactions", ":3\r\n")...), "invalid split_transactions")
}

func TestSynchronousGroupStatusWire(t *testing.T) {
	fields := testwire.GroupFields("a", "leader", "a", 3)
	fields = append(fields, "voters", "*2\r\n"+testwire.GroupMember("a")+testwire.GroupMember("b"), "mode", testwire.Bulk("synchronous"),
		"failures_tolerated", ":1\r\n", "durable_index", ":12\r\n", "applied_durable_index", ":11\r\n")
	progress := func(index string) string {
		return "*1\r\n" + testwire.Map("member_id", testwire.Bulk("b"), "identity", testwire.Bulk(testwire.MemberIdentity("b")), "connected", "#t\r\n",
			"matched_index", index, "applied_index", ":9\r\n", "needs_snapshot", "#f\r\n")
	}
	const statement = "SHOW REPLICATION GROUP"
	good := testwire.Map(append(fields, "progress", progress(":10\r\n"))...)
	checkAdminReply(t, statement, good, "mode = synchronous\nfailures_tolerated = 1\ndurable_index = 12\napplied_durable_index = 11\nprogress:\n  1) member_id = b, identity = "+testwire.MemberIdentity("b")+", connected = true, matched_index = 10, applied_index = 9, needs_snapshot = false",
		`"progress":[{"member_id":"b","identity":"`+testwire.MemberIdentity("b")+`","connected":true,"matched_index":10,"applied_index":9,"needs_snapshot":false}]`)
	checkBadAdminReply(t, statement, testwire.Map(append(fields, "progress", progress("_\r\n"))...), "matched_index")
	fields[len(fields)-5] = "_\r\n"
	checkBadAdminReply(t, statement, testwire.Map(fields...), "failures_tolerated")
}

// groupHelloWithIDs is the greeting of a group member that takes request IDs.
func groupHelloWithIDs(member, role, leader string, term uint64) testwire.Exchange {
	greeting := testwire.GroupHello(member, role, leader, term)
	greeting.Reply = strings.Replace(greeting.Reply, "*2\r\n"+testwire.Bulk("failover"), "*3\r\n"+testwire.Bulk("request_ids")+testwire.Bulk("failover"), 1)
	return greeting
}

func TestRequestWithIDWaitsForElection(t *testing.T) {
	const write = "SET BLOCK 0 0 IN world v = 7"
	// One more sweep than the usual search makes, then a leader.
	election := func(sweeps int, then ...[]testwire.Exchange) [][]testwire.Exchange {
		var sessions [][]testwire.Exchange
		for range sweeps {
			sessions = append(sessions, []testwire.Exchange{groupHelloWithIDs("a", "candidate", "", 1), {}})
		}
		return append(sessions, then...)
	}
	leader := groupHelloWithIDs("a", "leader", "a", 2)
	file := testwire.WriteTransactionFile(t, write+"\n")
	for _, tc := range []struct {
		name     string
		retry    string
		command  []string
		sessions [][]testwire.Exchange
		code     int
		want     string
	}{
		// The repeats still get their full time after a search of a second.
		{"write", "2s", []string{write}, election(7, testwire.Conversation(leader, testwire.Sent(idWrite, "", "a")),
			testwire.Conversation(leader, testwire.Sent(idWrite, ":42\r\n", "a"))), 0, "42\n"},
		{"transaction", "3s", []string{"transaction", file}, election(7, testwire.Conversation(leader, testwire.Sent("BEGIN ID $1", "+OK\r\n", "a"),
			testwire.Sent(write, "_\r\n"), testwire.Sent("COMMIT", commitMap("7", "world", ":42\r\n")))), 0, "txn = 7"},
		{"no leader in time", "1500ms", []string{write}, election(7), 1, "no serving replication leader"},
		{"no leader for the transaction", "1500ms", []string{"transaction", file}, election(7), 1, "no serving replication leader"},
		{"without --retry-id", "", []string{write}, election(6), 1, "no serving replication leader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := []string{"--managed", "--id", "a"}
			if tc.retry != "" {
				args = append(args, "--retry-id", tc.retry)
			}
			started := time.Now()
			code, out, failure := runSessions(t, "", tc.sessions, append(args, tc.command...)...)
			if code != tc.code || !strings.Contains(out+failure, tc.want) || code != 0 && out != "" || time.Since(started) > 3500*time.Millisecond {
				t.Fatal(code, out, failure, time.Since(started))
			}
		})
	}
}

func TestRepeatWriteOnNewLeader(t *testing.T) {
	hello := groupHelloWithIDs
	const pending = "-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=leader_changed the next leader decides\r\n"
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		testwire.Conversation(hello("a", "leader", "a", 1), testwire.Sent(idWrite, pending, "a")), {hello("a", "follower", "b", 2)}})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("b", "follower", "a", 1)}, testwire.Conversation(hello("b", "leader", "b", 2), testwire.Sent(idWrite, ":42\r\n", "a"))})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", testwire.MultiURI(first, second), "--managed", "--id", "a", "--retry-id", "3s", "SET BLOCK 0 0 IN world v = 7"},
		strings.NewReader(""), &out, &failure)
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
	if code != 0 || out.String() != "42\n" {
		t.Fatal(code, out.String(), failure.String())
	}
}
