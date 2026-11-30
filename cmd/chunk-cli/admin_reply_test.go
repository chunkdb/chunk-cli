package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestArchiveStatusWire(t *testing.T) {
	flags := watchWireMap("enabled", "*0\r\n", "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
	status := func(mode, lastError, revision string, extra ...string) string {
		archive := watchWireMap("mode", watchWireBulk(mode), "last_seal_ms", ":123\r\n", "error", lastError,
			"staged_bytes", ":9007199254740992\r\n", "tables", "*1\r\n"+watchWireMap(append([]string{"name", watchWireBulk("world"), "revision", revision}, extra...)...))
		return watchWireMap("version", watchWireBulk("2.0"), "uptime_ms", ":456\r\n", "read_only", "#f\r\n",
			"directory", flags, "tables", "*0\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n", "archive", archive)
	}
	checkAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n"),
		"archive:\n  mode = dir\n  last_seal_ms = 123\n  error = NULL\n  staged_bytes = 9007199254740992\n  tables:\n    1) name = world, revision = 5",
		`"archive":{"mode":"dir","last_seal_ms":123,"error":null,"staged_bytes":"9007199254740992","tables":[{"name":"world","revision":5}]}`)
	checkAdminReply(t, "SHOW STATUS", status("command", watchWireBulk("shipping failed"), ":0\r\n"),
		"error = shipping failed", `"error":"shipping failed"`)
	checkBadAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":-1\r\n"), "invalid or missing revision")
	checkAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n", "time_bound_ms", ":124\r\n"),
		"revision = 5, time_bound_ms = 124", `"revision":5,"time_bound_ms":124`)
	checkBadAdminReply(t, "SHOW STATUS", status("dir", "_\r\n", ":5\r\n", "time_bound_ms", "_\r\n"), "invalid time_bound_ms")
}

func TestDamageReportWire(t *testing.T) {
	const coords = "*3\r\n:-1\r\n:0\r\n:3\r\n"
	damage := []string{"chunk", coords, "file", watchWireBulk("L_-1_0_0/C_-1_0_3.wal"), "code", watchWireBulk("wal_not_replayable"),
		"detail", watchWireBulk("invalid WAL header")}
	checked := watchWireMap("chunks", ":2\r\n", "damaged", "*1\r\n"+watchWireMap(damage...))
	checkAdminReply(t, "CHECK TABLE world AREA -1 0 3 TO 0 0 3", checked, "1)\n    chunk = [-1, 0, 3]\n    file = L_-1_0_0/C_-1_0_3.wal",
		`"damaged":[{"chunk":[-1,0,3],"file":"L_-1_0_0/C_-1_0_3.wal","code":"wal_not_replayable","detail":"invalid WAL header"}]`)
	checkAdminReply(t, "CHECK TABLE world", watchWireMap("chunks", ":0\r\n", "damaged", "*0\r\n"), "damaged = []", `"damaged":[]`)
	checkBadAdminReply(t, "CHECK TABLE world", watchWireMap("chunks", ":0\r\n", "damaged", "*1\r\n"+watchWireMap(damage...)),
		"more damaged chunks than checked chunks")
	badDamage := append([]string(nil), damage...)
	badDamage[1] = "*2\r\n:0\r\n" + watchWireBulk("0")
	checkBadAdminReply(t, "CHECK TABLE world", watchWireMap("chunks", ":2\r\n", "damaged", "*1\r\n"+watchWireMap(badDamage...)),
		"invalid chunk coordinate")
	cut := watchWireMap("table", watchWireBulk("world"), "epoch", watchWireBulk(watchEpoch), "revision", ":6\r\n")
	backup := []string{"tables", ":1\r\n", "files", ":8\r\n", "bytes", ":200\r\n", "cuts", "*1\r\n" + cut}
	skipped := watchWireMap(append([]string{"table", watchWireBulk("world")}, damage...)...)
	const statement = "BACKUP TO 'snapshot' SKIP DAMAGED"
	checkAdminReply(t, statement, watchWireMap(append(backup, "skipped", "*1\r\n"+skipped)...),
		"1)\n    table = world\n    chunk = [-1, 0, 3]", `"skipped":[{"table":"world","chunk":[-1,0,3],`)
	checkAdminReply(t, statement, watchWireMap(append(backup, "skipped", "*0\r\n")...), "skipped = []", `"skipped":[]`)
	checkBadAdminReply(t, statement, watchWireMap(backup...), "invalid or missing skipped")
	checkBadAdminReply(t, statement, watchWireMap(append(backup, "skipped", "*1\r\n"+watchWireMap(damage...))...), "invalid or missing table")
}

func TestRestoreMissingBackupWire(t *testing.T) {
	const statement = "RESTORE TABLE world FROM 'missing' AS restored"
	const wire = "-ERR INVALID_ARGUMENT reason=invalid_argument backup 'missing' does not exist under --backup-dir\r\n"
	checkBadAdminReply(t, statement, wire, `"code":"INVALID_ARGUMENT","class":"fatal","reason":"invalid_argument"`)
}

