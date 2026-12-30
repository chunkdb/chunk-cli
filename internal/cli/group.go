package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/statement"
)

// groupCommand is one of the group commands. An empty action shows the group.
type groupCommand struct {
	action, member, successor string
	configuration             uint64
	json                      bool
}

const groupUsage = "usage: chunk-cli [options] group [show | add <member> | remove <member> | replace <member> [--with <member>] | transfer [--to <member>]] [--at-configuration <index>]"

func parseGroupCommand(args []string, json bool) (groupCommand, error) {
	command := groupCommand{json: json}
	if len(args) == 0 {
		return command, nil
	}
	action := strings.ToLower(args[0])
	switch action {
	case "show", "transfer":
		args = args[1:]
	case "add", "remove", "replace":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return command, fmt.Errorf("group %s needs a member ID; %s", action, groupUsage)
		}
		command.member = args[1]
		args = args[2:]
	default:
		if !strings.HasPrefix(action, "-") {
			return command, fmt.Errorf("unknown group command %q; %s", args[0], groupUsage)
		}
		action = "show"
	}
	if action != "show" {
		command.action = action
	}
	fs := flag.NewFlagSet("group", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&command.json, "json", json, "print the result as JSON")
	successorFlag := map[string]string{"replace": "with", "transfer": "to"}[action]
	if successorFlag != "" {
		fs.Func(successorFlag, "member ID", func(id string) error {
			command.successor = id
			if !chunkclient.ValidMemberID(id) {
				return errInvalidMember
			}
			return nil
		})
	}
	if command.member != "" {
		fs.Func("at-configuration", "make the change only at this configuration_index", func(text string) error {
			index, err := strconv.ParseUint(text, 10, 64)
			if err != nil || index == 0 {
				return errors.New("expected the configuration_index of the group")
			}
			command.configuration = index
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		return command, fmt.Errorf("group %s: %w", action, err)
	}
	if fs.NArg() != 0 {
		return command, fmt.Errorf("unexpected argument %q; %s", fs.Arg(0), groupUsage)
	}
	if command.member != "" && !chunkclient.ValidMemberID(command.member) {
		return command, fmt.Errorf("invalid member %q: %w", command.member, errInvalidMember)
	}
	if command.action == "replace" && command.successor == command.member {
		return command, errors.New("the member to replace and its successor are the same; leave out --with for a server that waits under the same ID")
	}
	return command, nil
}

var errInvalidMember = errors.New("a member ID has 1 to 64 lowercase letters, digits, _ or -, and starts with a letter or digit")

func (g groupCommand) statement() string {
	text := "ALTER REPLICATION GROUP "
	if g.action == "transfer" {
		text += "TRANSFER LEADERSHIP"
		if g.successor != "" {
			text += " TO '" + g.successor + "'"
		}
		return text
	}
	text += strings.ToUpper(g.action) + " MEMBER '" + g.member + "'"
	if g.successor != "" {
		text += " WITH '" + g.successor + "'"
	}
	if g.configuration != 0 {
		text += " AT CONFIGURATION " + strconv.FormatUint(g.configuration, 10)
	}
	return text
}

// repeatable reports a command that does nothing twice.
func (g groupCommand) repeatable() bool {
	return g.configuration != 0 || g.action == "transfer" && g.successor != ""
}

// outcome is what the members say about a change whose reply got lost.
type outcome int

const (
	outcomeUnknown outcome = iota
	outcomeDone
	outcomeNotDone
)

// settle compares the members before the change with the present ones. A voter
// and its replacement share a member ID, so only identities tell them apart. An
// identity that has left the group never comes back.
func (g groupCommand) settle(before, now *chunkclient.ReplicationGroupStatus) outcome {
	if before == nil {
		return outcomeUnknown
	}
	named := func(list []chunkclient.ReplicationMember, id string) string {
		for _, member := range list {
			if member.MemberID == id {
				return member.Identity
			}
		}
		return ""
	}
	in := func(identity string, lists ...[]chunkclient.ReplicationMember) bool {
		return slices.ContainsFunc(slices.Concat(lists...), func(m chunkclient.ReplicationMember) bool { return m.Identity == identity })
	}
	settled := len(now.IncomingVoters) == 0
	decide := func(done, unchanged bool) outcome {
		switch {
		case done:
			return outcomeDone
		case unchanged && settled:
			return outcomeNotDone
		}
		return outcomeUnknown
	}
	voter, learner := named(before.Voters, g.member), named(before.Learners, g.member)
	switch {
	case g.action == "add" && learner != "":
		return decide(in(learner, now.Voters), in(learner, now.Learners))
	case g.action == "remove" && learner+voter != "":
		// The learner goes first and the voter that it replaces stays.
		target := learner
		if target == "" {
			target = voter
		}
		stays := in(target, now.Voters, now.IncomingVoters, now.Learners)
		return decide(!stays, stays)
	case g.action != "replace" || voter == "":
		return outcomeUnknown
	}
	votes := in(voter, now.Voters, now.IncomingVoters)
	if g.successor != "" {
		successor := named(before.Learners, g.successor)
		return decide(!votes && successor != "" && in(successor, now.Voters), votes)
	}
	admitted := slices.ContainsFunc(slices.Concat(now.IncomingVoters, now.Learners), func(m chunkclient.ReplicationMember) bool {
		return m.Replaces == voter && !in(m.Identity, before.Learners)
	})
	replaced := slices.ContainsFunc(now.Voters, func(m chunkclient.ReplicationMember) bool {
		return m.MemberID == g.member && m.Identity != voter
	})
	return decide(admitted || !votes && replaced, votes)
}

// members reads the group. It returns nil if the reply says nothing.
func (g groupCommand) members(client *chunkclient.Client) (*chunkclient.ReplicationGroupStatus, error) {
	reply, err := client.Do("SHOW REPLICATION GROUP")
	if err != nil {
		return nil, err
	}
	group, err := chunkclient.ParseReplicationGroup(reply)
	if err != nil || group.State != "bootstrapped" {
		return nil, nil
	}
	return group, nil
}

// change sends the command and prints what the group did.
func (g groupCommand) change(session *connect.Session, retry time.Duration, stdout io.Writer) error {
	var reply chunkclient.Value
	// cause is the first unknown outcome of the change.
	var cause error
	// before has the members that the change names, for a repeat.
	var before *chunkclient.ReplicationGroupStatus
	send := func(client *chunkclient.Client) error {
		if !client.Info().Supports("quorum_failover") {
			return errors.New("the server does not support quorum_failover")
		}
		if retry > 0 && g.configuration != 0 && cause == nil {
			group, err := g.members(client)
			if err != nil && (connect.UnknownOutcome(err) || client.Broken() != nil || connect.IsLeaderRefusal(err)) {
				return err
			}
			if before = nil; group != nil && group.ConfigurationIndex == g.configuration {
				before = group
			}
		}
		replies, err := client.Pipeline([]chunkclient.Request{{Statement: g.statement(), MinTimeout: statement.TransferTimeout}})
		if err == nil && replies[0].Err != nil {
			err = replies[0].Err
		}
		if err != nil {
			if cause == nil && connect.UnknownOutcome(err) {
				cause = err
			}
			return err
		}
		reply = replies[0].Value
		return nil
	}
	var err error
	switch {
	case g.action == "transfer" && g.successor == "":
		err = session.RequestHere(send)
	case retry > 0 && g.repeatable():
		err = session.RequestChange(retry, send)
	default:
		err = session.Request(send)
	}
	if cause == nil && connect.UnknownOutcome(err) {
		return fmt.Errorf("the change was not sent: %v", err)
	}
	if cause != nil && connect.HasServerReason(err, "INVALID_ARGUMENT", "configuration_changed") {
		// The first attempt or another change came through. The members tell.
		result := outcomeUnknown
		if now, _ := g.members(session.Client); now != nil && now.ConfigurationIndex < g.configuration {
			result = outcomeNotDone // The group has never had this configuration.
		} else if now != nil {
			result = g.settle(before, now)
		}
		switch result {
		case outcomeDone:
			return g.print(chunkclient.Value{Kind: chunkclient.KindSimple, Text: "OK"}, stdout)
		case outcomeUnknown:
			err = connect.Unresolved(cause, err)
		}
	}
	if err != nil {
		return explainGroupError(err)
	}
	return g.print(reply, stdout)
}

func (g groupCommand) print(reply chunkclient.Value, stdout io.Writer) error {
	if g.action == "transfer" {
		transfer, err := chunkclient.ParseLeadershipTransfer(reply)
		if err != nil || g.json {
			if err == nil {
				err = output.PrintReply(stdout, reply, true)
			}
			return err
		}
		_, err = fmt.Fprintf(stdout, "member %s leads in term %d at %s\n", transfer.LeaderID, transfer.Term, transfer.LeaderEndpoint)
		return err
	}
	if err := chunkclient.ValidateOK("ALTER REPLICATION GROUP", reply); err != nil {
		return err
	}
	if g.json {
		fields := output.OrderedMap{{Key: "change", Value: g.action}, {Key: "member_id", Value: g.member}}
		if g.successor != "" {
			fields = append(fields, output.Field{Key: "successor", Value: g.successor})
		}
		return output.WriteJSON(stdout, fields)
	}
	var text string
	switch {
	case g.action == "add":
		text = "member " + g.member + " has a vote"
	case g.action == "remove":
		text = "member " + g.member + " is out of the group"
	case g.successor != "":
		text = "member " + g.successor + " has the vote of " + g.member + ", and " + g.member + " is out of the group"
	default:
		text = "the new server " + g.member + " is in the group and takes the vote once it has a copy of the data"
	}
	_, err := fmt.Fprintln(stdout, text)
	return err
}

// explainGroupError adds what to do. The error of the server stays inside.
func explainGroupError(err error) error {
	var server *chunkclient.ServerError
	if !errors.As(err, &server) {
		if connect.UnknownOutcome(err) {
			return fmt.Errorf("%w; run group to see what the group did", err)
		}
		return err
	}
	advice := map[string]string{
		"configuration_changed": "the group has other members by now; run group and decide again",
		"membership_pending":    "another change or a transfer is not complete; run the command again in a moment",
		"unknown_member":        "the group has no member with this ID",
		"invalid_membership":    "add and --with take a learner, replace and transfer a voter, and one voter has to stay",
		"would_lose_quorum":     "too few voters are connected and close behind for this change; bring a voter back first",
		"leader_removal":        "this member leads; run group transfer first",
		"member_alive":          "the old server is still in contact with the leader; stop it and run the command again",
		"no_replacement":        "no server waits under this member ID; start one with an empty directory",
		"ambiguous_replacement": "several servers wait under this member ID, or another learner already replaces the voter; stop or remove the wrong one",
		"endpoint_in_use":       "the server that waits has the endpoint of another member",
		"group_full":            "the group has 64 members",
		"learner_behind":        "the learner has not caught up yet; see progress in group",
		"member_feature":        "the program of that member lacks a feature of the group; upgrade it",
	}[server.Keys["reason"]]
	if server.Code == "OUTCOME_UNKNOWN" {
		advice = "run group to see what the group did"
	}
	if advice == "" || server.Code != "INVALID_ARGUMENT" && server.Code != "OUTCOME_UNKNOWN" {
		return err
	}
	return fmt.Errorf("%w; %s", err, advice)
}

// describeCopies gives each running copy of a member one line of the text
// output. The fields of the server stay in the output of --json alone.
func describeCopies(reply chunkclient.Value) chunkclient.Value {
	group, err := chunkclient.ParseReplicationGroup(reply)
	progress, _ := reply.Lookup("progress")
	if err != nil || len(progress.Items) != len(group.Progress) {
		return reply
	}
	bulk := func(text string) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(text)}
	}
	var lines []chunkclient.Value
	describe := func(member, identity string, c *chunkclient.ReplicationCopy) {
		if c == nil {
			return
		}
		amount := func(have uint64, total *uint64, unit string) string {
			if total == nil {
				return fmt.Sprintf("%d %s", have, unit)
			}
			return fmt.Sprintf("%d of %d %s", have, *total, unit)
		}
		text := fmt.Sprintf("%s (%s), %s, %s, %s, no movement for %d ms, %d failed tries", member, identity, c.State,
			amount(c.Bytes, c.TotalBytes, "bytes"), amount(c.Files, c.TotalFiles, "files"), c.IdleMs, c.FailedTries)
		lines = append(lines, chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{{Key: bulk("copy"), Value: bulk(text)}}})
	}
	without := func(entries []chunkclient.MapEntry) []chunkclient.MapEntry {
		return slices.DeleteFunc(slices.Clone(entries), func(entry chunkclient.MapEntry) bool { return string(entry.Key.Bulk) == "copy" })
	}
	describe(group.MemberID, group.Identity, group.Copy)
	for i, member := range group.Progress {
		describe(member.MemberID, member.Identity, member.Copy)
		progress.Items[i].Map = without(progress.Items[i].Map)
	}
	reply.Map = without(reply.Map)
	if len(lines) != 0 {
		reply.Map = append(reply.Map, chunkclient.MapEntry{Key: bulk("copies"), Value: chunkclient.Value{Kind: chunkclient.KindArray, Items: lines}})
	}
	return reply
}

