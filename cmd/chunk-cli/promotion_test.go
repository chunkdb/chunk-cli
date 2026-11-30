package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPromoteTableWire(t *testing.T) {
	const statement = "PROMOTE TABLE world"
	reply := func(epoch, fork string, extension ...string) string {
		return watchWireMap(append([]string{
			"table", watchWireBulk("world"), "epoch", watchWireBulk(epoch),
			"parent_epoch", watchWireBulk(watchEpoch), "fork_revision", fork,
		}, extension...)...)
	}
	checkAdminReply(t, statement, reply(successorEpoch, "(18446744073709551615\r\n", "future", "*0\r\n"),
		"parent_epoch = "+watchEpoch+"\nfork_revision = 18446744073709551615",
		`"parent_epoch":"`+watchEpoch+`","fork_revision":"18446744073709551615","future":[]`)
	checkBadAdminReply(t, statement, reply(successorEpoch, "_\r\n"), "invalid or missing fork_revision")
	checkBadAdminReply(t, statement, reply("bad", ":2\r\n"), "invalid or missing epoch")
	uri, done := fakeMigrationServer(t, []string{statement}, []string{"-ERR OUTCOME_UNKNOWN stage=table_promotion table=world publication uncertain\r\n"})
	var out, failure bytes.Buffer
	exit := run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if exit != 5 || out.Len() != 0 || !strings.Contains(failure.String(), `"stage":"table_promotion"`) {
		t.Fatal(exit, out.String(), failure.String())
	}
	checkAdminReply(t, "SHOW STATUS", worldStatus("ok", "follower", watchEpoch).reply,
		"role = follower", `"role":"follower","epoch":"`+watchEpoch+`"`)
	checkBadAdminReply(t, "SHOW STATUS", worldStatus("ok", "primary", "bad").reply, "invalid table epoch")
}
