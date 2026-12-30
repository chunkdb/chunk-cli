package cli

import (
	"bytes"
	"fmt"
	"regexp"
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
	for _, tc := range []struct {
		name, args    string
		first, second string // The replies of a and b to the change.
		code, sent    int
		want          string
	}{
		{"refused", "remove c", notLeader, "+OK\r\n", 0, 2, "out of the group"},
		{"named transfer refused", "transfer --to b", notLeader, transferred("b"), 0, 2, "member b leads"},
		{"transfer refused", "transfer", notLeader, transferred("a"), 1, 1, "reason=not_leader"},
		{"unknown without a configuration", "remove c", membership, "+OK\r\n", 5, 1, "run group to see"},
		{"unknown transfer without a name", "transfer", transfer, transferred("a"), 5, 1, "run group to see"},
		{"unknown, not applied", "remove c --at-configuration 7", membership, "+OK\r\n", 0, 2, "out of the group"},
		{"unknown transfer", "transfer --to b", transfer, transferred("b"), 0, 2, "member b leads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &testwire.Group{}
			group.Answer = func(member, line string) (string, bool) {
				if line == "SHOW REPLICATION GROUP" {
					return groupView(member, 7, []string{groupMember("a", "a"), groupMember("b", "b"), groupMember("c", "c")}, nil, nil), false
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

// groupMember is an entry of a member list. The identity repeats digit.
func groupMember(name, digit string, replaces ...string) string {
	fields := []string{"member_id", testwire.Bulk(name), "identity", testwire.Bulk(strings.Repeat(digit, 32)), "endpoint", testwire.Bulk("chunks://" + name + digit + ".example:4242/")}
	if len(replaces) != 0 {
		fields = append(fields, "replaces", testwire.Bulk(strings.Repeat(replaces[0], 32)))
	}
	return testwire.Map(fields...)
}

// groupView is what the leader answers to SHOW at a configuration.
func groupView(leader string, index int, voters, incoming, learners []string) string {
	list := func(members []string) string { return fmt.Sprintf("*%d\r\n", len(members)) + strings.Join(members, "") }
	reply := testwire.Map(append(testwire.GroupFields(leader, "leader", leader, 2),
		"voters", list(voters), "incoming_voters", list(incoming), "learners", list(learners))...)
	reply = strings.Replace(reply, testwire.Bulk(testwire.MemberIdentity(leader)), testwire.Bulk(strings.Repeat(leader, 32)), 1)
	return strings.Replace(reply, testwire.Bulk("configuration_index")+":1\r\n", testwire.Bulk("configuration_index")+fmt.Sprintf(":%d\r\n", index), 1)
}

// After an unknown outcome the repeat answers configuration_changed. The
// identities tell whether the first try or another change came through. A name
// does not, because a voter and its replacement share it.
func TestGroupCommandSettlesAnUnknownOutcome(t *testing.T) {
	const changed = "-ERR INVALID_ARGUMENT reason=configuration_changed membership change refused\r\n"
	a, b := groupMember("a", "a"), groupMember("b", "b")
	c, fresh, d := groupMember("c", "c"), groupMember("c", "e", "c"), groupMember("d", "d")
	type list = []string
	full := list{a, b, c}
	const done, refused, unknown = 0, 1, 5
	for _, tc := range []struct {
		name, args              string
		voters, learners        list // Before the change.
		index                   int  // After it.
		now, incoming, learning list
		code                    int
	}{
		{"removed voter", "remove c", full, nil, 8, list{a, b}, nil, nil, done},
		{"voter removed after its replacement", "remove c", full, list{fresh}, 8, full, nil, nil, done},
		{"not removed", "remove c", full, nil, 8, full, nil, list{d}, refused},
		{"replacement not removed", "remove c", full, list{fresh}, 8, full, nil, list{fresh, d}, refused},
		{"removal on its way", "remove c", full, nil, 8, full, list{a, b}, nil, unknown},
		{"removal of nobody", "remove e", full, nil, 8, full, nil, nil, unknown},
		{"learner added", "add d", full, list{d}, 8, list{a, b, c, d}, nil, nil, done},
		{"replacement added", "add c", full, list{fresh}, 8, list{a, b, fresh}, nil, nil, done},
		{"replacement not added", "add c", full, list{fresh}, 8, full, nil, list{fresh, d}, refused},
		{"added and removed again", "add d", full, list{d}, 9, full, nil, nil, unknown},
		{"replacement admitted", "replace c", full, nil, 8, full, nil, list{fresh}, done},
		{"replacement votes", "replace c", full, nil, 9, list{a, b, fresh}, nil, nil, done},
		{"replacement not admitted", "replace c", full, nil, 8, full, nil, list{d}, refused},
		{"replacement known before", "replace c", full, list{fresh}, 8, full, nil, list{fresh, d}, refused},
		{"replaced and removed", "replace c", full, nil, 9, list{a, b}, nil, nil, unknown},
		{"successor votes", "replace c --with d", full, list{d}, 8, list{a, b, d}, nil, nil, done},
		{"successor does not vote", "replace c --with d", full, list{d}, 8, full, nil, list{d}, refused},
		{"another successor", "replace c --with d", full, list{d}, 8, list{a, b, fresh}, nil, list{d}, unknown},
		{"an index that never was", "remove c", full, nil, 6, list{a, b}, nil, nil, refused},
	} {
		for _, first := range []string{membership, ""} {
			t.Run(tc.name, func(t *testing.T) {
				group := &testwire.Group{}
				group.Answer = func(member, line string) (string, bool) {
					show := line == "SHOW REPLICATION GROUP"
					switch {
					case show && member == "a":
						return groupView("a", 7, tc.voters, nil, tc.learners), false
					case show:
						return groupView("b", tc.index, tc.now, tc.incoming, tc.learning), false
					case member == "a":
						group.Lead("b")
						return first, first == ""
					}
					return changed, false
				}
				testwire.ServeGroup(t, group)
				code, out, failure := runGroupCommand(t, group, append(append([]string{"--retry-id", "5s", "group"}, strings.Fields(tc.args)...), "--at-configuration", "7")...)
				if code != tc.code || (code == done) != (out != "") {
					t.Fatal(code, out, failure, group.Lines())
				}
				if want := map[int]string{done: "", refused: "reason=configuration_changed", unknown: "still unknown after repeating the change"}[code]; !strings.Contains(failure, want) {
					t.Fatal(failure)
				}
			})
		}
	}
}

// Without the identities from before, a refusal of the repeat says nothing
// about the first try.
func TestGroupCommandWithoutTheMembersBefore(t *testing.T) {
	voters := []string{groupMember("a", "a"), groupMember("b", "b"), groupMember("c", "c")}
	for name, before := range map[string]string{
		"another configuration": groupView("a", 6, voters, nil, nil),
		"no right to look":      "-ERR PERMISSION_DENIED reason=permission_denied right=MONITOR MONITOR or ADMIN is needed\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			group := &testwire.Group{}
			group.Answer = func(member, line string) (string, bool) {
				switch {
				case line == "SHOW REPLICATION GROUP" && member == "a":
					return before, false
				case line == "SHOW REPLICATION GROUP":
					return groupView("b", 8, voters[:2], nil, nil), false
				case member == "a":
					group.Lead("b")
					return membership, false
				}
				return "-ERR INVALID_ARGUMENT reason=configuration_changed refused\r\n", false
			}
			testwire.ServeGroup(t, group)
			code, out, failure := runGroupCommand(t, group, "--retry-id", "5s", "--json", "group", "remove", "c", "--at-configuration", "7")
			if code != 5 || out != "" || !strings.Contains(failure, `"code":"OUTCOME_UNKNOWN"`) || !strings.Contains(failure, "still unknown after repeating the change") {
				t.Fatal(code, out, failure)
			}
		})
	}
}

// A connection that is lost while the command reads the members has sent no
// change.
func TestGroupCommandLosesTheLeaderBeforeTheChange(t *testing.T) {
	for _, recovers := range []bool{true, false} {
		group := &testwire.Group{}
		group.Answer = func(member, line string) (string, bool) {
			if line != "SHOW REPLICATION GROUP" {
				return "+OK\r\n", false
			}
			if member == "a" || !recovers {
				group.Lead("b")
				return "", true
			}
			return groupView("b", 7, []string{groupMember("a", "a"), groupMember("b", "b"), groupMember("c", "c")}, nil, nil), false
		}
		testwire.ServeGroup(t, group)
		code, out, failure := runGroupCommand(t, group, "--retry-id", "500ms", "group", "remove", "c", "--at-configuration", "7")
		changes := slices.DeleteFunc(group.Lines(), func(line string) bool { return !strings.Contains(line, alterGroup) })
		if recovers && (code != 0 || out == "" || len(changes) != 1) ||
			!recovers && (code != 1 || !strings.Contains(failure, "the change was not sent") || len(changes) != 0) {
			t.Fatal(recovers, code, out, failure, group.Lines())
		}
	}
}

// Each change of the members is one line of the text, and JSON has all fields.
// Fields and kinds of a later server are printed as they are.
func TestGroupPrintsPendingChanges(t *testing.T) {
	bulk := testwire.Bulk
	old, fresh := strings.Repeat("c", 32), strings.Repeat("e", 32)
	change := func(kind, state string, extra ...string) string {
		return testwire.Map(append([]string{"kind", bulk(kind), "state", bulk(state), "member_id", bulk("c")}, extra...)...)
	}
	show := func(changes ...string) string {
		return testwire.Map(append(testwire.GroupFields("a", "leader", "a", 1), "voters", "*2\r\n"+testwire.GroupMember("a")+testwire.GroupMember("b", "later", "#t\r\n"),
			"entry_version", ":1\r\n", "known_features", "(18446744073709551615\r\n", "log_entry_version", ":1\r\n", "log_features", ":7\r\n",
			"learners", "*1\r\n"+testwire.GroupMember("c", "wants_vote", "#t\r\n"),
			"peer_secret_digests", "*2\r\n"+bulk("first")+bulk("second"), "later", testwire.Map("x", ":1\r\n"),
			"pending_changes", fmt.Sprintf("*%d\r\n", len(changes))+strings.Join(changes, ""),
			"progress", "*1\r\n"+testwire.Map("member_id", bulk("b"), "identity", bulk(testwire.MemberIdentity("b")), "connected", "#f\r\n", "matched_index", ":0\r\n",
				"applied_index", ":0\r\n", "needs_snapshot", "#f\r\n", "entry_version", "_\r\n", "known_features", "_\r\n"))...)
	}
	var reply atomic.Value
	group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) { return reply.Load().(string), false }})
	reply.Store(show(
		change("replace", "waiting", "identity", bulk(old), "successor_id", bulk("c"), "successor_identity", bulk(fresh), "from_configuration", ":7\r\n"),
		change("remove", "later_state", "identity", bulk(old), "from_configuration", "_\r\n"),
		change("later_kind", "joint", "weight", ":3\r\n")))
	code, out, failure := runGroupCommand(t, group, "group")
	want := "pending_changes:\n  1) change = replace c (" + old + ") with c (" + fresh + "), waiting, from configuration 7\n" +
		"  2) change = remove c (" + old + "), later_state\n  3) kind = later_kind, state = joint, member_id = c, weight = 3\n"
	if code != 0 || failure != "" || !strings.Contains(out, want) || !strings.Contains(out, ".example:4242/, wants_vote = true, role = unknown\n") || !strings.Contains(out, "peer_secret_digests = [first, second]\n") ||
		!strings.Contains(out, "known_features = 18446744073709551615\n") || !strings.Contains(out, "entry_version = NULL, known_features = NULL") {
		t.Fatal(code, out, failure)
	}
	code, out, failure = runGroupCommand(t, group, "group", "--json")
	if code != 0 || failure != "" || !strings.Contains(out, `"pending_changes":[{"kind":"replace","state":"waiting","member_id":"c","identity":"`+old+
		`","successor_id":"c","successor_identity":"`+fresh+`","from_configuration":7},{"kind":"remove","state":"later_state","member_id":"c","identity":"`+old+
		`","from_configuration":null},{"kind":"later_kind","state":"joint","member_id":"c","weight":3}]`) || !strings.Contains(out, `"later":{"x":1}`) {
		t.Fatal(code, out, failure)
	}
	reply.Store(show())
	if code, out, failure := runGroupCommand(t, group, "group"); code != 0 || !strings.Contains(out, "pending_changes = []\n") {
		t.Fatal(code, out, failure)
	}
}

