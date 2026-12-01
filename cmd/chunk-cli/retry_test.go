package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

type retryExchange struct{ command, reply string }

func retryFixture(t *testing.T, sessions [][]retryExchange) (string, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	go func() {
		defer listener.Close()
		for _, session := range sessions {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			err = func() error {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				r := bufio.NewReader(conn)
				if len(session) == 0 || !strings.HasPrefix(session[0].command, "HELLO 3") {
					session = append([]retryExchange{{"HELLO 3", admissionHello()}}, session...)
				}
				for _, exchange := range session {
					if exchange.command == "" {
						if b, err := r.ReadByte(); !errors.Is(err, io.EOF) {
							return fmt.Errorf("expected client to disconnect without sending another statement, got %q: %v", b, err)
						}
						return nil
					}
					if err := expectSlotLine(r, exchange.command); err != nil {
						return err
					}
					if _, err := io.WriteString(conn, exchange.reply); err != nil {
						return err
					}
				}
				return nil
			}()
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	return "chunk://" + listener.Addr().String() + "/", done
}

func TestTransactionFileRetriesHELLORefusal(t *testing.T) {
	for _, code := range []string{"BUSY", "RATE_LIMITED"} {
		t.Run(code, func(t *testing.T) {
			uri, done := retryFixture(t, [][]retryExchange{
				{{"HELLO 3", "-" + code + " temporary admission refusal\r\n"}},
				{{"BEGIN", "+OK\r\n"}, {"PING", "+PONG\r\n"}, {"COMMIT", "_\r\n"}},
			})
			var out, failure bytes.Buffer
			exit := run([]string{"--uri", uri, "transaction", transactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
			if exit != 0 || out.String() != "OK\nPONG\n(nothing written)\n" || failure.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestWatchReconnectPreservesAfterIdentifiers(t *testing.T) {
	for _, table := range []string{"after", "world"} {
		t.Run(table, func(t *testing.T) {
			args := []string{table, "--area", "0,0,1,1", "--columns", "after", "--no-before"}
			if table == "after" {
				args = append(args, "--after", watchEpoch+":0")
			}
			watch, err := parseWatchArgs(args, false)
			if err != nil {
				t.Fatal(err)
			}
			resumed := "WATCH " + table + " AREA 0 0 TO 1 1 COLUMNS after NO BEFORE AFTER " + watchEpoch + " 1"
			describe := admissionDescribe(watchEpoch, 1, admissionColumn("after", "u8", 1), 1, 2)
			uri, done := retryFixture(t, [][]retryExchange{
				{{"DESCRIBE " + table, describe}},
				{{watch.statement, "+OK " + watchEpoch + " 0\r\n" + fixtureProgressWire(1)}},
				{{"DESCRIBE " + table, describe}},
				{{resumed, "+OK " + watchEpoch + " 1\r\n" + fixtureProgressWire(2)}, {"UNWATCH", "+OK\r\n"}},
			})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			out := &retryProgressOutput{cancel: cancel, revision: 2}
			if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out); err != nil {
				t.Fatal(err)
			}
			waitSlotServer(t, done)
		})
	}
}

func TestCatalogWatchReconnectResumesAndRebuilds(t *testing.T) {
	resync := ">5\r\n" + watchWireBulk("resync") + watchWireBulk(watchEpoch) + ":4\r\n_\r\n_\r\n"
	snapshot := ">8\r\n" + watchWireBulk("catalog") + watchWireBulk(watchEpoch) + ":4\r\n:123\r\n_\r\n*0\r\n_\r\n#t\r\n"
	uri, done := retryFixture(t, [][]retryExchange{
		{{"WATCH CATALOG AFTER " + watchEpoch + " 1", "+OK " + watchEpoch + " 1\r\n" + fixtureProgressWire(2)}},
		{{"WATCH CATALOG AFTER " + watchEpoch + " 2", "+OK " + watchEpoch + " 4\r\n" + resync}},
		{{"WATCH CATALOG", "+OK " + watchEpoch + " 4\r\n" + snapshot + fixtureProgressWire(5)}, {"UNWATCH", "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"--catalog", "--after", watchEpoch + ":1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 5}
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "catalog revision 4 ") != 1 || !strings.Contains(out.String(), "resync "+watchEpoch+":4") {
		t.Fatal(out.String())
	}
	waitSlotServer(t, done)
}

func TestCatalogWatchReconnectWaitsForCompleteSnapshot(t *testing.T) {
	start := func(revision int) string {
		return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", fmt.Sprintf(":%d\r\n", revision))
	}
	event := func(revision int, marker string) string {
		whole := "#f\r\n"
		if marker == "snapshot" {
			whole = "#t\r\n"
		}
		return ">9\r\n" + watchWireBulk("catalog") + watchWireBulk(watchEpoch) +
			fmt.Sprintf(":%d\r\n:123\r\n_\r\n*0\r\n_\r\n", revision) + whole + watchWireBulk(marker)
	}
	resync := ">5\r\n" + watchWireBulk("resync") + watchWireBulk(watchEpoch) + ":4\r\n_\r\n_\r\n"
	uri, done := retryFixture(t, [][]retryExchange{
		{{"WATCH CATALOG AFTER " + watchEpoch + " 1", start(4) + resync + event(4, "incomplete") + event(5, "delta") + fixtureProgressWire(6)}},
		{{"WATCH CATALOG", start(6) + event(6, "incomplete") + event(7, "delta") + fixtureProgressWire(8)}},
		{{"WATCH CATALOG", start(8) + event(8, "snapshot") + event(9, "delta") + fixtureProgressWire(10)}},
		{{"WATCH CATALOG AFTER " + watchEpoch + " 10", start(10) + fixtureProgressWire(11)}, {"UNWATCH", "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"--catalog", "--after", watchEpoch + ":1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 11}
	err = runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out)
	waitSlotServer(t, done)
	if err != nil || strings.Count(out.String(), "marker = incomplete") != 2 || strings.Count(out.String(), "marker = snapshot") != 1 ||
		!strings.Contains(out.String(), "progress "+watchEpoch+":11\n") {
		t.Fatal(err, out.String())
	}
}

func TestAreaWatchReconnectUsesConfirmedAreas(t *testing.T) {
	const replacement = "WATCH AREA 1 0 TO 1 0"
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", foundationDescribeWire()}},
		{{"WATCH world AREA 0 0 TO 0 0", "+OK " + watchEpoch + " 1\r\n"},
			{replacement, watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":2\r\n")}},
		{{"WATCH world AREA 1 0 TO 1 0 AFTER " + watchEpoch + " 2", "+OK " + watchEpoch + " 2\r\n" + fixtureProgressWire(3)}, {"UNWATCH", "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--area", "0,0,0,0", "--area-input"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 3}
	term := console{in: strings.NewReader(replacement + "\n"), out: io.Discard}
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, term, out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "area "+watchEpoch+":2\n") != 1 {
		t.Fatal(out.String())
	}
	waitSlotServer(t, done)
}

// A resumed WATCH names the projected column IDs as they are now. A lost
// description connection is retried like a lost stream.
func TestWatchReconnectRenamesProjectedColumns(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--columns", "label,n", "--no-before"}, false)
	if err != nil {
		t.Fatal(err)
	}
	initial := admissionDescribe(watchEpoch, 1, admissionColumn("n", "u8", 1)+admissionColumn("label", "u8", 2), 2, 2)
	renamed := admissionDescribe(watchEpoch, 2, admissionColumn("n", "u8", 1)+admissionColumn("caption", "u8", 2)+admissionColumn("label", "u8", 3), 3, 2)
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", initial}},
		{{"WATCH world COLUMNS label, n NO BEFORE", "+OK " + watchEpoch + " 0\r\n" + fixtureProgressWire(1)}},
		{{"HELLO 3", ""}},
		{{"DESCRIBE world", renamed}},
		{{"WATCH world COLUMNS caption, n NO BEFORE AFTER " + watchEpoch + " 1", "+OK " + watchEpoch + " 1\r\n" + fixtureProgressWire(2)}, {"UNWATCH", "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 2}
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
}

// Only the first attach takes the slot over; a reconnect that finds the slot
// held by another consumer ends the watch with SLOT_BUSY.
func TestWatchReconnectNeverTakesOver(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--partition", "0,2", "--ack-every", "10", "--takeover", "--ack-timeout-ms", "500", "--channel", "world.updated"}, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed := "WATCH world SLOT 'consumer' PARTITION 0, 2 ACK TIMEOUT 500 CHANNEL 'world.updated' AFTER " + watchEpoch + " 1"
	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":0\r\n")
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", admissionDescribe(watchEpoch, 1, admissionColumn("v", "u8", 1), 1, 2)}},
		{{"WATCH world SLOT 'consumer' PARTITION 0, 2 TAKEOVER ACK TIMEOUT 500 CHANNEL 'world.updated'", start + fixtureProgressWire(1)}},
		{{resumed, "-ERR SLOT_BUSY reason=slot_attached feed slot already has a watch\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 99}
	err = runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out)
	var server *chunkclient.ServerError
	if !errors.As(err, &server) || server.Code != "SLOT_BUSY" || server.Keys["reason"] != "slot_attached" {
		t.Fatalf("got %v", err)
	}
	waitSlotServer(t, done)
}

func TestWithoutTakeover(t *testing.T) {
	for statement, want := range map[string]string{
		"WATCH world SLOT 'consumer' TAKEOVER":                            "WATCH world SLOT 'consumer'",
		"WATCH world SLOT 'consumer' COLUMNS a, b TAKEOVER ACK TIMEOUT 5": "WATCH world SLOT 'consumer' COLUMNS a, b ACK TIMEOUT 5",
		"WATCH world SLOT 'consumer'":                                     "WATCH world SLOT 'consumer'",
	} {
		if got := withoutTakeover(statement); got != want {
			t.Errorf("%q: got %q, want %q", statement, got, want)
		}
	}
}

func transactionFile(t *testing.T, source string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "transaction.cql")
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestTransactionFileRetriesWithoutFailedOutput(t *testing.T) {
	for _, code := range []string{"CONFLICT", "BUSY", "RATE_LIMITED", "DISK_FULL"} {
		t.Run(code, func(t *testing.T) {
			failure := []retryExchange{{"BEGIN", "+OK\r\n"}, {"SET BLOCK 0 0 IN world v = 7", "_\r\n"}, {"COMMIT", "-" + code + " retry\r\n"}}
			success := []retryExchange{{"BEGIN", "+OK\r\n"}, {"SET BLOCK 0 0 IN world v = 7", "_\r\n"}, {"COMMIT", ":9\r\n"}}
			uri, done := retryFixture(t, [][]retryExchange{failure, success})
			file := transactionFile(t, "BEGIN\nSET BLOCK 0 0 IN world v = 7\nCOMMIT\n")
			var out, failureOut bytes.Buffer
			exit := run([]string{"--uri", uri, "--in", file, "transaction"}, strings.NewReader(""), &out, &failureOut)
			if exit != 0 || out.String() != "OK\n(applies at COMMIT)\n9\n" || failureOut.Len() != 0 {
				t.Fatalf("exit=%d out=%q stderr=%q", exit, out.String(), failureOut.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestTransactionFileRetryLimitAndDisable(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			attempts := maxRetries + 1
			if disabled {
				attempts = 1
			}
			var sessions [][]retryExchange
			for i := 0; i < attempts; i++ {
				sessions = append(sessions, []retryExchange{{"BEGIN", "-BUSY retry\r\n"}})
			}
			uri, done := retryFixture(t, sessions)
			file := transactionFile(t, "PING\n")
			args := []string{"--uri", uri}
			if disabled {
				args = append(args, "--no-retry")
			}
			args = append(args, "transaction", file)
			var out, failure bytes.Buffer
			exit := run(args, strings.NewReader(""), &out, &failure)
			if exit != 4 || out.Len() != 0 || !strings.Contains(failure.String(), fmt.Sprintf("gave up after %d attempt(s)", attempts)) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestTransactionFileDoesNotRetryUnknownCommit(t *testing.T) {
	// A COMMIT without a reply, as a lost connection leaves it, may have
	// applied: it exits like OUTCOME_UNKNOWN.
	for reply, want := range map[string]int{"": 5, "-OUTCOME_UNKNOWN unresolved\r\n": 5, "-SYNTAX invalid\r\n": 1} {
		t.Run(fmt.Sprintf("%q", reply), func(t *testing.T) {
			uri, done := retryFixture(t, [][]retryExchange{{{"BEGIN", "+OK\r\n"}, {"PING", "+PONG\r\n"}, {"COMMIT", reply}}})
			var out, failure bytes.Buffer
			exit := run([]string{"--uri", uri, "transaction", transactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
			if exit != want || out.Len() != 0 || strings.Contains(failure.String(), "gave up") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestTransactionFileDoesNotRetryReread(t *testing.T) {
	for _, code := range []string{"VERSION_MISMATCH", "CONDITION_FAILED", "SCHEMA_MISMATCH"} {
		t.Run(code, func(t *testing.T) {
			uri, done := retryFixture(t, [][]retryExchange{{{"BEGIN", "+OK\r\n"}, {"SET BLOCK 0 0 IN world v = 7", "_\r\n"}, {"COMMIT", "-" + code + " current=3 stale\r\n"}}})
			var out, failure bytes.Buffer
			exit := run([]string{"--uri", uri, "transaction", transactionFile(t, "SET BLOCK 0 0 IN world v = 7\n")}, strings.NewReader(""), &out, &failure)
			if exit != 2 || out.Len() != 0 || !strings.Contains(failure.String(), code) || strings.Contains(failure.String(), "gave up") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestTransactionFileWaitsRetryAfter(t *testing.T) {
	uri, done := retryFixture(t, [][]retryExchange{
		{{"BEGIN", "-RATE_LIMITED retry_after_ms=600 reason=auth_ban busy\r\n"}},
		{{"BEGIN", "+OK\r\n"}, {"PING", "+PONG\r\n"}, {"COMMIT", "_\r\n"}},
	})
	var out, failure bytes.Buffer
	start := time.Now()
	exit := run([]string{"--uri", uri, "transaction", transactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
	if exit != 0 || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	// Without retry_after_ms the first pause is 25 ms.
	if elapsed := time.Since(start); elapsed < 600*time.Millisecond {
		t.Fatalf("the retry came after %v, before retry_after_ms", elapsed)
	}
	waitSlotServer(t, done)
}

func TestRetryAfterIsCapped(t *testing.T) {
	for keys, want := range map[string]time.Duration{
		"600":                  600 * time.Millisecond,
		"10000":                maxRetryAfter,
		"60000":                maxRetryAfter,
		"18446744073709551615": maxRetryAfter,
	} {
		server := &chunkclient.ServerError{Code: "RATE_LIMITED", Keys: map[string]string{"retry_after_ms": keys}}
		if got, named := retryAfter(server); !named || got != want {
			t.Errorf("retry_after_ms=%s: got %v, %v; want %v", keys, got, named, want)
		}
	}
	if _, named := retryAfter(&chunkclient.ServerError{Code: "BUSY"}); named {
		t.Error("an error without retry_after_ms named a delay")
	}
}

func TestLostStatementExitsWithUnknownOutcome(t *testing.T) {
	for _, json := range []bool{false, true} {
		t.Run(fmt.Sprint(json), func(t *testing.T) {
			uri, done := retryFixture(t, [][]retryExchange{{{"SET BLOCK 0 0 IN world v = 7", ""}}})
			args := []string{"--uri", uri}
			if json {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			exit := run(append(args, "SET BLOCK 0 0 IN world v = 7"), strings.NewReader(""), &out, &failure)
			want := "the outcome is unknown"
			if json {
				want = `"class":"unknown_outcome"`
			}
			if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			waitSlotServer(t, done)
		})
	}
	// Inside a transaction the server rolls the statement back.
	uri, done := retryFixture(t, [][]retryExchange{{{"BEGIN", "+OK\r\n"}, {"SET BLOCK 0 0 IN world v = 7", ""}}})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", uri, "transaction", transactionFile(t, "SET BLOCK 0 0 IN world v = 7\n")}, strings.NewReader(""), &out, &failure)
	if exit != 1 || strings.Contains(failure.String(), "the outcome is unknown") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, done)
}

func TestTransactionFileValidation(t *testing.T) {
	for _, source := range []string{"", "BEGIN\nPING\n", "PING\nCOMMIT\n", "BEGIN\nBEGIN\nPING\nCOMMIT\n", "ROLLBACK\n", "CREATE USER bot PASSWORD\n"} {
		if _, err := transactionStatements([]byte(source)); err == nil {
			t.Fatalf("accepted %q", source)
		}
	}
	statements, err := transactionStatements([]byte("-- comment\n\nPING\n"))
	if err != nil || len(statements) != 1 || statements[0] != "PING" {
		t.Fatal(statements, err)
	}
}

func TestTransactionFileStdinAndJSONFailure(t *testing.T) {
	uri, done := retryFixture(t, [][]retryExchange{{{"BEGIN", "-RATE_LIMITED retry_after_ms=50 busy\r\n"}}})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", uri, "--no-retry", "--json", "--in", "-", "transaction"}, strings.NewReader("PING\n"), &out, &failure)
	if exit != 4 || out.Len() != 0 || !strings.Contains(failure.String(), `"code":"RATE_LIMITED"`) || !strings.Contains(failure.String(), `"retry_after_ms":50`) || !strings.Contains(failure.String(), "gave up after 1 attempt(s)") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	waitSlotServer(t, done)
}

func TestWatchReconnectsAfterLastCompleteOutput(t *testing.T) {
	for _, slot := range []bool{false, true} {
		t.Run(fmt.Sprint(slot), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			statement := "WATCH world"
			if slot {
				statement += " SLOT 'consumer'"
			}
			partial := slotWireChange(4)
			uri, done := retryFixture(t, [][]retryExchange{
				{{"DESCRIBE world", admissionDescribe(watchEpoch, 1, admissionColumn("v", "u8", 1), 1, 2)}},
				{{statement, "+OK " + watchEpoch + " 0\r\n" + slotWireSchema(1) + slotWireChange(3) + partial[:len(partial)/2]}},
				{{statement + " AFTER " + watchEpoch + " 3", "+OK " + watchEpoch + " 3\r\n" + fixtureProgressWire(4)}, {"UNWATCH", "+OK\r\n"}},
			})
			out := &retryProgressOutput{cancel: cancel}
			watch := watchOptions{table: "world", statement: statement, ackEvery: 10}
			if slot {
				watch.slot = "consumer"
			}
			if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, out); err != nil {
				t.Fatal(err)
			}
			if strings.Count(out.String(), "change revision 3 ") != 1 || strings.Contains(out.String(), "change revision 4 ") {
				t.Fatal(out.String())
			}
			waitSlotServer(t, done)
		})
	}
}

func TestWatchReconnectDisabled(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--no-reconnect"}, false)
	if err != nil || !watch.noReconnect {
		t.Fatal(watch, err)
	}
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", admissionDescribe(watchEpoch, 1, admissionColumn("v", "u8", 1), 1, 2)}},
		{{"WATCH world", "+OK " + watchEpoch + " 0\r\n"}},
	})
	err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, io.Discard)
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
}

// Cancellation inside the completed output write fixes the ACK boundary.
type retryProgressOutput struct {
	bytes.Buffer
	cancel   context.CancelFunc
	revision uint64
}

func (w *retryProgressOutput) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.HasPrefix(string(p), "progress ") && (w.revision == 0 || strings.Contains(string(p), fmt.Sprintf(":%d\n", w.revision))) {
		w.cancel()
	}
	return n, err
}
func (w *retryProgressOutput) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func TestTransactionFileReadOnlyBegin(t *testing.T) {
	begin, statements, err := parseTransactionFile([]byte("begin  read only\nPING\nCOMMIT\n"))
	if err != nil || begin != "BEGIN READ ONLY" || len(statements) != 1 {
		t.Fatal(begin, statements, err)
	}
	if begin, _, err := parseTransactionFile([]byte("PING\n")); err != nil || begin != "BEGIN" {
		t.Fatal(begin, err)
	}
}
