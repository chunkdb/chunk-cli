package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

const (
	successorEpoch         = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	firstWrite             = "SET BLOCK 0 0 IN world v = 7"
	nextWrite              = "SET BLOCK 0 1 IN world v = 8"
	statusPermissionDenied = "-ERR PERMISSION_DENIED reason=permission_denied right=MONITOR%20or%20ADMIN table=* MONITOR or ADMIN on *; ask an administrator to grant this right\r\n"
)

func primaryHello(role, readOnly string) retryExchange {
	hello := strings.Replace(admissionHello(), "%8\r\n", "%10\r\n", 1)
	hello += watchWireBulk("features") + "*1\r\n" + watchWireBulk("failover")
	hello += watchWireBulk("replication") + watchWireMap("role", watchWireBulk(role), "read_only", readOnly)
	return retryExchange{"HELLO 3", hello}
}

func TestHelloCommandWire(t *testing.T) {
	tag := migrationFile(t, "\x00A")
	reply := watchWireMap(
		"protocol", ":3\r\n", "server_version", watchWireBulk("2.0"), "max_line_bytes", ":65536\r\n",
		"max_parameters", ":65535\r\n", "max_area_chunks", ":4096\r\n", "max_response_bytes", ":67108864\r\n",
		"max_scan_limit", ":1024\r\n", "server_signature", "_\r\n", "connection_id", ":1\r\n",
		"features", "*3\r\n"+watchWireBulk("protocol_foundation")+watchWireBulk("write_tags")+watchWireBulk("future_feature"),
		"options", watchWireMap("statement_timeout_ms", ":0\r\n", "default_tag", watchWireBulk("\x00A")),
		"not_applied", "%0\r\n", "idle_timeout_ms", ":60000\r\n",
		"limits", watchWireMap("max_area_chunks", ":4096\r\n", "max_area_response_bytes", ":67108864\r\n",
			"txn_max_written_chunks", ":128\r\n", "txn_max_read_chunks", ":4096\r\n", "max_watches", ":16\r\n",
			"max_returning_rows", ":65536\r\n", "max_expression_nodes", ":256\r\n", "max_message_bytes", ":16384\r\n"),
		"replication", watchWireMap("role", watchWireBulk("primary"), "read_only", "#f\r\n"),
		"future_field", "#t\r\n")
	for _, json := range []bool{false, true} {
		uri, done := retryFixture(t, [][]retryExchange{{
			{"HELLO 3 WITH default_tag = $1", ""}, {"$2", ""}, {"\x00A", reply}, {},
		}})
		args := []string{"--uri", uri, "--default-tag-file", tag}
		want := []string{"default_tag = x'0041'", "future_feature", "future_field = true", "server_signature = NULL"}
		if json {
			args = append(args, "--json")
			want = []string{`"default_tag":"0041"`, `"future_feature"`, `"future_field":true`, `"server_signature":null`}
		}
		var out, failure bytes.Buffer
		code := run(append(args, "hello"), strings.NewReader(""), &out, &failure)
		waitSlotServer(t, done)
		if code != 0 || failure.Len() != 0 {
			t.Fatal(code, out.String(), failure.String())
		}
		for _, field := range want {
			if !strings.Contains(out.String(), field) {
				t.Errorf("missing %s in %q", field, out.String())
			}
		}
	}
}

