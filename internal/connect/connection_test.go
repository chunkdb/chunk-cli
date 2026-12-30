package connect_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestHelloCommandWire(t *testing.T) {
	tag := testwire.WriteMigrationFile(t, "\x00A")
	reply := testwire.Map(
		"protocol", ":3\r\n", "server_version", testwire.Bulk("2.0"), "max_line_bytes", ":65536\r\n",
		"max_parameters", ":65535\r\n", "max_area_chunks", ":4096\r\n", "max_response_bytes", ":67108864\r\n",
		"max_scan_limit", ":1024\r\n", "server_signature", "_\r\n", "connection_id", ":1\r\n",
		"features", "*3\r\n"+testwire.Bulk("protocol_foundation")+testwire.Bulk("write_tags")+testwire.Bulk("future_feature"),
		"options", testwire.Map("statement_timeout_ms", ":0\r\n", "default_tag", testwire.Bulk("\x00A")),
		"not_applied", "%0\r\n", "idle_timeout_ms", ":60000\r\n",
		"limits", testwire.Map("max_area_chunks", ":4096\r\n", "max_area_response_bytes", ":67108864\r\n",
			"txn_max_written_chunks", ":128\r\n", "txn_max_read_chunks", ":4096\r\n", "max_watches", ":16\r\n",
			"max_returning_rows", ":65536\r\n", "max_expression_nodes", ":256\r\n", "max_message_bytes", ":16384\r\n"),
		"replication", testwire.Map("role", testwire.Bulk("primary"), "read_only", "#f\r\n"),
		"future_field", "#t\r\n")
	for _, json := range []bool{false, true} {
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{
			{Command: "HELLO 3 WITH default_tag = $1", Reply: ""}, {Command: "$2", Reply: ""}, {Command: "\x00A", Reply: reply}, {},
		}})
		args := []string{"--uri", uri, "--default-tag-file", tag}
		want := []string{"default_tag = x'0041'", "future_feature", "future_field = true", "server_signature = NULL"}
		if json {
			args = append(args, "--json")
			want = []string{`"default_tag":"0041"`, `"future_feature"`, `"future_field":true`, `"server_signature":null`}
		}
		var out, failure bytes.Buffer
		code := cli.Run(append(args, "hello"), strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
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
	reply := strings.Replace(testwire.Hello(), "%8\r\n", "%10\r\n", 1) +
		testwire.Bulk("options") + testwire.Map("statement_timeout_ms", ":0\r\n") +
		testwire.Bulk("not_applied") + testwire.Map("block_value_lookup", testwire.Map("reason", testwire.Bulk("unknown_option")))
	for _, command := range []string{"hello", "PING"} {
		t.Run(command, func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{
				{Command: "HELLO 3 WITH block_value_lookup = true", Reply: reply}, {},
			}})
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, "--json", "--hello-option", "block_value_lookup=true", command},
				strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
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

func TestMultiAddressSelectsTheTargetTable(t *testing.T) {
	readOnly, readDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{testwire.PrimaryHello("primary", "#t\r\n"), {}}})
	follower, followerDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("mixed", "#f\r\n"),
		testwire.PrimaryStatus("*2\r\n" + testwire.StatusTable("world", "ok", "follower", testwire.Epoch) +
			testwire.StatusTable("other", "ok", "primary", testwire.SuccessorEpoch)), {},
	}})
	primary, primaryDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("unknown", "#f\r\n"),
		testwire.PrimaryStatus("*2\r\n" + testwire.StatusTable("world", "ok", "primary", testwire.Epoch) +
			testwire.StatusTable("other", "frozen", "primary", testwire.SuccessorEpoch)),
		{Command: testwire.FirstWrite, Reply: ":9\r\n"},
	}})
	var out, failure bytes.Buffer
	exit := cli.Run([]string{"--uri", testwire.MultiURI(readOnly, follower), "--endpoint", testwire.Endpoint(primary), testwire.FirstWrite},
		strings.NewReader(""), &out, &failure)
	if exit != 0 || out.String() != "9\n" || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, readDone)
	testwire.Wait(t, followerDone)
	testwire.Wait(t, primaryDone)
}

