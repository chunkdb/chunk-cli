package statement_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func position(index int) string { return fmt.Sprintf("1:%s:1:%d", testwire.Epoch, index) }

func positioned(index int, reply string) string {
	return "|2\r\n" + testwire.Bulk("position") + testwire.Bulk(position(index)) + testwire.Bulk("position_index") + fmt.Sprintf(":%d\r\n", index) + reply
}

func after(index int, statement string) string {
	return "AFTER POSITION '" + position(index) + "' WITHIN 1000 " + statement
}

// withPositions makes a greeting that applied positions=true.
func withPositions(hello testwire.Exchange) testwire.Exchange {
	head, body, _ := strings.Cut(hello.Reply, "\r\n")
	var count int
	fmt.Sscanf(head, "%%%d", &count)
	old := testwire.Bulk("features") + "*"
	at := strings.Index(body, old) + len(old)
	size, tail, _ := strings.Cut(body[at:], "\r\n")
	var features int
	fmt.Sscanf(size, "%d", &features)
	body = body[:at] + fmt.Sprint(features+1) + "\r\n" + testwire.Bulk("read_positions") + tail
	return testwire.Exchange{Command: "HELLO 3 WITH positions = true",
		Reply: fmt.Sprintf("%%%d\r\n", count+1) + body + testwire.Bulk("options") + testwire.Map("positions", "#t\r\n")}
}

func runCLI(t *testing.T, input string, args ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := cli.Run(args, strings.NewReader(input), &out, &stderr)
	return code, out.String(), stderr.String()
}

func TestPositionInOutput(t *testing.T) {
	hello := withPositions(testwire.FeatureHello())
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello, {Command: testwire.FirstWrite, Reply: positioned(17, ":42\r\n")}, {}},
		{hello, {Command: testwire.FirstWrite, Reply: positioned(9007199254740993, "(18446744073709551615\r\n")}, {}},
		{hello, {Command: "PING", Reply: "+PONG\r\n"}, {}},
		{hello, {Command: "PING", Reply: "+PONG\r\n"}, {}},
	})
	for _, tc := range []struct{ option, statement, want string }{
		{"--json", testwire.FirstWrite, `{"position":"` + position(17) + `","position_index":17,"reply":42}` + "\n"},
		{"--json", testwire.FirstWrite, `{"position":"` + position(9007199254740993) + `","position_index":"9007199254740993","reply":"18446744073709551615"}` + "\n"},
		// A standalone server reports none.
		{"--json", "PING", `{"position":null,"position_index":null,"reply":"PONG"}` + "\n"},
		{"--position", "PING", "PONG\nposition = NULL\n"},
	} {
		code, out, stderr := runCLI(t, "", "--uri", uri, tc.option, "--position", tc.statement)
		if code != 0 || out != tc.want {
			t.Fatal(code, out, stderr)
		}
	}
	testwire.Wait(t, done)
}

func TestReadAfterAPosition(t *testing.T) {
	hello := testwire.FeatureHello("read_positions")
	describe := testwire.LegacyDescribe()
	const read = "GET BLOCK 0 0 FROM world"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello, {Command: after(17, "DESCRIBE world"), Reply: describe}, {Command: after(17, read), Reply: "_\r\n"}, {}},
		{hello, {Command: "AFTER LATEST WITHIN 20 PING", Reply: "+PONG\r\n"}, {}},
		{hello, {Command: "AFTER LATEST PING", Reply: "+PONG\r\n"}, {}},
		{hello, {Command: after(17, "PING"), Reply: "-ERR TIMEOUT reason=position_timeout applied=false applied_index=9 behind\r\n"}, {}},
		{hello, {Command: after(17, "PING"), Reply: "-ERR BUSY reason=read_wait_budget full\r\n"}, {}},
		{hello, {Command: after(17, "PING"), Reply: "-ERR INVALID_ARGUMENT reason=position_group another group\r\n"}, {}},
	})
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--after-position", position(17), read}, 0, "NULL\n"},
		{[]string{"--after-latest", "--within", "20ms", "PING"}, 0, "PONG\n"},
		{[]string{"AFTER", "LATEST", "PING"}, 0, "PONG\n"},
		{[]string{"--after-position", position(17), "PING"}, 1, "applied_index=9"},
		{[]string{"--after-position", position(17), "PING"}, 4, "read_wait_budget"},
		{[]string{"--after-position", position(17), "PING"}, 1, "position_group"},
	} {
		code, out, stderr := runCLI(t, "", append([]string{"--uri", uri}, tc.args...)...)
		if code != tc.code || !strings.Contains(out+stderr, tc.want) {
			t.Fatal(tc.args, code, out, stderr)
		}
	}
	testwire.Wait(t, done)
}