func TestHelloShowsDeclinedBlockLookupOption(t *testing.T) {
	reply := strings.Replace(admissionHello(), "%8\r\n", "%10\r\n", 1) +
		watchWireBulk("options") + watchWireMap("statement_timeout_ms", ":0\r\n") +
		watchWireBulk("not_applied") + watchWireMap("block_value_lookup", watchWireMap("reason", watchWireBulk("unknown_option")))
	for _, command := range []string{"hello", "PING"} {
		t.Run(command, func(t *testing.T) {
			uri, done := retryFixture(t, [][]retryExchange{{
				{"HELLO 3 WITH block_value_lookup = true", reply}, {},
			}})
			var out, failure bytes.Buffer
			code := run([]string{"--uri", uri, "--json", "--hello-option", "block_value_lookup=true", command},
				strings.NewReader(""), &out, &failure)
			waitSlotServer(t, done)
			if command == "hello" {
				if code != 0 || !strings.Contains(out.String(), `"not_applied":{"block_value_lookup":{"reason":"unknown_option"}}`) || failure.Len() != 0 {
					t.Fatal(code, out.String(), failure.String())
				}
			} else if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "did not apply block_value_lookup=true") {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}

const statusFlags = "*0\r\n"

func statusTable(name, state, role, epoch string) string {
	return watchWireMap("name", watchWireBulk(name), "state", watchWireBulk(state), "reason", "_\r\n",
		"role", watchWireBulk(role), "epoch", watchWireBulk(epoch),
		"enabled", statusFlags, "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
}

func primaryStatus(tables string) retryExchange {
	flags := watchWireMap("enabled", statusFlags, "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
	return retryExchange{"SHOW STATUS", watchWireMap("directory", flags, "tables", tables,
		"read_only", "#f\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n")}
}

func worldStatus(state, role, epoch string) retryExchange {
	return primaryStatus("*1\r\n" + statusTable("world", state, role, epoch))
}

func endpointOf(uri string) string {
	return strings.TrimSuffix(strings.TrimPrefix(uri, "chunk://"), "/")
}

func multiURI(first, second string) string {
	return "chunk://" + endpointOf(first) + "," + endpointOf(second) + "/"
}

func TestMultiAddressSelectsTheTargetTable(t *testing.T) {
	readOnly, readDone := retryFixture(t, [][]retryExchange{{primaryHello("primary", "#t\r\n"), {}}})
	follower, followerDone := retryFixture(t, [][]retryExchange{{
		primaryHello("mixed", "#f\r\n"),
		primaryStatus("*2\r\n" + statusTable("world", "ok", "follower", watchEpoch) +
			statusTable("other", "ok", "primary", successorEpoch)), {},
	}})
	primary, primaryDone := retryFixture(t, [][]retryExchange{{
		primaryHello("unknown", "#f\r\n"),
		primaryStatus("*2\r\n" + statusTable("world", "ok", "primary", watchEpoch) +
			statusTable("other", "frozen", "primary", successorEpoch)),
		{firstWrite, ":9\r\n"},
	}})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", multiURI(readOnly, follower), "--endpoint", endpointOf(primary), firstWrite},
		strings.NewReader(""), &out, &failure)
	if exit != 0 || out.String() != "9\n" || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, readDone)
	waitSlotServer(t, followerDone)
	waitSlotServer(t, primaryDone)
}

func TestMultiAddressRetriesDiscovery(t *testing.T) {
	first, firstDone := retryFixture(t, [][]retryExchange{{{}}}) // HELLO without failover metadata.
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("unknown", "#f\r\n"), worldStatus("fenced", "primary", watchEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {firstWrite, ":9\r\n"}},
	})
	var out, failure bytes.Buffer
	if exit := run([]string{"--uri", multiURI(first, second), firstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressBoundsDiscovery(t *testing.T) {
	sessions := make([][]retryExchange, maxRetries+1)
	for i := range sessions {
		sessions[i] = []retryExchange{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}}
	}
	a, aDone := retryFixture(t, sessions)
	b, bDone := retryFixture(t, sessions)
	var failure bytes.Buffer
	if exit := run([]string{"--uri", multiURI(a, b), firstWrite}, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
		!strings.Contains(failure.String(), "no writable primary for table world") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	waitSlotServer(t, aDone)
	waitSlotServer(t, bDone)
}

func TestMultiAddressRejectsAmbiguity(t *testing.T) {
	earlier := make([][]retryExchange, maxRetries+1)
	later := make([][]retryExchange, maxRetries+1)
	for i := range earlier {
		earlier[i] = []retryExchange{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {}}
		later[i] = []retryExchange{primaryHello("mixed", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {}}
	}
	a, aDone := retryFixture(t, earlier)
	b, bDone := retryFixture(t, later)
	var failure bytes.Buffer
	if exit := run([]string{"--uri", multiURI(a, b), firstWrite}, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
		!strings.Contains(failure.String(), "multiple writable primaries for table world") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	waitSlotServer(t, aDone)
	waitSlotServer(t, bDone)
}

func TestMultiAddressRetriesOverlappingPrimaryObservations(t *testing.T) {
	a, aDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {}},
		{primaryHello("unknown", "#f\r\n"), worldStatus("fenced", "primary", watchEpoch), {}},
	})
	b, bDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {firstWrite, ":9\r\n"}},
	})
	var out, failure bytes.Buffer
	if exit := run([]string{"--uri", multiURI(a, b), firstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, aDone)
	waitSlotServer(t, bDone)
}

func TestMultiAddressSkipsPeerInRecovery(t *testing.T) {
	for _, first := range []bool{true, false} {
		fenced, fencedDone := retryFixture(t, [][]retryExchange{{
			primaryHello("unknown", "#f\r\n"),
			{"SHOW STATUS", "-ERR INTERNAL reason=internal migration outcome is unknown; restart the server before retrying the same named step\r\n"}, {},
		}})
		primary, primaryDone := retryFixture(t, [][]retryExchange{{
			primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {firstWrite, ":9\r\n"},
		}})
		uri := multiURI(primary, fenced)
		if first {
			uri = multiURI(fenced, primary)
		}
		var out, failure bytes.Buffer
		if exit := run([]string{"--uri", uri, firstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
			t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
		}
		waitSlotServer(t, fencedDone)
		waitSlotServer(t, primaryDone)
	}
}

func TestMultiAddressRetriesAdmissionRefusals(t *testing.T) {
	for _, limited := range []retryExchange{
		{"HELLO 3", "-ERR RATE_LIMITED reason=max_connections retry_after_ms=1 the user's connection limit is reached\r\n"},
		{"SHOW STATUS", "-ERR RATE_LIMITED reason=statements_per_sec retry_after_ms=1 the user's statement limit is reached\r\n"},
	} {
		t.Run(limited.command, func(t *testing.T) {
			first := []retryExchange{limited, {}}
			if limited.command == "SHOW STATUS" {
				first = append([]retryExchange{primaryHello("mixed", "#f\r\n")}, first...)
			}
			a, aDone := retryFixture(t, [][]retryExchange{first,
				{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
			})
			b, bDone := retryFixture(t, [][]retryExchange{
				{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {}},
				{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {firstWrite, ":9\r\n"}},
			})
			var out, failure bytes.Buffer
			if exit := run([]string{"--uri", multiURI(a, b), firstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, aDone)
			waitSlotServer(t, bDone)
		})
	}
}

func TestMultiAddressUsesDescribeWithTableRead(t *testing.T) {
	a, aDone := retryFixture(t, [][]retryExchange{{primaryHello("primary", "#t\r\n"), {}}})
	b, bDone := retryFixture(t, [][]retryExchange{{
		primaryHello("mixed", "#f\r\n"), {"SHOW STATUS", statusPermissionDenied},
		{"DESCRIBE world", admissionDescribe(watchEpoch, 1, slotWireColumn(), 1, 2)},
		{firstWrite, ":9\r\n"},
	}})
	var out, failure bytes.Buffer
	if exit := run([]string{"--uri", multiURI(a, b), firstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, aDone)
	waitSlotServer(t, bDone)
}

func TestMultiAddressReplicationWatchExplainsMissingDiscoveryGrant(t *testing.T) {
	a, aDone := retryFixture(t, [][]retryExchange{{primaryHello("primary", "#t\r\n"), {}}})
	b, bDone := retryFixture(t, [][]retryExchange{{
		primaryHello("mixed", "#f\r\n"),
		{"SHOW STATUS", statusPermissionDenied},
		{"DESCRIBE world", "-ERR PERMISSION_DENIED reason=permission_denied right=READ table=world READ on world; ask an administrator to grant this right\r\n"}, {},
	}})
	var failure bytes.Buffer
	exit := run([]string{"--uri", multiURI(a, b), "watch", "world", "--replication", "--json"}, strings.NewReader(""), io.Discard, &failure)
	if exit != 1 || !strings.Contains(failure.String(), `"code":"PERMISSION_DENIED"`) ||
		!strings.Contains(failure.String(), `"right":"READ"`) ||
		!strings.Contains(failure.String(), "grant MONITOR or ADMIN on * for SHOW STATUS, or READ on world for DESCRIBE") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	waitSlotServer(t, aDone)
	waitSlotServer(t, bDone)
}

func TestMultiAddressFailureKeepsTheWriteOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, reply, code, class, reason string
		exit                             int
	}{
		{"follower", "-ERR INVALID_ARGUMENT reason=follower write refused\r\n", "INVALID_ARGUMENT", "fatal", "follower", 1},
		{"connection_lost", "", "CLIENT_ERROR", "unknown_outcome", "", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, shell := range []bool{false, true} {
				first, firstDone := retryFixture(t, [][]retryExchange{
					{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {firstWrite, tc.reply}},
					{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
				})
				next := retryExchange{} // One-shot discovery sends no user statement.
				command, input, expectedExit := firstWrite, "", tc.exit
				if shell {
					next = retryExchange{nextWrite, ":9\r\n"}
					command, input, expectedExit = "shell", firstWrite+"\n"+nextWrite+"\nquit\n", 0
				}
				second, secondDone := retryFixture(t, [][]retryExchange{
					{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
					{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), next},
				})
				var out, failure bytes.Buffer
				exit := run([]string{"--uri", multiURI(first, second), "--table", "world", "--json", command},
					strings.NewReader(input), &out, &failure)
				var diagnostic struct {
					Error struct {
						Code, Class, Reason string
						Keys                map[string]string
					}
				}
				if err := json.Unmarshal(failure.Bytes(), &diagnostic); err != nil {
					t.Fatalf("shell=%t expected one JSON diagnostic, got %q: %v", shell, failure.String(), err)
				}
				if exit != expectedExit || diagnostic.Error.Code != tc.code || diagnostic.Error.Class != tc.class ||
					diagnostic.Error.Reason != tc.reason || diagnostic.Error.Keys["reason"] != tc.reason ||
					shell && !strings.Contains(out.String(), "chunk> 9\n") || !shell && out.Len() != 0 {
					t.Fatalf("shell=%t exit=%d stdout=%q stderr=%q", shell, exit, out.String(), failure.String())
				}
				waitSlotServer(t, firstDone)
				waitSlotServer(t, secondDone)
			}
		})
	}
}

func TestMultiAddressShellBlocksInterruptedTransaction(t *testing.T) {
	const afterRollback = "SET BLOCK 0 2 IN world v = 9"
	for _, tc := range []struct{ name, reply string }{
		{"connection lost", ""},
		{"follower refusal", "-ERR INVALID_ARGUMENT reason=follower write refused\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, firstDone := retryFixture(t, [][]retryExchange{
				{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
					{"BEGIN", "+OK\r\n"}, {firstWrite, tc.reply}},
				{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
			})
			second, secondDone := retryFixture(t, [][]retryExchange{
				{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
				{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {afterRollback, ":10\r\n"}, {}},
			})
			input := "BEGIN\n" + firstWrite + "\n" + nextWrite + "\nCOMMIT\nROLLBACK\n" + afterRollback + "\nquit\n"
			var out, failure bytes.Buffer
			exit := run([]string{"--uri", multiURI(first, second) + "world", "shell"}, strings.NewReader(input), &out, &failure)
			if exit != 0 || strings.Count(failure.String(), "transaction interrupted by failover; run ROLLBACK before continuing") != 2 ||
				!strings.Contains(out.String(), "chunk!> chunk!> chunk!> OK\nchunk> 10\n") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, firstDone)
			waitSlotServer(t, secondDone)
		})
	}
}

func TestMultiAddressTransactionDoesNotReplayLostCommit(t *testing.T) {
	first, firstDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
			{"BEGIN", "+OK\r\n"}, {firstWrite, "_\r\n"}, {"COMMIT", ""}},
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
	})
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch), {}},
	})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", multiURI(first, second), "transaction", transactionFile(t, firstWrite+"\n")},
		strings.NewReader(""), &out, &failure)
	if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), "the outcome is unknown") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressWatchReconnectsFromLastProcessedPosition(t *testing.T) {
	describe := admissionDescribe(watchEpoch, 1, slotWireColumn(), 1, 2)
	first, firstDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
			{"DESCRIBE world", describe}, {"WATCH world", "+OK " + watchEpoch + " 0\r\n" +
				fixtureProgressWire(3) + "-ERR INTERNAL reason=watch_feed_failed table left service\r\n"}},
		{primaryHello("unknown", "#f\r\n"), worldStatus("frozen", "primary", watchEpoch), {}},
	})
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch),
			{"WATCH world AFTER " + watchEpoch + " 3", "+OK " + successorEpoch + " 3\r\n" +
				strings.Replace(fixtureProgressWire(4), watchEpoch, successorEpoch, 1)}, {"UNWATCH", "+OK\r\n"}},
	})
	watch, err := parseWatchArgs([]string{"world"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 4}
	if err := runWatch(ctx, globalOptions{URI: multiURI(first, second), Timeout: time.Second}, watch, console{}, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "progress "+successorEpoch+":4\n") {
		t.Fatal(out.String())
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressReplicationWatchReportsGap(t *testing.T) {
	start := "+OK " + watchEpoch + " 9\r\n"
	resync := ">5\r\n" + watchWireBulk("resync") + watchWireBulk(successorEpoch) + ":4\r\n" +
		watchWireBulk(watchEpoch) + ":3\r\n"
	// The first server drops the watch after its start reply and before any
	// event. The caller's AFTER is still the last processed position.
	first, firstDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
			{"WATCH world REPLICATION AFTER " + watchEpoch + " 7", start}},
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
	})
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch),
			{"WATCH world REPLICATION AFTER " + watchEpoch + " 7", "+OK " + successorEpoch + " 4\r\n" + resync}},
	})
	watch, err := parseWatchArgs([]string{"world", "--replication", "--after", watchEpoch + ":7"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var out bytes.Buffer
	err = runWatch(ctx, globalOptions{URI: multiURI(first, second), Timeout: time.Second}, watch, console{}, &out)
	if err == nil || !strings.Contains(err.Error(), "retained history is unavailable") ||
		!strings.Contains(out.String(), `"type":"resync"`) || !strings.Contains(out.String(), `"fork_revision":3`) {
		t.Fatalf("output=%q error=%v", out.String(), err)
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressWatchReportsMissingSlot(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	first, firstDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
			{"DESCRIBE world", admissionDescribe(watchEpoch, 1, slotWireColumn(), 1, 2)},
			{statement + " TAKEOVER", "+OK " + watchEpoch + " 1\r\n" + fixtureProgressWire(3) +
				"-ERR INTERNAL reason=slot_watch_failed table left service\r\n"}},
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
	})
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch),
			{statement + " AFTER " + watchEpoch + " 3", "-ERR INVALID_ARGUMENT reason=invalid_argument unknown feed slot: consumer\r\n"}, {}},
	})
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--takeover", "--ack-every", "2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = runWatch(ctx, globalOptions{URI: multiURI(first, second), Timeout: time.Second}, watch, console{}, io.Discard)
	if err == nil || err.Error() != "INVALID_ARGUMENT reason=invalid_argument unknown feed slot: consumer" {
		t.Fatal(err)
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressSlotFailureRequiresChangedPrimary(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	const slotFailure = "-ERR INTERNAL reason=slot_watch_failed slot I/O failed\r\n"
	first, firstDone := retryFixture(t, [][]retryExchange{
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch),
			{"DESCRIBE world", admissionDescribe(watchEpoch, 1, slotWireColumn(), 1, 2)},
			{statement, "+OK " + watchEpoch + " 3\r\n" + slotFailure}},
		{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {}},
	})
	second, secondDone := retryFixture(t, [][]retryExchange{
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
		{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
	})
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = runWatch(ctx, globalOptions{URI: multiURI(first, second), Timeout: time.Second}, watch, console{}, io.Discard)
	if err == nil || err.Error() != "INTERNAL reason=slot_watch_failed slot I/O failed" {
		t.Fatal(err)
	}
	waitSlotServer(t, firstDone)
	waitSlotServer(t, secondDone)
}

