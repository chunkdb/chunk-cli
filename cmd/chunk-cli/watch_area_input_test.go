package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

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
