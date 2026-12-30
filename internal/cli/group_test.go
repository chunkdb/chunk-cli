package cli

import (
	"bytes"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const (
	alterGroup = "ALTER REPLICATION GROUP "
	notLeader  = "-ERR INVALID_ARGUMENT reason=not_leader leader_id=b leader_endpoint=chunks://b.example:4242/ refused\r\n"
	membership = "-ERR OUTCOME_UNKNOWN stage=replication_membership check the committed group membership\r\n"
	transfer   = "-ERR OUTCOME_UNKNOWN stage=replication_transfer no new leader is known yet\r\n"
)

func transferred(leader string) string {
	return testwire.Map("leader_id", testwire.Bulk(leader), "leader_endpoint", testwire.Bulk("chunks://"+leader+".example:4242/"), "term", ":5\r\n", "later", "_\r\n")
}

func runGroupCommand(t *testing.T, group *testwire.Group, args ...string) (int, string, string) {
	t.Helper()
	var out, failure bytes.Buffer
	code := Run(append([]string{"--uri", group.URI()}, args...), strings.NewReader(""), &out, &failure)
	return code, out.String(), failure.String()
}

func TestGroupCommandArguments(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"group add", "needs a member ID"},
		{"group add --at-configuration 4", "needs a member ID"},
		{"group add C", "1 to 64 lowercase letters"},
		{"group add d --with e", "flag provided but not defined: -with"},
		{"group add d --at-configuration 0", "expected the configuration_index"},
		{"group add d e", `unexpected argument "e"`},
		{"group replace c --with c", "are the same"},
		{"group replace c --with C'", "1 to 64 lowercase letters"},
		{"group transfer b", `unexpected argument "b"`},
		{"group transfer --at-configuration 3", "flag provided but not defined"},
		{"group promote b", `unknown group command "promote"`},
		{"--id x group add d", "group takes no --id"},
		{"--retry-id 1s group", "--retry-id applies to a group command that changes the group"},
		{"--out f group add d", "group takes connection options"},
	} {
		var out, failure bytes.Buffer
		code := Run(append([]string{"--uri", "chunk://127.0.0.1:1/"}, strings.Fields(tc.args)...), strings.NewReader(""), &out, &failure)
		if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), tc.want) {
			t.Errorf("%s: got %d, %q, %q", tc.args, code, out.String(), failure.String())
		}
	}
}

func TestGroupCommandsChangeTheGroup(t *testing.T) {
	for _, tc := range []struct{ args, statement, reply, text, json string }{
		{"add d", "ADD MEMBER 'd'", "+OK\r\n", "member d has a vote\n", `{"change":"add","member_id":"d"}`},
		{"remove db-1 --at-configuration 1841", "REMOVE MEMBER 'db-1' AT CONFIGURATION 1841", "+OK\r\n",
			"member db-1 is out of the group\n", `{"change":"remove","member_id":"db-1"}`},
		{"replace c", "REPLACE MEMBER 'c'", "+OK\r\n", "the new server c is in the group and takes the vote once it has a copy of the data\n",
			`{"change":"replace","member_id":"c"}`},
		{"replace c --with d --at-configuration 7", "REPLACE MEMBER 'c' WITH 'd' AT CONFIGURATION 7", "+OK\r\n",
			"member d has the vote of c, and c is out of the group\n", `{"change":"replace","member_id":"c","successor":"d"}`},
		{"transfer --to b", "TRANSFER LEADERSHIP TO 'b'", transferred("b"), "member b leads in term 5 at chunks://b.example:4242/\n",
			`{"leader_id":"b","leader_endpoint":"chunks://b.example:4242/","term":5,"later":null}`},
		{"transfer", "TRANSFER LEADERSHIP", transferred("b"), "member b leads in term 5 at chunks://b.example:4242/\n",
			`{"leader_id":"b","leader_endpoint":"chunks://b.example:4242/","term":5,"later":null}`},
	} {
		group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) { return tc.reply, false }})
		args := append([]string{"group"}, strings.Fields(tc.args)...)
		if code, out, failure := runGroupCommand(t, group, args...); code != 0 || out != tc.text || failure != "" {
			t.Errorf("%s: got %d, %q, %q", tc.args, code, out, failure)
		}
		if code, out, failure := runGroupCommand(t, group, append(args, "--json")...); code != 0 || out != tc.json+"\n" || failure != "" {
			t.Errorf("%s --json: got %d, %q, %q", tc.args, code, out, failure)
		}
		if want := "a: " + alterGroup + tc.statement; !slices.Equal(group.Lines(), []string{want, want}) {
			t.Error(tc.args, group.Lines())
		}
	}
}

