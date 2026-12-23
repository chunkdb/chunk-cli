package connect_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestManagedGroupStatus(t *testing.T) {
	voter := func(id string) string { return testwire.GroupMember(id) }
	for _, role := range []string{"leader", "candidate", ""} {
		t.Run("role="+role, func(t *testing.T) {
			leader, follower := "", "follower"
			if role == "leader" {
				leader = "a"
			}
			if role == "" {
				follower = ""
			}
			fields := testwire.GroupFields("a", role, leader, 9)
			fields = append(fields, "voters", "*2\r\n"+voter("a")+voter("b"),
				"commit_term", ":8\r\n", "commit_index", "(18446744073709551615\r\n")
			if role != "" {
				fields = append(fields, "learners", "*1\r\n"+voter("c"), "incoming_voters", "*1\r\n"+voter("b"))
			}
			a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{{
				testwire.GroupHello("a", role, leader, 9),
				{Command: "SHOW REPLICATION GROUP", Reply: testwire.Map(fields...)}, {},
			}})
			b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{{testwire.GroupHello("b", follower, leader, 9), {}}})
			var out, stderr bytes.Buffer
			code := cli.Run([]string{"--uri", a, "--endpoint", testwire.Endpoint(b), "--json", "group"}, nil, &out, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatal(code, stderr.String())
			}
			type member struct{ Role string }
			group := testwire.ReadJSON[struct {
				Leader           string `json:"leader_id"`
				Voters, Learners []member
				Index            string `json:"commit_index"`
			}](t, out.String())
			if group.Leader != leader || len(group.Voters) != 2 || group.Index != "18446744073709551615" ||
				role != "" && (group.Voters[0].Role != role || group.Voters[1].Role != follower ||
					len(group.Learners) != 1 || group.Learners[0].Role != "unknown") {
				t.Fatal(out.String())
			}
			testwire.Wait(t, ad)
			testwire.Wait(t, bd)
		})
	}
}

func TestManagedGroupRejectsUnsafeRoutes(t *testing.T) {
	hello := testwire.GroupHello
	change := func(from, to string) testwire.Exchange {
		h := hello("b", "follower", "a", 3)
		h.Reply = strings.Replace(h.Reply, testwire.Bulk(from), testwire.Bulk(to), 1)
		return h
	}
	for _, tc := range []struct {
		name   string
		second testwire.Exchange
		want   string
	}{
		{"foreign", change(testwire.Epoch, testwire.SuccessorEpoch), "mismatch"},
		{"genesis", change(strings.Repeat("b", 64), strings.Repeat("a", 64)), "mismatch"},
		{"conflicting", hello("b", "leader", "b", 3), "conflicting leaders"},
		{"duplicate", hello("a", "follower", "", 3), "duplicate"},
		{"standalone", testwire.PrimaryHello("primary", "#f\r\n"), "missing managed"},
		{"bad term", change("term", "term_unknown"), "missing term"},
		{"credentials", change("chunks://a.example:4242/", "chunks://x:secret@a.example/"), "invalid leader"},
		{"downgrade", change("chunks://a.example:4242/", "chunk://a.example/"), "invalid leader"},
		{"stale", hello("b", "candidate", "", 4), "no serving"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{{hello("a", "leader", "a", 3), {}}})
			b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{{tc.second, {}}})
			target, err := connect.NewTarget(connect.Options{URI: testwire.MultiURI(a, b), Managed: true})
			if err != nil {
				t.Fatal(err)
			}
			client, _, err := target.Open(t.Context(), chunkclient.Login{})
			if client != nil || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("client=%v err=%v", client, err)
			}
			testwire.Wait(t, ad)
			testwire.Wait(t, bd)
		})
	}
}

func TestManagedGroupFencingAndTermFloor(t *testing.T) {
	hello := testwire.GroupHello
	fenced := hello("a", "leader", "a", 5)
	fenced.Reply = strings.Replace(fenced.Reply, "#f\r\n", "#t\r\n", 1)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("a", "", "", 0), {}},
		{fenced, {}},
		{hello("a", "leader", "a", 4), {}},
		{hello("a", "leader", "a", 6), {}},
	})
	target, err := connect.NewTarget(connect.Options{URI: uri, Managed: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		client, _, err := target.Open(t.Context(), chunkclient.Login{})
		var discovery *connect.DiscoveryError
		if client != nil || !errors.As(err, &discovery) {
			t.Fatalf("sweep %d: client=%v err=%v", i, client, err)
		}
	}
	client, location, err := target.Open(t.Context(), chunkclient.Login{})
	if err != nil || location.Term != 6 {
		t.Fatal(location, err)
	}
	client.Close()
	testwire.Wait(t, done)
}

