package chunkclient

import (
	"fmt"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

// GroupIdentity is immutable across elections and changes to the voting set.
type GroupIdentity struct {
	GroupID, Genesis, RosterDigest string
}

// ReplicationGroup is the local member's view. Older members can report
// fenced membership without any election fields.
type ReplicationGroup struct {
	GroupIdentity
	State, MemberID, Role, LeaderID string
	LeaderEndpoint                  chunkuri.Endpoint
	Term                            uint64
	WritesFenced, ElectionsFenced   bool
}

func (g ReplicationGroup) Serving() bool {
	return g.State == "bootstrapped" && g.Role == "leader" && g.LeaderID == g.MemberID &&
		g.Term != 0 && !g.WritesFenced && !g.ElectionsFenced
}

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
	text := func(key string) string {
		field, _ := value.Lookup(key)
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
		return group, fmt.Errorf("%s: invalid group state", command)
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
			return group, fmt.Errorf("%s: invalid group identity or digest", command)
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

// ParseReplicationGroup checks the SHOW reply before displaying the roster.
// Joint configurations may list the same voter in both voting sets.
func ParseReplicationGroup(value Value) (ReplicationGroup, error) {
	const command = "SHOW REPLICATION GROUP"
	group, err := parseGroupIdentity(command, value)
	if err != nil || group.State == "standalone" {
		return group, err
	}
	for _, pair := range [][2]string{{"commit_term", "commit_index"}, {"last_term", "last_index"}} {
		_, term := value.Lookup(pair[0])
		_, index := value.Lookup(pair[1])
		if term || index {
			if err := validateReplyFields(command, value, replyField{pair[0], replyUint, false}, replyField{pair[1], replyUint, false}); err != nil {
				return group, err
			}
		}
	}
	for _, field := range []replyField{{"applied_index", replyUint, false}, {"voted_for", KindBulk, false}} {
		if _, ok := value.Lookup(field.name); ok {
			if err := validateReplyFields(command, value, field); err != nil {
				return group, err
			}
		}
	}
	type member struct{ endpoint, user string }
	members := make(map[string]member)
	for _, key := range []string{"voters", "incoming_voters", "learners"} {
		list, found := value.Lookup(key)
		if !found && key != "voters" {
			continue
		}
		if err := validateReplyFields(command, value, replyField{key, KindArray, false}); err != nil {
			return group, err
		}
		if len(list.Items) > 64 || group.State == "bootstrap_required" && len(list.Items) != 0 ||
			key == "voters" && group.State == "bootstrapped" && len(list.Items) == 0 {
			return group, fmt.Errorf("%s: invalid %s count", command, key)
		}
		previous := ""
		for _, item := range list.Items {
			if err := validateReplyFields(command, item, replyField{"member_id", KindBulk, false},
				replyField{"endpoint", KindBulk, false}, replyField{"peer_user", KindBulk, false}); err != nil {
				return group, err
			}
			id, _ := item.Lookup("member_id")
			endpoint, _ := item.Lookup("endpoint")
			user, _ := item.Lookup("peer_user")
			name, entry := string(id.Bulk), member{string(endpoint.Bulk), string(user.Bulk)}
			other, seen := members[name]
			if _, err := groupEndpoint(entry.endpoint); err != nil || !validMemberID(name) || name <= previous ||
				!cql.ValidIdentifier(entry.user) || len(entry.user) > 63 || seen && (key != "incoming_voters" || other != entry) {
				return group, fmt.Errorf("%s: invalid member in %s", command, key)
			}
			members[name], previous = entry, name
		}
	}
	if len(members) > 64 {
		return group, fmt.Errorf("%s: too many members", command)
	}
	return group, nil
}
