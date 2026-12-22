package chunkclient

import (
	"fmt"
	"strings"
)

// ReplicationGroup describes the local member. Identity fields are available
// after bootstrap.
type ReplicationGroup struct {
	State                                    string
	WritesFenced, ElectionsFenced            bool
	GroupID, MemberID, Genesis, RosterDigest string
}

// ReplicationVoter identifies a roster member and the user it authenticates as.
type ReplicationVoter struct {
	MemberID, Endpoint, PeerUser string
}

// ReplicationPosition identifies a committed log entry by term and index.
type ReplicationPosition struct {
	Term, Index uint64
}

// ReplicationGroupStatus includes the committed position only when the
// member can serve committed log entries.
type ReplicationGroupStatus struct {
	ReplicationGroup
	Voters []ReplicationVoter
	Commit *ReplicationPosition
}

func parseGroupIdentity(command string, value Value) (ReplicationGroup, error) {
	var group ReplicationGroup
	if err := validateReplyFields(command, value, replyField{"state", KindBulk, false}); err != nil {
		return group, err
	}
	text := func(key string) string {
		field, _ := value.Lookup(key)
		return string(field.Bulk)
	}
	group.State = text("state")
	for _, entry := range value.Map {
		field := string(entry.Key.Bulk)
		switch field {
		case "writes_fenced", "elections_fenced", "voters":
			if group.State == "standalone" {
				return group, fmt.Errorf("%s: unexpected %s for standalone server", command, field)
			}
		case "group_id", "member_id", "genesis", "roster_digest", "commit_term", "commit_index":
			if group.State != "bootstrapped" {
				return group, fmt.Errorf("%s: unexpected %s before bootstrap", command, field)
			}
		}
	}
	switch group.State {
	case "standalone":
		return group, nil
	case "bootstrap_required", "bootstrapped":
	default:
		return group, fmt.Errorf("%s: invalid state %q", command, group.State)
	}
	if err := validateReplyFields(command, value, replyField{"writes_fenced", KindBool, false}, replyField{"elections_fenced", KindBool, false}); err != nil {
		return group, err
	}
	writes, _ := value.Lookup("writes_fenced")
	elections, _ := value.Lookup("elections_fenced")
	group.WritesFenced, group.ElectionsFenced = writes.Bool, elections.Bool
	if group.State == "bootstrapped" {
		if err := validateReplyFields(command, value, replyField{"group_id", replyEpoch, false}, replyField{"member_id", KindBulk, false},
			replyField{"genesis", KindBulk, false}, replyField{"roster_digest", KindBulk, false}); err != nil {
			return group, err
		}
		group.GroupID, group.MemberID = text("group_id"), text("member_id")
		group.Genesis, group.RosterDigest = text("genesis"), text("roster_digest")
		if group.MemberID == "" || !validDigest(group.Genesis) || !validDigest(group.RosterDigest) {
			return group, fmt.Errorf("%s: invalid member identity or digest", command)
		}
	}
	return group, nil
}

func validDigest(text string) bool {
	return len(text) == 64 && strings.Trim(text, "0123456789abcdef") == ""
}

// ParseReplicationGroup decodes SHOW REPLICATION GROUP, including a
// zero-valued committed position at genesis.
func ParseReplicationGroup(value Value) (*ReplicationGroupStatus, error) {
	const command = "SHOW REPLICATION GROUP"
	group, err := parseGroupIdentity(command, value)
	if err != nil {
		return nil, err
	}
	status := &ReplicationGroupStatus{ReplicationGroup: group}
	term, hasTerm := value.Lookup("commit_term")
	index, hasIndex := value.Lookup("commit_index")
	if hasTerm || hasIndex {
		if err := validateReplyFields(command, value, replyField{"commit_term", replyUint, false}, replyField{"commit_index", replyUint, false}); err != nil {
			return nil, err
		}
		status.Commit = &ReplicationPosition{}
		status.Commit.Term, _ = term.Uint64()
		status.Commit.Index, _ = index.Uint64()
	}
	if group.State == "standalone" {
		return status, nil
	}
	if err := validateReplyFields(command, value, replyField{"voters", KindArray, false}); err != nil {
		return nil, err
	}
	voters, _ := value.Lookup("voters")
	status.Voters = make([]ReplicationVoter, len(voters.Items))
	local := false
	for i, voter := range voters.Items {
		if err := validateReplyFields(command, voter, replyField{"member_id", KindBulk, false},
			replyField{"endpoint", KindBulk, false}, replyField{"peer_user", KindBulk, false}); err != nil {
			return nil, err
		}
		member, _ := voter.Lookup("member_id")
		endpoint, _ := voter.Lookup("endpoint")
		user, _ := voter.Lookup("peer_user")
		id := string(member.Bulk)
		if id == "" || len(endpoint.Bulk) == 0 || len(user.Bulk) == 0 || i > 0 && id <= status.Voters[i-1].MemberID {
			return nil, fmt.Errorf("%s: invalid voter %d", command, i)
		}
		local = local || id == group.MemberID
		status.Voters[i] = ReplicationVoter{id, string(endpoint.Bulk), string(user.Bulk)}
	}
	if group.State == "bootstrapped" && !local || group.State == "bootstrap_required" && len(status.Voters) != 0 {
		return nil, fmt.Errorf("%s: voters disagree with group state", command)
	}
	return status, nil
}
