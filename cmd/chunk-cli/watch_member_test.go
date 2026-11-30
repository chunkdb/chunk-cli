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

const memberStatement = "WATCH world SLOT 'workers' MEMBER 'worker_a' ACK TIMEOUT 30000"
const endedMemberAck = "-ERR INVALID_ARGUMENT reason=invalid_argument no slot watch is open\r\n"

func memberStartWire(revision, token, partitions string) string {
	return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", revision,
		"generation", watchWireBulk(token), "partitions", partitions)
}

func memberWatchArgs() []string {
	return []string{"world", "--slot", "workers", "--member", "worker_a", "--ack-timeout-ms", "30000"}
}

func memberHelloWire() string {
	return strings.Replace(admissionHello(), "%8\r\n", "%9\r\n", 1) +
		watchWireBulk("features") + "*2\r\n" + watchWireBulk("slot_members") + watchWireBulk("future_feature")
}

func TestSlotMemberRebalanceWire(t *testing.T) {
	oldToken, newToken := watchEpoch+"-1", watchEpoch+"-2"
	oldStart := memberStartWire(":0\r\n", oldToken, "*2\r\n:0\r\n:2\r\n")
	newStart := memberStartWire(":1\r\n", newToken, "*1\r\n:2\r\n")
	boundary := ">3\r\n" + watchWireBulk("rebalance") + watchWireBulk(watchEpoch) + ":1\r\n"
	uri, done := fakeWatchServer(t, memberStatement, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, oldStart+slotWireSchema(0)+slotWireChange(1)+slotWireChange(2)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "ACK 2 GENERATION '"+oldToken+"'"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, slotWireChange(3)+boundary); err != nil {
			return err
		}
		// The pending third change must not be acknowledged after the
		// terminal push. The same member rejoins without AFTER.
		if err := expectSlotLine(r, memberStatement); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, endedMemberAck+newStart+slotWireChange(2)+slotWireChange(4)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "ACK 4 GENERATION '"+newToken+"'"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "-ERR TIMEOUT reason=ack_timeout oldest mutation was not acknowledged\r\n")
		return err
	}, memberHelloWire())
	watch, err := parseWatchArgs(append(memberWatchArgs(), "--ack-every", "2"), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, &out)
	waitSlotServer(t, done)
	if !hasServerReason(err, "TIMEOUT", "ack_timeout") {
		t.Fatal(err, out.String())
	}
	var starts, rebalances, revisions []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		event, kind, position, err := fixtureJSON(line)
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case "start":
			starts = append(starts, string(event["generation"])+string(event["partitions"]))
		case "rebalance":
			rebalances = append(rebalances, fmt.Sprint(position.Revision))
		case "change":
			revisions = append(revisions, fmt.Sprint(position.Revision))
		}
	}
	if strings.Join(starts, ",") != `"`+oldToken+`"[0,2],"`+newToken+`"[2]` ||
		strings.Join(rebalances, ",") != "1" || strings.Join(revisions, ",") != "1,2,3,2,4" {
		t.Fatal(out.String())
	}
}

func TestProjectedMemberRefreshesOnReturnedSocket(t *testing.T) {
	const projected = "WATCH world SLOT 'workers' MEMBER 'worker_a' COLUMNS v ACK TIMEOUT 30000"
	const renamed = "WATCH world SLOT 'workers' MEMBER 'worker_a' COLUMNS renamed ACK TIMEOUT 30000"
	oldToken, newToken := watchEpoch+"-1", watchEpoch+"-2"
	oldStart := memberStartWire(":0\r\n", oldToken, "*2\r\n:0\r\n:2\r\n")
	newStart := memberStartWire(":0\r\n", newToken, "*1\r\n:2\r\n")
	boundary := ">3\r\n" + watchWireBulk("rebalance") + watchWireBulk(watchEpoch) + ":0\r\n"
	uri, done := fakeWatchServer(t, projected, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, oldStart+slotWireSchema(0)+slotWireChange(1)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "ACK 1 GENERATION '"+oldToken+"'"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, boundary); err != nil {
			return err
		}
		if err := expectSlotLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		describe := strings.Replace(foundationDescribeWire(), watchWireBulk("v"), watchWireBulk("renamed"), 1)
		if _, err := io.WriteString(conn, endedMemberAck+describe); err != nil {
			return err
		}
		if err := expectSlotLine(r, renamed); err != nil {
			return err
		}
		_, err := io.WriteString(conn, newStart+"-ERR TIMEOUT reason=ack_timeout expired\r\n")
		return err
	}, memberHelloWire())
	watch, err := parseWatchArgs(append(memberWatchArgs(), "--columns", "v"), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, &out)
	waitSlotServer(t, done)
	if !hasServerReason(err, "TIMEOUT", "ack_timeout") || !strings.Contains(out.String(), `"generation":"`+newToken+`"`) {
		t.Fatal(err, out.String())
	}
}