func TestManagedWriteFollowsLeader(t *testing.T) {
	const write = "ALTER REPLICATION GROUP ADD MEMBER 'c'"
	hello := testwire.GroupHello
	for _, reason := range []string{"not_leader", "stale_term", "no_quorum"} {
		t.Run(reason, func(t *testing.T) {
			a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{hello("a", "leader", "a", 1), {Command: write, Reply: "-ERR INVALID_ARGUMENT reason=" + reason + " refused\r\n"}, {}},
				{hello("a", "candidate", "", 2), {}},
				{hello("a", "follower", "b", 3), {}},
			})
			b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{hello("b", "follower", "a", 1), {}},
				{hello("b", "follower", "", 2), {}},
				{hello("b", "leader", "b", 3), {Command: write, Reply: "+OK\r\n"}, {}},
			})
			var out, stderr bytes.Buffer
			code := cli.Run([]string{"--managed", "--uri", testwire.MultiURI(b, a), write}, nil, &out, &stderr)
			if code != 0 || out.String() != "OK\n" || stderr.Len() != 0 {
				t.Fatal(code, out.String(), stderr.String())
			}
			testwire.Wait(t, ad)
			testwire.Wait(t, bd)
		})
	}
}

func TestManagedWriteResendsRefusalOnce(t *testing.T) {
	hello := testwire.GroupHello("a", "leader", "a", 1)
	for _, refusal := range []string{
		"reason=no_quorum",
		"reason=not_leader leader_id= leader_endpoint=",
		"reason=not_leader leader_id=b leader_endpoint=chunks://b.example:4242/",
	} {
		refused := []testwire.Exchange{hello, {Command: testwire.FirstWrite, Reply: "-ERR INVALID_ARGUMENT " + refusal + " refused\r\n"}, {}}
		// The last session only checks the topology before the command exits.
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{refused, refused, {hello, {}}})
		var out, stderr bytes.Buffer
		code := cli.Run([]string{"--managed", "--uri", uri, testwire.FirstWrite}, nil, &out, &stderr)
		if code != 1 || out.Len() != 0 || strings.Count(stderr.String(), strings.Fields(refusal)[0]) != 1 {
			t.Fatal(code, out.String(), stderr.String())
		}
		testwire.Wait(t, done)
	}
}

