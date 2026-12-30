package statement_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
	watchcmd "github.com/chunkdb/chunk-cli/v2/internal/watch"
)

func TestReplicationGroupWire(t *testing.T) {
	const statement = "SHOW REPLICATION GROUP"
	b := testwire.Bulk
	checkAdminReply(t, statement, testwire.Map("state", b("standalone")), "state = standalone", `"state":"standalone"`)
	checkAdminReply(t, statement, testwire.Map("state", b("waiting"), "writes_fenced", "#t\r\n",
		"elections_fenced", "#t\r\n", "reason", b("no_group")), "reason = no_group", `"state":"waiting"`)
	checkAdminReply(t, statement, testwire.Map("state", b("later_state")), "state = later_state", `"state":"later_state"`)
	fields := []string{"state", b("bootstrapped"), "writes_fenced", "#t\r\n", "elections_fenced", "#t\r\n", "group_id", b(testwire.Epoch),
		"member_id", b("a"), "identity", b(testwire.MemberIdentity("a")), "genesis", b(strings.Repeat("b", 64)), "configuration_index", ":4\r\n",
		"voters", "*1\r\n" + testwire.GroupMember("a")}
	checkAdminReply(t, statement, testwire.Map(fields...), "configuration_index = 4", `"voters":[{"member_id":"a","identity":"`+testwire.MemberIdentity("a")+`","endpoint":"chunks://a.example:4242/"}]`)
	checkAdminReply(t, statement, testwire.Map(append(fields, "commit_term", ":1\r\n", "commit_index", "(18446744073709551615\r\n")...),
		"commit_index = 18446744073709551615", `"commit_index":"18446744073709551615"`)
	checkBadAdminReply(t, statement, testwire.Map(append(fields, "commit_term", ":1\r\n", "commit_index", ":-1\r\n")...), "invalid or missing commit_index")
	checkBadAdminReply(t, statement, testwire.Map("state", b("bootstrapped"), "writes_fenced", "#t\r\n"), "elections_fenced")
}

func TestArchiveStatusWire(t *testing.T) {
	flags := testwire.Map("enabled", "*0\r\n", "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
	txn := ":7\r\n"
	status := func(mode, lastError, revision string, extra ...string) string {
		archive := testwire.Map("mode", testwire.Bulk(mode), "last_seal_ms", ":123\r\n", "last_txn", txn, "error", lastError,
			"staged_bytes", ":9007199254740992\r\n", "tables", "*1\r\n"+testwire.Map(append([]string{"name", testwire.Bulk("world"), "revision", revision}, extra...)...))
		return testwire.Map("version", testwire.Bulk("2.0"), "uptime_ms", ":456\r\n", "read_only", "#f\r\n",
			"directory", flags, "tables", "*0\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n", "archive", archive)
	}
	checkAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n"),
		"archive:\n  mode = dir\n  last_seal_ms = 123\n  last_txn = 7\n  error = NULL\n  staged_bytes = 9007199254740992\n  tables:\n    1) name = world, revision = 5",
		`"archive":{"mode":"dir","last_seal_ms":123,"last_txn":7,"error":null,"staged_bytes":"9007199254740992","tables":[{"name":"world","revision":5}]}`)
	checkAdminReply(t, "SHOW STATUS", status("command", testwire.Bulk("shipping failed"), ":0\r\n"),
		"error = shipping failed", `"error":"shipping failed"`)
	checkBadAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":-1\r\n"), "invalid or missing revision")
	checkAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n", "time_bound_ms", ":124\r\n"),
		"revision = 5, time_bound_ms = 124", `"revision":5,"time_bound_ms":124`)
	checkBadAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n", "time_bound_ms", "_\r\n"), "invalid time_bound_ms")
	txn = "_\r\n"
	checkBadAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n"), "invalid or missing last_txn")
}

func TestDamageReportWire(t *testing.T) {
	const coords = "*3\r\n:-1\r\n:0\r\n:3\r\n"
	damage := []string{"chunk", coords, "file", testwire.Bulk("L_-1_0_0/C_-1_0_3.wal"), "code", testwire.Bulk("wal_not_replayable"),
		"detail", testwire.Bulk("invalid WAL header")}
	checked := testwire.Map("chunks", ":2\r\n", "damaged", "*1\r\n"+testwire.Map(damage...))
	checkAdminReply(t, "CHECK TABLE world AREA -1 0 3 TO 0 0 3", checked, "1)\n    chunk = [-1, 0, 3]\n    file = L_-1_0_0/C_-1_0_3.wal",
		`"damaged":[{"chunk":[-1,0,3],"file":"L_-1_0_0/C_-1_0_3.wal","code":"wal_not_replayable","detail":"invalid WAL header"}]`)
	checkAdminReply(t, "CHECK TABLE world", testwire.Map("chunks", ":0\r\n", "damaged", "*0\r\n"), "damaged = []", `"damaged":[]`)
	checkBadAdminReply(t, "CHECK TABLE world", testwire.Map("chunks", ":0\r\n", "damaged", "*1\r\n"+testwire.Map(damage...)),
		"more damaged chunks than checked chunks")
	badDamage := append([]string(nil), damage...)
	badDamage[1] = "*2\r\n:0\r\n" + testwire.Bulk("0")
	checkBadAdminReply(t, "CHECK TABLE world", testwire.Map("chunks", ":2\r\n", "damaged", "*1\r\n"+testwire.Map(badDamage...)),
		"invalid chunk coordinate")
	cut := testwire.Map("table", testwire.Bulk("world"), "epoch", testwire.Bulk(testwire.Epoch), "revision", ":6\r\n")
	backup := []string{"tables", ":1\r\n", "files", ":8\r\n", "bytes", ":200\r\n", "cuts", "*1\r\n" + cut}
	skipped := testwire.Map(append([]string{"table", testwire.Bulk("world")}, damage...)...)
	const statement = "BACKUP TO 'snapshot' SKIP DAMAGED"
	checkAdminReply(t, statement, testwire.Map(append(backup, "skipped", "*1\r\n"+skipped)...),
		"1)\n    table = world\n    chunk = [-1, 0, 3]", `"skipped":[{"table":"world","chunk":[-1,0,3],`)
	checkAdminReply(t, statement, testwire.Map(append(backup, "skipped", "*0\r\n")...), "skipped = []", `"skipped":[]`)
	checkBadAdminReply(t, statement, testwire.Map(backup...), "invalid or missing skipped")
	checkBadAdminReply(t, statement, testwire.Map(append(backup, "skipped", "*1\r\n"+testwire.Map(damage...))...), "invalid or missing table")
}

