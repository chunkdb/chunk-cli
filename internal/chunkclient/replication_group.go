package chunkclient

import (
	"fmt"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

// GroupIdentity is immutable across elections and changes to the voting set.
type GroupIdentity struct {
	GroupID, Genesis, RosterDigest string
}

// ReplicationGroup describes the local member. Identity fields are available
// after bootstrap. Role stays empty on a member without election admission.
type ReplicationGroup struct {
	GroupIdentity
	State, MemberID, Role, LeaderID string
	LeaderEndpoint                  chunkuri.Endpoint
	Term                            uint64
	WritesFenced, ElectionsFenced   bool
}

// Serving reports a leader that admits writes in its term.
func (g ReplicationGroup) Serving() bool {
	return g.State == "bootstrapped" && g.Role == "leader" && g.LeaderID == g.MemberID &&
		g.Term != 0 && !g.WritesFenced && !g.ElectionsFenced
}

// ReplicationVoter identifies a roster member and the user it authenticates as.
type ReplicationVoter struct {
	MemberID, Endpoint, PeerUser string
}

// ReplicationPosition identifies a committed log entry by term and index.
type ReplicationPosition struct {
	Term, Index uint64
}

// ReplicationGroupStatus is the SHOW reply. Commit is nil when the member
// reports no committed position. IncomingVoters is the proposed voting set
// during a membership change.
type ReplicationGroupStatus struct {
	ReplicationGroup
	Voters, IncomingVoters, Learners []ReplicationVoter
	Commit                           *ReplicationPosition
	// Mode is membership or synchronous, empty on servers that omit it.
	Mode string
	// DurableIndex and AppliedDurableIndex are the synced ends of the log and
	// of the tables with synchronous writes.
	DurableIndex, AppliedDurableIndex *uint64
	// Progress is the leader's view of the other members.
	Progress []ReplicationProgress
}

// ReplicationProgress is how far one member confirmed the leader's log.
type ReplicationProgress struct {
	MemberID      string
	MatchedIndex  uint64
	NeedsSnapshot bool
}

const maxGroupMembers = 64

func validMemberID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && id[0] != '_' && id[0] != '-' &&
		strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func validDigest(text string) bool {
	return len(text) == 64 && strings.Trim(text, "0123456789abcdef") == ""
}

// A peer URI supplies only a host and port. Never import credentials,
// alternate addresses, a table or transport settings from a peer.
func groupEndpoint(raw string) (chunkuri.Endpoint, error) {
	host, ok := strings.CutPrefix(raw, "chunks://")
	if !ok || len(raw) > 255 {
		return chunkuri.Endpoint{}, fmt.Errorf("invalid group endpoint")
	}
	return chunkuri.ParseEndpoint(strings.TrimSuffix(host, "/"))
}

func parseGroupIdentity(command string, value Value) (ReplicationGroup, error) {
	var group ReplicationGroup
	if err := validateReplyFields(command, value, replyField{"state", KindBulk, false}); err != nil {
		return group, err
	}
	text := func(name string) string {
		field, _ := value.Lookup(name)
		return string(field.Bulk)
	}
	group.State = text("state")
	election := false
	for _, entry := range value.Map {
		field := string(entry.Key.Bulk)
		switch field {
		case "writes_fenced", "elections_fenced", "voters", "incoming_voters", "learners":
			if group.State == "standalone" {
				return group, fmt.Errorf("%s: unexpected %s for standalone server", command, field)
			}
		case "role", "leader_id", "leader_endpoint":
			election = true
			fallthrough
		case "group_id", "member_id", "genesis", "roster_digest", "term", "commit_term", "commit_index":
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
		if strings.Trim(group.GroupID, "0") == "" || !validMemberID(group.MemberID) ||
			!validDigest(group.Genesis) || strings.Trim(group.Genesis, "0") == "" || !validDigest(group.RosterDigest) {
			return group, fmt.Errorf("%s: invalid member identity or digest", command)
		}
	}
	if term, found := value.Lookup("term"); found || election {
		if err := validateReplyFields(command, value, replyField{"term", replyUint, false}); err != nil {
			return group, err
		}
		group.Term, _ = term.Uint64()
	}
	if !election {
		if !group.WritesFenced || !group.ElectionsFenced {
			return group, fmt.Errorf("%s: missing election fields", command)
		}
		return group, nil
	}
	if err := validateReplyFields(command, value, replyField{"role", KindBulk, false},
		replyField{"leader_id", KindBulk, false}, replyField{"leader_endpoint", KindBulk, false}); err != nil {
		return group, err
	}
	group.Role, group.LeaderID = text("role"), text("leader_id")
	switch group.Role {
	case "leader", "follower", "candidate", "learner", "removed", "fenced":
	default:
		return group, fmt.Errorf("%s: invalid group role", command)
	}
	if group.LeaderID != "" || text("leader_endpoint") != "" {
		endpoint, err := groupEndpoint(text("leader_endpoint"))
		if err != nil || !validMemberID(group.LeaderID) {
			return group, fmt.Errorf("%s: invalid leader identity or endpoint", command)
		}
		group.LeaderEndpoint = endpoint
	}
	if group.Role == "leader" && group.LeaderID != group.MemberID || !group.WritesFenced && !group.Serving() {
		return group, fmt.Errorf("%s: inconsistent leader or write fence", command)
	}
	return group, nil
}

func parseGroupMembers(command, key string, list Value) ([]ReplicationVoter, error) {
	if len(list.Items) > maxGroupMembers {
		return nil, fmt.Errorf("%s: too many %s", command, key)
	}
	members := make([]ReplicationVoter, len(list.Items))
	for i, item := range list.Items {
		if err := validateReplyFields(command, item, replyField{"member_id", KindBulk, false},
			replyField{"endpoint", KindBulk, false}, replyField{"peer_user", KindBulk, false}); err != nil {
			return nil, err
		}
		id, _ := item.Lookup("member_id")
		endpoint, _ := item.Lookup("endpoint")
		user, _ := item.Lookup("peer_user")
		member := ReplicationVoter{string(id.Bulk), string(endpoint.Bulk), string(user.Bulk)}
		if !validMemberID(member.MemberID) || member.Endpoint == "" || member.PeerUser == "" ||
			i > 0 && member.MemberID <= members[i-1].MemberID {
			return nil, fmt.Errorf("%s: invalid member %d in %s", command, i, key)
		}
		members[i] = member
	}
	return members, nil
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
	if group.State == "standalone" {
		return status, nil
	}
	position := func(term, index string) (*ReplicationPosition, error) {
		termValue, hasTerm := value.Lookup(term)
		indexValue, hasIndex := value.Lookup(index)
		if !hasTerm && !hasIndex {
			return nil, nil
		}
		if err := validateReplyFields(command, value, replyField{term, replyUint, false}, replyField{index, replyUint, false}); err != nil {
			return nil, err
		}
		cut := &ReplicationPosition{}
		cut.Term, _ = termValue.Uint64()
		cut.Index, _ = indexValue.Uint64()
		return cut, nil
	}
	if status.Commit, err = position("commit_term", "commit_index"); err != nil {
		return nil, err
	}
	if _, err := position("last_term", "last_index"); err != nil {
		return nil, err
	}
	for _, field := range []replyField{{"applied_index", replyUint, false}, {"voted_for", KindBulk, false}} {
		if _, found := value.Lookup(field.name); found {
			if err := validateReplyFields(command, value, field); err != nil {
				return nil, err
			}
		}
	}
	if err := parseSynchronousStatus(command, value, status); err != nil {
		return nil, err
	}
	// A joint configuration can list a voter in both voting sets. A learner
	// belongs to neither.
	members := make(map[string]ReplicationVoter)
	for _, set := range []struct {
		key  string
		list *[]ReplicationVoter
	}{{"voters", &status.Voters}, {"incoming_voters", &status.IncomingVoters}, {"learners", &status.Learners}} {
		list, found := value.Lookup(set.key)
		if !found && set.key != "voters" {
			continue
		}
		if err := validateReplyFields(command, value, replyField{set.key, KindArray, false}); err != nil {
			return nil, err
		}
		if *set.list, err = parseGroupMembers(command, set.key, list); err != nil {
			return nil, err
		}
		for _, member := range *set.list {
			if other, seen := members[member.MemberID]; seen && (set.key != "incoming_voters" || other != member) {
				return nil, fmt.Errorf("%s: conflicting entries for member %s", command, member.MemberID)
			}
			members[member.MemberID] = member
		}
	}
	// A removed member stays in no set. A fenced one can be either.
	_, local := members[group.MemberID]
	local = local || group.Role == "removed" || group.Role == "fenced"
	if group.State == "bootstrapped" && (!local || len(status.Voters) == 0) || group.State == "bootstrap_required" && len(members) != 0 {
		return nil, fmt.Errorf("%s: voters disagree with group state", command)
	}
	return status, nil
}

// parseSynchronousStatus reads the fields of a group that can take writes
// with a quorum. Servers without that mode omit them.
func parseSynchronousStatus(command string, value Value, status *ReplicationGroupStatus) error {
	if mode, found := value.Lookup("mode"); found {
		if err := validateReplyFields(command, value, replyField{"mode", KindBulk, false}); err != nil {
			return err
		}
		status.Mode = string(mode.Bulk)
	}
	for _, field := range []struct {
		name string
		dst  **uint64
	}{{"durable_index", &status.DurableIndex}, {"applied_durable_index", &status.AppliedDurableIndex}} {
		if index, found := value.Lookup(field.name); found {
			if err := validateReplyFields(command, value, replyField{field.name, replyUint, false}); err != nil {
				return err
			}
			number, _ := index.Uint64()
			*field.dst = &number
		}
	}
	progress, found := value.Lookup("progress")
	if !found {
		return nil
	}
	if err := validateReplyFields(command, value, replyField{"progress", KindArray, false}); err != nil {
		return err
	}
	for _, item := range progress.Items {
		if err := validateReplyFields(command, item, replyField{"member_id", KindBulk, false},
			replyField{"matched_index", replyUint, false}, replyField{"needs_snapshot", KindBool, false}); err != nil {
			return err
		}
		id, _ := item.Lookup("member_id")
		matched, _ := item.Lookup("matched_index")
		snapshot, _ := item.Lookup("needs_snapshot")
		if !validMemberID(string(id.Bulk)) {
			return fmt.Errorf("%s: invalid member in progress", command)
		}
		index, _ := matched.Uint64()
		status.Progress = append(status.Progress, ReplicationProgress{string(id.Bulk), index, snapshot.Bool})
	}
	return nil
}
