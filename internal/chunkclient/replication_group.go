package chunkclient

import (
	"cmp"
	"fmt"
	"slices"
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
// MemberID. A member with the role fenced has failed. Later
// servers can report other states and roles, which serve nothing here.
type ReplicationGroup struct {
	GroupIdentity
	State, MemberID, Identity string
	Reason                    string
	Role, LeaderID            string
	LeaderEndpoint            chunkuri.Endpoint
	Term                      uint64
	// ConfigurationIndex rises with each committed change of the members.
	ConfigurationIndex uint64
	WritesFenced       bool
}

// Serving reports a leader that admits writes in its term.
func (g ReplicationGroup) Serving() bool {
	return g.State == "bootstrapped" && g.Role == "leader" && g.LeaderID == g.MemberID &&
		g.Term != 0 && !g.WritesFenced
}

// ReplicationMember is one entry of the member lists. Replaces is the identity
// of the voter whose vote this member takes, or empty. WantsVote says of a
// learner whether it gets a vote by itself once it has caught up. It is nil in
// the other lists and on an earlier server.
type ReplicationMember struct {
	MemberID, Identity, Endpoint, Replaces string
	WantsVote                              *bool
}

// CompareMembers orders members by member ID and then by identity.
func CompareMembers(a, b ReplicationMember) int {
	return cmp.Or(strings.Compare(a.MemberID, b.MemberID), strings.Compare(a.Identity, b.Identity))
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
	// DurableIndex and AppliedDurableIndex are the synced ends of the log and
	// of the tables.
	DurableIndex, AppliedDurableIndex *uint64
	// Progress is the leader's view of the other members.
	Progress []ReplicationProgress
	// FailuresTolerated is how many more voters can fail before writes stop,
	// reported by the leader.
	FailuresTolerated *uint64
	// PendingChanges lists the changes of the members that are not complete,
	// reported by the leader. It is nil if the server does not report it.
	PendingChanges []ReplicationChange
	// EntryVersion and KnownFeatures are what the program of the member knows,
	// LogEntryVersion and LogFeatures what its log and directory need. They are
	// nil on an earlier server.
	EntryVersion, KnownFeatures, LogEntryVersion, LogFeatures *uint64
	// Copy is nil if the member takes no copy of the leader's directory, and on
	// an earlier server.
	Copy *ReplicationCopy
	// PeerSecretDigests is nil without ADMIN on * and on an earlier server.
	PeerSecretDigests []string
}

// ReplicationCopy is how far a member is with its copy of the leader's
// directory. State is waiting, preparing, copying or installing. Later servers
// can report others. The totals are nil until the leader has told them.
type ReplicationCopy struct {
	State                  string
	Bytes, Files           uint64
	TotalBytes, TotalFiles *uint64
	// FailedTries counts since the member needs the copy, and IdleMs since the
	// copy last got further.
	FailedTries, IdleMs uint64
}

// ReplicationChange is a change of the members that is not complete. Kind is
// join, add, remove or replace, and State proposed, joint or waiting. Later
// servers can report others. The members of an unknown kind can be empty.
type ReplicationChange struct {
	Kind, State                    string
	MemberID, Identity             string
	SuccessorID, SuccessorIdentity string
	// FromConfiguration is the configuration index before the change, nil if
	// the leader does not know it any more.
	FromConfiguration *uint64
}

// Known reports a kind of change that this program can describe.
func (c ReplicationChange) Known() bool {
	switch c.Kind {
	case "join", "add", "remove", "replace":
		return true
	}
	return false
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
	// EntryVersion and KnownFeatures are nil if the member has not told this
	// leader, and on an earlier server.
	EntryVersion, KnownFeatures *uint64
	// Copy is nil if the member takes none or has not told this leader, and on
	// an earlier server.
	Copy *ReplicationCopy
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
		group.WritesFenced = true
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
	if err := validateReplyFields(command, value, replyField{"writes_fenced", KindBool, false}); err != nil {
		return group, err
	}
	writes, _ := value.Lookup("writes_fenced")
	group.WritesFenced = writes.Bool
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
		if !group.WritesFenced {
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

// parseGroupMembers reads a list of members. During a replacement two entries
// can share a member ID, so only the identity is a key. The lists of a
// configuration are in ascending member ID order. The servers in joining have
// asked by themselves and come in any order.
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
		if wants, found := item.Lookup("wants_vote"); found {
			if err := validateReplyFields(command, item, replyField{"wants_vote", KindBool, false}); err != nil {
				return nil, err
			}
			member.WantsVote = &wants.Bool
		}
		ordered := i == 0 || CompareMembers(members[i-1], member) < 0
		if key == "joining" {
			ordered = !slices.ContainsFunc(members[:i], func(other ReplicationMember) bool { return other.Identity == member.Identity })
		}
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
	if err := parseLeaderView(command, value, status); err != nil {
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
		slices.SortFunc(status.Joining, CompareMembers)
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

// parseLeaderView reads the durable positions and the leader's view of
// the other members.
func parseLeaderView(command string, value Value, status *ReplicationGroupStatus) error {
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
	for _, field := range []struct {
		name string
		dst  **uint64
	}{{"entry_version", &status.EntryVersion}, {"known_features", &status.KnownFeatures},
		{"log_entry_version", &status.LogEntryVersion}, {"log_features", &status.LogFeatures}} {
		var err error
		if *field.dst, err = optionalUint(command, value, field.name); err != nil {
			return err
		}
	}
	var err error
	if status.Copy, err = parseCopy(command, value); err != nil {
		return err
	}
	if err := parsePendingChanges(command, value, status); err != nil {
		return err
	}
	if digests, found := value.Lookup("peer_secret_digests"); found {
		if err := validateReplyFields(command, value, replyField{"peer_secret_digests", KindArray, false}); err != nil {
			return err
		}
		status.PeerSecretDigests = make([]string, len(digests.Items))
		for i, digest := range digests.Items {
			if digest.Kind != KindBulk {
				return fmt.Errorf("%s: invalid peer_secret_digests", command)
			}
			status.PeerSecretDigests[i] = string(digest.Bulk)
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
		var err error
		if entry.EntryVersion, err = optionalUint(command, item, "entry_version"); err != nil {
			return err
		}
		if entry.KnownFeatures, err = optionalUint(command, item, "known_features"); err != nil {
			return err
		}
		if entry.Copy, err = parseCopy(command, item); err != nil {
			return err
		}
		status.Progress = append(status.Progress, entry)
	}
	return nil
}

// optionalUint returns nil for a field that is missing or NULL.
func optionalUint(command string, value Value, name string) (*uint64, error) {
	field, found := value.Lookup(name)
	if !found {
		return nil, nil
	}
	if err := validateReplyFields(command, value, replyField{name, replyUint, true}); err != nil {
		return nil, err
	}
	if field.Kind == KindNull {
		return nil, nil
	}
	number, err := field.Uint64()
	return &number, err
}

// parseCopy returns nil for a field that is missing or NULL.
func parseCopy(command string, value Value) (*ReplicationCopy, error) {
	field, found := value.Lookup("copy")
	if !found {
		return nil, nil
	}
	if err := validateReplyFields(command, value, replyField{"copy", KindMap, true}); err != nil {
		return nil, err
	}
	if field.Kind == KindNull {
		return nil, nil
	}
	if err := validateReplyFields(command, field, replyField{"state", KindBulk, false}, replyField{"bytes", replyUint, false}, replyField{"files", replyUint, false},
		replyField{"failed_tries", replyUint, false}, replyField{"idle_ms", replyUint, false}); err != nil {
		return nil, err
	}
	state, _ := field.Lookup("state")
	number := func(name string) uint64 {
		reported, _ := field.Lookup(name)
		n, _ := reported.Uint64()
		return n
	}
	c := &ReplicationCopy{State: string(state.Bulk), Bytes: number("bytes"), Files: number("files"), FailedTries: number("failed_tries"), IdleMs: number("idle_ms")}
	var err error
	if c.TotalBytes, err = optionalUint(command, field, "total_bytes"); err != nil {
		return nil, err
	}
	if c.TotalFiles, err = optionalUint(command, field, "total_files"); err != nil {
		return nil, err
	}
	return c, nil
}

func parsePendingChanges(command string, value Value, status *ReplicationGroupStatus) error {
	list, found := value.Lookup("pending_changes")
	if !found {
		return nil
	}
	if err := validateReplyFields(command, value, replyField{"pending_changes", KindArray, false}); err != nil {
		return err
	}
	status.PendingChanges = make([]ReplicationChange, len(list.Items))
	for i, item := range list.Items {
		if err := validateReplyFields(command, item, replyField{"kind", KindBulk, false}, replyField{"state", KindBulk, false}); err != nil {
			return err
		}
		text := func(name string) string {
			field, _ := item.Lookup(name)
			return string(field.Bulk)
		}
		change := ReplicationChange{Kind: text("kind"), State: text("state"), MemberID: text("member_id"), Identity: text("identity"),
			SuccessorID: text("successor_id"), SuccessorIdentity: text("successor_identity")}
		if change.Known() {
			var err error
			if change.FromConfiguration, err = optionalUint(command, item, "from_configuration"); err != nil {
				return err
			}
			if !ValidMemberID(change.MemberID) || !validIdentity(change.Identity) ||
				change.Kind == "replace" && (!ValidMemberID(change.SuccessorID) || !validIdentity(change.SuccessorIdentity)) {
				return fmt.Errorf("%s: invalid member in pending_changes", command)
			}
		} // Another kind can have other fields, or these with another meaning.
		status.PendingChanges[i] = change
	}
	return nil
}
