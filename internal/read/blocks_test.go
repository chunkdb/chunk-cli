package read_test

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestBlockValueLookupWire(t *testing.T) {
	hello := strings.Replace(testwire.Hello(), "%8\r\n", "%9\r\n", 1) +
		testwire.Bulk("features") + "*2\r\n" + testwire.Bulk("block_value_lookup") + testwire.Bulk("future_feature")
	page := func(rows, more, after string) string {
		return testwire.Map("rows", rows, "more", more, "after", after)
	}
	const lookup = testwire.ProjectedBlockLookup
	const resume = "GET BLOCKS FROM world COLUMNS text, n WHERE n = 1 AFTER 'r1' ALLOW SCAN"
	const rectangle = testwire.RectangularBlockPage
	const scannedRow = "*1\r\n*5\r\n:-9007199254740992\r\n:2\r\n:0\r\n"
	projected := scannedRow + testwire.Bulk("wet") + ":2\r\n"
	extended := strings.Replace(projected, "*5\r\n", "*6\r\n", 1) + "%0\r\n"
	testCases := []struct {
		name, statement, wire, want string
		json                        bool
		exit                        int
	}{
		{"3D projected JSON", lookup, page(projected, "#t\r\n", testwire.Bulk("r1")),
			`{"rows":[["-9007199254740992",2,0,"wet",2]],"more":true,"after":"r1"}`, true, 0},
		{"3D projected text", lookup, page("*1\r\n*5\r\n:-3\r\n:2\r\n:0\r\n_\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"1) [-3, 2, 0, NULL, 2]\nmore = false\nafter = NULL", false, 0},
		{"trailing row field", lookup, page(extended, "#f\r\n", "_\r\n"),
			`{"rows":[["-9007199254740992",2,0,"wet",2]],"more":false,"after":null}`, true, 0},
		{"scan continuation", resume, page("*0\r\n", "#t\r\n", testwire.Bulk("r2")), `{"rows":[],"more":true,"after":"r2"}`, true, 0},
		{"future map key", resume, strings.Replace(page("*0\r\n", "#f\r\n", "_\r\n"), "%3\r\n", "%4\r\n", 1) + testwire.Bulk("future") + "#t\r\n",
			`{"rows":[],"more":false,"after":null,"future":true}`, true, 0},
		{"scan refused", lookup, "-ERR INVALID_ARGUMENT reason=no_index columns=n scan needs ALLOW SCAN\r\n", `"reason":"no_index"`, true, 1},
		{"cursor missing", lookup, page("*0\r\n", "#t\r\n", "_\r\n"), "invalid rows, more or after", true, 1},
		{"duplicate rows", lookup, testwire.Map("rows", "*0\r\n", "more", "#f\r\n", "after", "_\r\n", "rows", "*0\r\n"), "duplicate rows", true, 1},
		{"duplicate more", lookup, testwire.Map("rows", "*0\r\n", "more", "#f\r\n", "after", "_\r\n", "more", "#t\r\n"), "duplicate more", true, 1},
		{"duplicate after", lookup, testwire.Map("rows", "*0\r\n", "more", "#t\r\n", "after", testwire.Bulk("r1"), "after", "_\r\n"), "duplicate after", true, 1},
		{"coordinate must be signed scalar", lookup, page("*1\r\n*5\r\n*2\r\n:0\r\n:1\r\n:0\r\n:0\r\n_\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"invalid coordinate", true, 1},
		{"wrong column type", lookup, page("*1\r\n*5\r\n:0\r\n:0\r\n:0\r\n:1\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"invalid value for column text", true, 1},
		{"row count rejected from header", lookup, "%3\r\n$4\r\nrows\r\n*2\r\n", "row array cardinality", true, 1},
		{"rectangular shape", rectangle, testwire.Map("chunks", "*0\r\n", "more", "#t\r\n", "after", "*3\r\n:-1\r\n:0\r\n:0\r\n"),
			`{"chunks":[],"more":true,"after":[-1,0,0]}`, true, 0},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			serverHello := hello
			if tc.statement == rectangle {
				serverHello = strings.Replace(hello, "*2\r\n", "*3\r\n", 1) + testwire.Bulk("area_paging")
			}
			uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
				if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
					return err
				}
				if err := testwire.ExpectLine(r, tc.statement); err != nil {
					return err
				}
				// One write holds the two complete responses (or a malformed
				// lookup prefix). The CLI must still associate them by frame.
				_, err := io.WriteString(conn, testwire.ModelDescribe()+tc.wire)
				return err
			}, serverHello)
			args := []string{"--uri", uri}
			if tc.json {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			exit := cli.Run(append(args, tc.statement), strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if exit != tc.exit || tc.exit == 0 && (out.String() != tc.want+"\n" || failure.Len() != 0) ||
				tc.exit != 0 && (out.Len() != 0 || !strings.Contains(failure.String(), tc.want)) {
				t.Fatal(exit, out.String(), failure.String())
			}
		})
	}
}

func TestUnprojectedBlockRejectsWiderRow(t *testing.T) {
	for _, query := range []string{"GET BLOCK 0 0 FROM world", "GET BLOCK 0 0 FROM world WITH VERSION"} {
		for _, json := range []bool{false, true} {
			row := "*2\r\n:7\r\n:8\r\n"
			if strings.HasSuffix(query, "WITH VERSION") {
				row = "*2\r\n:1\r\n" + row
			}
			uri, done := testwire.Script(t, []string{"DESCRIBE world", query}, []string{testwire.LegacyDescribe(), row})
			args := []string{"--uri", uri}
			if json {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			code := cli.Run(append(args, query), strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code == 0 || out.Len() != 0 || !strings.Contains(failure.String(), "table may have changed") {
				t.Fatal(code, out.String(), failure.String())
			}
		}
	}
}

func TestFoundationReadMetadataWire(t *testing.T) {
	for _, tc := range []struct {
		statement, reply, want string
		exit                   int
	}{
		{"GET BLOCK 0 0 FROM world WITH VERSION WITH SCHEMA", "*4\r\n_\r\n:1\r\n_\r\n%0\r\n", `{"version":null,"schema_version":1,"values":null}`, 0},
		{"GET BLOCK 0 0 FROM world COLUMNS v WITH SCHEMA WITH VERSION", "*3\r\n(18446744073709551615\r\n:1\r\n*2\r\n:7\r\n$9\r\nextension\r\n", `{"version":"18446744073709551615","schema_version":1,"values":{"v":7}}`, 0},
		{"GET AREA 0 0 TO 0 0 FROM world WITH SCHEMA", "*2\r\n:1\r\n*0\r\n", `{"schema_version":1,"entries":[]}`, 0},
		{"GET AREA 0 0 TO 0 0 FROM world WHERE v > 9 WITH SCHEMA", "*2\r\n:1\r\n*0\r\n", `{"schema_version":1,"entries":[]}`, 0},
		{"GET BLOCKS -1 0 TO 1 0 FROM world COLUMNS v WHERE v > 9 WITH SCHEMA", "*2\r\n:1\r\n*0\r\n", `{"schema_version":1,"entries":[]}`, 0},
		{"GET BLOCK 0 0 FROM world WITH SCHEMA", "*2\r\n:2\r\n*1\r\n:7\r\n", "", 2},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"DESCRIBE world", tc.statement}, []string{testwire.LegacyDescribe(), tc.reply})
			var out, failure bytes.Buffer
			got := cli.Run([]string{"--uri", uri, "--json", tc.statement}, strings.NewReader(""), &out, &failure)
			if got != tc.exit || tc.want != "" && out.String() != tc.want+"\n" || tc.exit != 0 && (!strings.Contains(failure.String(), `"code":"SCHEMA_MISMATCH"`) || out.Len() != 0) {
				t.Fatal(got, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
	if got := read.Classify("GET BLOCK 0 0"); got.Kind != read.Other || got.Table != "" {
		t.Fatal("implicit table", got)
	}
}

func TestReadSchemaMismatchWire(t *testing.T) {
	describe := strings.Replace(testwire.ModelDescribe(), testwire.Bulk("version")+":7\r\n", testwire.Bulk("version")+":8\r\n", 1)
	form := testwire.Bulk(string(testwire.ModelForm(t)))
	for _, tc := range []struct{ statement, reply string }{
		{"GET BLOCK -1 2 0 FROM world WITH SCHEMA", "*2\r\n:7\r\n*2\r\n:7\r\n" + testwire.Bulk("")},
		{"GET AREA -1 2 0 TO -1 2 0 FROM world", "*1\r\n*4\r\n:-1\r\n:2\r\n:0\r\n" + form},
		{"GET CHUNK -1 2 0 FROM world", form},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"DESCRIBE world", tc.statement}, []string{describe, tc.reply})
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, "--json", tc.statement}, strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			const diagnostic = `"code":"SCHEMA_MISMATCH","class":"reread","reason":"schema_mismatch","keys":{"actual":7,"current":8,"reason":"schema_mismatch","table":"world"}`
			if code != 2 || out.Len() != 0 || !strings.Contains(failure.String(), diagnostic) {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}

func TestPointListBlockReadsWire(t *testing.T) {
	describe := testwire.Map("table", testwire.Bulk("world"), "version", ":7\r\n",
		"columns", "*2\r\n"+testwire.Column("n", "u8", 1)+testwire.Column("payload", "bytes(2)", 2),
		"chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", testwire.DescribeOptions(1048576),
		"epoch", testwire.Bulk(testwire.Epoch), "revision", ":9\r\n", "dims", ":2\r\n", "chunk_columns", "*0\r\n")
	const one = "GET BLOCKS (0 0) FROM world COLUMNS payload"
	const points = "GET BLOCKS (-1 2), (0 0), (2 0), (-1 2) FROM world COLUMNS payload"
	const row = "*1\r\n$2\r\nAB\r\n"
	const versioned = "*4\r\n*2\r\n:9\r\n" + row + "*2\r\n_\r\n_\r\n*2\r\n:9\r\n_\r\n*2\r\n:9\r\n" + row
	for _, tc := range []struct {
		name, statement, reply, want string
		json                         bool
		exit                         int
	}{
		{"bare", one, "*1\r\n" + row, "[[\"4142\"]]\n", true, 0},
		{"schema", one + " WITH SCHEMA", "*2\r\n:7\r\n*1\r\n" + row, "[7,[[\"4142\"]]]\n", true, 0},
		{"version", points + " WITH VERSION", versioned, "[[9,[\"4142\"]],[null,null],[9,null],[9,[\"4142\"]]]\n", true, 0},
		{"both", points + " WITH SCHEMA WITH VERSION", "*2\r\n:7\r\n" + versioned, "[7,[[9,[\"4142\"]],[null,null],[9,null],[9,[\"4142\"]]]]\n", true, 0},
		{"text", points + " WITH VERSION WITH SCHEMA", "*2\r\n:7\r\n" + versioned, "schema_version = 7\n1) [9, [x'4142']]\n2) [NULL, NULL]\n3) [9, NULL]\n4) [9, [x'4142']]\n", false, 0},
		{"wrong count", one, "*0\r\n", "expected 1 point entries", true, 1},
		{"wrong type", "GET BLOCKS (-1 2), (0 0) FROM world COLUMNS payload", "*2\r\n" + row + "*1\r\n:9\r\n", "invalid value for column payload", false, 1},
		{"wrong version envelope", one + " WITH VERSION", "*1\r\n" + row, "point 1 needs a version and row", true, 1},
		{"different schema", one + " WITH SCHEMA", "*2\r\n:8\r\n*1\r\n" + row, `"code":"SCHEMA_MISMATCH","class":"reread"`, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"DESCRIBE world", tc.statement}, []string{describe, tc.reply})
			var out, failure bytes.Buffer
			args := []string{"--uri", uri}
			if tc.json {
				args = append(args, "--json")
			}
			code := cli.Run(append(args, tc.statement), strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code != tc.exit {
				t.Fatal(code, out.String(), failure.String())
			}
			if code == 0 && (out.String() != tc.want || failure.Len() != 0) ||
				code != 0 && (out.Len() != 0 || !strings.Contains(failure.String(), tc.want)) {
				t.Fatal(out.String(), failure.String())
			}
		})
	}
}