func TestMemberBackupWire(t *testing.T) {
	backup := func(index string) string {
		return testwire.Map("tables", ":0\r\n", "files", ":8\r\n", "bytes", ":200\r\n", "cuts", "*0\r\n", "skipped", "*0\r\n",
			"replication", testwire.Map("group_id", testwire.Bulk(testwire.Epoch), "member_id", testwire.Bulk("b"), "term", ":3\r\n", "index", index))
	}
	const statement = "BACKUP TO 'snapshot' SKIP DAMAGED"
	checkAdminReply(t, statement, backup("(9223372036854775808\r\n"),
		"replication:\n  group_id = "+testwire.Epoch+"\n  member_id = b\n  term = 3\n  index = 9223372036854775808",
		`"replication":{"group_id":"`+testwire.Epoch+`","member_id":"b","term":3,"index":"9223372036854775808"}`)
	checkBadAdminReply(t, statement, backup("_\r\n"), "invalid or missing index")
}

func TestRestoreMissingBackupWire(t *testing.T) {
	const statement = "RESTORE TABLE world FROM 'missing' AS restored"
	const wire = "-ERR INVALID_ARGUMENT reason=invalid_argument backup 'missing' does not exist under --backup-dir\r\n"
	checkBadAdminReply(t, statement, wire, `"code":"INVALID_ARGUMENT","class":"fatal","reason":"invalid_argument"`)
}

func TestTableStatsWire(t *testing.T) {
	stats := func(presentBlocks, cacheBytes string) string {
		return testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", "_\r\n", "dims", ":2\r\n",
			"chunks", ":1\r\n", "present_blocks", presentBlocks, "tombstones", ":0\r\n", "retained_deletion_floor", ":0\r\n", "loaded_chunks", ":1\r\n",
			"cache_bytes", cacheBytes, "history_bytes", ":3\r\n", "open_transactions", ":1\r\n", "files", ":7\r\n",
			"disk_bytes", ":180\r\n", "image_bytes", ":50\r\n", "wal_bytes", ":40\r\n",
			"archive_bytes", ":30\r\n", "index_bytes", ":20\r\n", "slots", ":0\r\n", "watches", ":0\r\n", "feed_bytes", ":2\r\n")
	}
	const statement = "SHOW TABLE STATS world"
	checkAdminReply(t, statement, stats(":4\r\n", ":9007199254740992\r\n"), "cache_bytes = 9007199254740992",
		`"cache_bytes":"9007199254740992","history_bytes":3,"open_transactions":1,"files":7,"disk_bytes":180,"image_bytes":50,"wal_bytes":40,"archive_bytes":30,"index_bytes":20,"slots":0,"watches":0,"feed_bytes":2`)
	checkAdminReply(t, statement, stats(":4\r\n", ":12\r\n"), "present_blocks = 4", `"chunks":1,"present_blocks":4,"tombstones":0`)
	checkBadAdminReply(t, statement, stats(":4\r\n", testwire.Bulk("12")), "invalid cache_bytes")
	for _, invalid := range []string{":-1\r\n", "_\r\n", testwire.Bulk("4")} {
		checkBadAdminReply(t, statement, stats(invalid, ":12\r\n"), "invalid present_blocks")
	}
}

func TestMigrationUnitReplyWire(t *testing.T) {
	record := func(statement, outcome, steps string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("a"), "applied_ms", ":123\r\n", "user", testwire.Bulk("admin"),
			"statement", testwire.Bulk(statement), "outcome", testwire.Bulk(outcome), "steps", steps)
	}
	// The server's migration engine test uses this unparseable ledger entry.
	const legacy = "ALTER TABLE own SECRET own_text"
	checkAdminReply(t, "SHOW MIGRATIONS", record(legacy, "applied", "_\r\n"),
		"1) name = a, applied_ms = 123, user = admin, statement = "+legacy+", outcome = applied, steps = NULL\n",
		`"statement":"`+legacy+`","outcome":"applied","steps":null`)
	checkBadAdminReply(t, "SHOW MIGRATIONS", record(legacy, "skipped", "_\r\n"), "invalid outcome")
	checkBadAdminReply(t, "SHOW MIGRATIONS", record("ALTER TABLE world ADD COLUMN a u8", "applied", "*1\r\n:0\r\n"), "invalid step text")
}

