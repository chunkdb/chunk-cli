package watch_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestCatalogInventoryFlagWire(t *testing.T) {
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	event := func(rev, whole string) string {
		return ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) +
			":" + rev + "\r\n:123\r\n_\r\n*0\r\n_\r\n" + whole
	}
	for _, json := range []bool{false, true} {
		uri, done := testwire.Script(t, []string{"WATCH CATALOG"},
			[]string{start + event("1", "#t\r\n") + event("2", "#f\r\n") + event("3", ":1\r\n")})
		args := []string{"--uri", uri, "watch", "--catalog"}
		expected := []string{"catalog revision 1 time_ms 123 whole = true\n", "catalog revision 2 time_ms 123 whole = false\n"}
		if json {
			args = append(args, "--json")
			expected = []string{`"whole":true}`, `"whole":false}`}
		}
		var out, failure bytes.Buffer
		code := cli.Run(args, strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		if code != 1 || strings.Count(out.String(), "\n") != 3 || !strings.Contains(failure.String(), "invalid whole inventory flag") {
			t.Fatal(code, out.String(), failure.String())
		}
		for _, want := range expected {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in %q", want, out.String())
			}
		}
	}
}

func TestCatalogInventoryMarkerWire(t *testing.T) {
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	event := func(revision int, whole, marker, extra string) string {
		arity := "9"
		if extra != "" {
			arity = "10"
		}
		return ">" + arity + "\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) +
			fmt.Sprintf(":%d\r\n:123\r\n_\r\n*0\r\n_\r\n", revision) + whole + testwire.Bulk(marker) + extra
	}
	wire := start + event(1, "#t\r\n", "snapshot", "") + event(2, "#f\r\n", "delta", "_\r\n") +
		event(3, "#f\r\n", "incomplete", "") + event(4, "#t\r\n", "delta", "")
	for _, json := range []bool{false, true} {
		uri, done := testwire.Script(t, []string{"WATCH CATALOG"}, []string{wire})
		args := []string{"--uri", uri, "watch", "--catalog"}
		prefix := "marker = "
		if json {
			args = append(args, "--json")
			prefix = `"marker":"`
		}
		var out, failure bytes.Buffer
		code := cli.Run(args, strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		if code != 1 || strings.Count(out.String(), "\n") != 4 ||
			!strings.Contains(failure.String(), "inventory flag and marker disagree") {
			t.Fatal(code, out.String(), failure.String())
		}
		for _, marker := range []string{"snapshot", "delta", "incomplete"} {
			if !strings.Contains(out.String(), prefix+marker) {
				t.Errorf("missing %s in %q", marker, out.String())
			}
		}
	}
}

func TestCatalogSchemaHistoryWire(t *testing.T) {
	const null = "_\r\n"
	data := testwire.Map("table", testwire.Bulk("world"), "version", ":2\r\n",
		"columns", "*1\r\n"+testwire.Column("n", "u8", 1), "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:8\r\n:8\r\n",
		"options", "%0\r\n", "epoch", testwire.Bulk(testwire.Epoch), "dims", ":2\r\n", "chunk_columns", "*0\r\n",
		"block_schema", testwire.Bulk("AB"), "chunk_schema", testwire.Bulk("C\x00"))
	record := testwire.Map("kind", testwire.Bulk("table"), "action", testwire.Bulk("alter"), "name", testwire.Bulk("world"), "table", null, "data", data)
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	push := ">9\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) +
		":2\r\n:123\r\n" + null + "*1\r\n" + record + null + "#f\r\n" + testwire.Bulk("delta")
	terminal := "-ERR INTERNAL reason=watch_feed_failed catalog feed failed\r\n"
	uri, done := testwire.Script(t, []string{"WATCH CATALOG"}, []string{start + push + terminal})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "watch", "--catalog", "--json", "--no-reconnect"}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || !strings.Contains(out.String(), `"block_schema":"4142","chunk_schema":"4300"`) ||
		!strings.Contains(failure.String(), "watch_feed_failed") {
		t.Fatal(code, out.String(), failure.String())
	}
}