func TestGroupCommandExplainsRefusals(t *testing.T) {
	for reason, advice := range map[string]string{
		"configuration_changed": "run group and decide again", "would_lose_quorum": "bring a voter back first", "leader_removal": "run group transfer first",
		"member_alive": "stop it", "no_replacement": "start one with an empty directory", "ambiguous_replacement": "stop or remove the wrong one",
		"group_full": "64 members", "membership_pending": "in a moment", "learner_behind": "has not caught up", "transfer_failed": "the member is away",
	} {
		group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) {
			return "-ERR INVALID_ARGUMENT reason=" + reason + " the member is away; this member still leads\r\n", false
		}})
		code, out, failure := runGroupCommand(t, group, "group", "remove", "c")
		if code != 1 || out != "" || !strings.Contains(failure, "reason="+reason) || !strings.Contains(failure, advice) || len(group.Lines()) != 1 {
			t.Errorf("%s: got %d, %q, %q, %q", reason, code, out, failure, group.Lines())
		}
	}
	group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) { return membership, false }})
	code, _, failure := runGroupCommand(t, group, "group", "remove", "c", "--at-configuration", "7", "--json")
	if code != 5 || !strings.Contains(failure, `"stage":"replication_membership"`) || len(group.Lines()) != 1 {
		t.Fatal(code, failure, group.Lines())
	}
}

// The commands repeat a change by themselves only if that cannot do it twice.
func TestGroupCommandRepeatsSafely(t *testing.T) {
	status := func(voters ...string) string {
		list := "*0\r\n"
		if len(voters) != 0 {
			list = "*" + string(rune('0'+len(voters))) + "\r\n"
			for _, voter := range voters {
				list += testwire.GroupMember(voter)
			}
		}
		return testwire.Map(append(testwire.GroupFields("b", "leader", "b", 2), "voters", list)...)
	}
	const changed = "-ERR INVALID_ARGUMENT reason=configuration_changed membership change refused\r\n"
	for _, tc := range []struct {
		name, args    string
		first, second string // The replies of a and b to the change.
		voters        []string
		code, sent    int
		want          string
	}{
		{"refused", "remove c", notLeader, "+OK\r\n", nil, 0, 2, "out of the group"},
		{"named transfer refused", "transfer --to b", notLeader, transferred("b"), nil, 0, 2, "member b leads"},
		{"transfer refused", "transfer", notLeader, transferred("a"), nil, 1, 1, "reason=not_leader"},
		{"unknown without a configuration", "remove c", membership, "+OK\r\n", nil, 5, 1, "run group to see"},
		{"unknown transfer without a name", "transfer", transfer, transferred("a"), nil, 5, 1, "run group to see"},
		{"unknown, not applied", "remove c --at-configuration 7", membership, "+OK\r\n", nil, 0, 2, "out of the group"},
		{"unknown, applied", "remove c --at-configuration 7", membership, changed, []string{"a", "b"}, 0, 2, "out of the group"},
		{"lost, applied", "remove c --at-configuration 7", "", changed, []string{"a", "b"}, 0, 2, "out of the group"},
		{"unknown, another change", "remove c --at-configuration 7", membership, changed, []string{"a", "b", "c"}, 1, 2, "run group and decide again"},
		{"unknown transfer", "transfer --to b", transfer, transferred("b"), nil, 0, 2, "member b leads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &testwire.Group{}
			group.Answer = func(member, line string) (string, bool) {
				if line == "SHOW REPLICATION GROUP" {
					return status(tc.voters...), false
				}
				if member == "b" {
					return tc.second, false
				}
				group.Lead("b")
				return tc.first, tc.first == ""
			}
			testwire.ServeGroup(t, group)
			code, out, failure := runGroupCommand(t, group, append([]string{"--retry-id", "5s", "group"}, strings.Fields(tc.args)...)...)
			sent := 0
			for _, line := range group.Lines() {
				if strings.Contains(line, alterGroup) {
					sent++
				}
			}
			if code != tc.code || sent != tc.sent || !strings.Contains(out+failure, tc.want) {
				t.Fatal(code, out, failure, group.Lines())
			}
		})
	}
}

// The change was not sent yet, so the search for a leader can take as long as
// --retry-id says.
func TestGroupCommandWaitsForAnElection(t *testing.T) {
	var greetings atomic.Int32
	group := &testwire.Group{Answer: func(string, string) (string, bool) { return "+OK\r\n", false }}
	group.Greet = func(member string) (string, bool) {
		if member == "b" && greetings.Add(1) == 9 {
			group.Lead("b")
		}
		return "", false
	}
	testwire.ServeGroup(t, group)
	group.Lead("")
	if code, out, failure := runGroupCommand(t, group, "--retry-id", "10s", "group", "add", "d"); code != 0 || out != "member d has a vote\n" {
		t.Fatal(code, out, failure)
	}
	group.Lead("")
	began := time.Now()
	if code, _, failure := runGroupCommand(t, group, "group", "add", "d"); code != 1 || !strings.Contains(failure, "no serving replication leader") || time.Since(began) > 8*time.Second {
		t.Fatal(code, failure)
	}
}

