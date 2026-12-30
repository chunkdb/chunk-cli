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

// A learner says whether it wants a vote, except on an earlier server.
func TestReplicationGroupWantsVote(t *testing.T) {
	yes, no := true, false
	b := foundationBulk
	parse := func(wants ...Value) (*ReplicationGroupStatus, error) {
		member := func(id string, extra ...Value) Value {
			return foundationMap(append([]Value{b("member_id"), b(id), b("identity"), b(strings.Repeat(id, 32)), b("endpoint"), b("chunks://" + id + ".example/")}, extra...)...)
		}
		return ParseReplicationGroup(foundationMap(b("state"), b("bootstrapped"), b("writes_fenced"), Value{Kind: KindBool, Bool: true}, b("group_id"), b(strings.Repeat("a", 32)),
			b("member_id"), b("a"), b("identity"), b(strings.Repeat("a", 32)), b("genesis"), b(strings.Repeat("b", 64)), b("configuration_index"), Value{Kind: KindInteger, Text: "7"},
			b("voters"), Value{Kind: KindArray, Items: []Value{member("a")}}, b("learners"), Value{Kind: KindArray, Items: []Value{member("c", wants...)}}))
	}
	for _, tc := range []struct {
		wants []Value
		want  *bool
	}{{nil, nil}, {[]Value{b("wants_vote"), {Kind: KindBool, Bool: true}}, &yes}, {[]Value{b("wants_vote"), {Kind: KindBool}}, &no}} {
		group, err := parse(tc.wants...)
		if err != nil || !reflect.DeepEqual(group.Learners[0].WantsVote, tc.want) || group.Voters[0].WantsVote != nil {
			t.Fatal(group, err)
		}
	}
	if _, err := parse(b("wants_vote"), b("yes")); err == nil {
		t.Fatal("accepted a wish as text")
	}
}