func TestSlotMemberStopsAtRebalance(t *testing.T) {
	token := watchEpoch + "-1"
	start := memberStartWire(":4\r\n", token, "*2\r\n:1\r\n:3\r\n")
	// Unknown map fields in the assignment do not change ACK handling.
	start = strings.Replace(start, "%4\r\n", "%5\r\n", 1) + watchWireBulk("future") + "%0\r\n"
	end := ">3\r\n" + watchWireBulk("rebalance") + watchWireBulk(watchEpoch) + ":4\r\n"
	uri, done := fakeWatchServer(t, memberStatement, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, start+end); err != nil {
			return err
		}
		if line, err := r.ReadString('\n'); !errors.Is(err, io.EOF) || line != "" {
			return fmt.Errorf("expected member to close after rebalance, got %q: %v", line, err)
		}
		return nil
	}, memberHelloWire())
	var out, failure bytes.Buffer
	args := append([]string{"--uri", uri, "watch"}, memberWatchArgs()...)
	exit := run(append(args, "--no-reconnect"), strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	want := fmt.Sprintf("start %s:4 generation '%s' partitions [1 3]\nrebalance %s:4\n", watchEpoch, token, watchEpoch)
	if exit != 0 || failure.Len() != 0 || out.String() != want {
		t.Fatal(exit, out.String(), failure.String())
	}
}

func TestSlotMemberTransportReconnectUsesNewWriterToken(t *testing.T) {
	hello := retryExchange{"HELLO 3", memberHelloWire()}
	const firstToken = watchEpoch + "-1"
	const nextToken = successorEpoch + "-1"
	first := memberStartWire(":0\r\n", firstToken, "*2\r\n:0\r\n:1\r\n")
	next := memberStartWire(":0\r\n", nextToken, "*2\r\n:0\r\n:1\r\n")
	change := slotWireChange(1)
	uri, done := retryFixture(t, [][]retryExchange{
		{{"DESCRIBE world", foundationDescribeWire()}},
		{hello, {memberStatement, first + change}, {"ACK 1 GENERATION '" + firstToken + "'", ""}},
		{hello, {memberStatement, next + change}, {"ACK 1 GENERATION '" + nextToken + "'", "-ERR TIMEOUT reason=ack_timeout expired\r\n"}},
	})
	watch, err := parseWatchArgs(memberWatchArgs(), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, &out)
	waitSlotServer(t, done)
	if !hasServerReason(err, "TIMEOUT", "ack_timeout") || strings.Count(out.String(), `"type":"change"`) != 2 ||
		!strings.Contains(out.String(), `"generation":"`+nextToken+`"`) {
		t.Fatal(err, out.String())
	}
}

func TestSlotMemberFlags(t *testing.T) {
	for _, args := range [][]string{
		{"world", "--member", "m", "--ack-timeout-ms", "1"},
		{"world", "--slot", "s", "--member", "m"},
		{"world", "--slot", "s", "--member", "m", "--ack-timeout-ms", "2147483648"},
		append(memberWatchArgs(), "--member", ""),
		append(memberWatchArgs(), "--member", "bad'name"),
		append(memberWatchArgs(), "--partition", "0"),
		append(memberWatchArgs(), "--after", watchEpoch+":1"),
		append(memberWatchArgs(), "--takeover"),
	} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