func TestTransferStatementIsNotRepeatedOnAnotherLeader(t *testing.T) {
	for statement, want := range map[string]int{
		"alter replication group TRANSFER LEADERSHIP;":       1,
		"ALTER REPLICATION GROUP TRANSFER LEADERSHIP TO 'b'": 2,
	} {
		group := &testwire.Group{}
		group.Answer = func(member, _ string) (string, bool) {
			if member == "b" {
				return transferred("b"), false
			}
			group.Lead("b")
			return notLeader, false
		}
		testwire.ServeGroup(t, group)
		code, out, failure := runGroupCommand(t, group, "--managed", statement)
		if len(group.Lines()) != want || (code == 0) != (want == 2) || want == 2 && !strings.Contains(out, "leader_id = b") {
			t.Fatal(statement, code, out, failure, group.Lines())
		}
	}
}

func TestTransferChecksTheReply(t *testing.T) {
	for _, args := range [][]string{{"group", "transfer"}, {"--managed", alterGroup + "TRANSFER LEADERSHIP"}} {
		group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) { return "+OK\r\n", false }})
		if code, out, failure := runGroupCommand(t, group, args...); code != 1 || out != "" || !strings.Contains(failure, "TRANSFER LEADERSHIP") {
			t.Fatal(args, code, out, failure)
		}
	}
}

// A server that still looks for its group must not hide the members. If no
// seed is a member, the command shows what the server waits for.
func TestGroupOfAWaitingServer(t *testing.T) {
	fields := []string{"state", testwire.Bulk("waiting"), "writes_fenced", "#t\r\n", "elections_fenced", "#t\r\n", "member_id", testwire.Bulk("a"),
		"endpoint", testwire.Bulk("chunks://a.example:4242/"), "reason", testwire.Bulk("peer_unreachable")}
	hello := strings.Replace(testwire.GroupHello("a", "leader", "a", 1).Reply, testwire.Map(testwire.GroupFields("a", "leader", "a", 1)...), testwire.Map(fields...), 1)
	var all atomic.Bool
	group := &testwire.Group{Greet: func(member string) (string, bool) { return hello, member == "a" || all.Load() }}
	group.Answer = func(member, line string) (string, bool) {
		switch {
		case line != "SHOW REPLICATION GROUP":
			return "+OK\r\n", false
		case all.Load():
			return testwire.Map(append(fields, "detail", testwire.Bulk("chunks://b.example:4242/ does not answer"))...), false
		}
		return testwire.Map(append(testwire.GroupFields("b", "leader", "b", 2), "voters", "*1\r\n"+testwire.GroupMember("b"),
			"joining", "*1\r\n"+testwire.GroupMember("c"), "failures_tolerated", ":0\r\n", "later", "*0\r\n")...), false
	}
	testwire.ServeGroup(t, group)
	group.Lead("b")
	code, out, failure := runGroupCommand(t, group, "group", "show")
	if code != 0 || failure != "" || !strings.Contains(out, "leader_id = b\n") || !strings.Contains(out, "joining:\n  1) member_id = c") || !strings.Contains(out, "failures_tolerated = 0\n") {
		t.Fatal(code, out, failure)
	}
	if code, out, failure := runGroupCommand(t, group, "group", "add", "d"); code != 0 || out != "member d has a vote\n" {
		t.Fatal(code, out, failure)
	}
	all.Store(true)
	code, out, failure = runGroupCommand(t, group, "group")
	if code != 0 || failure != "" || !strings.Contains(out, "state = waiting\n") || !strings.Contains(out, "detail = chunks://b.example:4242/ does not answer\n") {
		t.Fatal(code, out, failure)
	}
	if code, _, failure := runGroupCommand(t, group, "group", "add", "d"); code != 1 || !strings.Contains(failure, "in no group yet, state=waiting reason=peer_unreachable") {
		t.Fatal(code, failure)
	}
}

// Every change that only the leader takes follows it once, and none is
// repeated after an unknown outcome.
func TestManagedChangesFollowTheLeader(t *testing.T) {
	for _, statement := range []string{
		"CREATE SLOT 'consumer' ON world", "DROP SLOT IF EXISTS 'consumer' ON world", "CREATE TABLE other (id u8) CHUNK 2 x 2",
		"ALTER TABLE world ADD COLUMN IF NOT EXISTS n u8 DEFAULT 0", "DROP TABLE IF EXISTS other", "SWAP TABLES world, other",
		"CREATE INDEX IF NOT EXISTS by_id ON world (id)", "DROP INDEX IF EXISTS by_id ON world", "ENABLE FEATURE 'messages'",
		"CREATE USER other VERIFIER 'v'", "GRANT READ ON world TO other", "REVOKE READ ON world FROM other", "DROP USER IF EXISTS other",
	} {
		for reply, want := range map[string]int{notLeader: 2, "-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=quorum_timeout not confirmed\r\n": 1} {
			group := &testwire.Group{}
			group.Answer = func(member, _ string) (string, bool) {
				if member == "b" {
					return "+OK\r\n", false
				}
				group.Lead("b")
				return reply, false
			}
			testwire.ServeGroup(t, group)
			code, out, failure := runGroupCommand(t, group, "--managed", statement)
			if len(group.Lines()) != want || (want == 2) != (code == 0 && out == "OK\n") || want == 1 && code != 5 {
				t.Fatal(statement, code, out, failure, group.Lines())
			}
		}
	}
}
