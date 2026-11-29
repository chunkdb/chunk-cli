package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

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

func TestSlotChannelsWire(t *testing.T) {
	const null = "_\r\n"
	audit := watchWireBulk("_audit")
	orders := watchWireBulk("world.orders")
	filters := func(channels string) string {
		return watchWireMap("area", null, "areas", null, "column_ids", null, "columns", null,
			"no_before", "#f\r\n", "chunks", "#f\r\n", "channels", channels)
	}
	show := func(channels string) string {
		partition := watchWireMap("partition", ":0\r\n", "acked", ":0\r\n", "attached", "#f\r\n", "peer", null, "last_ack_ms", null)
		return "*1\r\n" + watchWireMap("table", watchWireBulk("world"), "name", watchWireBulk("consumer"), "epoch", watchWireBulk(watchEpoch),
			"acked", ":0\r\n", "revision", ":0\r\n", "lag_revisions", ":0\r\n", "retained_bytes", ":0\r\n",
			"attached", "#f\r\n", "peer", null, "last_ack_ms", null, "lost", "#f\r\n", "lost_reason", null,
			"filters", filters(channels), "owner", watchWireBulk("admin"), "partitions", "*1\r\n"+partition)
	}
	const statement = "SHOW SLOTS ON world"
	const jsonChannels = `"channels":["_audit","world.orders"]`
	valid := "*2\r\n" + audit + orders
	checkAdminReply(t, statement, show(valid), "channels = [_audit, world.orders]", jsonChannels)
	checkAdminReply(t, statement, show(null), "channels = NULL", `"channels":null`)
	for _, bad := range []string{"*0\r\n", "*2\r\n" + orders + audit, "*2\r\n" + audit + audit,
		"*1\r\n" + watchWireBulk("Invalid"), "*1\r\n" + null} {
		checkBadAdminReply(t, statement, show(bad), "channel")
	}

	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":1\r\n")
	event := func(revision, name, channels, user, whole string) string {
		change := watchWireMap("kind", watchWireBulk("slot"), "action", watchWireBulk("create"), "name", watchWireBulk(name),
			"table", watchWireBulk("world"), "data", watchWireMap("filters", filters(channels), "owner", watchWireBulk("admin")))
		return ">8\r\n" + watchWireBulk("catalog") + watchWireBulk(watchEpoch) +
			":" + revision + "\r\n:123\r\n" + user + "*1\r\n" + change + null + whole
	}
	snapshot := event("1", "consumer", valid, null, "#t\r\n")
	malformed := event("2", "other", ":0\r\n", watchWireBulk("admin"), "#f\r\n")
	uri, done := fakeMigrationServer(t, []string{"WATCH CATALOG"}, []string{start + snapshot + malformed})
	var out, failure bytes.Buffer
	code := run([]string{"--uri", uri, "watch", "--catalog", "--json"}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if code != 1 || strings.Count(out.String(), "\n") != 2 || !strings.Contains(out.String(), jsonChannels) ||
		!strings.Contains(failure.String(), "invalid channels") {
		t.Fatal(code, out.String(), failure.String())
	}
}
