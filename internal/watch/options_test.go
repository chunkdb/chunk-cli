package watch

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestFoundationWatchFlags(t *testing.T) {
	opts, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--columns", "v", "--no-before", "--chunks", "--takeover", "--ack-timeout-ms", "500"}, false)
	if err != nil || opts.statement != "WATCH world SLOT 'consumer' COLUMNS v NO BEFORE CHUNKS TAKEOVER ACK TIMEOUT 500" {
		t.Fatal(opts, err)
	}
	for _, args := range [][]string{{"world", "--takeover"}, {"world", "--ack-timeout-ms", "1"}, {"world", "--slot", "consumer", "--ack-timeout-ms", "0"}, {"world", "--columns", "v,$1"}} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Fatal("accepted", args)
		}
	}
}

func TestWatchChannelArguments(t *testing.T) {
	args := []string{"world", "--slot", "consumer", "--partition", "0,2", "--channel", "world.orders", "--channel", "_audit"}
	watch, err := parseWatchArgs(args, false)
	if err != nil || watch.statement != "WATCH world SLOT 'consumer' PARTITION 0, 2 CHANNEL 'world.orders', '_audit'" {
		t.Fatal(watch.statement, err)
	}
	for _, bad := range []string{"", "Orders", "9orders", "two names", "a' TAKEOVER", "a,b", strings.Repeat("a", 64)} {
		if _, err := parseWatchArgs([]string{"world", "--channel", bad}, false); err == nil {
			t.Errorf("accepted channel %q", bad)
		}
	}
	for _, args := range [][]string{{"world", "--replication", "--channel", "orders"}, {"--catalog", "--channel", "orders"}} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	args = []string{"world"}
	for i := range 64 {
		args = append(args, "--channel", fmt.Sprintf("_%d", i))
	}
	if _, err := parseWatchArgs(args, false); err != nil {
		t.Fatal(err)
	}
	if _, err := parseWatchArgs(append(args, "--channel", "_0"), false); err == nil {
		t.Fatal("accepted 65 channel names")
	}
}

func TestWatchArguments(t *testing.T) {
	opts, err := parseWatchArgs([]string{"world", "--area", "-2,0,3,4", "--after", testwire.Epoch + ":18446744073709551615", "--json"}, false)
	if err != nil || opts.statement != "WATCH world AREA -2 0 TO 3 4 AFTER "+testwire.Epoch+" 18446744073709551615" || !opts.json {
		t.Fatalf("got %+v, %v", opts, err)
	}
	for _, args := range [][]string{nil, {"bad-name"}, {"world", "--area", "0,0,1"}, {"world", "--area", "1,0,0,0"}, {"world", "--area", "0,2,0,1"}, {"world", "--area", "9223372036854775808,0,0,0"}, {"world", "--after", "abc:1"}, {"world", "--after", testwire.Epoch + ":-1"}, {"world", "--after", testwire.Epoch + ":18446744073709551616"}, {"world", "--wat"}, {"world", "extra"}} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if opts, err := parseWatchArgs([]string{"world"}, true); err != nil || !opts.json {
		t.Fatalf("global --json: %+v %v", opts, err)
	}
}

func TestWatchThreeAxisArea(t *testing.T) {
	opts, err := parseWatchArgs([]string{"space", "--area", "-1,0,+2,3,4,5"}, false)
	if err != nil || opts.statement != "WATCH space AREA -1 0 2 TO 3 4 5" {
		t.Fatalf("got %+v, %v", opts, err)
	}
	opts, err = parseWatchArgs([]string{"space", "--area", "0,0,3,0,0,5"}, false)
	if err != nil || opts.statement != "WATCH space AREA 0 0 3 TO 0 0 5" {
		t.Fatalf("z above x1 and y1: %+v, %v", opts, err)
	}
	for _, area := range []string{"0,0,0,0,0", "0,5,0,0,1,0", "0,0,0,0,0,0,0", "0,0,0,0,0,0,0,0", "0,0,1,0,0,0", "1,0,0,0,0,0", "0,0,0,0,0,x"} {
		if _, err := parseWatchArgs([]string{"space", "--area", area}, false); err == nil {
			t.Errorf("accepted --area %s", area)
		}
	}
	_, err = parseWatchArgs([]string{"space", "--area", "0,0,0,0,0"}, false)
	if err == nil || !strings.Contains(err.Error(), "cx0,cy0,cz0,cx1,cy1,cz1") {
		t.Fatalf("arity error: %v", err)
	}
}

