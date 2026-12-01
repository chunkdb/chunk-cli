package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestReplicationWatchWire(t *testing.T) {
	const null = "_\r\n"
	const revision = "9007199254740992"
	formBytes := outputModelForm(t)
	binary.LittleEndian.PutUint64(formBytes[8:], 9007199254740993)
	binary.LittleEndian.PutUint64(formBytes[24:], 124)
	formHex := hex.EncodeToString(formBytes)
	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":1\r\n")
	identity := watchWireBulk(watchEpoch)
	check := watchWireMap("name", watchWireBulk("live"), "expression", watchWireBulk("n = 1"))
	columnStep := watchWireMap("kind", watchWireBulk("retype"), "column_id", ":1\r\n",
		"default", watchWireBulk("a\x00\x00\x00\x00\x00\x00\x00"), "conversion", watchWireBulk("exact"))
	checkStep := watchWireMap("kind", watchWireBulk("add_check"), "check", check)
	bytesColumn := watchWireMap("id", ":2\r\n", "name", watchWireBulk("text"), "type", watchWireBulk("bytes(8)"),
		"null", "#t\r\n", "required", "#f\r\n", "default", watchWireBulk("AB"))
	schema := ">2\r\n" + watchWireBulk("schema") + watchWireMap(
		"epoch", identity, "revision", ":2\r\n", "schema_version", ":7\r\n", "dims", ":3\r\n",
		"columns", "*2\r\n"+admissionColumn("n", "u8", 1)+bytesColumn,
		"chunk_columns", "*2\r\n"+admissionColumn("flag", "bool", 1)+strings.Replace(admissionColumn("label", "text(8)", 2), watchWireBulk("null")+"#f\r\n", watchWireBulk("null")+"#t\r\n", 1),
		"checks", "*1\r\n"+check, "step", "*2\r\n"+columnStep+checkStep)
	// feed_protocol.cpp emits parameter-encoded rows and opaque forms.
	rows := "*6\r\n:-1\r\n:0\r\n:3\r\n:" + revision + "\r\n" + watchWireBulk("rows") +
		"*2\r\n*1\r\n*4\r\n:-2\r\n:0\r\n:3\r\n*2\r\n" + watchWireBulk("A\x00\x00\x00\x00\x00\x00\x00") + null +
		"*2\r\n" + watchWireBulk("\x01") + watchWireBulk("z")
	form := "*6\r\n:0\r\n:0\r\n:3\r\n:9007199254740993\r\n" + watchWireBulk("form") + watchWireBulk(string(formBytes))
	empty := "*6\r\n:1\r\n:0\r\n:3\r\n:9007199254740993\r\n" + watchWireBulk("form") + null
	header := ">10\r\n" + watchWireBulk("replication") + identity
	commit := header + ":" + revision + "\r\n:123\r\n" + watchWireBulk("replicator") + ":7\r\n*1\r\n" + rows + null + null + null
	transaction := header + ":9007199254740993\r\n:124\r\n" + null + ":7\r\n*2\r\n" + form + empty + null + null + null
	collect := ">4\r\n" + watchWireBulk("collect") + identity + ":9007199254740994\r\n*1\r\n*5\r\n:1\r\n:0\r\n:3\r\n:9007199254740993\r\n:124\r\n"
	compact := ">5\r\n" + watchWireBulk("compact") + identity + ":9007199254740995\r\n:" + revision + "\r\n" + null
	progress := ">3\r\n" + watchWireBulk("progress") + identity + ":9007199254740996\r\n"
	resync := ">5\r\n" + watchWireBulk("resync") + identity + ":9007199254740997\r\n" + null + null
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			uri, done := fakeMigrationServer(t, []string{"WATCH world REPLICATION AFTER " + watchEpoch + " 1"},
				[]string{start + schema + commit + transaction + collect + compact + progress + resync})
			args := []string{"--uri", uri, "watch", "world", "--replication", "--after", watchEpoch + ":1"}
			if mode == "json" {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			code := run(args, strings.NewReader(""), &out, &failure)
			waitSlotServer(t, done)
			if code != 1 || !strings.Contains(failure.String(), "rebuild the mirror from a new copy") {
				t.Fatal(code, failure.String(), out.String())
			}
			var expected []string
			if mode == "json" {
				expected = []string{
					`"type":"start"`, `"type":"schema"`, `"checks":[{"name":"live","expression":"n = 1"}]`,
					`"default":"6100000000000000","conversion":"exact"`, `"kind":"add_check"`, `"default":"4142"`,
					`"type":"replication"`, `"revision":"` + revision + `"`,
					`[-1,0,3,"` + revision + `","rows",[[[-2,0,3,["4100000000000000",null]]],["01","7a"]]]`,
					`[0,0,3,"9007199254740993","form","` + formHex + `"],[1,0,3,"9007199254740993","form",null]`,
					`"tag":null,"txn":null,"txn_tables":null`, `"type":"collect"`, `[1,0,3,"9007199254740993",124]`,
					`"type":"compact"`, `"before":"` + revision + `"`, `"type":"progress"`,
					`"type":"resync"`, `"parent_epoch":null,"fork_revision":null`,
				}
			} else {
				expected = []string{"start " + watchEpoch + ":1", "schema " + watchEpoch + ":2", "replication " + watchEpoch + ":" + revision,
					"default = x'4142'", "x'4100000000000000'", "x'7a'", "x'" + formHex + "'", "collect " + watchEpoch + ":9007199254740994", "before = " + revision,
					"progress " + watchEpoch + ":9007199254740996", "resync " + watchEpoch + ":9007199254740997"}
			}
			for _, want := range expected {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %q", want, out.String())
				}
			}
		})
	}
}