func TestManagedVersionGuardAndGroupStatus(t *testing.T) {
	const guarded = testwire.FirstWrite + " IF VERSION 6"
	hello := testwire.GroupHello
	status := testwire.Map(append(testwire.GroupFields("a", "leader", "a", 2), "voters",
		"*1\r\n"+testwire.GroupMember("a"))...)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("a", "leader", "a", 1), {Command: guarded, Reply: "-ERR INVALID_ARGUMENT reason=stale_term refused\r\n"}, {}},
		{hello("a", "leader", "a", 2), {Command: guarded, Reply: ":7\r\n"}, {Command: "SHOW REPLICATION GROUP", Reply: status}, {}},
	})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", uri, "shell"}, strings.NewReader(guarded+"\nSHOW REPLICATION GROUP\nquit\n"), &out, &stderr)
	if code != 0 || !strings.HasPrefix(out.String(), "chunk> 7\n") || !strings.Contains(out.String(), "role = leader") || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedCancelReachesFormerLeader(t *testing.T) {
	hello := testwire.GroupHello
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("a", "leader", "a", 1), {}},
		{hello("a", "follower", "b", 2), {}},
		{hello("a", "follower", "b", 2), {}},
		{hello("b", "leader", "b", 2), {}},
	})
	target, err := connect.NewTarget(connect.Options{URI: uri, Managed: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	client, location, err := target.Open(t.Context(), chunkclient.Login{})
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	canceller, err := target.DialMember(t.Context(), location, chunkclient.Login{})
	if err != nil {
		t.Fatal(err)
	}
	canceller.Close()
	var discovery *connect.DiscoveryError
	if _, err := target.DialRelated(t.Context(), location, chunkclient.Login{}); !errors.As(err, &discovery) {
		t.Fatal(err)
	}
	if _, err := target.DialMember(t.Context(), location, chunkclient.Login{}); err == nil || !strings.Contains(err.Error(), "member changed") {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

func TestManagedTransactionFile(t *testing.T) {
	const refusal = "-ERR INVALID_ARGUMENT reason=not_leader leader_id=b leader_endpoint=chunks://b.example:4242/ refused\r\n"
	const unknown = "-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=quorum_timeout uncertain\r\n"
	hello := testwire.GroupHello("a", "leader", "a", 1)
	begin, write := testwire.Exchange{Command: "BEGIN", Reply: "+OK\r\n"}, testwire.Exchange{Command: testwire.FirstWrite, Reply: "_\r\n"}
	commit := func(reply string) []testwire.Exchange {
		return []testwire.Exchange{hello, begin, write, {Command: "COMMIT", Reply: reply}, {}}
	}
	early := []testwire.Exchange{hello, begin, {Command: testwire.FirstWrite, Reply: refusal}, {}}
	probe := []testwire.Exchange{hello, {}}
	for _, tc := range []struct {
		name     string
		flags    []string
		sessions [][]testwire.Exchange
		code     int
		want     string
	}{
		{"write refused", nil, [][]testwire.Exchange{early, commit(":7\r\n")}, 0, ""},
		{"commit refused", nil, [][]testwire.Exchange{commit(refusal), commit(":7\r\n")}, 0, ""},
		{"refused twice", nil, [][]testwire.Exchange{commit(refusal), early, probe}, 1, "not_leader"},
		{"no retry", []string{"--no-retry"}, [][]testwire.Exchange{early, probe}, 1, "not_leader"},
		{"unknown", nil, [][]testwire.Exchange{commit(unknown)}, 5, "quorum_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := testwire.ServeExchanges(t, tc.sessions)
			var out, stderr bytes.Buffer
			args := append(append([]string{"--managed", "--uri", uri}, tc.flags...), "transaction", "-")
			code := cli.Run(args, strings.NewReader(testwire.FirstWrite+"\n"), &out, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.want) ||
				code == 0 && (out.String() != "OK\n(applies at COMMIT)\n7\n" || stderr.Len() != 0) || code != 0 && out.Len() != 0 {
				t.Fatal(code, out.String(), stderr.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestManagedShellSurvivesRefusedCommit(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.GroupHello("a", "leader", "a", 1), {Command: "BEGIN", Reply: "+OK\r\n"}, {Command: testwire.FirstWrite, Reply: "_\r\n"},
			{Command: "COMMIT", Reply: "-ERR INVALID_ARGUMENT reason=stale_term refused\r\n"}, {}},
		{testwire.GroupHello("a", "leader", "a", 2), {Command: "PING", Reply: "+PONG\r\n"}, {}},
	})
	var out, stderr bytes.Buffer
	input := "BEGIN\n" + testwire.FirstWrite + "\nCOMMIT\nROLLBACK\nPING\nquit\n"
	code := cli.Run([]string{"--managed", "--uri", uri, "shell"}, strings.NewReader(input), &out, &stderr)
	if code != 0 || strings.Count(stderr.String(), "stale_term") != 1 || !strings.HasSuffix(out.String(), "chunk!> OK\nchunk> PONG\nchunk> ") {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedReturningDoesNotReplayAfterSchemaRefusal(t *testing.T) {
	const write = "SET BLOCK 2 3 IN world x = 9 RETURNING x"
	applied := testwire.Map("applied", "#t\r\n", "version", ":1\r\n", "rows", "*1\r\n*3\r\n:2\r\n:3\r\n:9\r\n")
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.GroupHello("a", "leader", "a", 1),
			{Command: "DESCRIBE world", Reply: "-ERR INVALID_ARGUMENT reason=not_leader refused\r\n"},
			{Command: write, Reply: applied}, {}},
		{testwire.GroupHello("a", "leader", "a", 2), {}},
	})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", uri, write}, nil, &out, &stderr)
	if code != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "DESCRIBE world") {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedShellSkipsStaleLogin(t *testing.T) {
	hello := testwire.GroupHello
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("a", "leader", "a", 1), {Command: testwire.FirstWrite, Reply: "-ERR INVALID_ARGUMENT reason=stale_term refused\r\n"}, {}},
		{hello("a", "leader", "a", 1), {}},
		{hello("a", "leader", "a", 2), {Command: testwire.FirstWrite, Reply: ":7\r\n"}, {Command: "PING", Reply: "+PONG\r\n"}, {}},
	})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", uri, "shell"}, strings.NewReader(testwire.FirstWrite+"\nPING\nquit\n"), &out, &stderr)
	if code != 0 || out.String() != "chunk> 7\nchunk> PONG\nchunk> " || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedGroupStaysPinnedAfterRefusal(t *testing.T) {
	hello := testwire.GroupHello("b", "leader", "b", 2)
	hello.Reply = strings.Replace(hello.Reply, testwire.Epoch, testwire.SuccessorEpoch, 1)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.GroupHello("a", "leader", "a", 1), {Command: testwire.FirstWrite, Reply: "-ERR INVALID_ARGUMENT reason=not_leader refused\r\n"}, {}},
		{hello, {}},
	})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", uri, testwire.FirstWrite}, nil, &out, &stderr)
	if code != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "mismatch") || !strings.Contains(stderr.String(), "not_leader") {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedMigrationRetriesOnlyRefusedUnit(t *testing.T) {
	file := testwire.WriteMigrationFile(t, "-- migrate: first\nDROP TABLE w\n-- migrate: second\nDROP TABLE x\n")
	const second = "MIGRATE 'second' DROP TABLE x"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.GroupHello("a", "leader", "a", 1), {Command: "MIGRATE 'first' DROP TABLE w", Reply: "+applied\r\n"},
			{Command: second, Reply: "-ERR INVALID_ARGUMENT reason=no_quorum refused\r\n"}, {}},
		{testwire.GroupHello("a", "leader", "a", 1), {Command: second, Reply: "+applied\r\n"}, {}},
	})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", uri, "migrate", file}, nil, &out, &stderr)
	if code != 0 || out.String() != "first applied\nsecond applied\n" || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedWriteDoesNotReplay(t *testing.T) {
	for _, tc := range []struct {
		reply, want string
		code        int
	}{
		{"-ERR OUTCOME_UNKNOWN stage=replication_membership uncertain\r\n", "unknown_outcome", 5},
		{"-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=quorum_timeout uncertain\r\n", "quorum_timeout", 5},
		{"-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=not_leader uncertain\r\n", "unknown_outcome", 5},
		{"-ERR INVALID_ARGUMENT reason=replication_fenced disabled\r\n", "replication_fenced", 1},
		{"-ERR INVALID_ARGUMENT reason=not_leader applied=true applied\r\n", "not_leader", 1},
		{"-ERR INVALID_ARGUMENT reason=membership_pending pending\r\n", "membership_pending", 1},
		{"-ERR PERMISSION_DENIED reason=not_leader denied\r\n", "PERMISSION_DENIED", 1},
		{"", "unknown_outcome", 5},
	} {
		sessions := [][]testwire.Exchange{{testwire.GroupHello("a", "leader", "a", 2), {Command: testwire.FirstWrite, Reply: tc.reply}}}
		if tc.reply == "" {
			sessions = append(sessions, []testwire.Exchange{testwire.GroupHello("a", "leader", "a", 3), {}})
		}
		uri, done := testwire.ServeExchanges(t, sessions)
		var out, stderr bytes.Buffer
		code := cli.Run([]string{"--uri", uri, "--managed", "--json", testwire.FirstWrite}, nil, &out, &stderr)
		if code != tc.code || out.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Fatal(tc, code, out.String(), stderr.String())
		}
		testwire.Wait(t, done)
	}
}

