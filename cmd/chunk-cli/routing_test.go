package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestMultiAddressRoutesDeleteByFrom(t *testing.T) {
	const statement = "DELETE BLOCK 0 0 FROM world"
	follower, followerDone := retryFixture(t, [][]retryExchange{{
		primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {},
	}})
	primary, primaryDone := retryFixture(t, [][]retryExchange{{
		primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {statement, ":9\r\n"},
	}})
	uri := multiURI(follower, primary)
	opts := globalOptions{URI: uri + "world"}
	if _, err := newConnectionTarget(opts, nil, "DELETE BLOCK 0 0 FROM other"); err == nil ||
		!strings.Contains(err.Error(), "statement names table other") {
		t.Fatalf("delete of another table: %v", err)
	}
	var out, failure bytes.Buffer
	if exit := run([]string{"--uri", uri, statement}, strings.NewReader(""), &out, &failure); exit != 0 ||
		out.String() != "9\n" || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, followerDone)
	waitSlotServer(t, primaryDone)
}

func TestMultiAddressRejectsNodeLocalCommands(t *testing.T) {
	statements := []string{
		"CANCEL 17", "kill\tconnection 17", "SHOW CONNECTIONS", "SHOW STATUS", "SHOW METRICS", "SHOW APPLIED CATALOG",
		"RELOAD TLS", "FLUSH WAL", "PROMOTE TABLE world", "RECOVER TABLE world",
		"APPLY $1", "BACKUP STREAM", "RESTORE TABLE world FROM 'backup'",
	}
	for _, statement := range statements {
		if _, err := newConnectionTarget(globalOptions{URI: "chunk://a,b/world"}, nil, statement); err == nil ||
			!strings.Contains(err.Error(), "requires a single endpoint") {
			t.Errorf("%s: %v", statement, err)
		}
		if _, err := newConnectionTarget(globalOptions{URI: "chunk://a/world"}, nil, statement); err != nil {
			t.Errorf("direct %s: %v", statement, err)
		}
	}
	follower, followerDone := retryFixture(t, [][]retryExchange{{
		primaryHello("follower", "#f\r\n"), worldStatus("ok", "follower", watchEpoch), {},
	}})
	primary, primaryDone := retryFixture(t, [][]retryExchange{{
		primaryHello("primary", "#f\r\n"), worldStatus("ok", "primary", watchEpoch), {"PING", "+PONG\r\n"}, {},
	}})
	var out, failure bytes.Buffer
	input := strings.Join(statements, "\n") + "\nPING\nquit\n"
	exit := run([]string{"--uri", multiURI(follower, primary) + "world", "shell"}, strings.NewReader(input), &out, &failure)
	if exit != 0 || !strings.Contains(out.String(), "chunk> PONG\n") ||
		strings.Count(failure.String(), "requires a single endpoint") != len(statements) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, followerDone)
	waitSlotServer(t, primaryDone)
}

func TestCheckStatementScansRoutingPrefixWithoutAllocating(t *testing.T) {
	target := connectionTarget{table: "world"}
	for _, statement := range []string{
		"SET BLOCK -1 12IN world v = '" + strings.Repeat("FROM other, CANCEL 17, ", 4096) + "'",
		"DELETE BLOCK 1 -1 FROM world IF VERSION 9",
		"GET BLOCKS (0 0, 0 1) FROM world WHERE v = 'FROM other'",
	} {
		if table, local := routingPrefix(statement); table != "world" || local != "" {
			t.Fatalf("route = (%q, %q)", table, local)
		}
		if n := testing.AllocsPerRun(10, func() {
			if err := target.checkStatement(statement); err != nil {
				t.Fatal(err)
			}
		}); n != 0 {
			t.Fatalf("routing allocated %g times per call", n)
		}
	}
}