func TestCommitTimeDefaultWire(t *testing.T) {
	column := func(id, name, kind, nullable, value string) string {
		return testwire.Map("id", id, "name", testwire.Bulk(name), "type", testwire.Bulk(kind),
			"null", nullable, "required", "#f\r\n", "default", value)
	}
	const marker = "COMMIT_TIME"
	tableRecord := func(nullable string, includeRevision bool) string {
		columns := "*3\r\n" + column(":1\r\n", "updated", "u64", nullable, testwire.Bulk(marker)) +
			column(":2\r\n", "expires", "u64", "#t\r\n", "_\r\n") +
			column(":3\r\n", "label", "text(16)", "#f\r\n", testwire.Bulk(marker))
		fields := []string{"table", testwire.Bulk("world"), "version", ":1\r\n", "columns", columns,
			"chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n",
			"options", testwire.DescribeOptions(1048576, "expire_column", testwire.Bulk("expires")),
			"epoch", testwire.Bulk(testwire.Epoch)}
		if includeRevision {
			fields = append(fields, "revision", ":0\r\n")
		}
		return testwire.Map(append(fields, "dims", ":2\r\n", "chunk_columns", "*0\r\n")...)
	}
	const defaultJSON = `"name":"updated","type":"u64","null":false,"required":false,"default":"COMMIT_TIME"`
	describe := tableRecord("#f\r\n", true)
	checkAdminReply(t, "DESCRIBE world", describe,
		"updated u64 DEFAULT COMMIT_TIME\n  expires u64 NULL\n  label text(16) DEFAULT 'COMMIT_TIME'",
		defaultJSON)
	checkBadAdminReply(t, "DESCRIBE world", tableRecord("#t\r\n", true), "invalid default for column updated")

	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
	schema := ">2\r\n" + testwire.Bulk("schema") + testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n",
		"schema_version", ":2\r\n", "dims", ":2\r\n",
		"columns", "*1\r\n"+column(":1\r\n", "updated", "u64", "#f\r\n", testwire.Bulk(marker)), "chunk_columns", "*0\r\n")
	change := ">10\r\n" + testwire.Bulk("change") + testwire.Bulk(testwire.Epoch) +
		":2\r\n:123\r\n_\r\n:2\r\n*1\r\n*4\r\n:0\r\n:0\r\n_\r\n*1\r\n:123\r\n_\r\n_\r\n*0\r\n"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: describe}},
		{{Command: "WATCH world", Reply: start + schema + change}},
	})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "watch", "world", "--json", "--no-reconnect"}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || !strings.Contains(out.String(), defaultJSON) || !strings.Contains(out.String(), `"after":{"updated":123}`) {
		t.Fatal(code, out.String(), failure.String())
	}

	entry := testwire.Map("kind", testwire.Bulk("table"), "action", testwire.Bulk("create"),
		"name", testwire.Bulk("world"), "table", "_\r\n", "data", tableRecord("#f\r\n", false))
	catalog := ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) + ":0\r\n:123\r\n_\r\n*1\r\n" + entry + "_\r\n#t\r\n"
	uri, done = testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "WATCH CATALOG", Reply: start + catalog}}})
	out.Reset()
	watchOpts, err := watchcmd.Parse([]string{"--catalog", "--no-reconnect"}, uri, "", true)
	if err != nil {
		t.Fatal(err)
	}
	err = watchcmd.Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watchOpts, cliout.Console{}, &out)
	testwire.Wait(t, done)
	const optionsJSON = `"options":{"durability_mode":"relaxed","checkpoint_updates":256,"checkpoint_wal_bytes":1048576,"wal_group_commit_updates":8,"checkpoint_compression":"none","var_max_chunk_bytes":1048576,"feed_buffer_bytes":67108864,"slot_max_bytes":1073741824,"expire_column":"expires"}`
	if !errors.Is(err, io.EOF) || !strings.Contains(out.String(), defaultJSON) || !strings.Contains(out.String(), optionsJSON) || !strings.Contains(out.String(), `"whole":true`) {
		t.Fatal(err, out.String())
	}
}

func checkAdminReply(t *testing.T, statement, wire, text, json string) {
	t.Helper()
	for _, mode := range []struct {
		json bool
		want string
	}{{false, text}, {true, json}} {
		uri, done := testwire.Script(t, []string{statement}, []string{wire})
		args := []string{"--uri", uri}
		if mode.json {
			args = append(args, "--json")
		}
		var out, failure bytes.Buffer
		code := cli.Run(append(args, statement), strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		if code != 0 || failure.Len() != 0 || !strings.Contains(out.String(), mode.want) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q, wanted %q", statement, code, out.String(), failure.String(), mode.want)
		}
	}
}

func checkBadAdminReply(t *testing.T, statement, wire, want string) {
	t.Helper()
	uri, done := testwire.Script(t, []string{statement}, []string{wire})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), want) {
		t.Fatalf("%s: exit %d, stdout %q, stderr %q, wanted %q", statement, code, out.String(), failure.String(), want)
	}
}

func TestSecondaryIndexMetadataWire(t *testing.T) {
	index := func(prefix string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("by_value"), "column", testwire.Bulk("v"),
			"prefix", prefix, "state", testwire.Bulk("ready"))
	}
	describe := func(indexes string, catalog bool) string {
		pairs := []string{"table", testwire.Bulk("world"), "version", ":1\r\n",
			"chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n",
			"columns", "*1\r\n" + testwire.SlotColumn(), "epoch", testwire.Bulk(testwire.Epoch)}
		if !catalog {
			pairs = append(pairs, "revision", ":1\r\n")
		}
		pairs = append(pairs, "dims", ":2\r\n", "chunk_columns", "*0\r\n")
		if indexes != "" {
			pairs = append(pairs, "indexes", indexes)
		}
		return testwire.Map(pairs...)
	}
	const indexText = "indexes:\n  by_value (v) ready"
	const indexJSON = `"indexes":[{"name":"by_value","column":"v","prefix":null,"state":"ready"}]`
	checkAdminReply(t, "CREATE INDEX IF NOT EXISTS by_value ON world (v)", "+OK\r\n", "OK", `"OK"`)
	checkAdminReply(t, "DROP INDEX IF EXISTS by_value ON world", "+OK\r\n", "OK", `"OK"`)
	checkAdminReply(t, "DESCRIBE world", describe(index("_\r\n"), false), indexText, indexJSON)
	checkBadAdminReply(t, "DESCRIBE world", describe(index(testwire.Bulk("bad")), false), "invalid or missing prefix")
	checkAdminReply(t, "DESCRIBE world", describe(index(":32\r\n"), false),
		"by_value (v PREFIX 32) ready", `"prefix":32`)
	extended := strings.Replace(index("_\r\n"), "%4\r\n", "%5\r\n", 1) + testwire.Bulk("future") + "#t\r\n"
	checkAdminReply(t, "DESCRIBE world", describe(extended, false), indexText, `"prefix":null,"state":"ready","future":true`)
	building := func(total string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("by_value"), "column", testwire.Bulk("v"),
			"prefix", "_\r\n", "state", testwire.Bulk("building"), "chunks_done", ":14\r\n", "chunks_total", total)
	}
	checkAdminReply(t, "DESCRIBE world", describe(building(":20\r\n"), false),
		"by_value (v) building (14/20 chunks)", `"state":"building","chunks_done":14,"chunks_total":20`)
	checkBadAdminReply(t, "DESCRIBE world", describe(building(":13\r\n"), false), "chunks_done exceeds chunks_total")
	checkBadAdminReply(t, "DESCRIBE world", describe(building("_\r\n"), false), "invalid or missing chunks_total")
	catalog := func(revision, indexes string) string {
		entry := testwire.Map("kind", testwire.Bulk("table"), "action", testwire.Bulk("alter"), "name", testwire.Bulk("world"),
			"table", "_\r\n", "data", describe(indexes, true))
		return ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) + revision + ":123\r\n_\r\n*1\r\n" + entry + "_\r\n#f\r\n"
	}
	for _, json := range []bool{false, true} {
		start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "WATCH CATALOG", Reply: start + catalog(":1\r\n", index("_\r\n")) + catalog(":2\r\n", "")}}})
		watchOpts, err := watchcmd.Parse([]string{"--catalog", "--no-reconnect"}, "", "", json)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = watchcmd.Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watchOpts, cliout.Console{}, &out)
		testwire.Wait(t, done)
		want := "    indexes:\n      by_value (v) ready"
		if json {
			want = indexJSON
		}
		if !errors.Is(err, io.EOF) || strings.Count(out.String(), want) != 1 || strings.Count(out.String(), "catalog") != 2 {
			t.Fatal(err, out.String())
		}
	}
}