func TestPositionOptionsAreChecked(t *testing.T) {
	file := filepath.Join(t.TempDir(), "txn.cql")
	if err := os.WriteFile(file, []byte("AFTER LATEST BEGIN\nCOMMIT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"not both", []string{"--after-latest", "--after-position", position(1), "PING"}},
		{"needs a position", []string{"--after-position", "", "PING"}},
		{"needs a position", []string{"--after-position", "a b", "PING"}},
		{"--within needs", []string{"--within", "1s", "PING"}},
		{"0s to 1m", []string{"--within", "2m", "--after-latest", "PING"}},
		{"already", []string{"--after-latest", "AFTER LATEST PING"}},
		{"expected AFTER", []string{"AFTER LATEST"}},
		{"runs in the shell", []string{"AFTER LATEST BEGIN"}},
		{"applies to the shell", []string{"--read-own-writes", "PING"}},
		{"before the statement", []string{"--after-latest", "shell"}},
		{"takes no --after", []string{"--after-latest", "watch", "world"}},
		{"group takes", []string{"--managed", "--after-latest", "SHOW REPLICATION GROUP"}},
		{"takes no AFTER", []string{"transaction", file}},
		{"need the HELLO option", []string{"--position", "--hello-option", "positions=false", "PING"}},
		{"true or false", []string{"--hello-option", "positions=maybe", "PING"}},
	} {
		if code, out, stderr := runCLI(t, "", tc.args...); code != 1 || out != "" || !strings.Contains(stderr, tc.want) {
			t.Fatal(tc.args, code, out, stderr)
		}
	}

	older := testwire.FeatureHello()
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{older, {}}, {older, {}}, {older, {}},
		{{Command: "HELLO 3 WITH positions = true", Reply: older.Reply}, {}},
	})
	for want, args := range map[string][]string{
		"feature read_positions": {"--after-latest", "PING"},
		"before a read or BEGIN": {"--after-latest", testwire.FirstWrite},
		"shorter than half":      {"--after-latest", "--within", "3s", "PING"},
	} {
		if code, out, stderr := runCLI(t, "", append([]string{"--uri", uri}, args...)...); code != 1 || out != "" || !strings.Contains(stderr, want) {
			t.Fatal(args, code, out, stderr)
		}
	}
	if code, _, stderr := runCLI(t, "", "--uri", uri, "--position", "PING"); code != 1 || !strings.Contains(stderr, "did not apply positions") {
		t.Fatal(code, stderr)
	}
	testwire.Wait(t, done)
}

func TestTransactionAfterAPosition(t *testing.T) {
	hello := withPositions(testwire.FeatureHello())
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{hello,
		{Command: after(3, "BEGIN"), Reply: positioned(3, "+OK\r\n")}, {Command: testwire.FirstWrite, Reply: positioned(3, "_\r\n")},
		{Command: "COMMIT", Reply: positioned(4, ":8\r\n")}, {}}})
	file := testwire.WriteTransactionFile(t, testwire.FirstWrite+"\n")
	code, out, stderr := runCLI(t, "", "--uri", uri, "--json", "--position", "--after-position", position(3), "transaction", file)
	if code != 0 || out != "\"OK\"\nnull\n{\"position\":\""+position(4)+"\",\"position_index\":4,\"reply\":8}\n" {
		t.Fatal(code, out, stderr)
	}
	testwire.Wait(t, done)
}

func TestShellPrintsAPositionPerLine(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.FeatureHello("read_positions"), {}},
		{withPositions(testwire.FeatureHello()), {Command: "PING", Reply: positioned(6, "+PONG\r\n")}, {}},
	})
	if code, out, stderr := runCLI(t, "--position PING\nquit\n", "--uri", uri, "shell"); code != 0 || !strings.Contains(stderr, "reports no positions") {
		t.Fatal(code, out, stderr)
	}
	if code, out, stderr := runCLI(t, "--position PING\nquit\n", "--uri", uri, "--read-own-writes", "shell"); code != 0 || out != "chunk> PONG\nposition = "+position(6)+"\nchunk> " {
		t.Fatal(code, out, stderr)
	}
	testwire.Wait(t, done)
}

func TestShellReadsItsOwnWrites(t *testing.T) {
	hello := func(term uint64) testwire.Exchange {
		return withPositions(testwire.GroupHello("a", "leader", "a", term))
	}
	const list = "SHOW TABLES"
	tables := "*0\r\n"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello(1),
			{Command: list, Reply: tables},
			{Command: testwire.FirstWrite, Reply: positioned(2, ":7\r\n")},
			{Command: after(2, list), Reply: positioned(5, tables)},
			// A probe of one server does not wait. The user's own clause wins.
			{Command: "PING", Reply: "+PONG\r\n"},
			{Command: after(1, "PING"), Reply: "+PONG\r\n"},
			{Command: after(5, "BEGIN"), Reply: positioned(5, "+OK\r\n")},
			{Command: list, Reply: positioned(5, tables)},
			{Command: "ROLLBACK", Reply: positioned(5, "+OK\r\n")},
			// The outcome of this write is unknown.
			{Command: testwire.FirstWrite, Reply: ""}},
		{hello(2),
			{Command: "AFTER LATEST WITHIN 1000 " + list, Reply: "-ERR INVALID_ARGUMENT reason=no_quorum refused\r\n"}, {}},
		{hello(3),
			{Command: "AFTER LATEST WITHIN 1000 " + list, Reply: positioned(9, tables)},
			{Command: after(9, list), Reply: positioned(9, tables)}, {}},
	})
	input := strings.Join([]string{list, testwire.FirstWrite, list, "PING", "--after-position " + position(1) + " PING", "BEGIN", list, "--after-latest PING", "ROLLBACK",
		testwire.FirstWrite, list, list, "quit", ""}, "\n")
	code, out, stderr := runCLI(t, input, "--uri", uri, "--managed", "--read-own-writes", "shell")
	if code != 0 || strings.Count(stderr, "error:") != 2 || !strings.Contains(stderr, "put AFTER before BEGIN") || !strings.Contains(stderr, "outcome is unknown") {
		t.Fatal(code, out, stderr)
	}
	testwire.Wait(t, done)
}
