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
		"DELETE BLOCK 1 -1 FROM world IF version = 9",
		"DELETE BLOCK 1 -1 FROM world IF version2 = 9",
		"DELETE BLOCK 1 -1 FROM world IF version - 1 = 8",
		"DELETE BLOCK 1 -1 FROM world IF version -$1 = 8",
		"SET BLOCK 1 0 IN world v = 'it''s IF VERSION 9'",
		"SET CHUNK 0 0 IN world $1 IF ABSENT",
		`SET BLOCK 1 0 IN world "IF VERSION 42" = 0`,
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

func TestVersionGuardsRequireDirectEndpoint(t *testing.T) {
	opts := Options{URI: "chunk://a,b/world"}
	target, err := NewTarget(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"SET BLOCK 0 0 IN world v = 1 IF VERSION 9",
		"SET BLOCK 0 0 IN world v = 1e2IF VERSION 9",
		"SET BLOCK 0 0 IN world v = 'a''b'iF\tVeRsIoN$1 RETURNING v",
		"DELETE BLOCK 0 0 FROM world IF VERSION 9",
		"SET CHUNK 0 0 IN world $1IF VERSION 9",
		"SET CHUNK 0 0 IN world BLOCKS (DELETE 1 1) IF VERSION 9",
		"SET BLOCK 0 0 IN world v = 1 IF VERSION -0",
		"DELETE BLOCK 0 0 FROM world IF VERSION\t-0",
		"SET CHUNK 0 0 IN world $1 IF VERSION-0",
	} {
		_, err := NewTarget(opts, statement)
		for _, failure := range []error{err, target.CheckStatement(statement)} {
			if failure == nil || !strings.Contains(failure.Error(), "IF VERSION requires a single endpoint") {
				t.Errorf("%s: %v", statement, failure)
			}
		}
		if _, err := NewTarget(Options{URI: "chunk://a/world"}, statement); err != nil {
			t.Fatalf("direct %s: %v", statement, err)
		}
	}
}