// describeChanges puts each pending change of the members into words for the
// text output, one line each. A kind that this program does not know keeps its
// fields.
func describeChanges(reply chunkclient.Value) {
	group, err := chunkclient.ParseReplicationGroup(reply)
	list, _ := reply.Lookup("pending_changes")
	if err != nil || len(list.Items) != len(group.PendingChanges) {
		return
	}
	for i, change := range group.PendingChanges {
		if !change.Known() {
			continue
		}
		text := fmt.Sprintf("%s %s (%s)", change.Kind, change.MemberID, change.Identity)
		if change.SuccessorID != "" {
			text += fmt.Sprintf(" with %s (%s)", change.SuccessorID, change.SuccessorIdentity)
		}
		text += ", " + change.State
		if change.FromConfiguration != nil {
			text += fmt.Sprintf(", from configuration %d", *change.FromConfiguration)
		}
		bulk := func(text string) chunkclient.Value {
			return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(text)}
		}
		list.Items[i] = chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{{Key: bulk("change"), Value: bulk(text)}}}
	}
}

// runGroup connects and runs one group command.
func runGroup(opts globalOptions, command groupCommand, term output.Console, stdout io.Writer) error {
	opts.Managed = true
	target, err := connect.NewTarget(opts.Options)
	if err != nil {
		return err
	}
	login, err := connect.Login(opts.Options, target.FirstEndpoint(), term)
	if err != nil {
		return err
	}
	if command.action == "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		reply, err := target.InspectGroup(ctx, login)
		if err != nil {
			return err
		}
		if !command.json {
			describeChanges(reply)
			reply = describeCopies(reply)
		}
		return output.PrintReply(stdout, reply, command.json)
	}
	client, location, err := target.OpenCommand(login, opts.Statement.RetryID)
	if err != nil {
		return err
	}
	session := &connect.Session{Client: client, Target: target, Login: login, Location: location}
	defer func() { _ = session.Close() }()
	return command.change(session, opts.Statement.RetryID, stdout)
}