func TestMultiAddressRetriesDiscovery(t *testing.T) {
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{{}}}) // HELLO without failover metadata.
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("unknown", "#f\r\n"), testwire.WorldStatus("fenced", "primary", testwire.Epoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {Command: testwire.FirstWrite, Reply: ":9\r\n"}},
	})
	var out, failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", testwire.MultiURI(first, second), testwire.FirstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestMultiAddressBoundsDiscovery(t *testing.T) {
	sessions := make([][]testwire.Exchange, connect.MaxRetries+1)
	for i := range sessions {
		sessions[i] = []testwire.Exchange{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}}
	}
	a, aDone := testwire.ServeExchanges(t, sessions)
	b, bDone := testwire.ServeExchanges(t, sessions)
	var failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), testwire.FirstWrite}, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
		!strings.Contains(failure.String(), "no writable primary for table world") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	testwire.Wait(t, aDone)
	testwire.Wait(t, bDone)
}

func TestMultiAddressRejectsAmbiguity(t *testing.T) {
	earlier := make([][]testwire.Exchange, connect.MaxRetries+1)
	later := make([][]testwire.Exchange, connect.MaxRetries+1)
	for i := range earlier {
		earlier[i] = []testwire.Exchange{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {}}
		later[i] = []testwire.Exchange{testwire.PrimaryHello("mixed", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {}}
	}
	a, aDone := testwire.ServeExchanges(t, earlier)
	b, bDone := testwire.ServeExchanges(t, later)
	var failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), testwire.FirstWrite}, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
		!strings.Contains(failure.String(), "multiple writable primaries for table world") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	testwire.Wait(t, aDone)
	testwire.Wait(t, bDone)
}

func TestMultiAddressRetriesOverlappingPrimaryObservations(t *testing.T) {
	a, aDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {}},
		{testwire.PrimaryHello("unknown", "#f\r\n"), testwire.WorldStatus("fenced", "primary", testwire.Epoch), {}},
	})
	b, bDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {Command: testwire.FirstWrite, Reply: ":9\r\n"}},
	})
	var out, failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), testwire.FirstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, aDone)
	testwire.Wait(t, bDone)
}

func TestMultiAddressSkipsPeerInRecovery(t *testing.T) {
	for _, first := range []bool{true, false} {
		fenced, fencedDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
			testwire.PrimaryHello("unknown", "#f\r\n"),
			{Command: "SHOW STATUS", Reply: "-ERR INTERNAL reason=internal migration outcome is unknown; restart the server before retrying the same named step\r\n"}, {},
		}})
		primary, primaryDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
			testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {Command: testwire.FirstWrite, Reply: ":9\r\n"},
		}})
		uri := testwire.MultiURI(primary, fenced)
		if first {
			uri = testwire.MultiURI(fenced, primary)
		}
		var out, failure bytes.Buffer
		if exit := cli.Run([]string{"--uri", uri, testwire.FirstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
			t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
		}
		testwire.Wait(t, fencedDone)
		testwire.Wait(t, primaryDone)
	}
}

func TestMultiAddressRetriesAdmissionRefusals(t *testing.T) {
	for _, limited := range []testwire.Exchange{
		{Command: "HELLO 3", Reply: "-ERR RATE_LIMITED reason=max_connections retry_after_ms=1 the user's connection limit is reached\r\n"},
		{Command: "SHOW STATUS", Reply: "-ERR RATE_LIMITED reason=statements_per_sec retry_after_ms=1 the user's statement limit is reached\r\n"},
	} {
		t.Run(limited.Command, func(t *testing.T) {
			first := []testwire.Exchange{limited, {}}
			if limited.Command == "SHOW STATUS" {
				first = append([]testwire.Exchange{testwire.PrimaryHello("mixed", "#f\r\n")}, first...)
			}
			a, aDone := testwire.ServeExchanges(t, [][]testwire.Exchange{first,
				{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
			})
			b, bDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {}},
				{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {Command: testwire.FirstWrite, Reply: ":9\r\n"}},
			})
			var out, failure bytes.Buffer
			if exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), testwire.FirstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, aDone)
			testwire.Wait(t, bDone)
		})
	}
}