func TestManagedShellPreservesTransactionBoundary(t *testing.T) {
	hello := testwire.GroupHello
	a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("a", "leader", "a", 1), {Command: "BEGIN", Reply: "+OK\r\n"},
			{Command: testwire.FirstWrite, Reply: "-ERR INVALID_ARGUMENT reason=stale_term refused\r\n"}, {}},
		{hello("a", "follower", "b", 2), {}},
		{hello("a", "leader", "a", 3), {Command: "PING", Reply: "+PONG\r\n"}, {}},
	})
	b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{hello("b", "follower", "a", 1), {}},
		{hello("b", "leader", "b", 2), {Command: testwire.NextWrite}},
		{hello("b", "follower", "a", 3), {}},
	})
	input := "BEGIN\n" + testwire.FirstWrite + "\nCOMMIT\nROLLBACK\n" + testwire.NextWrite + "\nPING\nquit\n"
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--managed", "--uri", testwire.MultiURI(a, b), "shell"}, strings.NewReader(input), &out, &stderr)
	if code != 0 || !strings.Contains(stderr.String(), "stale_term") || !strings.Contains(stderr.String(), "transaction interrupted") ||
		!strings.Contains(stderr.String(), "outcome is unknown") || !strings.Contains(out.String(), "chunk!> chunk!> OK\nchunk> chunk> PONG\n") {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, ad)
	testwire.Wait(t, bd)
}

// withField replaces one field of the group in a greeting or status.
func withField(exchange testwire.Exchange, name, from, to string) testwire.Exchange {
	exchange.Reply = strings.Replace(exchange.Reply, testwire.Bulk(name)+from, testwire.Bulk(name)+to, 1)
	return exchange
}