func TestWatchSlotArguments(t *testing.T) {
	opts, err := parseWatchArgs([]string{"world", "--slot", "consumer_1", "--ack-every", "2", "--area", "0,0,1,1", "--after", testwire.Epoch + ":9"}, false)
	if err != nil || opts.statement != "WATCH world SLOT 'consumer_1' AREA 0 0 TO 1 1 AFTER "+testwire.Epoch+" 9" || opts.ackEvery != 2 {
		t.Fatalf("got %+v, %v", opts, err)
	}
	opts, err = parseWatchArgs([]string{"world", "--slot", "consumer"}, false)
	if err != nil || opts.ackEvery != 1 {
		t.Fatalf("default: %+v %v", opts, err)
	}
	for _, args := range [][]string{
		{"world", "--slot", ""}, {"world", "--slot", "UPPER"}, {"world", "--slot", "1bad"},
		{"world", "--slot", "bad'name"}, {"world", "--slot", "bad\nname"}, {"world", "--slot", strings.Repeat("a", 64)},
		{"world", "--ack-every", "1"}, {"world", "--slot", "consumer", "--ack-every", "0"},
		{"world", "--slot", "consumer", "--ack-every", "-1"}, {"world", "--slot", "consumer", "--ack-every", "18446744073709551616"},
	} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func watchPush(kind string, values ...chunkclient.Value) chunkclient.Value {
	return chunkclient.Value{Kind: chunkclient.KindPush, Items: append([]chunkclient.Value{testwire.BulkValue(kind), testwire.BulkValue(testwire.Epoch), testwire.IntValue("9")}, values...)}
}

func TestWatchAckEveryRequiresSlot(t *testing.T) {
	_, err := parseWatchArgs([]string{"world", "--ack-every", "1"}, false)
	if err == nil || err.Error() != "--ack-every requires --slot" {
		t.Fatalf("argument error: %v", err)
	}
}

func TestWatchUsesURIPathTable(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		table string
		want  string
	}{
		{"path table", []string{"--slot", "consumer"}, "world", "WATCH world SLOT 'consumer'"},
		{"path table alone", nil, "world", "WATCH world"},
		{"named table wins", []string{"space", "--no-before"}, "world", "WATCH space NO BEFORE"},
	}
	for _, c := range cases {
		opts, err := parseWatchArgs(withURITable(c.args, c.table), false)
		if err != nil || opts.statement != c.want {
			t.Errorf("%s: got %+v, %v", c.name, opts, err)
		}
	}
	for _, args := range [][]string{nil, {"--slot", "consumer"}} {
		if _, err := parseWatchArgs(withURITable(args, ""), false); err == nil || !strings.Contains(err.Error(), "URI path") {
			t.Errorf("accepted %q without a table: %v", args, err)
		}
	}
}

func TestWatchSeveralAreas(t *testing.T) {
	opts, err := parseWatchArgs([]string{"world", "--area", "0,0,1,1", "--area", "-4,2,-3,+2"}, false)
	if err != nil || opts.statement != "WATCH world AREA 0 0 TO 1 1, AREA -4 2 TO -3 2" {
		t.Fatalf("got %+v, %v", opts, err)
	}
	if _, err := parseWatchArgs([]string{"world", "--area", "0,0,1,1", "--area", "0,0,0,1,1,1"}, false); err == nil || err.Error() != "--area values need the same axes" {
		t.Fatalf("mixed axes: %v", err)
	}
}
