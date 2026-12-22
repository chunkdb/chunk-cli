package chunkclient

import (
	"math"
	"strings"
	"testing"
)

func TestReplicationGroupStates(t *testing.T) {
	b := foundationBulk
	fence := Value{Kind: KindBool, Bool: true}
	member := b("node_a")
	id := b(strings.Repeat("a", 32))
	digest := b(strings.Repeat("b", 64))
	voter := foundationMap(b("member_id"), member, b("endpoint"), b("a.example:4242"), b("peer_user"), b("peer_a"))
	for _, state := range []string{"standalone", "bootstrap_required", "bootstrapped"} {
		fields := []Value{b("state"), b(state)}
		replication := []Value{b("role"), b("unknown"), b("read_only"), fence}
		voters := Value{Kind: KindArray}
		if state != "standalone" {
			fields = append(fields, b("writes_fenced"), fence, b("elections_fenced"), fence)
			if state == "bootstrapped" {
				fields = append(fields, b("group_id"), id, b("member_id"), member, b("genesis"), digest, b("roster_digest"), digest)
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
			if _, err := ParseReplicationGroup(foundationMap(append(fields, b("voters"), voters)...)); err == nil {
				t.Fatal("accepted voters on a standalone server")
			}
			continue
		}
		if group == nil || *group != status.ReplicationGroup || !group.WritesFenced || !group.ElectionsFenced {
			t.Fatal(group, status)
		}
		if state == "bootstrap_required" {
			if _, err := ParseReplicationGroup(foundationMap(append(fields, b("group_id"), id)...)); err == nil {
				t.Fatal("accepted group identity before bootstrap")
			}
		} else {
			if group.MemberID != "node_a" || len(status.Voters) != 1 || status.Voters[0].PeerUser != "peer_a" {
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