// asMember gives a greeting or status of a member another identity.
func asMember(exchange testwire.Exchange, member, identity string) testwire.Exchange {
	return withField(exchange, "identity", testwire.Bulk(testwire.MemberIdentity(member)), testwire.Bulk(identity))
}

func TestManagedGroupIgnoresRemovedMember(t *testing.T) {
	hello := testwire.GroupHello
	// The removed member voted for itself in later terms before it learned that
	// it is out. The other members have seen a change that it has not.
	c, cd := testwire.ServeExchanges(t, [][]testwire.Exchange{{hello("c", "removed", "b", 9), {}}})
	a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{{withField(hello("a", "leader", "a", 5), "configuration_index", ":1\r\n", ":8\r\n"), {}}})
	target, err := connect.NewTarget(connect.Options{URI: testwire.MultiURI(c, a), Managed: true})
	if err != nil {
		t.Fatal(err)
	}
	client, location, err := target.Open(t.Context(), chunkclient.Login{})
	if err != nil || location.Term != 5 || location.Identity != testwire.MemberIdentity("a") {
		t.Fatal(location, err)
	}
	client.Close()
	testwire.Wait(t, cd)
	testwire.Wait(t, ad)
}

func TestManagedGroupStatusOfReplacement(t *testing.T) {
	hello := testwire.GroupHello
	replacement := strings.Repeat("d", 32)
	entry := strings.Replace(testwire.GroupMember("c", "replaces", testwire.Bulk(testwire.MemberIdentity("c"))),
		testwire.Bulk("identity")+testwire.Bulk(testwire.MemberIdentity("c")), testwire.Bulk("identity")+testwire.Bulk(replacement), 1)
	// The member with the later list answers, also when another one comes first.
	fields := append(testwire.GroupFields("b", "candidate", "", 9), "voters", "*3\r\n"+testwire.GroupMember("a")+testwire.GroupMember("b")+testwire.GroupMember("c"),
		"incoming_voters", "*0\r\n", "learners", "*1\r\n"+entry)
	later := func(exchange testwire.Exchange) testwire.Exchange {
		return withField(exchange, "configuration_index", ":1\r\n", ":7\r\n")
	}
	a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{{hello("a", "follower", "", 9), {}}})
	b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{{later(hello("b", "candidate", "", 9)),
		later(testwire.Exchange{Command: "SHOW REPLICATION GROUP", Reply: testwire.Map(fields...)}), {}}})
	c, cd := testwire.ServeExchanges(t, [][]testwire.Exchange{{asMember(hello("c", "learner", "", 9), "c", replacement), {}}})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--uri", testwire.MultiURI(a, b), "--endpoint", testwire.Endpoint(c), "--json", "group"}, nil, &out, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatal(code, stderr.String())
	}
	type member struct{ Identity, Role, Replaces string }
	group := testwire.ReadJSON[struct {
		Index            int `json:"configuration_index"`
		Voters, Learners []member
	}](t, out.String())
	if group.Index != 7 || len(group.Voters) != 3 || group.Voters[0].Role != "follower" || group.Voters[1].Role != "candidate" ||
		group.Voters[2].Role != "unknown" || len(group.Learners) != 1 ||
		group.Learners[0] != (member{replacement, "learner", testwire.MemberIdentity("c")}) {
		t.Fatal(out.String())
	}
	testwire.Wait(t, ad)
	testwire.Wait(t, bd)
	testwire.Wait(t, cd)
}

func TestManagedGroupStatusOfRemovedMember(t *testing.T) {
	fields := append(testwire.GroupFields("c", "removed", "a", 9), "voters", "*2\r\n"+testwire.GroupMember("a")+testwire.GroupMember("b"))
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{testwire.GroupHello("c", "removed", "a", 9),
		{Command: "SHOW REPLICATION GROUP", Reply: testwire.Map(fields...)}, {}}})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "group"}, nil, &out, &stderr)
	if code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "role = removed\n") {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestManagedCancelRefusesReplacedMember(t *testing.T) {
	hello := testwire.GroupHello("a", "leader", "a", 1)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{hello, {}}, {asMember(hello, "a", strings.Repeat("d", 32)), {}}})
	target, err := connect.NewTarget(connect.Options{URI: uri, Managed: true})
	if err != nil {
		t.Fatal(err)
	}
	client, location, err := target.Open(t.Context(), chunkclient.Login{})
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	if _, err := target.DialMember(t.Context(), location, chunkclient.Login{}); err == nil || !strings.Contains(err.Error(), "member changed") {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}
