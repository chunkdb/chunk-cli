package chunkclient

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestManagedGroupProtocol(t *testing.T) {
	b := foundationBulk
	yes, no := Value{Kind: KindBool, Bool: true}, Value{Kind: KindBool}
	empty := Value{Kind: KindArray}
	for _, state := range []Value{
		foundationMap(b("state"), b("standalone"), b("future"), empty),
		foundationMap(b("state"), b("waiting"), b("writes_fenced"), yes, b("reason"), b("no_group"), b("member_id"), b("db-1"), b("detail"), b("x")),
		foundationMap(b("state"), b("joining"), b("reason"), b("name_in_use")),
		foundationMap(b("state"), b("later_state"), b("writes_fenced"), no),
	} {
		group, err := ParseReplicationGroup(state)
		if err != nil || group.Serving() || group.State != "standalone" && !group.WritesFenced {
			t.Fatal(group, err)
		}
		if group.State == "waiting" && (group.Reason != "no_group" || group.MemberID != "db-1") {
			t.Fatal(group)
		}
	}
	id, endpoint, identity := b("node-1"), b("chunks://[::1]:4242/"), b(strings.Repeat("d", 32))
	voter := foundationMap(b("member_id"), id, b("identity"), identity, b("endpoint"), endpoint)
	voters := Value{Kind: KindArray, Items: []Value{voter}}
	maximum := Value{Kind: KindBigNumber, Text: "18446744073709551615"}
	fields := []Value{
		b("state"), b("bootstrapped"), b("group_id"), b(strings.Repeat("a", 32)), b("member_id"), id,
		b("identity"), identity, b("genesis"), b(strings.Repeat("c", 64)), b("configuration_index"), maximum,
		b("writes_fenced"), no, b("term"), maximum,
		b("role"), b("leader"), b("leader_id"), id, b("leader_endpoint"), endpoint, b("future"), yes,
	}
	metadata := foundationMap(b("role"), b("unknown"), b("read_only"), yes, b("group"), foundationMap(fields...))
	var info ServerInfo
	if err := parseHelloExtensions(foundationMap(b("replication"), metadata), &info); err != nil {
		t.Fatal(err)
	}
	g := info.Replication.Group
	if g == nil || !g.Serving() || g.Term != math.MaxUint64 || g.ConfigurationIndex != math.MaxUint64 || g.Identity != string(identity.Bulk) || g.LeaderEndpoint.Host != "::1" {
		t.Fatal(g)
	}
	fields = append(fields, b("voters"), voters, b("commit_term"), maximum, b("commit_index"), maximum)
	if group, err := ParseReplicationGroup(foundationMap(fields...)); err != nil || group.ReplicationGroup != *g {
		t.Fatal(group, err)
	}
	// Earlier servers sent more fields. They mean nothing to this client.
	want, _ := ParseReplicationGroup(foundationMap(fields...))
	older := append(slices.Clone(fields), b("elections_fenced"), no, b("mode"), b("synchronous"), b("sync_writes"), yes)
	if group, err := ParseReplicationGroup(foundationMap(older...)); err != nil || !reflect.DeepEqual(group, want) {
		t.Fatal(group, err)
	}
	for name, bad := range map[string]Value{
		"term": b("1"), "leader_id": b("foreign"), "role": b("learner"),
		"writes_fenced": b("false"), "group_id": b("bad"), "identity": b(strings.Repeat("0", 32)), "configuration_index": b("1"), "genesis": b("bad"), "member_id": b("-"),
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

func TestReplicationGroupStates(t *testing.T) {
	b := foundationBulk
	fence := Value{Kind: KindBool, Bool: true}
	member := b("node_a")
	id, identity := b(strings.Repeat("a", 32)), b(strings.Repeat("d", 32))
	digest := b(strings.Repeat("b", 64))
	voter := foundationMap(b("member_id"), member, b("identity"), identity, b("endpoint"), b("chunks://a.example:4242/"))
	for _, state := range []string{"standalone", "waiting", "bootstrapped"} {
		fields := []Value{b("state"), b(state)}
		replication := []Value{b("role"), b("unknown"), b("read_only"), fence}
		voters := Value{Kind: KindArray}
		if state != "standalone" {
			fields = append(fields, b("writes_fenced"), fence)
			if state == "bootstrapped" {
				fields = append(fields, b("group_id"), id, b("member_id"), member, b("identity"), identity, b("genesis"), digest, b("configuration_index"), Value{Kind: KindInteger, Text: "1"})
				voters.Items = []Value{voter}
			}
			replication = append(replication, b("group"), foundationMap(fields...))
			fields = append(fields, b("voters"), voters)
		}
		var info ServerInfo
		if err := parseHelloExtensions(foundationMap(b("replication"), foundationMap(replication...)), &info); err != nil {
			t.Fatal(err)
		}
		status, err := ParseReplicationGroup(foundationMap(fields...))
		if err != nil || status.State != state || status.Commit != nil {
			t.Fatal(status, err)
		}
		group := info.Replication.Group
		if state == "standalone" {
			if group != nil {
				t.Fatal(group)
			}
			continue
		}
		if group == nil || *group != status.ReplicationGroup || !group.WritesFenced {
			t.Fatal(group, status)
		}
		if state == "bootstrapped" {
			if _, err := ParseReplicationGroup(foundationMap(append(fields[:len(fields)-1], Value{Kind: KindArray})...)); err == nil {
				t.Fatal("accepted a bootstrapped group without voters")
			}
			fields[len(fields)-1] = voters
			if group.MemberID != "node_a" || len(status.Voters) != 1 || status.Voters[0] != (ReplicationMember{MemberID: "node_a", Identity: string(identity.Bulk), Endpoint: "chunks://a.example:4242/"}) {
				t.Fatal(status)
			}
			maximum := Value{Kind: KindBigNumber, Text: "18446744073709551615"}
			fields = append(fields, b("commit_term"), maximum, b("commit_index"), maximum)
			status, err = ParseReplicationGroup(foundationMap(fields...))
			if err != nil || status.Commit == nil || status.Commit.Term != math.MaxUint64 || status.Commit.Index != math.MaxUint64 {
				t.Fatal(status, err)
			}
			for _, bad := range [][]Value{fields[:len(fields)-2], append(fields, b("commit_term"), maximum)} {
				if _, err := ParseReplicationGroup(foundationMap(bad...)); err == nil {
					t.Fatal("accepted incomplete or duplicate commit fields")
				}
			}
		}
	}
}

func TestReplicationGroupMemberSets(t *testing.T) {
	b := foundationBulk
	fence := Value{Kind: KindBool, Bool: true}
	one := Value{Kind: KindInteger, Text: "1"}
	identity := func(id string) string { return strings.Repeat("0", 31) + id }
	member := func(id string) Value {
		return foundationMap(b("member_id"), b(id), b("identity"), b(identity(id)), b("endpoint"), b("chunks://"+id+".example:4242/"))
	}
	set := func(ids ...string) Value {
		list := Value{Kind: KindArray}
		for _, id := range ids {
			list.Items = append(list.Items, member(id))
		}
		return list
	}
	replacement := func(replaces string) Value {
		return foundationMap(b("member_id"), b("c"), b("identity"), b(strings.Repeat("e", 32)), b("endpoint"), b("chunks://c.example:4242/"), b("replaces"), b(replaces))
	}
	status := func(role string, voters, incoming, learners Value) Value {
		return foundationMap(b("state"), b("bootstrapped"), b("writes_fenced"), fence,
			b("group_id"), b(strings.Repeat("a", 32)), b("member_id"), b("d"), b("identity"), b(identity("d")), b("genesis"), b(strings.Repeat("b", 64)),
			b("configuration_index"), one, b("term"), one, b("role"), b(role), b("leader_id"), b("a"),
			b("leader_endpoint"), b("chunks://a.example:4242/"), b("voted_for"), b(""), b("last_term"), one, b("last_index"), one,
			b("applied_index"), one, b("commit_term"), one, b("commit_index"), one,
			b("voters"), voters, b("incoming_voters"), incoming, b("learners"), learners)
	}
	asks := func(id, digit string) Value {
		return foundationMap(b("member_id"), b(id), b("identity"), b(identity(digit)), b("endpoint"), b("chunks://"+id+".example:4242/"))
	}
	asking := func(servers ...Value) Value {
		reply := status("leader", set("a", "d"), set(), set())
		for i, entry := range reply.Map {
			if string(entry.Key.Bulk) == "leader_id" {
				reply.Map[i].Value = b("d")
			}
		}
		reply.Map = append(reply.Map, MapEntry{Key: b("joining"), Value: Value{Kind: KindArray, Items: servers}})
		return reply
	}
	for name, tc := range map[string]struct {
		reply Value
		valid bool
	}{
		"learner":             {status("learner", set("a", "b"), set(), set("d")), true},
		"joint":               {status("follower", set("a", "b"), set("a", "b", "d"), set()), true},
		"removed":             {status("removed", set("a", "b"), set(), set()), true},
		"replacement":         {status("learner", set("a", "c"), set(), Value{Kind: KindArray, Items: []Value{replacement(identity("c")), member("d")}}), true},
		"shared name":         {status("follower", Value{Kind: KindArray, Items: []Value{member("c"), replacement(identity("c")), member("d")}}, set(), set()), true},
		"bad replaces":        {status("follower", Value{Kind: KindArray, Items: []Value{replacement("c"), member("d")}}, set(), set()), false},
		"replaces itself":     {status("follower", Value{Kind: KindArray, Items: []Value{replacement(strings.Repeat("e", 32)), member("d")}}, set(), set()), false},
		"repeated identity":   {status("follower", set("c", "c", "d"), set(), set()), false},
		"unlisted follower":   {status("follower", set("a", "b"), set(), set()), false},
		"voting learner":      {status("learner", set("a", "d"), set(), set("d")), false},
		"unordered":           {status("follower", set("d", "a"), set(), set()), false},
		"no committed voters": {status("learner", set(), set(), set("d")), false},
		"joining":             {status("joining", set(), set(), set()), true},
		"later role":          {status("later_role", set("a", "b"), set(), set()), true},
		// The server keeps these by identity, so the names come in any order.
		"joining servers":      {asking(asks("c", "1"), asks("c", "9"), asks("a", "a")), true},
		"repeated asker":       {asking(asks("c", "1"), asks("a", "1")), false},
		"too many":             {status("learner", Value{Kind: KindArray, Items: make([]Value, 65)}, set(), set("d")), false},
		"joint missing fields": {status("follower", set("d"), Value{Kind: KindArray, Items: []Value{foundationMap(b("member_id"), b("a"))}}, set()), false},
	} {
		got, err := ParseReplicationGroup(tc.reply)
		if tc.valid != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "joint" && (err != nil || len(got.Voters) != 2 || len(got.IncomingVoters) != 3 || got.Commit == nil) {
			t.Error(got, err)
		}
		if name == "joining servers" && (err != nil || !slices.Equal([]string{got.Joining[0].Identity, got.Joining[1].Identity, got.Joining[2].Identity},
			[]string{identity("a"), identity("1"), identity("9")})) {
			t.Error(got, err)
		}
		if name == "replacement" && (err != nil || got.Learners[0].Replaces != identity("c") || got.Learners[0].MemberID != got.Voters[1].MemberID) {
			t.Error(got, err)
		}
	}
}