func TestIndexBuildProgressWire(t *testing.T) {
	reply := func(total string) string {
		progress := testwire.Map("files_done", ":0\r\n", "files_total", ":0\r\n", "bytes_done", ":0\r\n", "bytes_total", ":0\r\n",
			"chunks_done", ":14\r\n", "chunks_total", total)
		return "*1\r\n" + testwire.Map("id", ":10\r\n", "user", "_\r\n", "peer", testwire.Bulk("127.0.0.1"),
			"state", testwire.Bulk("running"), "statement", testwire.Bulk("CREATE INDEX by_value ON world (v)"), "progress", progress)
	}
	checkAdminReply(t, "SHOW CONNECTIONS", reply(":20\r\n"), "chunks_done = 14\n    chunks_total = 20", `"chunks_done":14,"chunks_total":20`)
	checkBadAdminReply(t, "SHOW CONNECTIONS", reply("_\r\n"), "invalid or missing chunks_total")
}

func TestPromoteTableWire(t *testing.T) {
	const statement = "PROMOTE TABLE world"
	reply := func(epoch, fork string, extension ...string) string {
		return testwire.Map(append([]string{
			"table", testwire.Bulk("world"), "epoch", testwire.Bulk(epoch),
			"parent_epoch", testwire.Bulk(testwire.Epoch), "fork_revision", fork,
		}, extension...)...)
	}
	checkAdminReply(t, statement, reply(testwire.SuccessorEpoch, "(18446744073709551615\r\n", "future", "*0\r\n"),
		"parent_epoch = "+testwire.Epoch+"\nfork_revision = 18446744073709551615",
		`"parent_epoch":"`+testwire.Epoch+`","fork_revision":"18446744073709551615","future":[]`)
	checkBadAdminReply(t, statement, reply(testwire.SuccessorEpoch, "_\r\n"), "invalid or missing fork_revision")
	checkBadAdminReply(t, statement, reply("bad", ":2\r\n"), "invalid or missing epoch")
	uri, done := testwire.Script(t, []string{statement}, []string{"-ERR OUTCOME_UNKNOWN stage=table_promotion table=world publication uncertain\r\n"})
	var out, failure bytes.Buffer
	exit := cli.Run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), `"stage":"table_promotion"`) {
		t.Fatal(exit, out.String(), failure.String())
	}
	checkAdminReply(t, "SHOW STATUS", testwire.WorldStatus("ok", "follower", testwire.Epoch).Reply,
		"role = follower", `"role":"follower","epoch":"`+testwire.Epoch+`"`)
	checkBadAdminReply(t, "SHOW STATUS", testwire.WorldStatus("ok", "primary", "bad").Reply, "invalid table epoch")
}