// A copy that runs is one line of the text, and JSON has the fields of the
// server. Without a copy the text says nothing.
func TestGroupPrintsCopies(t *testing.T) {
	bulk := testwire.Bulk
	const none = "_\r\n"
	waiting := testwire.Map("state", bulk("waiting"), "bytes", ":0\r\n", "total_bytes", none, "files", ":0\r\n", "total_files", none, "failed_tries", ":2\r\n", "idle_ms", ":61000\r\n")
	running := testwire.Map("state", bulk("later_state"), "bytes", ":734003200\r\n", "total_bytes", ":2147483648\r\n", "files", ":812\r\n", "total_files", ":2400\r\n",
		"failed_tries", ":0\r\n", "idle_ms", ":140\r\n", "later", ":1\r\n")
	show := func(own string, members ...string) string {
		progress := fmt.Sprintf("*%d\r\n", len(members))
		for i, copied := range members {
			id := string(rune('b' + i))
			fields := []string{"member_id", bulk(id), "identity", bulk(testwire.MemberIdentity(id)), "connected", "#t\r\n", "matched_index", ":0\r\n",
				"applied_index", ":0\r\n", "needs_snapshot", "#t\r\n"}
			if copied != "" {
				fields = append(fields, "copy", copied)
			}
			progress += testwire.Map(fields...)
		}
		fields := append(testwire.GroupFields("a", "leader", "a", 1), "voters", "*1\r\n"+testwire.GroupMember("a"), "progress", progress)
		if own != "" {
			fields = append(fields, "copy", own)
		}
		return testwire.Map(fields...)
	}
	var reply atomic.Value
	group := testwire.ServeGroup(t, &testwire.Group{Answer: func(string, string) (string, bool) { return reply.Load().(string), false }})
	reply.Store(show(none, waiting, running, none, ""))
	want := "copies:\n  1) copy = b (" + testwire.MemberIdentity("b") + "), waiting, 0 bytes, 0 files, no movement for 61000 ms, 2 failed tries\n" +
		"  2) copy = c (" + testwire.MemberIdentity("c") + "), later_state, 734003200 of 2147483648 bytes, 812 of 2400 files, no movement for 140 ms, 0 failed tries\n"
	code, out, failure := runGroupCommand(t, group, "group")
	if code != 0 || failure != "" || !strings.Contains(out, want) || strings.Count(out, "copy = ") != 2 || !strings.Contains(out, "needs_snapshot = true\n") {
		t.Fatal(code, out, failure)
	}
	code, out, failure = runGroupCommand(t, group, "group", "--json")
	if code != 0 || failure != "" || !strings.Contains(out, `"copy":null`) || !strings.Contains(out, `"copy":{"state":"waiting","bytes":0,"total_bytes":null,"files":0,"total_files":null,"failed_tries":2,"idle_ms":61000}`) ||
		!strings.Contains(out, `"copy":{"state":"later_state","bytes":734003200,"total_bytes":2147483648,"files":812,"total_files":2400,"failed_tries":0,"idle_ms":140,"later":1}`) || strings.Contains(out, "copies") {
		t.Fatal(code, out, failure)
	}
	for _, own := range []string{none, ""} {
		reply.Store(show(own))
		if code, out, failure := runGroupCommand(t, group, "group"); code != 0 || strings.Contains(out, "cop") {
			t.Fatal(code, out, failure)
		}
	}
	reply.Store(show(running))
	if code, out, failure := runGroupCommand(t, group, "group"); code != 0 || !strings.Contains(out, "1) copy = a ("+testwire.MemberIdentity("a")+"), later_state, ") {
		t.Fatal(code, out, failure)
	}
}