func TestReplicationCopy(t *testing.T) {
	b := foundationBulk
	number := func(text string) Value { return Value{Kind: KindInteger, Text: text} }
	null := Value{Kind: KindNull}
	fields := func(state string, total Value) Value {
		return foundationMap(b("state"), b(state), b("bytes"), number("734003200"), b("total_bytes"), total, b("files"), number("812"), b("total_files"), null,
			b("failed_tries"), number("1"), b("idle_ms"), number("140"), b("later"), foundationMap())
	}
	total := uint64(2147483648)
	for name, test := range map[string]struct {
		value Value
		want  *ReplicationCopy
	}{
		"earlier server": {foundationMap(), nil},
		"no copy":        {foundationMap(b("copy"), null), nil},
		"running": {foundationMap(b("copy"), fields("copying", number("2147483648"))),
			&ReplicationCopy{State: "copying", Bytes: 734003200, TotalBytes: &total, Files: 812, FailedTries: 1, IdleMs: 140}},
		"later state": {foundationMap(b("copy"), fields("later_state", null)), &ReplicationCopy{State: "later_state", Bytes: 734003200, Files: 812, FailedTries: 1, IdleMs: 140}},
	} {
		if got, err := parseCopy("SHOW", test.value); err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, bad := range map[string]Value{"text": b("copying"), "no fields": foundationMap(), "total as text": fields("copying", b("1"))} {
		if _, err := parseCopy("SHOW", foundationMap(b("copy"), bad)); err == nil {
			t.Error("accepted", name)
		}
	}
}

func TestReplicationGroupReport(t *testing.T) {
	b := foundationBulk
	number := func(text string) Value { return Value{Kind: KindInteger, Text: text} }
	list := func(items ...Value) Value { return Value{Kind: KindArray, Items: items} }
	no, null, most := Value{Kind: KindBool}, Value{Kind: KindNull}, Value{Kind: KindBigNumber, Text: "18446744073709551615"}
	own, old, fresh := strings.Repeat("a", 32), strings.Repeat("c", 32), strings.Repeat("e", 32)
	parse := func(extra ...Value) (*ReplicationGroupStatus, error) {
		return ParseReplicationGroup(foundationMap(append([]Value{b("state"), b("bootstrapped"), b("writes_fenced"), no, b("group_id"), b(own), b("member_id"), b("a"),
			b("identity"), b(own), b("genesis"), b(strings.Repeat("b", 64)), b("configuration_index"), number("7"), b("term"), number("2"), b("role"), b("leader"),
			b("leader_id"), b("a"), b("leader_endpoint"), b("chunks://a.example:4242/"),
			b("voters"), list(foundationMap(b("member_id"), b("a"), b("identity"), b(own), b("endpoint"), b("chunks://a.example:4242/"), b("later"), list(null)))}, extra...)...))
	}
	progress := func(extra ...Value) Value {
		return foundationMap(append([]Value{b("member_id"), b("b"), b("identity"), b(old), b("connected"), no, b("matched_index"), number("0"),
			b("applied_index"), number("0"), b("needs_snapshot"), no, b("later"), foundationMap()}, extra...)...)
	}
	change := func(kind, state string, extra ...Value) Value {
		return foundationMap(append([]Value{b("kind"), b(kind), b("state"), b(state), b("later"), list(number("1"))}, extra...)...)
	}
	member := []Value{b("member_id"), b("c"), b("identity"), b(old)}
	with := func(extra ...Value) []Value { return append(slices.Clone(member), extra...) }

	// An earlier server, or a member that does not lead.
	g, err := parse(b("progress"), list(progress()))
	if err != nil || g.EntryVersion != nil || g.KnownFeatures != nil || g.LogEntryVersion != nil || g.LogFeatures != nil ||
		g.PendingChanges != nil || g.PeerSecretDigests != nil || g.Progress[0].EntryVersion != nil || g.Progress[0].KnownFeatures != nil {
		t.Fatalf("%+v %v", g, err)
	}
	g, err = parse(b("pending_changes"), list(), b("peer_secret_digests"), list())
	if err != nil || g.PendingChanges == nil || len(g.PendingChanges) != 0 || g.PeerSecretDigests == nil || len(g.PeerSecretDigests) != 0 {
		t.Fatalf("%+v %v", g, err)
	}

	one, seven, all := uint64(1), uint64(7), uint64(math.MaxUint64)
	g, err = parse(b("entry_version"), number("1"), b("known_features"), most, b("log_entry_version"), number("1"), b("log_features"), number("7"), b("later"), null,
		b("progress"), list(progress(b("entry_version"), number("1"), b("known_features"), number("7")), progress(b("entry_version"), null, b("known_features"), null)),
		b("peer_secret_digests"), list(b("first"), b("second")),
		b("pending_changes"), list(
			change("replace", "joint", with(b("successor_id"), b("c"), b("successor_identity"), b(fresh), b("from_configuration"), number("7"))...),
			change("remove", "proposed", with(b("from_configuration"), null)...),
			change("add", "later_state", with(b("from_configuration"), most)...),
			change("later_kind", "later_state", b("member_id"), b("c"), b("identity"), number("4"), b("from_configuration"), b("x")),
			change("later_kind", "proposed")))
	if err != nil || !reflect.DeepEqual([]*uint64{g.EntryVersion, g.KnownFeatures, g.LogEntryVersion, g.LogFeatures}, []*uint64{&one, &all, &one, &seven}) ||
		!reflect.DeepEqual([]*uint64{g.Progress[0].EntryVersion, g.Progress[0].KnownFeatures, g.Progress[1].EntryVersion, g.Progress[1].KnownFeatures}, []*uint64{&one, &seven, nil, nil}) ||
		!slices.Equal(g.PeerSecretDigests, []string{"first", "second"}) ||
		!reflect.DeepEqual(g.PendingChanges, []ReplicationChange{
			{Kind: "replace", State: "joint", MemberID: "c", Identity: old, SuccessorID: "c", SuccessorIdentity: fresh, FromConfiguration: &seven},
			{Kind: "remove", State: "proposed", MemberID: "c", Identity: old},
			{Kind: "add", State: "later_state", MemberID: "c", Identity: old, FromConfiguration: &all},
			{Kind: "later_kind", State: "later_state", MemberID: "c"},
			{Kind: "later_kind", State: "proposed"},
		}) {
		t.Fatalf("%+v %v", g, err)
	}

	for name, bad := range map[string][]Value{
		"negative version":            {b("entry_version"), number("-1")},
		"features as text":            {b("log_features"), b("7")},
		"version of a member":         {b("progress"), list(progress(b("entry_version"), b("1")))},
		"changes as a map":            {b("pending_changes"), foundationMap()},
		"change without a kind":       {b("pending_changes"), list(foundationMap(b("state"), b("joint")))},
		"change without a state":      {b("pending_changes"), list(foundationMap(b("kind"), b("later_kind")))},
		"removal of nobody":           {b("pending_changes"), list(change("remove", "proposed"))},
		"replacement by nobody":       {b("pending_changes"), list(change("replace", "joint", member...))},
		"configuration index as text": {b("pending_changes"), list(change("remove", "proposed", with(b("from_configuration"), b("7"))...))},
		"digests as text":             {b("peer_secret_digests"), b("first")},
		"digest that is not a string": {b("peer_secret_digests"), list(number("1"))},
	} {
		if _, err := parse(bad...); err == nil {
			t.Error("accepted", name)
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