func TestStatementReplyWire(t *testing.T) {
	const null = "_\r\n"
	const number = ":9007199254740992\r\n"
	const epoch = "0123456789abcdef0123456789abcdef"
	progress := testwire.Map("files_done", ":1\r\n", "files_total", ":2\r\n", "bytes_done", ":3\r\n", "bytes_total", ":4\r\n")
	connection := func(progress string) string {
		return "*1\r\n" + testwire.Map("id", number, "user", null, "peer", testwire.Bulk("peer"),
			"state", testwire.Bulk("running"), "statement", testwire.Bulk("RESTORE TABLE"), "progress", progress)
	}
	cut := testwire.Map("table", testwire.Bulk("world"), "epoch", testwire.Bulk(epoch), "revision", number)
	backup := func(tables string) string {
		return testwire.Map("tables", tables, "files", ":8\r\n", "bytes", ":632\r\n", "cuts", "*1\r\n"+cut)
	}
	restore := func(epochField string) string {
		return testwire.Map("table", testwire.Bulk("new_world"), "epoch", testwire.Bulk(epoch), "parent_epoch", epochField,
			"fork_revision", number, "files", ":3\r\n", "bytes", ":245\r\n")
	}
	users := func(grants string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("bot"), "manages_users", "#f\r\n",
			"requires_channel_binding", "#t\r\n", "verifiers", ":2\r\n", "grants", grants,
			"server_rights", "*1\r\n"+testwire.Bulk("MONITOR"))
	}
	const firstStep = "ALTER TABLE w ADD COLUMN a u8"
	const secondStep = "ALTER TABLE w ADD COLUMN b u8"
	const migrationStatement = firstStep + "; " + secondStep
	migration := func(user string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("a"), "applied_ms", ":123\r\n", "user", user,
			"statement", testwire.Bulk(migrationStatement), "outcome", testwire.Bulk("applied"),
			"steps", "*2\r\n"+testwire.Bulk(firstStep)+testwire.Bulk(secondStep))
	}
	scan := func(row, cursor string) string {
		return testwire.Map("chunks", "*1\r\n"+row, "more", "#t\r\n", "after", cursor,
			"epoch", testwire.Bulk(epoch), "position", null, "retained_deletion_floor", ":1\r\n")
	}
	const cursor = "*3\r\n:0\r\n:0\r\n:1\r\n"
	const scanRow = "*4\r\n:0\r\n:0\r\n:0\r\n" + number
	for _, tc := range []struct {
		statement, reply, text, json, broken, errorPart string
	}{
		{"PING", "+PONG\r\n", "PONG\n", "\"PONG\"\n", "+OK\r\n", "expected PONG"},
		{"FLUSH WAL", "+OK\r\n", "OK\n", "\"OK\"\n", null, "expected OK"},
		{"SET BLOCK 0 0 IN world n=1", number, "9007199254740992\n", "\"9007199254740992\"\n", null, "invalid revision"},
		{"COMPACT TOMBSTONES world BEFORE 2", ":2\r\n", "2\n", "2\n", ":-1\r\n", "invalid revision"},
		{"SHOW TABLES", "*1\r\n" + testwire.Bulk("world"), "1) world\n", "[\"world\"]\n", "*1\r\n" + null, "invalid table name"},
		{"SHOW METRICS", testwire.Bulk("chunkdb_metric 1\n"), "chunkdb_metric 1\n", "\"chunkdb_metric 1\\n\"\n", "+OK\r\n", "expected UTF-8 text"},
		{"CANCEL 0", testwire.Map("cancelled", "#f\r\n"), "cancelled = false\n", "{\"cancelled\":false}\n", testwire.Map("cancelled", ":0\r\n"), "invalid or missing cancelled"},
		{"KILL CONNECTION 0", testwire.Map("killed", "#f\r\n"), "killed = false\n", "{\"killed\":false}\n", testwire.Map("killed", "#f\r\n", "killed", "#t\r\n"), "duplicate killed"},
		{"MIGRATE 'a' DROP TABLE w", "+skipped\r\n", "skipped\n", "\"skipped\"\n", "+OK\r\n", "expected applied or skipped"},
		{"SHOW MIGRATIONS", migration(null),
			"1)\n  name = a\n  applied_ms = 123\n  user = NULL\n  statement = " + migrationStatement + "\n  outcome = applied\n  steps = [" + firstStep + ", " + secondStep + "]\n",
			`[{"name":"a","applied_ms":123,"user":null,"statement":"` + migrationStatement + `","outcome":"applied","steps":["` + firstStep + `","` + secondStep + `"]}]` + "\n",
			migration(":0\r\n"), "invalid or missing user"},
		{"SHOW CONNECTIONS", connection(progress), "1)\n  id = 9007199254740992\n  user = NULL\n  peer = peer\n  state = running\n  statement = RESTORE TABLE\n  progress:\n    files_done = 1\n    files_total = 2\n    bytes_done = 3\n    bytes_total = 4\n",
			`[{"id":"9007199254740992","user":null,"peer":"peer","state":"running","statement":"RESTORE TABLE","progress":{"files_done":1,"files_total":2,"bytes_done":3,"bytes_total":4}}]` + "\n",
			connection(testwire.Map("files_done", ":1\r\n")), "invalid or missing files_total"},
		{"SHOW USERS", users(testwire.Map("world", testwire.Bulk("READ"))), "1)\n  name = bot\n  manages_users = false\n  requires_channel_binding = true\n  verifiers = 2\n  grants:\n    world = READ\n  server_rights = [MONITOR]\n",
			`[{"name":"bot","manages_users":false,"requires_channel_binding":true,"verifiers":2,"grants":{"world":"READ"},"server_rights":["MONITOR"]}]` + "\n",
			users(testwire.Map("world", ":1\r\n")), "invalid grant"},
		{"BACKUP TO 'snapshot'", backup(":1\r\n"), "tables = 1\nfiles = 8\nbytes = 632\ncuts:\n  1) table = world, epoch = " + epoch + ", revision = 9007199254740992\n",
			`{"tables":1,"files":8,"bytes":632,"cuts":[{"table":"world","epoch":"` + epoch + `","revision":"9007199254740992"}]}` + "\n",
			backup(":2\r\n"), "table count and cuts disagree"},
		{"RESTORE TABLE world FROM 'snapshot' AS new_world", restore(testwire.Bulk(epoch)),
			"table = new_world\nepoch = " + epoch + "\nparent_epoch = " + epoch + "\nfork_revision = 9007199254740992\nfiles = 3\nbytes = 245\n",
			`{"table":"new_world","epoch":"` + epoch + `","parent_epoch":"` + epoch + `","fork_revision":"9007199254740992","files":3,"bytes":245}` + "\n",
			restore(testwire.Bulk("bad")), "invalid or missing parent_epoch"},
		{"AGGREGATE CHUNK 0 0 FROM world COUNT(*), AVG(n)", testwire.Map("count(*)", ":1\r\n", "avg(n)", ",2.5\r\n"), "count(*) = 1\navg(n) = 2.5\n",
			`{"count(*)":1,"avg(n)":2.5}` + "\n", testwire.Map("count(*)", null, "avg(n)", ":2\r\n"), "invalid result for count(*)"},
		{"AGGREGATE BLOCKS 0 0 0 TO 1 1 1 FROM world MAX(n) WHERE tag = 'BY CHUNK' BY CHUNK", "*1\r\n" + scanRow, "1) [0, 0, 0, 9007199254740992]\n",
			`[[0,0,0,"9007199254740992"]]` + "\n", "*1\r\n*3\r\n:0\r\n:0\r\n:0\r\n", "row does not match"},
		{"SCAN CHUNKS FROM world WHERE n > 0 LIMIT 1", scan(scanRow, cursor),
			"chunks:\n  1) [0, 0, 0, 9007199254740992]\nmore = true\nafter = [0, 0, 1]\nepoch = " + epoch + "\nposition = NULL\nretained_deletion_floor = 1\n",
			`{"chunks":[[0,0,0,"9007199254740992"]],"more":true,"after":[0,0,1],"epoch":"` + epoch + `","position":null,"retained_deletion_floor":1}` + "\n",
			scan(scanRow, "*2\r\n:0\r\n:0\r\n"), "invalid after coordinate"},
		{"SCAN CHUNKS FROM world BLOCKS 0 0 0 TO 0 0 0 LIMIT 1", scan(scanRow, cursor),
			"chunks:\n  1) [0, 0, 0, 9007199254740992]\nmore = true\nafter = [0, 0, 1]\nepoch = " + epoch + "\nposition = NULL\nretained_deletion_floor = 1\n",
			`{"chunks":[[0,0,0,"9007199254740992"]],"more":true,"after":[0,0,1],"epoch":"` + epoch + `","position":null,"retained_deletion_floor":1}` + "\n",
			scan(scanRow, null), "after and more disagree"},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			for _, form := range []struct {
				json                bool
				wire, want, failure string
			}{
				{false, tc.reply, tc.text, ""},
				{true, tc.reply, tc.json, ""},
				{false, tc.broken, "", tc.errorPart},
				{true, tc.broken, "", tc.errorPart},
			} {
				uri, done := testwire.Script(t, []string{tc.statement}, []string{form.wire})
				args := []string{"--uri", uri}
				if form.json {
					args = append(args, "--json")
				}
				var out, failure bytes.Buffer
				code := cli.Run(append(args, tc.statement), strings.NewReader(""), &out, &failure)
				if form.failure == "" {
					if code != 0 || out.String() != form.want || failure.Len() != 0 {
						t.Fatalf("got %d, stdout %q, stderr %q; want %q", code, out.String(), failure.String(), form.want)
					}
				} else if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), form.failure) {
					t.Fatalf("bad reply got %d, stdout %q, stderr %q; want %q", code, out.String(), failure.String(), form.failure)
				}
				testwire.Wait(t, done)
			}
		})
	}
}

