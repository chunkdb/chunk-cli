package main

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
)

const projectedBlockLookup = "GET BLOCKS FROM world WHERE (n >= 1 AND n < 3) LIMIT 1 COLUMNS text, n"
const rectangularBlockPage = "GET BLOCKS -1 0 0 TO 1 0 0 FROM world COLUMNS n WHERE n = 1 ALLOW SCAN LIMIT 1"

func TestBlockValueLookupWire(t *testing.T) {
	hello := strings.Replace(admissionHello(), "%8\r\n", "%9\r\n", 1) +
		watchWireBulk("features") + "*2\r\n" + watchWireBulk("block_value_lookup") + watchWireBulk("future_feature")
	page := func(rows, more, after string) string {
		return watchWireMap("rows", rows, "more", more, "after", after)
	}
	const lookup = projectedBlockLookup
	const resume = "GET BLOCKS FROM world COLUMNS text, n WHERE n = 1 AFTER 'r1' ALLOW SCAN"
	const rectangle = rectangularBlockPage
	const scannedRow = "*1\r\n*5\r\n:-9007199254740992\r\n:2\r\n:0\r\n"
	projected := scannedRow + watchWireBulk("wet") + ":2\r\n"
	extended := strings.Replace(projected, "*5\r\n", "*6\r\n", 1) + "%0\r\n"
	testCases := []struct {
		name, statement, wire, want string
		json                        bool
		exit                        int
	}{
		{"3D projected JSON", lookup, page(projected, "#t\r\n", watchWireBulk("r1")),
			`{"rows":[["-9007199254740992",2,0,"wet",2]],"more":true,"after":"r1"}`, true, 0},
		{"3D projected text", lookup, page("*1\r\n*5\r\n:-3\r\n:2\r\n:0\r\n_\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"1) [-3, 2, 0, NULL, 2]\nmore = false\nafter = NULL", false, 0},
		{"trailing row field", lookup, page(extended, "#f\r\n", "_\r\n"),
			`{"rows":[["-9007199254740992",2,0,"wet",2]],"more":false,"after":null}`, true, 0},
		{"scan continuation", resume, page("*0\r\n", "#t\r\n", watchWireBulk("r2")), `{"rows":[],"more":true,"after":"r2"}`, true, 0},
		{"future map key", resume, strings.Replace(page("*0\r\n", "#f\r\n", "_\r\n"), "%3\r\n", "%4\r\n", 1) + watchWireBulk("future") + "#t\r\n",
			`{"rows":[],"more":false,"after":null,"future":true}`, true, 0},
		{"scan refused", lookup, "-ERR INVALID_ARGUMENT reason=no_index columns=n scan needs ALLOW SCAN\r\n", `"reason":"no_index"`, true, 1},
		{"cursor missing", lookup, page("*0\r\n", "#t\r\n", "_\r\n"), "invalid rows, more or after", true, 1},
		{"duplicate rows", lookup, watchWireMap("rows", "*0\r\n", "more", "#f\r\n", "after", "_\r\n", "rows", "*0\r\n"), "duplicate rows", true, 1},
		{"duplicate more", lookup, watchWireMap("rows", "*0\r\n", "more", "#f\r\n", "after", "_\r\n", "more", "#t\r\n"), "duplicate more", true, 1},
		{"duplicate after", lookup, watchWireMap("rows", "*0\r\n", "more", "#t\r\n", "after", watchWireBulk("r1"), "after", "_\r\n"), "duplicate after", true, 1},
		{"coordinate must be signed scalar", lookup, page("*1\r\n*5\r\n*2\r\n:0\r\n:1\r\n:0\r\n:0\r\n_\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"invalid coordinate", true, 1},
		{"wrong column type", lookup, page("*1\r\n*5\r\n:0\r\n:0\r\n:0\r\n:1\r\n:2\r\n", "#f\r\n", "_\r\n"),
			"invalid value for column text", true, 1},
		{"row count rejected from header", lookup, "%3\r\n$4\r\nrows\r\n*2\r\n", "row array cardinality", true, 1},
		{"rectangular shape", rectangle, watchWireMap("chunks", "*0\r\n", "more", "#t\r\n", "after", "*3\r\n:-1\r\n:0\r\n:0\r\n"),
			`{"chunks":[],"more":true,"after":[-1,0,0]}`, true, 0},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			serverHello := hello
			if tc.statement == rectangle {
				serverHello = strings.Replace(hello, "*2\r\n", "*3\r\n", 1) + watchWireBulk("area_paging")
			}
			uri, done := rawAdmissionServer(t, func(conn net.Conn, r *bufio.Reader) error {
				if err := expectSlotLine(r, "DESCRIBE world"); err != nil {
					return err
				}
				if err := expectSlotLine(r, tc.statement); err != nil {
					return err
				}
				// One write holds the two complete responses (or a malformed
				// lookup prefix). The CLI must still associate them by frame.
				_, err := io.WriteString(conn, modelDescribeWire()+tc.wire)
				return err
			}, serverHello)
			args := []string{"--uri", uri}
			if tc.json {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			exit := run(append(args, tc.statement), strings.NewReader(""), &out, &failure)
			waitSlotServer(t, done)
			if exit != tc.exit || tc.exit == 0 && (out.String() != tc.want+"\n" || failure.Len() != 0) ||
				tc.exit != 0 && (out.Len() != 0 || !strings.Contains(failure.String(), tc.want)) {
				t.Fatal(exit, out.String(), failure.String())
			}
		})
	}
}

func TestBlockLookupHelloOption(t *testing.T) {
	opts, _, err := parseGlobalFlags([]string{"--hello-option", "block_value_lookup=true"}, io.Discard)
	if err != nil || !opts.SessionOptions["block_value_lookup"].Bool {
		t.Fatal(opts.SessionOptions, err)
	}
	if _, _, err := parseGlobalFlags([]string{"--hello-option", "block_value_lookup=1"}, io.Discard); err == nil {
		t.Fatal("accepted a non-boolean block_value_lookup")
	}
	uri, done := retryFixture(t, [][]retryExchange{{{}}})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", uri, "GET BLOCKS FROM world WHERE n = 1"}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "server does not support block_value_lookup") {
		t.Fatal(exit, out.String(), failure.String())
	}
	const helloLine = "HELLO 3 WITH block_value_lookup = true"
	const rectangle = "GET BLOCKS 0 0 0 TO 4095 0 0 FROM world WHERE n = 1"
	hello := strings.Replace(admissionHello(), "%8\r\n", "%10\r\n", 1) +
		watchWireBulk("features") + "*1\r\n" + watchWireBulk("block_value_lookup") +
		watchWireBulk("options") + watchWireMap("block_value_lookup", "#t\r\n")
	uri, done = retryFixture(t, [][]retryExchange{{{helloLine, hello}, {"DESCRIBE world", modelDescribeWire()},
		{rectangle, "-ERR INVALID_ARGUMENT reason=no_index columns=n WHERE needs a usable secondary index or ALLOW SCAN\r\n"}}})
	out.Reset()
	failure.Reset()
	exit = run([]string{"--uri", uri, "--hello-option", "block_value_lookup=true", rectangle}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "reason=no_index") {
		t.Fatal(exit, out.String(), failure.String())
	}
	uri, done = retryFixture(t, [][]retryExchange{{{helloLine, admissionHello()}, {}}})
	out.Reset()
	failure.Reset()
	exit = run([]string{"--uri", uri, "--hello-option", "block_value_lookup=true", rectangle}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if exit != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "did not apply block_value_lookup=true") {
		t.Fatal(exit, out.String(), failure.String())
	}
}
