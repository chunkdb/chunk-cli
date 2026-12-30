package chunkclient

import (
	"fmt"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

// GroupIdentity stays the same through elections and changes of the members.
type GroupIdentity struct {
	GroupID, Genesis string
}

// ReplicationGroup describes the local server. State is standalone,
// bootstrapped for a member of a group, or waiting or joining for a server
// that looks for its group and says why in Reason. Identity belongs to one data
// directory, so a member with a new disk has another one under the same
// MemberID. Role stays empty on a member without election admission. Later
// servers can report other states and roles, which serve nothing here.
type ReplicationGroup struct {
	GroupIdentity
	State, MemberID, Identity string
	Reason                    string
	Role, LeaderID            string
	LeaderEndpoint            chunkuri.Endpoint
	Term                      uint64
	// ConfigurationIndex rises with each committed change of the members.
	ConfigurationIndex            uint64
	WritesFenced, ElectionsFenced bool
}

// Serving reports a leader that admits writes in its term.
func (g ReplicationGroup) Serving() bool {
	return g.State == "bootstrapped" && g.Role == "leader" && g.LeaderID == g.MemberID &&
		g.Term != 0 && !g.WritesFenced && !g.ElectionsFenced
}

// ReplicationMember is one entry of the member lists. Replaces is the identity
// of the voter whose vote this member takes, or empty.
type ReplicationMember struct {
	MemberID, Identity, Endpoint, Replaces string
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
	Voters, IncomingVoters, Learners []ReplicationMember
	// Joining lists the servers that wait to replace the member with the same
	// ID. Only the leader reports it.
	Joining []ReplicationMember
	Commit  *ReplicationPosition
	// Mode is synchronous: a quorum confirms every write.
	Mode string
	// DurableIndex and AppliedDurableIndex are the synced ends of the log and
	// of the tables.
	DurableIndex, AppliedDurableIndex *uint64
	// Progress is the leader's view of the other members.
	Progress []ReplicationProgress
	// FailuresTolerated is how many more voters can fail before writes stop,
	// reported by the leader.
	FailuresTolerated *uint64
}

// LeadershipTransfer names the leader after a transfer.
type LeadershipTransfer struct {
	LeaderID, LeaderEndpoint string
	Term                     uint64
}

// ParseLeadershipTransfer decodes the reply of TRANSFER LEADERSHIP.
func ParseLeadershipTransfer(value Value) (LeadershipTransfer, error) {
	const command = "ALTER REPLICATION GROUP TRANSFER LEADERSHIP"
	if err := validateReplyFields(command, value, replyField{"leader_id", KindBulk, false},
		replyField{"leader_endpoint", KindBulk, false}, replyField{"term", replyUint, false}); err != nil {
		return LeadershipTransfer{}, err
	}
	id, _ := value.Lookup("leader_id")
	endpoint, _ := value.Lookup("leader_endpoint")
	term, _ := value.Lookup("term")
	transfer := LeadershipTransfer{LeaderID: string(id.Bulk), LeaderEndpoint: string(endpoint.Bulk)}
	transfer.Term, _ = term.Uint64()
	if !ValidMemberID(transfer.LeaderID) {
		return LeadershipTransfer{}, fmt.Errorf("%s: invalid leader_id", command)
	}
	return transfer, nil
}

// ReplicationProgress is how far one member confirmed and applied the
// leader's log.
type ReplicationProgress struct {
	MemberID, Identity         string
	Connected                  bool
	MatchedIndex, AppliedIndex uint64
	NeedsSnapshot              bool
}

const maxGroupMembers = 64

// ValidMemberID checks the name of a group member.
func ValidMemberID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && id[0] != '_' && id[0] != '-' &&
		strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

// validIdentity accepts the 32 hex digits of a group or member, never zero.
func validIdentity(text string) bool {
	return ValidEpoch(text) && strings.Trim(text, "0") != ""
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
		switch string(entry.Key.Bulk) {
		case "role", "leader_id", "leader_endpoint":
			election = true
		}
	}
	switch group.State {
	case "standalone":
		return group, nil
	case "bootstrapped":
	default:
		// The server is in no group, or its state is newer than this client.
		group.WritesFenced, group.ElectionsFenced = true, true
		for _, field := range []struct {
			name string
			dst  *string
		}{{"member_id", &group.MemberID}, {"reason", &group.Reason}} {
			if _, found := value.Lookup(field.name); found {
				if err := validateReplyFields(command, value, replyField{field.name, KindBulk, false}); err != nil {
					return group, err
				}
				*field.dst = text(field.name)
			}
		}
		return group, nil
	}
	if err := validateReplyFields(command, value, replyField{"writes_fenced", KindBool, false}, replyField{"elections_fenced", KindBool, false}); err != nil {
		return group, err
	}
	writes, _ := value.Lookup("writes_fenced")
	elections, _ := value.Lookup("elections_fenced")
	group.WritesFenced, group.ElectionsFenced = writes.Bool, elections.Bool
	if err := validateReplyFields(command, value, replyField{"group_id", replyEpoch, false}, replyField{"member_id", KindBulk, false},
		replyField{"identity", replyEpoch, false}, replyField{"genesis", KindBulk, false}, replyField{"configuration_index", replyUint, false}); err != nil {
		return group, err
	}
	group.GroupID, group.Genesis = text("group_id"), text("genesis")
	group.MemberID, group.Identity = text("member_id"), text("identity")
	index, _ := value.Lookup("configuration_index")
	group.ConfigurationIndex, _ = index.Uint64()
	if !validIdentity(group.GroupID) || !ValidMemberID(group.MemberID) || !validIdentity(group.Identity) ||
		!validDigest(group.Genesis) || strings.Trim(group.Genesis, "0") == "" {
		return group, fmt.Errorf("%s: invalid member identity or digest", command)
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
	if group.LeaderID != "" || text("leader_endpoint") != "" {
		endpoint, err := groupEndpoint(text("leader_endpoint"))
		if err != nil || !ValidMemberID(group.LeaderID) {
			return group, fmt.Errorf("%s: invalid leader identity or endpoint", command)
		}
		group.LeaderEndpoint = endpoint
	}
	if !knownRole(group.Role) {
		return group, nil // No route takes a member with this role.
	}
	if group.Role == "leader" && group.LeaderID != group.MemberID || !group.WritesFenced && !group.Serving() {
		return group, fmt.Errorf("%s: inconsistent leader or write fence", command)
	}
	return group, nil
}

func knownRole(role string) bool {
	switch role {
	case "leader", "follower", "candidate", "learner", "joining", "removed", "fenced":
		return true
	}
	return false
}

// parseGroupMembers reads a list in ascending member ID order. During a
// replacement two entries can share a member ID, so only the identity is a key.
func parseGroupMembers(command, key string, list Value) ([]ReplicationMember, error) {
	if len(list.Items) > maxGroupMembers {
		return nil, fmt.Errorf("%s: too many %s", command, key)
	}
	members := make([]ReplicationMember, len(list.Items))
	for i, item := range list.Items {
		if err := validateReplyFields(command, item, replyField{"member_id", KindBulk, false},
			replyField{"identity", replyEpoch, false}, replyField{"endpoint", KindBulk, false}); err != nil {
			return nil, err
		}
		id, _ := item.Lookup("member_id")
		identity, _ := item.Lookup("identity")
		endpoint, _ := item.Lookup("endpoint")
		member := ReplicationMember{MemberID: string(id.Bulk), Identity: string(identity.Bulk), Endpoint: string(endpoint.Bulk)}
		if replaces, found := item.Lookup("replaces"); found {
			if err := validateReplyFields(command, item, replyField{"replaces", replyEpoch, false}); err != nil {
				return nil, err
			}
			member.Replaces = string(replaces.Bulk)
		}
		ordered := i == 0 || member.MemberID > members[i-1].MemberID ||
			member.MemberID == members[i-1].MemberID && member.Identity > members[i-1].Identity
		if !ordered || !ValidMemberID(member.MemberID) || !validIdentity(member.Identity) || member.Endpoint == "" ||
			member.Replaces == member.Identity {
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
	if group.State != "bootstrapped" {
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
	members := make(map[string]ReplicationMember)
	for _, set := range []struct {
		key  string
		list *[]ReplicationMember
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
			if other, seen := members[member.Identity]; seen && (set.key != "incoming_voters" || other != member) {
				return nil, fmt.Errorf("%s: conflicting entries for member %s", command, member.MemberID)
			}
			members[member.Identity] = member
		}
	}
	if waiting, found := value.Lookup("joining"); found {
		if err := validateReplyFields(command, value, replyField{"joining", KindArray, false}); err != nil {
			return nil, err
		}
		if status.Joining, err = parseGroupMembers(command, "joining", waiting); err != nil {
			return nil, err
		}
	}
	// A removed member is in no set. A fenced one can be either. A joining one
	// does not have the log of its group yet.
	_, local := members[group.Identity]
	local = local || group.Role == "removed" || group.Role == "fenced" || !knownRole(group.Role)
	if group.Role != "joining" && (!local || len(status.Voters) == 0) {
		return nil, fmt.Errorf("%s: voters disagree with the local member", command)
	}
	return status, nil
}

// parseSynchronousStatus reads the durable positions and the leader's view of
// the other members.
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
	}{{"durable_index", &status.DurableIndex}, {"applied_durable_index", &status.AppliedDurableIndex}, {"failures_tolerated", &status.FailuresTolerated}} {
		if reported, found := value.Lookup(field.name); found {
			if err := validateReplyFields(command, value, replyField{field.name, replyUint, false}); err != nil {
				return err
			}
			number, _ := reported.Uint64()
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
			replyField{"identity", replyEpoch, false}, replyField{"connected", KindBool, false}, replyField{"matched_index", replyUint, false},
			replyField{"applied_index", replyUint, false}, replyField{"needs_snapshot", KindBool, false}); err != nil {
			return err
		}
		id, _ := item.Lookup("member_id")
		identity, _ := item.Lookup("identity")
		connected, _ := item.Lookup("connected")
		matched, _ := item.Lookup("matched_index")
		applied, _ := item.Lookup("applied_index")
		snapshot, _ := item.Lookup("needs_snapshot")
		entry := ReplicationProgress{MemberID: string(id.Bulk), Identity: string(identity.Bulk), Connected: connected.Bool, NeedsSnapshot: snapshot.Bool}
		entry.MatchedIndex, _ = matched.Uint64()
		entry.AppliedIndex, _ = applied.Uint64()
		if !ValidMemberID(entry.MemberID) || !validIdentity(entry.Identity) {
			return fmt.Errorf("%s: invalid member in progress", command)
		}
		status.Progress = append(status.Progress, entry)
	}
	return nil
}
