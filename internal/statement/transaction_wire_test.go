package statement_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestMultiAddressTransactionDoesNotReplayLostCommit(t *testing.T) {
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
			{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: testwire.FirstWrite, Reply: "_\r\n"}, {Command: "COMMIT", Reply: ""}},
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
	})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {}},
	})
	var out, failure bytes.Buffer
	exit := cli.Run([]string{"--uri", testwire.MultiURI(first, second), "transaction", testwire.WriteTransactionFile(t, testwire.FirstWrite+"\n")},
		strings.NewReader(""), &out, &failure)
	if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), "the outcome is unknown") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestTransactionRefusesNumberedIn(t *testing.T) {
	var out, failure bytes.Buffer
	got := cli.Run([]string{"--uri", "chunk://127.0.0.1:1", "--no-retry", "--in", "t.cql", "--in", "2=x.bin", "transaction"}, strings.NewReader(""), &out, &failure)
	if got == 0 || !strings.Contains(failure.String(), "numbered --in") {
		t.Fatal(got, failure.String())
	}
}

func TestTransactionFileRetriesHELLORefusal(t *testing.T) {
	for _, code := range []string{"BUSY", "RATE_LIMITED"} {
		t.Run(code, func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{{Command: "HELLO 3", Reply: "-" + code + " temporary admission refusal\r\n"}},
				{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "PING", Reply: "+PONG\r\n"}, {Command: "COMMIT", Reply: "_\r\n"}},
			})
			var out, failure bytes.Buffer
			exit := cli.Run([]string{"--uri", uri, "transaction", testwire.WriteTransactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
			if exit != 0 || out.String() != "OK\nPONG\n(nothing written)\n" || failure.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestTransactionFileRetriesWithoutFailedOutput(t *testing.T) {
	for _, code := range []string{"CONFLICT", "BUSY", "RATE_LIMITED", "DISK_FULL"} {
		t.Run(code, func(t *testing.T) {
			failure := []testwire.Exchange{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "SET BLOCK 0 0 IN world v = 7", Reply: "_\r\n"}, {Command: "COMMIT", Reply: "-" + code + " retry\r\n"}}
			success := []testwire.Exchange{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "SET BLOCK 0 0 IN world v = 7", Reply: "_\r\n"}, {Command: "COMMIT", Reply: ":9\r\n"}}
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{failure, success})
			file := testwire.WriteTransactionFile(t, "BEGIN\nSET BLOCK 0 0 IN world v = 7\nCOMMIT\n")
			var out, failureOut bytes.Buffer
			exit := cli.Run([]string{"--uri", uri, "--in", file, "transaction"}, strings.NewReader(""), &out, &failureOut)
			if exit != 0 || out.String() != "OK\n(applies at COMMIT)\n9\n" || failureOut.Len() != 0 {
				t.Fatalf("exit=%d out=%q stderr=%q", exit, out.String(), failureOut.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestTransactionFileRetryLimitAndDisable(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			attempts := connect.MaxRetries + 1
			if disabled {
				attempts = 1
			}
			var sessions [][]testwire.Exchange
			for i := 0; i < attempts; i++ {
				sessions = append(sessions, []testwire.Exchange{{Command: "BEGIN", Reply: "-BUSY retry\r\n"}})
			}
			uri, done := testwire.ServeExchanges(t, sessions)
			file := testwire.WriteTransactionFile(t, "PING\n")
			args := []string{"--uri", uri}
			if disabled {
				args = append(args, "--no-retry")
			}
			args = append(args, "transaction", file)
			var out, failure bytes.Buffer
			exit := cli.Run(args, strings.NewReader(""), &out, &failure)
			if exit != 4 || out.Len() != 0 || !strings.Contains(failure.String(), fmt.Sprintf("gave up after %d attempt(s)", attempts)) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestTransactionFileDoesNotRetryUnknownCommit(t *testing.T) {
	// A COMMIT without a reply, as a lost connection leaves it, may have
	// applied: it exits like OUTCOME_UNKNOWN.
	for reply, want := range map[string]int{"": 5, "-OUTCOME_UNKNOWN unresolved\r\n": 5, "-SYNTAX invalid\r\n": 1} {
		t.Run(fmt.Sprintf("%q", reply), func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "PING", Reply: "+PONG\r\n"}, {Command: "COMMIT", Reply: reply}}})
			var out, failure bytes.Buffer
			exit := cli.Run([]string{"--uri", uri, "transaction", testwire.WriteTransactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
			if exit != want || out.Len() != 0 || strings.Contains(failure.String(), "gave up") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestTransactionFileDoesNotRetryReread(t *testing.T) {
	for _, code := range []string{"VERSION_MISMATCH", "CONDITION_FAILED", "SCHEMA_MISMATCH"} {
		t.Run(code, func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "SET BLOCK 0 0 IN world v = 7", Reply: "_\r\n"}, {Command: "COMMIT", Reply: "-" + code + " current=3 stale\r\n"}}})
			var out, failure bytes.Buffer
			exit := cli.Run([]string{"--uri", uri, "transaction", testwire.WriteTransactionFile(t, "SET BLOCK 0 0 IN world v = 7\n")}, strings.NewReader(""), &out, &failure)
			if exit != 2 || out.Len() != 0 || !strings.Contains(failure.String(), code) || strings.Contains(failure.String(), "gave up") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestTransactionFileWaitsRetryAfter(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "BEGIN", Reply: "-RATE_LIMITED retry_after_ms=600 reason=auth_ban busy\r\n"}},
		{{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "PING", Reply: "+PONG\r\n"}, {Command: "COMMIT", Reply: "_\r\n"}},
	})
	var out, failure bytes.Buffer
	start := time.Now()
	exit := cli.Run([]string{"--uri", uri, "transaction", testwire.WriteTransactionFile(t, "PING\n")}, strings.NewReader(""), &out, &failure)
	if exit != 0 || failure.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	// Without retry_after_ms the first pause is 25 ms.
	if elapsed := time.Since(start); elapsed < 600*time.Millisecond {
		t.Fatalf("the retry came after %v, before retry_after_ms", elapsed)
	}
	testwire.Wait(t, done)
}

func TestTransactionFileStdinAndJSONFailure(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "BEGIN", Reply: "-RATE_LIMITED retry_after_ms=50 busy\r\n"}}})
	var out, failure bytes.Buffer
	exit := cli.Run([]string{"--uri", uri, "--no-retry", "--json", "--in", "-", "transaction"}, strings.NewReader("PING\n"), &out, &failure)
	if exit != 4 || out.Len() != 0 || !strings.Contains(failure.String(), `"code":"RATE_LIMITED"`) || !strings.Contains(failure.String(), `"retry_after_ms":50`) || !strings.Contains(failure.String(), "gave up after 1 attempt(s)") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
	}
	testwire.Wait(t, done)
}
