package statement_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestMultiAddressShellBlocksInterruptedTransaction(t *testing.T) {
	const afterRollback = "SET BLOCK 0 2 IN world v = 9"
	for _, tc := range []struct{ name, reply string }{
		{"connection lost", ""},
		{"follower refusal", "-ERR INVALID_ARGUMENT reason=follower write refused\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
					{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: testwire.FirstWrite, Reply: tc.reply}},
				{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
			})
			second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
				{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch), {Command: afterRollback, Reply: ":10\r\n"}, {}},
			})
			input := "BEGIN\n" + testwire.FirstWrite + "\n" + testwire.NextWrite + "\nCOMMIT\nROLLBACK\n" + afterRollback + "\nquit\n"
			var out, failure bytes.Buffer
			exit := cli.Run([]string{"--uri", testwire.MultiURI(first, second) + "world", "shell"}, strings.NewReader(input), &out, &failure)
			if exit != 0 || strings.Count(failure.String(), "transaction interrupted by failover; run ROLLBACK before continuing") != 2 ||
				!strings.Contains(out.String(), "chunk!> chunk!> chunk!> OK\nchunk> 10\n") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", exit, out.String(), failure.String())
			}
			testwire.Wait(t, firstDone)
			testwire.Wait(t, secondDone)
		})
	}
}

func TestShellSelfKillReply(t *testing.T) {
	const statement = "KILL CONNECTION 1"
	reply := testwire.Map("killed", "#t\r\n", "reason", testwire.Bulk("self_kill"))
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: statement, Reply: reply}}})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader(statement+"\nPING\n"), &out, &stderr)
	testwire.Wait(t, done)
	if code != 0 || stderr.Len() != 0 || out.String() != "chunk> killed = true\nreason = self_kill\n" {
		t.Fatal(code, out.String(), stderr.String())
	}
}

func TestShellRefusedEndKeepsStagedWrites(t *testing.T) {
	for _, tc := range []struct{ command, refusal string }{
		{"COMMIT", "RATE_LIMITED reason=statements_per_sec"},
		{"COMMIT", "BUSY reason=user_admission_memory"},
		{"ROLLBACK typo", "SYNTAX reason=syntax"},
	} {
		t.Run(tc.refusal, func(t *testing.T) {
			commands := []string{"BEGIN", testwire.FirstWrite, tc.command, testwire.NextWrite, "ROLLBACK", testwire.FirstWrite}
			uri, done := testwire.Script(t, commands, []string{"+OK\r\n", "_\r\n", "-ERR " + tc.refusal + " refused\r\n", "_\r\n", "+OK\r\n", ":9\r\n"})
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader(strings.Join(commands, "\n")), &out, &failure)
			testwire.Wait(t, done)
			const want = "chunk> OK\nchunk*> (applies at COMMIT)\nchunk*> chunk*> (applies at COMMIT)\nchunk*> OK\nchunk> 9\nchunk> "
			if code != 0 || out.String() != want || !strings.Contains(failure.String(), tc.refusal) {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}

func TestShellLostStagedWriteAfterMalformedCommit(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		{Command: "BEGIN", Reply: "+OK\r\n"}, {Command: "COMMIT typo", Reply: "-ERR SYNTAX invalid\r\n"},
		{Command: testwire.FirstWrite},
	}})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader("BEGIN\nCOMMIT typo\n"+testwire.FirstWrite+"\n"), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || out.String() != "chunk> OK\nchunk*> chunk*> " || !strings.Contains(failure.String(), "SYNTAX") || strings.Contains(failure.String(), "outcome is unknown") {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestShellDiscardsAmbiguousCommitSession(t *testing.T) {
	uri, done := testwire.Script(t, []string{"BEGIN", "COMMIT"}, []string{"+OK\r\n", "-ERR TIMEOUT applied=false stopped\r\n"})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader("BEGIN\nCOMMIT\nPING\n"), &out, &failure)
	testwire.Wait(t, done)
	if code == 0 || out.String() != "chunk> OK\nchunk*> " || !strings.Contains(failure.String(), "TIMEOUT") {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestShellRejectsMalformedTransactionReply(t *testing.T) {
	for _, control := range []struct{ statement, reply, failure string }{
		{"BEGIN", "+PONG\r\n", "BEGIN: expected OK"},
		{"COMMIT", "#t\r\n", "COMMIT: invalid revision"},
		{"ROLLBACK", ":1\r\n", "ROLLBACK: expected OK"},
	} {
		statements, replies := []string{control.statement}, []string{control.reply}
		input, want := control.statement+"\n", "chunk> "
		if control.statement != "BEGIN" {
			statements = append([]string{"BEGIN"}, statements...)
			replies = append([]string{"+OK\r\n"}, replies...)
			input, want = "BEGIN\n"+input, "chunk> OK\nchunk*> "
		}
		uri, done := testwire.Script(t, statements, replies)
		var out, failure bytes.Buffer
		code := cli.Run([]string{"--uri", uri, "shell"}, strings.NewReader(input), &out, &failure)
		if code != 1 || out.String() != want || !strings.Contains(failure.String(), control.failure) {
			t.Fatalf("%s: exit %d, output %q, stderr %q", control.statement, code, out.String(), failure.String())
		}
		testwire.Wait(t, done)
	}
}