func TestTableStatsWire(t *testing.T) {
	stats := func(presentBlocks, cacheBytes string) string {
		return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", "_\r\n", "dims", ":2\r\n",
			"chunks", ":1\r\n", "present_blocks", presentBlocks, "tombstones", ":0\r\n", "retained_deletion_floor", ":0\r\n", "loaded_chunks", ":1\r\n",
			"cache_bytes", cacheBytes, "history_bytes", ":3\r\n", "open_transactions", ":1\r\n", "files", ":7\r\n",
			"disk_bytes", ":180\r\n", "image_bytes", ":50\r\n", "wal_bytes", ":40\r\n",
			"archive_bytes", ":30\r\n", "index_bytes", ":20\r\n", "slots", ":0\r\n", "watches", ":0\r\n", "feed_bytes", ":2\r\n")
	}
	const statement = "SHOW TABLE STATS world"
	checkAdminReply(t, statement, stats(":4\r\n", ":9007199254740992\r\n"), "cache_bytes = 9007199254740992",
		`"cache_bytes":"9007199254740992","history_bytes":3,"open_transactions":1,"files":7,"disk_bytes":180,"image_bytes":50,"wal_bytes":40,"archive_bytes":30,"index_bytes":20,"slots":0,"watches":0,"feed_bytes":2`)
	checkAdminReply(t, statement, stats(":4\r\n", ":12\r\n"), "present_blocks = 4", `"chunks":1,"present_blocks":4,"tombstones":0`)
	checkBadAdminReply(t, statement, stats(":4\r\n", watchWireBulk("12")), "invalid cache_bytes")
	for _, invalid := range []string{":-1\r\n", "_\r\n", watchWireBulk("4")} {
		checkBadAdminReply(t, statement, stats(invalid, ":12\r\n"), "invalid present_blocks")
	}
}

func TestMigrationUnitReplyWire(t *testing.T) {
	record := func(statement, outcome, steps string) string {
		return "*1\r\n" + watchWireMap("name", watchWireBulk("a"), "applied_ms", ":123\r\n", "user", watchWireBulk("admin"),
			"statement", watchWireBulk(statement), "outcome", watchWireBulk(outcome), "steps", steps)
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
		return watchWireMap("id", id, "name", watchWireBulk(name), "type", watchWireBulk(kind),
			"null", nullable, "required", "#f\r\n", "default", value)
	}
	const marker = "COMMIT_TIME"
	tableRecord := func(nullable string, includeRevision bool) string {
		columns := "*3\r\n" + column(":1\r\n", "updated", "u64", nullable, watchWireBulk(marker)) +
			column(":2\r\n", "expires", "u64", "#t\r\n", "_\r\n") +
			column(":3\r\n", "label", "text(16)", "#f\r\n", watchWireBulk(marker))
		fields := []string{"table", watchWireBulk("world"), "version", ":1\r\n", "columns", columns,
			"chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n",
			"options", describeOptionsWire(1048576, "expire_column", watchWireBulk("expires")),
			"epoch", watchWireBulk(watchEpoch)}
		if includeRevision {
			fields = append(fields, "revision", ":0\r\n")
		}
		return watchWireMap(append(fields, "dims", ":2\r\n", "chunk_columns", "*0\r\n")...)
	}
	const defaultJSON = `"name":"updated","type":"u64","null":false,"required":false,"default":"COMMIT_TIME"`
	describe := tableRecord("#f\r\n", true)
	checkAdminReply(t, "DESCRIBE world", describe,
		"updated u64 DEFAULT COMMIT_TIME\n  expires u64 NULL\n  label text(16) DEFAULT 'COMMIT_TIME'",
		defaultJSON)
	checkBadAdminReply(t, "DESCRIBE world", tableRecord("#t\r\n", true), "invalid default for column updated")

	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":0\r\n")
	schema := ">2\r\n" + watchWireBulk("schema") + watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":1\r\n",
		"schema_version", ":2\r\n", "dims", ":2\r\n",
		"columns", "*1\r\n"+column(":1\r\n", "updated", "u64", "#f\r\n", watchWireBulk(marker)), "chunk_columns", "*0\r\n")
	change := ">10\r\n" + watchWireBulk("change") + watchWireBulk(watchEpoch) +
		":2\r\n:123\r\n_\r\n:2\r\n*1\r\n*4\r\n:0\r\n:0\r\n_\r\n*1\r\n:123\r\n_\r\n_\r\n*0\r\n"
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", describe}},
		{{"WATCH world", start + schema + change}},
	})
	var out, failure bytes.Buffer
	code := run([]string{"--uri", uri, "watch", "world", "--json", "--no-reconnect"}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if code != 1 || !strings.Contains(out.String(), defaultJSON) || !strings.Contains(out.String(), `"after":{"updated":123}`) {
		t.Fatal(code, out.String(), failure.String())
	}

	entry := watchWireMap("kind", watchWireBulk("table"), "action", watchWireBulk("create"),
		"name", watchWireBulk("world"), "table", "_\r\n", "data", tableRecord("#f\r\n", false))
	catalog := ">8\r\n" + watchWireBulk("catalog") + watchWireBulk(watchEpoch) + ":0\r\n:123\r\n_\r\n*1\r\n" + entry + "_\r\n#t\r\n"
	uri, done = retryFixture(t, [][]retryExchange{{{"WATCH CATALOG", start + catalog}}})
	out.Reset()
	err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second},
		watchOptions{catalog: true, statement: "WATCH CATALOG", json: true, noReconnect: true}, console{}, &out)
	waitSlotServer(t, done)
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
		uri, done := fakeMigrationServer(t, []string{statement}, []string{wire})
		args := []string{"--uri", uri}
		if mode.json {
			args = append(args, "--json")
		}
		var out, failure bytes.Buffer
		code := run(append(args, statement), strings.NewReader(""), &out, &failure)
		waitSlotServer(t, done)
		if code != 0 || failure.Len() != 0 || !strings.Contains(out.String(), mode.want) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q, wanted %q", statement, code, out.String(), failure.String(), mode.want)
		}
	}
}

func checkBadAdminReply(t *testing.T, statement, wire, want string) {
	t.Helper()
	uri, done := fakeMigrationServer(t, []string{statement}, []string{wire})
	var out, failure bytes.Buffer
	code := run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), want) {
		t.Fatalf("%s: exit %d, stdout %q, stderr %q, wanted %q", statement, code, out.String(), failure.String(), want)
	}
}
