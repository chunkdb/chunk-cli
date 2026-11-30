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

func TestWatchMessagesWire(t *testing.T) {
	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":0\r\n")
	commit := watchWireBulk(watchEpoch) + ":1\r\n:123\r\n_\r\n:1\r\n*0\r\n" + watchWireBulk("\x00\xfe") + "_\r\n"
	change := ">11\r\n" + watchWireBulk("change") + commit + "*0\r\n"
	chunks := ">10\r\n" + watchWireBulk("chunks") + commit
	messages := "*1\r\n*2\r\n" + watchWireBulk("inventory.changed") + watchWireBulk("\x00\xff")
	for _, tc := range []struct {
		name, statement, push string
		json, valid           bool
	}{
		{"change text", "WATCH world", change + messages, false, true},
		{"change JSON", "WATCH world", change + messages, true, true},
		{"chunks text", "WATCH world CHUNKS", chunks + messages, false, true},
		{"chunks JSON", "WATCH world CHUNKS", chunks + messages, true, true},
		{"invalid pair", "WATCH world", change + "*1\r\n*2\r\n" + watchWireBulk("Bad") + "_\r\n", false, false},
		{"null messages", "WATCH world", change + "_\r\n", true, false},
		{"map messages", "WATCH world CHUNKS", chunks + "%0\r\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := fakeWatchServer(t, tc.statement, func(conn net.Conn, _ *bufio.Reader) error {
				_, err := io.WriteString(conn, start+tc.push)
				return err
			})
			var stdout bytes.Buffer
			err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second},
				watchOptions{table: "world", statement: tc.statement, json: tc.json, noReconnect: true}, console{}, &stdout)
			waitSlotServer(t, done)
			want := "  message inventory.changed: x'00ff'\n"
			if tc.valid && !tc.json && !strings.Contains(stdout.String(), "  tag = x'00fe'\n") {
				t.Fatal(stdout.String())
			}
			if tc.json {
				want = `"messages":[{"channel":"inventory.changed","message":"00ff"}]`
				if tc.valid && !strings.Contains(stdout.String(), `"tag":"00fe","txn":null`) {
					t.Fatal(stdout.String())
				}
			}
			if tc.valid {
				if !errors.Is(err, io.EOF) || strings.Count(stdout.String(), want) != 1 {
					t.Fatal(err, stdout.String())
				}
			} else if err == nil || !strings.Contains(err.Error(), "invalid message") || strings.Count(stdout.String(), "\n") != 1 {
				t.Fatal(err, stdout.String())
			}
		})
	}
	t.Run("slot acknowledgement", func(t *testing.T) {
		uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
			if _, err := io.WriteString(conn, start+change+messages); err != nil {
				return err
			}
			return expectSlotLine(r, "ACK 1")
		})
		var out bytes.Buffer
		err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watchOptions{
			table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: true, noReconnect: true,
		}, console{}, &out)
		waitSlotServer(t, done)
		if !errors.Is(err, io.EOF) || !strings.Contains(out.String(), `"messages":[{"channel":"inventory.changed","message":"00ff"}]`) {
			t.Fatal(err, out.String())
		}
	})
	t.Run("slot output failure", func(t *testing.T) {
		uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
			if _, err := io.WriteString(conn, start+change+messages); err != nil {
				return err
			}
			if line, err := r.ReadString('\n'); line != "" || !errors.Is(err, io.EOF) {
				return fmt.Errorf("unexpected slot write after output failure: %q, %v", line, err)
			}
			return nil
		})
		out := &slotOutput{failType: "change"}
		err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watchOptions{
			table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: true, noReconnect: true,
		}, console{}, out)
		waitSlotServer(t, done)
		if err == nil || err.Error() != "output failed" || strings.Contains(out.String(), `"messages"`) {
			t.Fatal(err, out.String())
		}
	})
}
