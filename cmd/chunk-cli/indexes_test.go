package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestSecondaryIndexMetadataWire(t *testing.T) {
	index := func(prefix string) string {
		return "*1\r\n" + watchWireMap("name", watchWireBulk("by_value"), "column", watchWireBulk("v"),
			"prefix", prefix, "state", watchWireBulk("ready"))
	}
	describe := func(indexes string, catalog bool) string {
		pairs := []string{"table", watchWireBulk("world"), "version", ":1\r\n",
			"chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n",
			"columns", "*1\r\n" + slotWireColumn(), "epoch", watchWireBulk(watchEpoch)}
		if !catalog {
			pairs = append(pairs, "revision", ":1\r\n")
		}
		pairs = append(pairs, "dims", ":2\r\n", "chunk_columns", "*0\r\n")
		if indexes != "" {
			pairs = append(pairs, "indexes", indexes)
		}
		return watchWireMap(pairs...)
	}
	const indexText = "indexes:\n  by_value (v) ready"
	const indexJSON = `"indexes":[{"name":"by_value","column":"v","prefix":null,"state":"ready"}]`
	checkAdminReply(t, "CREATE INDEX IF NOT EXISTS by_value ON world (v)", "+OK\r\n", "OK", `"OK"`)
	checkAdminReply(t, "DROP INDEX IF EXISTS by_value ON world", "+OK\r\n", "OK", `"OK"`)
	checkAdminReply(t, "DESCRIBE world", describe(index("_\r\n"), false), indexText, indexJSON)
	checkBadAdminReply(t, "DESCRIBE world", describe(index(watchWireBulk("bad")), false), "invalid or missing prefix")
	checkAdminReply(t, "DESCRIBE world", describe(index(":32\r\n"), false),
		"by_value (v PREFIX 32) ready", `"prefix":32`)
	extended := strings.Replace(index("_\r\n"), "%4\r\n", "%5\r\n", 1) + watchWireBulk("future") + "#t\r\n"
	checkAdminReply(t, "DESCRIBE world", describe(extended, false), indexText, `"prefix":null,"state":"ready","future":true`)
	building := func(total string) string {
		return "*1\r\n" + watchWireMap("name", watchWireBulk("by_value"), "column", watchWireBulk("v"),
			"prefix", "_\r\n", "state", watchWireBulk("building"), "chunks_done", ":14\r\n", "chunks_total", total)
	}
	checkAdminReply(t, "DESCRIBE world", describe(building(":20\r\n"), false),
		"by_value (v) building (14/20 chunks)", `"state":"building","chunks_done":14,"chunks_total":20`)
	checkBadAdminReply(t, "DESCRIBE world", describe(building(":13\r\n"), false), "chunks_done exceeds chunks_total")
	checkBadAdminReply(t, "DESCRIBE world", describe(building("_\r\n"), false), "invalid or missing chunks_total")
	catalog := func(revision, indexes string) string {
		entry := watchWireMap("kind", watchWireBulk("table"), "action", watchWireBulk("alter"), "name", watchWireBulk("world"),
			"table", "_\r\n", "data", describe(indexes, true))
		return ">8\r\n" + watchWireBulk("catalog") + watchWireBulk(watchEpoch) + revision + ":123\r\n_\r\n*1\r\n" + entry + "_\r\n#f\r\n"
	}
	for _, json := range []bool{false, true} {
		start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":0\r\n")
		uri, done := retryFixture(t, [][]retryExchange{{{"WATCH CATALOG", start + catalog(":1\r\n", index("_\r\n")) + catalog(":2\r\n", "")}}})
		watch, err := parseWatchArgs([]string{"--catalog", "--no-reconnect"}, json)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, &out)
		waitSlotServer(t, done)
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
		progress := watchWireMap("files_done", ":0\r\n", "files_total", ":0\r\n", "bytes_done", ":0\r\n", "bytes_total", ":0\r\n",
			"chunks_done", ":14\r\n", "chunks_total", total)
		return "*1\r\n" + watchWireMap("id", ":10\r\n", "user", "_\r\n", "peer", watchWireBulk("127.0.0.1"),
			"state", watchWireBulk("running"), "statement", watchWireBulk("CREATE INDEX by_value ON world (v)"), "progress", progress)
	}
	checkAdminReply(t, "SHOW CONNECTIONS", reply(":20\r\n"), "chunks_done = 14\n    chunks_total = 20", `"chunks_done":14,"chunks_total":20`)
	checkBadAdminReply(t, "SHOW CONNECTIONS", reply("_\r\n"), "invalid or missing chunks_total")
}

func TestIndexStatementRouting(t *testing.T) {
	for _, statement := range []string{
		"CREATE INDEX by_value ON world (v)",
		"CREATE INDEX if ON world (v)",
		"CREATE INDEX IF NOT EXISTS on ON world (v)",
		"DROP INDEX if ON world",
		"DROP INDEX IF EXISTS by_value ON world",
	} {
		target, err := newConnectionTarget(globalOptions{URI: "chunk://a,b/"}, nil, statement)
		if err != nil || target.table != "world" {
			t.Fatal(statement, target.table, err)
		}
		if err := target.checkStatement(strings.Replace(statement, "ON world", "ON other", 1)); err == nil ||
			!strings.Contains(err.Error(), "statement names table other") {
			t.Fatal(statement, err)
		}
	}
}