func TestMultiAddressUsesDescribeWithTableRead(t *testing.T) {
	a, aDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{testwire.PrimaryHello("primary", "#t\r\n"), {}}})
	b, bDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("mixed", "#f\r\n"), {Command: "SHOW STATUS", Reply: testwire.StatusPermissionDenied},
		{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2)},
		{Command: testwire.FirstWrite, Reply: ":9\r\n"},
	}})
	var out, failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), testwire.FirstWrite}, strings.NewReader(""), &out, &failure); exit != 0 || out.String() != "9\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, aDone)
	testwire.Wait(t, bDone)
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
				first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
					{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {Command: testwire.FirstWrite, Reply: tc.reply}},
					{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
				})
				next := testwire.Exchange{} // One-shot discovery sends no user statement.
				command, input, expectedExit := testwire.FirstWrite, "", tc.exit
				if shell {
					next = testwire.Exchange{Command: testwire.NextWrite, Reply: ":9\r\n"}
					command, input, expectedExit = "shell", testwire.FirstWrite+"\n"+testwire.NextWrite+"\nquit\n", 0
				}
				second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
					{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
					{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), next},
				})
				var out, failure bytes.Buffer
				exit := cli.Run([]string{"--uri", testwire.MultiURI(first, second), "--table", "world", "--json", command},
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
				testwire.Wait(t, firstDone)
				testwire.Wait(t, secondDone)
			}
		})
	}
}

func TestMultiAddressRequiresOneRoutingTable(t *testing.T) {
	for _, args := range [][]string{
		{"--uri", "chunk://a,b/", "shell"},
		{"--uri", "chunk://a,b/other", testwire.FirstWrite},
		{"--uri", "chunk://a,a:4242/world", testwire.FirstWrite},
		{"--uri", "chunk://a,b/", "watch", "--catalog"},
	} {
		var failure bytes.Buffer
		if exit := cli.Run(args, strings.NewReader(""), io.Discard, &failure); exit != 1 ||
			strings.Contains(failure.String(), "no writable primary") {
			t.Fatalf("%v: exit=%d stderr=%q", args, exit, failure.String())
		}
	}
}

func TestLostStatementExitsWithUnknownOutcome(t *testing.T) {
	for _, json := range []bool{false, true} {
		t.Run(fmt.Sprint(json), func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "SET BLOCK 0 0 IN world v = 7", Reply: ""}}})
			args := []string{"--uri", uri}
			if json {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			exit := cli.Run(append(args, "SET BLOCK 0 0 IN world v = 7"), strings.NewReader(""), &out, &failure)
			want := "the outcome is unknown"
			if json {
				want = `"class":"unknown_outcome"`
			}
			if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
	// Inside a transaction the server rolls the statement back.
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "SET BLOCK 0 0 IN world v = 7", Reply: ""}}})
	var out, failure bytes.Buffer
	exit := cli.Run([]string{"--uri", uri, "transaction", testwire.WriteTransactionFile(t, "SET BLOCK 0 0 IN world v = 7\n")}, strings.NewReader(""), &out, &failure)
	if exit != 1 || strings.Contains(failure.String(), "the outcome is unknown") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, done)
}

