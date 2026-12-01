package watch

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const endedMemberAck = "-ERR INVALID_ARGUMENT reason=invalid_argument no slot watch is open\r\n"

func TestSlotMemberRebalanceWire(t *testing.T) {
	oldToken, newToken := testwire.Epoch+"-1", testwire.Epoch+"-2"
	oldStart := testwire.MemberStart(":0\r\n", oldToken, "*2\r\n:0\r\n:2\r\n")
	newStart := testwire.MemberStart(":1\r\n", newToken, "*1\r\n:2\r\n")
	boundary := ">3\r\n" + testwire.Bulk("rebalance") + testwire.Bulk(testwire.Epoch) + ":1\r\n"
	uri, done := testwire.ServeWatch(t, testwire.MemberStatement, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, oldStart+testwire.SlotSchema(0)+testwire.SlotChange(1)+testwire.SlotChange(2)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 2 GENERATION '"+oldToken+"'"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, testwire.SlotChange(3)+boundary); err != nil {
			return err
		}
		// The pending third change must not be acknowledged after the
		// terminal push. The same member rejoins without AFTER.
		if err := testwire.ExpectLine(r, testwire.MemberStatement); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, endedMemberAck+newStart+testwire.SlotChange(2)+testwire.SlotChange(4)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 4 GENERATION '"+newToken+"'"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "-ERR TIMEOUT reason=ack_timeout oldest mutation was not acknowledged\r\n")
		return err
	}, testwire.MemberHello())
	watch, err := parseWatchArgs(append(testwire.MemberArgs(), "--ack-every", "2"), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, &out)
	testwire.Wait(t, done)
	if !connect.HasServerReason(err, "TIMEOUT", "ack_timeout") {
		t.Fatal(err, out.String())
	}
	var starts, rebalances, revisions []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		event, kind, position, err := testwire.WatchEvent(line)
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
	oldToken, newToken := testwire.Epoch+"-1", testwire.Epoch+"-2"
	oldStart := testwire.MemberStart(":0\r\n", oldToken, "*2\r\n:0\r\n:2\r\n")
	newStart := testwire.MemberStart(":0\r\n", newToken, "*1\r\n:2\r\n")
	boundary := ">3\r\n" + testwire.Bulk("rebalance") + testwire.Bulk(testwire.Epoch) + ":0\r\n"
	uri, done := testwire.ServeWatch(t, projected, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, oldStart+testwire.SlotSchema(0)+testwire.SlotChange(1)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 1 GENERATION '"+oldToken+"'"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, boundary); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		describe := strings.Replace(testwire.LegacyDescribe(), testwire.Bulk("v"), testwire.Bulk("renamed"), 1)
		if _, err := io.WriteString(conn, endedMemberAck+describe); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, renamed); err != nil {
			return err
		}
		_, err := io.WriteString(conn, newStart+"-ERR TIMEOUT reason=ack_timeout expired\r\n")
		return err
	}, testwire.MemberHello())
	watch, err := parseWatchArgs(append(testwire.MemberArgs(), "--columns", "v"), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, &out)
	testwire.Wait(t, done)
	if !connect.HasServerReason(err, "TIMEOUT", "ack_timeout") || !strings.Contains(out.String(), `"generation":"`+newToken+`"`) {
		t.Fatal(err, out.String())
	}
}

func TestSlotMemberTransportReconnectUsesNewWriterToken(t *testing.T) {
	hello := testwire.Exchange{Command: "HELLO 3", Reply: testwire.MemberHello()}
	const firstToken = testwire.Epoch + "-1"
	const nextToken = testwire.SuccessorEpoch + "-1"
	first := testwire.MemberStart(":0\r\n", firstToken, "*2\r\n:0\r\n:1\r\n")
	next := testwire.MemberStart(":0\r\n", nextToken, "*2\r\n:0\r\n:1\r\n")
	change := testwire.SlotChange(1)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
		{hello, {Command: testwire.MemberStatement, Reply: first + change}, {Command: "ACK 1 GENERATION '" + firstToken + "'", Reply: ""}},
		{hello, {Command: testwire.MemberStatement, Reply: next + change}, {Command: "ACK 1 GENERATION '" + nextToken + "'", Reply: "-ERR TIMEOUT reason=ack_timeout expired\r\n"}},
	})
	watch, err := parseWatchArgs(testwire.MemberArgs(), true)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, &out)
	testwire.Wait(t, done)
	if !connect.HasServerReason(err, "TIMEOUT", "ack_timeout") || strings.Count(out.String(), `"type":"change"`) != 2 ||
		!strings.Contains(out.String(), `"generation":"`+nextToken+`"`) {
		t.Fatal(err, out.String())
	}
}

func TestSlotMemberFlags(t *testing.T) {
	for _, args := range [][]string{
		{"world", "--member", "m", "--ack-timeout-ms", "1"},
		{"world", "--slot", "s", "--member", "m"},
		{"world", "--slot", "s", "--member", "m", "--ack-timeout-ms", "2147483648"},
		append(testwire.MemberArgs(), "--member", ""),
		append(testwire.MemberArgs(), "--member", "bad'name"),
		append(testwire.MemberArgs(), "--partition", "0"),
		append(testwire.MemberArgs(), "--after", testwire.Epoch+":1"),
		append(testwire.MemberArgs(), "--takeover"),
	} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
