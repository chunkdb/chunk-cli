package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestApplyReplyWire(t *testing.T) {
	const payload = ">3\r\n$8\r\nprogress\r\n$32\r\n" + watchEpoch + "\r\n:8\r\n"
	file := migrationFile(t, payload)
	for _, tc := range []struct {
		reply, want string
		json        bool
	}{
		{"+applied\r\n", "applied\n", false},
		{"+skipped\r\n", "\"skipped\"\n", true},
		{"+OK\r\n", "", true},
	} {
		// Each bulk body is the original push, including its final CRLF.
		lines := strings.Split(payload, "\r\n")
		commands := append([]string{"APPLY $1", fmt.Sprintf("$%d", len(payload))}, lines...)
		replies := make([]string, len(commands))
		replies[len(replies)-1] = tc.reply
		uri, done := fakeMigrationServer(t, commands, replies)
		args := []string{"--uri", uri, "--in", file}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "APPLY $1"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if stdout.String() != tc.want || tc.want != "" && (code != 0 || stderr.Len() != 0) ||
			tc.want == "" && (code != 1 || !strings.Contains(stderr.String(), "APPLY: expected applied or skipped")) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestBudgetErrorWire(t *testing.T) {
	for _, tc := range []struct {
		wire, want, class string
		code              int
	}{
		{"DISK_FULL reason=min_free_disk available=4 limit=9007199254740992", `"available":4,"limit":"9007199254740992"`, "backoff", 4},
		{"DISK_FULL reason=max_disk_bytes table=world used=5 limit=4", `"limit":4,"reason":"max_disk_bytes","table":"world","used":5`, "backoff", 4},
		{"DISK_FULL reason=disk_full", `"reason":"disk_full"`, "backoff", 4},
		{"BUSY reason=reply_budget", `"reason":"reply_budget"`, "backoff", 4},
		{"BUSY reason=input_budget", `"reason":"input_budget"`, "backoff", 4},
		{"BUSY reason=large_chunk_cache_full", `"reason":"large_chunk_cache_full"`, "backoff", 4},
		{"CONFLICT reason=history_limit", `"reason":"history_limit"`, "rerun", 3},
	} {
		for _, json := range []bool{false, true} {
			uri, done := fakeMigrationServer(t, []string{"SET BLOCK 0 0 IN world n = 1"}, []string{"-ERR " + tc.wire + " refused\r\n"})
			args := []string{"--uri", uri}
			if json {
				args = append(args, "--json")
			}
			var stdout, stderr bytes.Buffer
			code := run(append(args, "SET BLOCK 0 0 IN world n = 1"), strings.NewReader(""), &stdout, &stderr)
			waitSlotServer(t, done)
			if code != tc.code || stdout.Len() != 0 || json && (!strings.Contains(stderr.String(), tc.want) ||
				!strings.Contains(stderr.String(), `"class":"`+tc.class+`"`)) || !json && (!strings.HasSuffix(stderr.String(), " refused\n") ||
				!strings.Contains(stderr.String(), "reason=")) {
				t.Fatal(code, stdout.String(), stderr.String())
			}
		}
	}
}

func TestFrozenStatusWire(t *testing.T) {
	flags := []string{"enabled", "*0\r\n", "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n"}
	reason := "its slots' durable frontier stopped because storage failed"
	table := watchWireMap(append([]string{"name", watchWireBulk("world"), "state", watchWireBulk("frozen"), "reason", watchWireBulk(reason)}, flags...)...)
	wire := watchWireMap("directory", watchWireMap(flags...), "tables", "*1\r\n"+table, "activation_pending", "#f\r\n")
	for _, json := range []bool{false, true} {
		uri, done := fakeMigrationServer(t, []string{"SHOW STATUS"}, []string{wire})
		args := []string{"--uri", uri}
		want := "state = frozen\n    reason = " + reason
		if json {
			args = append(args, "--json")
			want = `"state":"frozen","reason":"` + reason + `"`
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "SHOW STATUS"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if code != 0 || !strings.Contains(stdout.String(), want) || stderr.Len() != 0 {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestMultiAreaSlotWire(t *testing.T) {
	const null = "_\r\n"
	const first = "*4\r\n:-1\r\n:0\r\n:0\r\n:0\r\n"
	const second = "*4\r\n:3\r\n:3\r\n:3\r\n:3\r\n"
	for _, tc := range []struct {
		json  bool
		areas string
		want  string
		exit  int
	}{
		{false, first + second, "area = NULL\n    areas:\n      1) [-1, 0, 0, 0]\n      2) [3, 3, 3, 3]", 0},
		{true, first + second, `"area":null,"areas":[[-1,0,0,0],[3,3,3,3]]`, 0},
		{true, first + "*2\r\n:3\r\n:3\r\n", "invalid", 1},
		{false, second + first, "unordered area bounds", 1},
	} {
		filters := watchWireMap("area", null, "areas", "*2\r\n"+tc.areas, "column_ids", null, "columns", null,
			"no_before", "#f\r\n", "chunks", "#f\r\n")
		slot := watchWireMap("table", watchWireBulk("world"), "name", watchWireBulk("consumer"), "epoch", watchWireBulk(watchEpoch),
			"acked", ":0\r\n", "retained_bytes", ":0\r\n", "lost", "#f\r\n", "filters", filters)
		uri, done := fakeMigrationServer(t, []string{"SHOW SLOTS ON world"}, []string{"*1\r\n" + slot})
		args := []string{"--uri", uri}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "SHOW SLOTS ON world"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if code != tc.exit || code == 0 && (!strings.Contains(stdout.String(), tc.want) || stderr.Len() != 0) ||
			code != 0 && (!strings.Contains(stderr.String(), tc.want) || stdout.Len() != 0) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestWatchAreaReplacementWire(t *testing.T) {
	const old = "WATCH world AREA 0 0 TO 0 0"
	const first = "WATCH AREA 0 0 0 TO 0 0 0"
	const second = "WATCH AREA -1 0 TO 0 0, AREA 5 0 TO 5 0"
	for _, json := range []bool{false, true} {
		uri, done := fakeWatchServer(t, old, func(conn net.Conn, r *bufio.Reader) error {
			position := func(revision string) string {
				return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", revision+"\r\n")
			}
			if _, err := io.WriteString(conn, position(":1")); err != nil {
				return err
			}
			if err := expectSlotLine(r, first); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, "-ERR INVALID_ARGUMENT axes differ\r\n"); err != nil {
				return err
			}
			if err := expectSlotLine(r, second); err != nil {
				return err
			}
			_, err := io.WriteString(conn, fixtureProgressWire(2)+position(":2")+fixtureProgressWire(3))
			return err
		})
		var stdout, stderr bytes.Buffer
		opts, err := parseWatchArgs([]string{"world", "--area", "0,0,0,0", "--area-input", "--no-reconnect"}, json)
		if err != nil {
			t.Fatal(err)
		}
		err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, opts,
			console{in: strings.NewReader(first + "\n" + second + "\n"), out: &stderr}, &stdout)
		waitSlotServer(t, done)
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		before, area, after := "progress "+watchEpoch+":2", "area "+watchEpoch+":2", "progress "+watchEpoch+":3"
		if json {
			before = `{"type":"progress","position":{"epoch":"` + watchEpoch + `","revision":2}}`
			area = `{"type":"area","position":{"epoch":"` + watchEpoch + `","revision":2}}`
			after = `{"type":"progress","position":{"epoch":"` + watchEpoch + `","revision":3}}`
		}
		if !errors.Is(err, io.EOF) || !strings.Contains(stderr.String(), "INVALID_ARGUMENT") ||
			len(lines) != 4 || lines[1] != before || lines[2] != area || lines[3] != after {
			t.Fatal(err, stdout.String(), stderr.String())
		}
	}
}

func TestPublishReplyForms(t *testing.T) {
	for _, statement := range []string{
		"SET BLOCK 0 0 IN world n = 1 RETURNING NEW n PUBLISH 'events' $1",
		"DELETE BLOCK 0 0 FROM world RETURNING OLD n PUBLISH 'events' x'00'",
	} {
		info := classify(statement)
		if info.kind != statementReturning || strings.Join(info.columns, ",") != "n" {
			t.Fatal(statement, info)
		}
	}
	for _, statement := range []string{
		"SET CHUNK -1 0 IN world COLUMNS n $1 IF ABSENT PUBLISH 'events' $2",
		"SET CHUNK -1 0 IN world COLUMNS n $1PUBLISH'events'$2",
	} {
		if shape, ok := rawChunkShapeOf(statement); !ok || shape.table != "world" || strings.Join(shape.columns, ",") != "n" {
			t.Fatal(statement, shape, ok)
		}
	}
}

func TestWatchMessagesWire(t *testing.T) {
	change := strings.Replace(slotWireChange(1), ">7\r\n", ">11\r\n", 1) + "_\r\n_\r\n*0\r\n"
	chunks := strings.Replace(foundationChunksPush(2), ">9\r\n", ">10\r\n", 1)
	messages := "*1\r\n*2\r\n" + watchWireBulk("inventory.changed") + watchWireBulk("\x00\xff")
	for _, tc := range []struct {
		json, valid bool
		pushes      string
	}{
		{false, true, change + messages + chunks + messages},
		{true, true, change + messages + chunks + messages},
		{false, false, change + "*1\r\n*2\r\n" + watchWireBulk("Bad") + "_\r\n"},
		{true, false, change + "_\r\n"},
		{true, false, chunks + "%0\r\n"},
	} {
		uri, done := fakeWatchServer(t, "WATCH world", func(conn net.Conn, _ *bufio.Reader) error {
			_, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+tc.pushes)
			return err
		})
		var stdout bytes.Buffer
		err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second},
			watchOptions{table: "world", statement: "WATCH world", json: tc.json, noReconnect: true}, console{}, &stdout)
		waitSlotServer(t, done)
		want := "  message inventory.changed: x'00ff'\n"
		if tc.json {
			want = `"messages":[{"channel":"inventory.changed","message":"00ff"}]`
		}
		if tc.valid {
			if !errors.Is(err, io.EOF) || strings.Count(stdout.String(), want) != 2 {
				t.Fatal(err, stdout.String())
			}
		} else if err == nil || !strings.Contains(err.Error(), "invalid message") || strings.Count(stdout.String(), "\n") != 1 {
			t.Fatal(err, stdout.String())
		}
	}
}

func TestInvalidWatchAreaControls(t *testing.T) {
	for _, line := range []string{"UNWATCH", "WATCH AREA", "WATCH AREA 1 0 TO 0 0", "WATCH AREA 0 0 TO 0 0, AREA 0 0 0 TO 0 0 0", "WATCH AREA 0 0 TO 0 0 CHUNKS",
		"WATCH AREA 0 0 TO 0 0" + strings.Repeat(", AREA 0 0 TO 0 0", 64)} {
		if _, err := parseWatchAreaCommand(line); err == nil {
			t.Fatal("accepted", line)
		}
	}
	if _, err := parseWatchArgs([]string{"world", "--slot", "s", "--area-input"}, false); err == nil {
		t.Fatal("accepted area controls on a slot")
	}
}