func TestReturningCoordinateNamedColumnWire(t *testing.T) {
	const statement = "SET BLOCK 2 3 IN world x = 9 RETURNING x"
	schema := testwire.Describe(testwire.Epoch, 1, testwire.Column("x", "u8", 1), 1, 2)
	reply := testwire.Map("applied", "#t\r\n", "version", ":1\r\n", "rows", "*1\r\n*3\r\n:2\r\n:3\r\n:9\r\n")
	uri, done := testwire.Script(t, []string{"DESCRIBE world", statement}, []string{schema, reply})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	const want = `{"applied":true,"version":1,"rows":[{"x":2,"y":3,"values":{"x":9}}]}` + "\n"
	if code != 0 || out.String() != want || failure.Len() != 0 {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestApplyReplyWire(t *testing.T) {
	const payload = ">3\r\n$8\r\nprogress\r\n$32\r\n" + testwire.Epoch + "\r\n:8\r\n"
	file := testwire.WriteMigrationFile(t, payload)
	for _, tc := range []struct {
		reply, want string
		json        bool
	}{
		{"+applied\r\n", "applied\n", false},
		{"+skipped\r\n", "\"skipped\"\n", true},
		{"+OK\r\n", "", true},
	} {
		// Each bulk body is the original push, including its final CRLF.
		lines := strings.Split(payload, "\r\n")
		commands := append([]string{"APPLY $1", fmt.Sprintf("$%d", len(payload))}, lines...)
		replies := make([]string, len(commands))
		replies[len(replies)-1] = tc.reply
		uri, done := testwire.Script(t, commands, replies)
		args := []string{"--uri", uri, "--in", file}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := cli.Run(append(args, "APPLY $1"), strings.NewReader(""), &stdout, &stderr)
		testwire.Wait(t, done)
		if stdout.String() != tc.want || tc.want != "" && (code != 0 || stderr.Len() != 0) ||
			tc.want == "" && (code != 1 || !strings.Contains(stderr.String(), "APPLY: expected applied or skipped")) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestApplyCatalogReplyWire(t *testing.T) {
	const payload = ">3\r\n$8\r\nprogress\r\n$32\r\n" + testwire.Epoch + "\r\n:8\r\n"
	file := testwire.WriteMigrationFile(t, payload)
	position := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", "(18446744073709551615\r\n", "later", "#t\r\n")
	for _, tc := range []struct {
		statement, reply, want, failure string
	}{
		{"APPLY CATALOG $1", position, `{"epoch":"` + testwire.Epoch + `","revision":"18446744073709551615","later":true}`, ""},
		{"apply catalog$1", "_\r\n", "", "APPLY CATALOG: expected a map"},
		{"SHOW APPLIED CATALOG", "_\r\n", "null", ""},
		{"SHOW APPLIED CATALOG", position, `{"epoch":"` + testwire.Epoch + `","revision":"18446744073709551615","later":true}`, ""},
		{"SHOW APPLIED CATALOG", testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", "#t\r\n"), "", "invalid or missing revision"},
	} {
		commands := []string{tc.statement}
		args := []string{"--json"}
		if strings.HasPrefix(strings.ToUpper(tc.statement), "APPLY") {
			commands = append(commands, fmt.Sprintf("$%d", len(payload)))
			commands = append(commands, strings.Split(payload, "\r\n")...)
			args = append(args, "--in", file)
		}
		replies := make([]string, len(commands))
		replies[len(replies)-1] = tc.reply
		uri, done := testwire.Script(t, commands, replies)
		var out, failure bytes.Buffer
		code := cli.Run(append(args, "--uri", uri, tc.statement), strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		if tc.failure == "" && (code != 0 || out.String() != tc.want+"\n" || failure.Len() != 0) ||
			tc.failure != "" && (code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), tc.failure)) {
			t.Fatal(tc.statement, code, out.String(), failure.String())
		}
	}
}

func TestFrozenStatusWire(t *testing.T) {
	flags := []string{"enabled", "*0\r\n", "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n"}
	reason := "its slots' durable frontier stopped because storage failed"
	table := testwire.Map(append([]string{"name", testwire.Bulk("world"), "state", testwire.Bulk("frozen"), "reason", testwire.Bulk(reason)}, flags...)...)
	wire := testwire.Map("directory", testwire.Map(flags...), "tables", "*1\r\n"+table, "activation_pending", "#f\r\n")
	for _, json := range []bool{false, true} {
		uri, done := testwire.Script(t, []string{"SHOW STATUS"}, []string{wire})
		args := []string{"--uri", uri}
		want := "state = frozen\n    reason = " + reason
		if json {
			args = append(args, "--json")
			want = `"state":"frozen","reason":"` + reason + `"`
		}
		var stdout, stderr bytes.Buffer
		code := cli.Run(append(args, "SHOW STATUS"), strings.NewReader(""), &stdout, &stderr)
		testwire.Wait(t, done)
		if code != 0 || !strings.Contains(stdout.String(), want) || stderr.Len() != 0 {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestAppliedCatalogStatusWire(t *testing.T) {
	flags := testwire.Map("compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n", "enabled", "*0\r\n")
	status := func(position string) string {
		return testwire.Map("version", testwire.Bulk("2.0"), "uptime_ms", ":1\r\n", "read_only", "#f\r\n",
			"directory", flags, "tables", "*0\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n",
			"applied_catalog", position)
	}
	for _, position := range []string{"_\r\n", testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":8\r\n")} {
		uri, done := testwire.Script(t, []string{"SHOW STATUS"}, []string{status(position)})
		var out, failure bytes.Buffer
		code := cli.Run([]string{"--uri", uri, "--json", "SHOW STATUS"}, strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		want := `"applied_catalog":null`
		if position != "_\r\n" {
			want = `"applied_catalog":{"epoch":"` + testwire.Epoch + `","revision":8}`
		}
		if code != 0 || !strings.Contains(out.String(), want) || failure.Len() != 0 {
			t.Fatal(code, out.String(), failure.String())
		}
	}
	checkBadAdminReply(t, "SHOW STATUS", status(testwire.Map("epoch", testwire.Bulk("bad"), "revision", ":8\r\n")), "invalid or missing epoch")
}

func TestAggregateReplyExtensionWire(t *testing.T) {
	const statement = "AGGREGATE CHUNK 0 0 FROM world COUNT(*), MAX(n)"
	reply := testwire.Map("count(*)", ":1\r\n", "future", "#t\r\n", "max(n)", ":2\r\n")
	checkAdminReply(t, statement, reply, "count(*) = 1\nfuture = true\nmax(n) = 2", `{"count(*)":1,"future":true,"max(n)":2}`)
	checkBadAdminReply(t, statement, testwire.Map("count(*)", ":1\r\n", "future", "#t\r\n"), "missing result for max(n)")
	checkBadAdminReply(t, statement, testwire.Map("count(*)", ":1\r\n", "count(*)", ":1\r\n", "max(n)", ":2\r\n"), "duplicate or out-of-order result")
}

func TestWalArchiveTableStatsWire(t *testing.T) {
	stats := func(state, size string) string {
		return testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":89\r\n", "dims", ":3\r\n",
			"chunks", ":1\r\n", "present_blocks", ":4\r\n", "tombstones", ":0\r\n", "retained_deletion_floor", ":0\r\n",
			"loaded_chunks", ":1\r\n", "cache_bytes", ":40\r\n", "history_bytes", ":3\r\n", "open_transactions", ":1\r\n", "files", ":7\r\n",
			"disk_bytes", ":180\r\n", "image_bytes", ":50\r\n", "wal_bytes", ":40\r\n", "archive_bytes", ":30\r\n",
			"index_bytes", ":20\r\n", "slots", ":0\r\n", "watches", ":0\r\n", "feed_bytes", ":2\r\n",
			"wal_archive_bytes", size, "wal_archive_state", state)
	}
	const statement = "SHOW TABLE STATS world"
	checkAdminReply(t, statement, stats(testwire.Bulk("available"), "(18446744073709551615\r\n"),
		"wal_archive_bytes = 18446744073709551615\nwal_archive_state = available", `"wal_archive_bytes":"18446744073709551615","wal_archive_state":"available"`)
	checkAdminReply(t, statement, stats(testwire.Bulk("available"), ":0\r\n"),
		"wal_archive_bytes = 0\nwal_archive_state = available", `"wal_archive_bytes":0,"wal_archive_state":"available"`)
	for _, state := range []string{"disabled", "unavailable"} {
		checkAdminReply(t, statement, stats(testwire.Bulk(state), "_\r\n"),
			"wal_archive_bytes = NULL\nwal_archive_state = "+state, `"wal_archive_bytes":null,"wal_archive_state":"`+state+`"`)
	}
	checkBadAdminReply(t, statement, stats(testwire.Bulk("available"), "_\r\n"), "wal_archive_bytes does not match wal_archive_state")
	checkBadAdminReply(t, statement, stats(testwire.Bulk("unavailable"), ":0\r\n"), "wal_archive_bytes does not match wal_archive_state")
	checkBadAdminReply(t, statement, stats(testwire.Bulk("available"), ":-1\r\n"), "invalid or missing wal_archive_bytes")
	checkBadAdminReply(t, statement, stats("#t\r\n", ":0\r\n"), "invalid or missing wal_archive_state")
}

func TestSlotChannelsWire(t *testing.T) {
	const null = "_\r\n"
	audit := testwire.Bulk("_audit")
	orders := testwire.Bulk("world.orders")
	filters := func(channels string) string {
		return testwire.Map("area", null, "areas", null, "column_ids", null, "columns", null,
			"no_before", "#f\r\n", "chunks", "#f\r\n", "channels", channels)
	}
	show := func(channels string) string {
		partition := testwire.Map("partition", ":0\r\n", "acked", ":0\r\n", "attached", "#f\r\n", "peer", null, "last_ack_ms", null)
		return "*1\r\n" + testwire.Map("table", testwire.Bulk("world"), "name", testwire.Bulk("consumer"), "epoch", testwire.Bulk(testwire.Epoch),
			"acked", ":0\r\n", "revision", ":0\r\n", "lag_revisions", ":0\r\n", "retained_bytes", ":0\r\n",
			"attached", "#f\r\n", "peer", null, "last_ack_ms", null, "lost", "#f\r\n", "lost_reason", null,
			"filters", filters(channels), "owner", testwire.Bulk("admin"), "partitions", "*1\r\n"+partition)
	}
	const statement = "SHOW SLOTS ON world"
	const jsonChannels = `"channels":["_audit","world.orders"]`
	valid := "*2\r\n" + audit + orders
	checkAdminReply(t, statement, show(valid), "channels = [_audit, world.orders]", jsonChannels)
	checkAdminReply(t, statement, show(null), "channels = NULL", `"channels":null`)
	for _, bad := range []string{"*0\r\n", "*2\r\n" + orders + audit, "*2\r\n" + audit + audit,
		"*1\r\n" + testwire.Bulk("Invalid"), "*1\r\n" + null} {
		checkBadAdminReply(t, statement, show(bad), "channel")
	}

	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	event := func(revision, name, channels, user, whole string) string {
		change := testwire.Map("kind", testwire.Bulk("slot"), "action", testwire.Bulk("create"), "name", testwire.Bulk(name),
			"table", testwire.Bulk("world"), "data", testwire.Map("filters", filters(channels), "owner", testwire.Bulk("admin")))
		return ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) +
			":" + revision + "\r\n:123\r\n" + user + "*1\r\n" + change + null + whole
	}
	snapshot := event("1", "consumer", valid, null, "#t\r\n")
	malformed := event("2", "other", ":0\r\n", testwire.Bulk("admin"), "#f\r\n")
	uri, done := testwire.Script(t, []string{"WATCH CATALOG"}, []string{start + snapshot + malformed})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "watch", "--catalog", "--json"}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || strings.Count(out.String(), "\n") != 2 || !strings.Contains(out.String(), jsonChannels) ||
		!strings.Contains(failure.String(), "invalid channels") {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestShowSlotPartitionsWire(t *testing.T) {
	const null = "_\r\n"
	const statement = "SHOW SLOTS ON world"
	first := testwire.Map("partition", ":0\r\n", "acked", ":5\r\n", "attached", "#t\r\n",
		"peer", testwire.Bulk("127.0.0.1:1234"), "last_ack_ms", ":11\r\n")
	slot := func(secondID string) string {
		second := testwire.Map("partition", secondID, "acked", ":2\r\n", "attached", "#f\r\n", "peer", null, "last_ack_ms", null)
		filters := testwire.Map("area", null, "columns", null, "column_ids", null, "no_before", "#f\r\n", "chunks", "#f\r\n", "areas", null)
		return "*1\r\n" + testwire.Map("table", testwire.Bulk("world"), "name", testwire.Bulk("consumer"), "epoch", testwire.Bulk(testwire.Epoch),
			"acked", ":2\r\n", "revision", ":6\r\n", "lag_revisions", ":4\r\n", "retained_bytes", ":100\r\n",
			"attached", "#t\r\n", "peer", testwire.Bulk("127.0.0.1:1234"), "last_ack_ms", ":11\r\n", "lost", "#f\r\n",
			"lost_reason", null, "filters", filters, "owner", null, "partitions", "*2\r\n"+first+second)
	}
	checkAdminReply(t, statement, slot(":1\r\n"),
		"partition = 0, acked = 5, attached = true, peer = 127.0.0.1:1234, last_ack_ms = 11\n    2) partition = 1, acked = 2, attached = false, peer = NULL, last_ack_ms = NULL",
		`"partitions":[{"partition":0,"acked":5,"attached":true,"peer":"127.0.0.1:1234","last_ack_ms":11},{"partition":1,"acked":2,"attached":false,"peer":null,"last_ack_ms":null}]`)
	checkBadAdminReply(t, statement, slot(":0\r\n"), "invalid partition number")
}

func TestMultiAreaSlotWire(t *testing.T) {
	const null = "_\r\n"
	const first = "*4\r\n:-1\r\n:0\r\n:0\r\n:0\r\n"
	const second = "*4\r\n:3\r\n:3\r\n:3\r\n:3\r\n"
	for _, tc := range []struct {
		json  bool
		areas string
		want  string
		exit  int
	}{
		{false, first + second, "area = NULL\n    areas:\n      1) [-1, 0, 0, 0]\n      2) [3, 3, 3, 3]", 0},
		{true, first + second, `"area":null,"areas":[[-1,0,0,0],[3,3,3,3]]`, 0},
		{true, first + "*2\r\n:3\r\n:3\r\n", "invalid", 1},
		{false, second + first, "unordered area bounds", 1},
	} {
		filters := testwire.Map("area", null, "areas", "*2\r\n"+tc.areas, "column_ids", null, "columns", null,
			"no_before", "#f\r\n", "chunks", "#f\r\n")
		slot := testwire.Map("table", testwire.Bulk("world"), "name", testwire.Bulk("consumer"), "epoch", testwire.Bulk(testwire.Epoch),
			"acked", ":0\r\n", "retained_bytes", ":0\r\n", "lost", "#f\r\n", "filters", filters)
		uri, done := testwire.Script(t, []string{"SHOW SLOTS ON world"}, []string{"*1\r\n" + slot})
		args := []string{"--uri", uri}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := cli.Run(append(args, "SHOW SLOTS ON world"), strings.NewReader(""), &stdout, &stderr)
		testwire.Wait(t, done)
		if code != tc.exit || code == 0 && (!strings.Contains(stdout.String(), tc.want) || stderr.Len() != 0) ||
			code != 0 && (!strings.Contains(stderr.String(), tc.want) || stdout.Len() != 0) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}
