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