// Earlier servers send more fields at login and in SHOW, later ones do not.
func TestGroupOfAnEarlierServer(t *testing.T) {
	older := []string{"elections_fenced", "#f\r\n", "mode", testwire.Bulk("synchronous"), "sync_writes", "#t\r\n"}
	group := &testwire.Group{}
	fields := func(member string) []string {
		role := map[bool]string{true: "leader", false: "follower"}[member == "a"]
		return testwire.GroupFields(member, role, "a", 1)
	}
	group.Greet = func(member string) (string, bool) {
		hello := testwire.GroupHello(member, map[bool]string{true: "leader", false: "follower"}[member == "a"], "a", 1).Reply
		return strings.Replace(hello, testwire.Map(fields(member)...), testwire.Map(append(fields(member), older...)...), 1), true
	}
	group.Answer = func(member, line string) (string, bool) {
		if line == "SHOW REPLICATION GROUP" {
			return testwire.Map(append(append(fields(member), "voters", "*2\r\n"+testwire.GroupMember("a")+testwire.GroupMember("b")), older...)...), false
		}
		return "+OK\r\n", false
	}
	testwire.ServeGroup(t, group)
	if code, out, failure := runGroupCommand(t, group, "group", "remove", "b"); code != 0 || !strings.Contains(out, "out of the group") {
		t.Fatal(code, out, failure)
	}
	if code, out, failure := runGroupCommand(t, group, "group"); code != 0 || !strings.Contains(out, "leader_id = a\n") || strings.Count(out, "role = ") != 3 {
		t.Fatal(code, out, failure)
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

// The server lists the waiting servers by identity, and the output by name.
var joiningOrder = regexp.MustCompile(`(?s)joining:\n  1\) member_id = c, identity = 2+,.*  2\) member_id = c, identity = 3+,.*  3\) member_id = d, identity = 1+,`)

// A server that still looks for its group must not hide the members. If no
// seed is a member, the command shows what the server waits for.
func TestGroupOfAWaitingServer(t *testing.T) {
	fields := []string{"state", testwire.Bulk("waiting"), "writes_fenced", "#t\r\n", "member_id", testwire.Bulk("a"),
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
			"joining", "*3\r\n"+groupMember("d", "1")+groupMember("c", "3")+groupMember("c", "2"), "failures_tolerated", ":0\r\n", "later", "*0\r\n")...), false
	}
	testwire.ServeGroup(t, group)
	group.Lead("b")
	code, out, failure := runGroupCommand(t, group, "group", "show")
	if code != 0 || failure != "" || !strings.Contains(out, "leader_id = b\n") || !joiningOrder.MatchString(out) || !strings.Contains(out, "failures_tolerated = 0\n") {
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
