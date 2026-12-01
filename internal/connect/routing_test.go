package connect

import (
	"strings"
	"testing"
)

func TestIndexStatementRouting(t *testing.T) {
	for _, statement := range []string{
		"CREATE INDEX by_value ON world (v)",
		"CREATE INDEX if ON world (v)",
		"CREATE INDEX IF NOT EXISTS on ON world (v)",
		"DROP INDEX if ON world",
		"DROP INDEX IF EXISTS by_value ON world",
	} {
		target, err := NewTarget(Options{URI: "chunk://a,b/"}, statement)
		if err != nil || target.table != "world" {
			t.Fatal(statement, target.table, err)
		}
		if err := target.CheckStatement(strings.Replace(statement, "ON world", "ON other", 1)); err == nil ||
			!strings.Contains(err.Error(), "statement names table other") {
			t.Fatal(statement, err)
		}
	}
}

func TestCheckStatementScansRoutingPrefixWithoutAllocating(t *testing.T) {
	target := Target{table: "world"}
	for _, statement := range []string{
		"SET BLOCK -1 12IN world v = '" + strings.Repeat("FROM other, CANCEL 17, ", 4096) + "'",
		"DELETE BLOCK 1 -1 FROM world IF VERSION 9",
		"GET BLOCKS (0 0, 0 1) FROM world WHERE v = 'FROM other'",
	} {
		if table, local := routingPrefix(statement); table != "world" || local != "" {
			t.Fatalf("route = (%q, %q)", table, local)
		}
		if n := testing.AllocsPerRun(10, func() {
			if err := target.CheckStatement(statement); err != nil {
				t.Fatal(err)
			}
		}); n != 0 {
			t.Fatalf("routing allocated %g times per call", n)
		}
	}
}
