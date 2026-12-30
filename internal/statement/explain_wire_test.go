package statement_test

import (
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const explainLookup = "EXPLAIN GET BLOCKS FROM world WHERE label >= $1 AND kind = 3"

// planWire is an EXPLAIN reply. Pairs replace its fields or add new ones; an
// empty value drops a field.
func planWire(pairs ...string) string {
	b := testwire.Bulk
	fields := []string{"statement", b("GET BLOCKS"), "table", b("world"), "access", b("scan"), "index", "_\r\n",
		"residual", b("kind = 3"), "reason", b("no_index"), "detail", b("no usable comparison"), "allow_scan", b("needed"), "refused", "#t\r\n"}
	return testwire.Map(replacePairs(fields, pairs)...)
}

func indexWire(pairs ...string) string {
	fields := []string{"name", testwire.Bulk("by_label"), "column", testwire.Bulk("label"), "prefix", ":2\r\n", "ranges", "*0\r\n"}
	return testwire.Map(replacePairs(fields, pairs)...)
}

func rangeWire(low, high string, pairs ...string) string {
	return testwire.Map(append([]string{"low", low, "include_low", "#t\r\n", "high", high, "include_high", "#f\r\n"}, pairs...)...)
}

func replacePairs(fields, pairs []string) []string {
	for i := 0; i < len(pairs); i += 2 {
		at := 0
		for at < len(fields) && fields[at] != pairs[i] {
			at += 2
		}
		switch {
		case at == len(fields):
			fields = append(fields, pairs[i], pairs[i+1])
		case pairs[i+1] == "":
			fields = append(fields[:at], fields[at+2:]...)
		default:
			fields[at+1] = pairs[i+1]
		}
	}
	return fields
}

func explainSession(statement, reply string, parameters ...string) [][]testwire.Exchange {
	return [][]testwire.Exchange{testwire.Conversation(testwire.FeatureHello("explain"), testwire.Sent(statement, reply, parameters...))}
}

func TestExplainWire(t *testing.T) {
	indexed := planWire("access", testwire.Bulk("index"), "reason", "_\r\n", "detail", "_\r\n",
		"allow_scan", testwire.Bulk("not_needed"), "refused", "#f\r\n", "future", "*0\r\n",
		"index", indexWire("ranges", "*4\r\n"+rangeWire(testwire.Bulk("a'"), "$2\r\na\xff\r\n")+rangeWire(testwire.Bulk("NULL"), "_\r\n", "future", ":1\r\n")+
			rangeWire("(18446744073709551615\r\n", ",1.5\r\n")+rangeWire(":-5\r\n", "#t\r\n")))
	parameter := testwire.WriteMigrationFile(t, "a'")
	for _, tc := range []struct{ name, reply, text, json string }{
		{"refused scan", planWire(),
			"statement = GET BLOCKS\ntable = world\naccess = scan\nindex = NULL\nresidual = kind = 3\nreason = no_index\ndetail = no usable comparison\nallow_scan = needed\nrefused = true\n",
			`{"statement":"GET BLOCKS","table":"world","access":"scan","index":null,"residual":"kind = 3","reason":"no_index","detail":"no usable comparison","allow_scan":"needed","refused":true}` + "\n"},
		{"index", indexed,
			"statement = GET BLOCKS\ntable = world\naccess = index\nindex:\n  name = by_label\n  column = label\n  prefix = 2\n  ranges:\n" +
				"    1) low = 'a''', include_low = true, high = x'61ff', include_high = false\n" +
				"    2) low = 'NULL', include_low = true, high = NULL, include_high = false, future = 1\n" +
				"    3) low = 18446744073709551615, include_low = true, high = 1.5, include_high = false\n" +
				"    4) low = -5, include_low = true, high = true, include_high = false\n" +
				"residual = kind = 3\nreason = NULL\ndetail = NULL\nallow_scan = not_needed\nrefused = false\nfuture = []\n",
			`{"statement":"GET BLOCKS","table":"world","access":"index","index":{"name":"by_label","column":"label","prefix":2,"ranges":[` +
				`{"low":"a'","include_low":true,"high":{"hex":"61ff"},"include_high":false},` +
				`{"low":"NULL","include_low":true,"high":null,"include_high":false,"future":1},` +
				`{"low":"18446744073709551615","include_low":true,"high":1.5,"include_high":false},` +
				`{"low":-5,"include_low":true,"high":true,"include_high":false}]},` +
				`"residual":"kind = 3","reason":null,"detail":null,"allow_scan":"not_needed","refused":false,"future":[]}` + "\n"},
	} {
		for _, json := range []bool{false, true} {
			args, want := []string{"--in", parameter, explainLookup}, tc.text
			if json {
				args, want = append([]string{"--json"}, args...), tc.json
			}
			code, out, failure := runSessions(t, "", explainSession(explainLookup, tc.reply, "a'"), args...)
			if code != 0 || failure != "" || out != want {
				t.Errorf("%s: exit %d, stderr %q\ngot  %q\nwant %q", tc.name, code, failure, out, want)
			}
		}
	}
}

func TestExplainSendsEveryReadUnchanged(t *testing.T) {
	for _, statement := range []string{
		"EXPLAIN GET BLOCKS 0 0 TO 9 9 FROM world WHERE kind = 3 LIMIT 5 AFTER 1 1 ALLOW SCAN",
		"explain get area around 0 0 radius 2 from world",
		"EXPLAIN SCAN CHUNKS FROM world SINCE 4 WITH DATA",
		"EXPLAIN AGGREGATE AREA 0 0 TO 1 1 FROM world COUNT(*) BY CHUNK",
	} {
		// The reply is a plan, not the rows, page or counts of the read.
		code, out, failure := runSessions(t, "", explainSession(statement, planWire()), "--blocks", statement)
		if code != 0 || failure != "" || !strings.Contains(out, "reason = no_index\n") {
			t.Errorf("%s: %d %q %q", statement, code, out, failure)
		}
	}
	code, out, failure := runSessions(t, "", explainSession("EXPLAIN GET AREA 0 0 TO 1 1 FROM missing", "-ERR NO_TABLE table=missing unknown table\r\n"),
		"EXPLAIN GET AREA 0 0 TO 1 1 FROM missing")
	if code != 1 || out != "" || !strings.Contains(failure, "NO_TABLE") {
		t.Fatal(code, out, failure)
	}
}

func TestExplainInShellTransaction(t *testing.T) {
	const statement = "EXPLAIN GET BLOCKS FROM world WHERE kind = 3"
	session := testwire.Conversation(testwire.FeatureHello("explain"), testwire.Sent("BEGIN", "+OK\r\n"), testwire.Sent(statement, planWire()), testwire.Sent("COMMIT", "_\r\n"))
	code, out, failure := runSessions(t, "help\nBEGIN\n"+statement+"\nCOMMIT\n", [][]testwire.Exchange{session}, "shell")
	if code != 0 || failure != "" || !strings.Contains(out, "refused = true\nchunk*> ") || !strings.Contains(out, "  EXPLAIN before GET AREA") {
		t.Fatal(code, out, failure)
	}
}

func TestExplainRejectsBrokenPlans(t *testing.T) {
	const statement = "EXPLAIN GET BLOCKS FROM world WHERE kind = 3"
	index := func(pairs ...string) string { return planWire("index", indexWire(pairs...)) }
	broken := map[string]string{
		"expected a map":        "*0\r\n",
		"without an index":      planWire("access", testwire.Bulk("index")),
		"missing index":         planWire("index", testwire.Bulk("by_label")),
		"missing refused":       planWire("refused", testwire.Bulk("true")),
		"missing residual":      planWire("residual", ":1\r\n"),
		"duplicate table":       strings.Replace(planWire("future", "_\r\n"), testwire.Bulk("future"), testwire.Bulk("table"), 1),
		"missing name":          index("name", ""),
		"missing prefix":        index("prefix", ":-1\r\n"),
		"missing ranges":        index("ranges", "_\r\n"),
		"range: expected a map": index("ranges", "*1\r\n_\r\n"),
		"missing high":          index("ranges", "*1\r\n"+testwire.Map("low", "_\r\n", "include_low", "#t\r\n")),
		"missing low":           index("ranges", "*1\r\n"+rangeWire("*0\r\n", "_\r\n")),
	}
	for _, field := range []string{"statement", "table", "access", "index", "residual", "reason", "detail", "allow_scan", "refused"} {
		broken["invalid or missing "+field] = planWire(field, "")
	}
	for want, reply := range broken {
		code, out, failure := runSessions(t, "", explainSession(statement, reply), "--json", statement)
		if code != 1 || out != "" || !strings.Contains(failure, "EXPLAIN") || !strings.Contains(failure, want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", want, code, out, failure)
		}
	}
}