func TestMultiAddressRoutesDeleteByFrom(t *testing.T) {
	const statement = "DELETE BLOCK 0 0 FROM world"
	follower, followerDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {},
	}})
	primary, primaryDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {Command: statement, Reply: ":9\r\n"},
	}})
	uri := testwire.MultiURI(follower, primary)
	opts := connect.Options{URI: uri + "world"}
	if _, err := connect.NewTarget(opts, "DELETE BLOCK 0 0 FROM other"); err == nil ||
		!strings.Contains(err.Error(), "statement names table other") {
		t.Fatalf("delete of another table: %v", err)
	}
	var out, failure bytes.Buffer
	if exit := cli.Run([]string{"--uri", uri, statement}, strings.NewReader(""), &out, &failure); exit != 0 ||
		out.String() != "9\n" || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, followerDone)
	testwire.Wait(t, primaryDone)
}

func TestStatementsBetweenGroupMembersAreRefused(t *testing.T) {
	const refusal = "statements between group members are not available in this client"
	statements := []string{"REPLICATION HELLO 'g' 'm' 'h' $1", "replication\tfetch SNAPSHOT 1 1", "REPLICATION FETCH TREE 'd'",
		"REPLICATION VOTE 'i' 1 0 0 'p'", "REPLICATION APPEND 'i' 1 0 0 'p' 0"}
	for _, statement := range statements {
		for _, flags := range [][]string{{"--uri", "chunk://127.0.0.1:1/"}, {"--uri", "chunk://127.0.0.1:1,127.0.0.1:2/world"}, {"--uri", "chunk://127.0.0.1:1/", "--managed"}} {
			var out, failure bytes.Buffer
			if code := cli.Run(append(flags, statement), nil, &out, &failure); code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), refusal) {
				t.Fatal(statement, code, out.String(), failure.String())
			}
		}
	}
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "PING", Reply: "+PONG\r\n"}, {}}})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader(strings.Join(statements, "\n")+"\nPING\nquit\n"), &out, &failure)
	if code != 0 || !strings.Contains(out.String(), "PONG\n") || strings.Count(failure.String(), refusal) != len(statements) {
		t.Fatal(code, out.String(), failure.String())
	}
	testwire.Wait(t, done)
}

func TestMultiAddressRejectsNodeLocalCommands(t *testing.T) {
	statements := []string{
		"CANCEL 17", "kill\tconnection 17", "SHOW CONNECTIONS", "SHOW STATUS", "SHOW METRICS", "SHOW APPLIED CATALOG",
		"RELOAD TLS", "FLUSH WAL", "PROMOTE TABLE world", "RECOVER TABLE world",
		"SHOW REPLICATION GROUP",
		"SET BLOCK 0 0 IN world v = 8 IF VERSION 9", "DELETE BLOCK 0 0 FROM world IF VERSION 9",
		"APPLY $1", "BACKUP STREAM", "RESTORE TABLE world FROM 'backup'",
	}
	for _, statement := range statements {
		if _, err := connect.NewTarget(connect.Options{URI: "chunk://a,b/world"}, statement); err == nil ||
			!strings.Contains(err.Error(), "requires a single endpoint") {
			t.Errorf("%s: %v", statement, err)
		}
		if _, err := connect.NewTarget(connect.Options{URI: "chunk://a/world"}, statement); err != nil {
			t.Errorf("direct %s: %v", statement, err)
		}
	}
	follower, followerDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {},
	}})
	primary, primaryDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {Command: "PING", Reply: "+PONG\r\n"}, {},
	}})
	var out, failure bytes.Buffer
	input := strings.Join(statements, "\n") + "\nPING\nquit\n"
	exit := cli.Run([]string{"--uri", testwire.MultiURI(follower, primary) + "world", "shell"}, strings.NewReader(input), &out, &failure)
	if exit != 0 || !strings.Contains(out.String(), "chunk> PONG\n") ||
		strings.Count(failure.String(), "requires a single endpoint") != len(statements) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, followerDone)
	testwire.Wait(t, primaryDone)
}
