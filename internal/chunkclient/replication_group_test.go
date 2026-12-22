package chunkclient

import (
	"math"
	"strings"
	"testing"
)

func TestManagedGroupProtocol(t *testing.T) {
	b := foundationBulk
	yes, no := Value{Kind: KindBool, Bool: true}, Value{Kind: KindBool}
	empty := Value{Kind: KindArray}
	for _, state := range []Value{
		foundationMap(b("state"), b("standalone")),
		foundationMap(b("state"), b("bootstrap_required"), b("writes_fenced"), yes, b("elections_fenced"), yes, b("voters"), empty),
	} {
		if group, err := ParseReplicationGroup(state); err != nil || group.Serving() {
			t.Fatal(group, err)
		}
	}
	id, endpoint := b("node-1"), b("chunks://[::1]:4242/")
	voter := foundationMap(b("member_id"), id, b("endpoint"), endpoint, b("peer_user"), b("peer_a"))
	voters := Value{Kind: KindArray, Items: []Value{voter}}
	maximum := Value{Kind: KindBigNumber, Text: "18446744073709551615"}
	fields := []Value{
		b("state"), b("bootstrapped"), b("group_id"), b(strings.Repeat("a", 32)), b("member_id"), id,
		b("roster_digest"), b(strings.Repeat("b", 64)), b("genesis"), b(strings.Repeat("c", 64)),
		b("writes_fenced"), no, b("elections_fenced"), no, b("term"), maximum,
		b("role"), b("leader"), b("leader_id"), id, b("leader_endpoint"), endpoint, b("future"), yes,
	}
	metadata := foundationMap(b("role"), b("unknown"), b("read_only"), yes, b("group"), foundationMap(fields...))
	var info ServerInfo
	if err := parseHelloExtensions(foundationMap(b("replication"), metadata), &info); err != nil {
		t.Fatal(err)
	}
	g := info.Replication.Group
	if g == nil || !g.Serving() || g.Term != math.MaxUint64 || g.LeaderEndpoint.Host != "::1" {
		t.Fatal(g)
	}
	fields = append(fields, b("voters"), voters, b("commit_term"), maximum, b("commit_index"), maximum)
	if group, err := ParseReplicationGroup(foundationMap(fields...)); err != nil || group != *g {
		t.Fatal(group, err)
	}
	for name, bad := range map[string]Value{
		"term": b("1"), "leader_id": b("foreign"), "role": b("learner"), "elections_fenced": yes,
		"writes_fenced": b("false"), "group_id": b("bad"), "roster_digest": b("bad"), "member_id": b("-"),
		"leader_endpoint": b("chunks://a.example,b.example/"), "commit_index": {Kind: KindInteger, Text: "-1"},
		"voters": {Kind: KindArray, Items: []Value{voter, voter}},
	} {
		status := foundationMap(fields...)
		for i, entry := range status.Map {
			if string(entry.Key.Bulk) == name {
				status.Map[i].Value = bad
			}
		}
		if _, err := ParseReplicationGroup(status); err == nil {
			t.Error("accepted malformed", name)
		}
	}
	for _, invalid := range [][]Value{fields[:len(fields)-2], append(fields, b("term"), maximum), append(fields, b("learners"), voters)} {
		if _, err := ParseReplicationGroup(foundationMap(invalid...)); err == nil {
			t.Error("accepted incomplete or conflicting group status")
		}
	}
}