func TestReplicationWatchReconnectsAfterPrintedEvent(t *testing.T) {
	position := func(revision string) string {
		return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":"+revision+"\r\n")
	}
	compact := ">4\r\n" + watchWireBulk("compact") + watchWireBulk(watchEpoch) + ":2\r\n:1\r\n"
	uri, done := retryFixture(t, [][]retryExchange{
		{{"WATCH world REPLICATION", position("1") + compact}},
		{{"WATCH world REPLICATION AFTER " + watchEpoch + " 2", position("2") + fixtureProgressWire(3)}, {"UNWATCH", "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--replication"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 3}
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
}

func TestMalformedReplicationWatchWire(t *testing.T) {
	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":1\r\n")
	prefix := ">10\r\n" + watchWireBulk("replication") + watchWireBulk(watchEpoch) + ":2\r\n:123\r\n_\r\n:1\r\n"
	for _, tc := range []struct {
		name, push, want string
	}{
		{"reserved", prefix + "*0\r\n_\r\n_\r\n*0\r\n", "invalid replication txn_tables"},
		{"version", prefix + "*1\r\n*5\r\n:0\r\n:0\r\n:1\r\n" + watchWireBulk("form") + "_\r\n_\r\n_\r\n_\r\n", "invalid chunk version"},
		{"parameter", prefix + "*1\r\n*5\r\n:0\r\n:0\r\n:2\r\n" + watchWireBulk("rows") + "*2\r\n*1\r\n*3\r\n:0\r\n:0\r\n*1\r\n:7\r\n_\r\n_\r\n_\r\n_\r\n", "expected parameter bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := fakeMigrationServer(t, []string{"WATCH world REPLICATION"}, []string{start + tc.push})
			var out, failure bytes.Buffer
			code := run([]string{"--uri", uri, "watch", "world", "--replication", "--json"}, strings.NewReader(""), &out, &failure)
			waitSlotServer(t, done)
			if code != 1 || strings.Count(out.String(), "\n") != 1 || !strings.Contains(failure.String(), tc.want) ||
				!strings.Contains(failure.String(), `"code":"CLIENT_ERROR","class":"fatal"`) {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}

func TestReplicationWatchRejectsOrdinaryWatchOptions(t *testing.T) {
	for _, other := range [][]string{
		{"--slot", "consumer"}, {"--partition", "0"}, {"--columns", "v"}, {"--area", "0,0,1,1"},
		{"--area-input"}, {"--chunks"}, {"--no-before"}, {"--takeover"}, {"--ack-every", "1"},
		{"--ack-timeout-ms", "1"}, {"--catalog"},
	} {
		if _, err := parseWatchArgs(append([]string{"world", "--replication"}, other...), false); err == nil {
			t.Errorf("accepted %v", other)
		}
	}
}