func TestMultiAddressPreservesTakeoverThroughDiscovery(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer' TAKEOVER"
	for _, tc := range []struct {
		name    string
		initial []retryExchange
	}{
		{"no primary", []retryExchange{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}}},
		{"schema connection lost", []retryExchange{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {"DESCRIBE world", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, firstDone := retryFixture(t, [][]retryExchange{
				tc.initial,
				{primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", successorEpoch),
					{"DESCRIBE world", admissionDescribe(successorEpoch, 1, slotWireColumn(), 1, 2)},
					{statement, "-ERR SLOT_BUSY reason=takeover_pending a takeover is pending\r\n"}, {}},
			})
			second, secondDone := retryFixture(t, [][]retryExchange{
				{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
				{primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {}},
			})
			watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--takeover"}, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err = runWatch(ctx, globalOptions{URI: multiURI(first, second), Timeout: time.Second}, watch, console{}, io.Discard)
			if !hasServerReason(err, "SLOT_BUSY", "takeover_pending") {
				t.Fatal(err)
			}
			waitSlotServer(t, firstDone)
			waitSlotServer(t, secondDone)
		})
	}
}

func TestMultiAddressRequiresOneRoutingTable(t *testing.T) {
	for _, args := range [][]string{
		{"--uri", "chunk://a,b/", "shell"},
		{"--uri", "chunk://a,b/other", firstWrite},
		{"--uri", "chunk://a,a:4242/world", firstWrite},
		{"--uri", "chunk://a,b/", "watch", "--catalog"},
	} {
		var failure bytes.Buffer
		if exit := run(args, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
			strings.Contains(failure.String(), "no writable primary") {
			t.Fatalf("%v: exit=%d stderr=%q", args, exit, failure.String())
		}
	}
}
