package connect

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

// Target copies share the identity and term established by the first sweep.
// A reconnect must never fall back to a different group or an older term.
// leader is the identity of the member that reported leadership in that term.
type groupRoute struct {
	identity chunkclient.GroupIdentity
	term     uint64
	leader   string
	stale    bool
	// accepted holds the addresses of members that took the login, and refused
	// those of servers that did not.
	accepted map[string]bool
	refused  map[string]loginRefusal
}

type loginRefusal struct {
	at   time.Time
	term uint64 // The highest term known then.
	err  error
}

// refusalMemory is how long a refused login does not go to the same address
// again. A server bans an address that fails too often. A member that has joined
// meanwhile and leads is asked before that.
const refusalMemory = 10 * time.Second

func (r *groupRoute) refuse(address string, err error) {
	if r.refused == nil {
		r.refused = make(map[string]loginRefusal)
	}
	r.refused[address] = loginRefusal{time.Now(), r.term, err}
	if withoutUsers(err) {
		delete(r.accepted, address) // It has a new directory.
	}
}

// accept remembers a member that has the users of the group. A server that
// waits or joins can only take a user of its own.
func (r *groupRoute) accept(address string, g *chunkclient.ReplicationGroup) bool {
	delete(r.refused, address)
	if g.State != "bootstrapped" || g.Role == "joining" {
		return false
	}
	if r.accepted == nil {
		r.accepted = make(map[string]bool)
	}
	r.accepted[address] = true
	return true
}

// loginRefused reports that this server does not take the user and password. A
// member that joins knows no users yet. Some builds of the server answer the
// same there as for a wrong password. A stale login is no verdict: the user
// changed during the login.
func loginRefused(err error) bool {
	var server *chunkclient.ServerError
	return errors.As(err, &server) && server.Code == "AUTH_FAILED" && server.Keys["reason"] != "stale_login"
}

// withoutUsers reports that this server knows no users of the group and has not
// checked the password.
func withoutUsers(err error) bool {
	var server *chunkclient.ServerError
	return errors.As(err, &server) && server.Code == "AUTH_FAILED" && server.LoginReason() == chunkclient.ReasonNoGroupUsers
}

func (r *groupRoute) observe(g *chunkclient.ReplicationGroup) error {
	if r.identity.GroupID == "" {
		r.identity = g.GroupIdentity
	} else if r.identity != g.GroupIdentity {
		return errors.New("replication group ID or genesis mismatch")
	}
	// The group ignores the votes of a member that it removed, so the term of
	// that member can be ahead of every leader.
	if g.Role == "removed" {
		return nil
	}
	if g.Term > r.term {
		r.term, r.leader, r.stale = g.Term, "", false
	}
	if g.Term == r.term && g.Role == "leader" {
		if r.leader != "" && r.leader != g.Identity {
			return fmt.Errorf("conflicting leaders in term %d", g.Term)
		}
		r.leader = g.Identity
	}
	return nil
}

// NoteLeaderRefusal invalidates the login term when the server has already
// moved past it. A temporarily unavailable quorum may recover in the same term.
func (t Target) NoteLeaderRefusal(err error) bool {
	if t.group == nil || !IsLeaderRefusal(err) {
		return false
	}
	if HasServerReason(err, "INVALID_ARGUMENT", "stale_term") {
		t.group.stale = true
	}
	return true
}

// IsLeaderRefusal excludes replication_fenced, which can mean the operation
// is disabled on every member, and any potentially applied request.
func IsLeaderRefusal(err error) bool {
	var server *chunkclient.ServerError
	if !errors.As(err, &server) || server == nil || server.Code != "INVALID_ARGUMENT" {
		return false
	}
	if applied, found := server.Keys["applied"]; found && applied != "false" {
		return false
	}
	switch server.Keys["reason"] {
	case "not_leader", "stale_term", "no_quorum":
		return true
	}
	return false
}

// openGroup keeps the authenticated session that proved its own leadership.
// Inspection also works while all members are fenced or voting.
func (t Target) openGroup(ctx context.Context, login chunkclient.Login, observed map[string]chunkclient.ReplicationGroup) (*chunkclient.Client, PrimaryLocation, error) {
	var selected *chunkclient.Client
	var location PrimaryLocation
	// waiting is a server without a group, which inspection shows if no seed
	// is a member.
	var waiting *chunkclient.Client
	defer func() {
		for _, client := range []*chunkclient.Client{selected, waiting} {
			if client != nil {
				_ = client.Close()
			}
		}
	}()
	var hint, shown *chunkclient.ReplicationGroup
	var failures []string
	// Two members can share a name while one replaces the other, so seen holds
	// identities. named holds the names of members that are still in the group.
	seen, named := make(map[string]bool), make(map[string]bool)
	// If every server that can be reached refuses the login, the user or the
	// password is wrong. A login that worked before can still work on a member
	// that is away now, unless one that took it refuses it now.
	proven := len(t.group.accepted) != 0
	var changed, refusal, banned error
	known, undecided := false, false
	for i := 0; i <= len(t.endpoints); i++ {
		var endpoint chunkuri.Parsed
		if i == len(t.endpoints) {
			var ok bool
			if endpoint, ok = t.hintedEndpoint(hint, seen, named); !ok {
				endpoint, ok = t.promotedEndpoint(hint)
			}
			if !ok {
				break
			}
		} else {
			endpoint = t.endpoints[i]
		}
		address := strings.ToLower(endpoint.Address())
		refuse := func(err error) {
			failures = append(failures, endpoint.Address()+": "+err.Error())
			if withoutUsers(err) {
				return
			}
			err = fmt.Errorf("discover group at %s: %w", endpoint.Address(), err)
			refusal = cmp.Or(refusal, err)
			if t.group.accepted[address] {
				changed = cmp.Or(changed, err)
			}
		}
		// The hint is of the present term. A member that leads since a later
		// term than the one of its refusal has joined the group meanwhile.
		promoted := i == len(t.endpoints) && hint.Role != "removed" && hint.Term > t.group.refused[address].term
		if earlier, found := t.group.refused[address]; found && !promoted && time.Since(earlier.at) < refusalMemory {
			refuse(earlier.err)
			continue
		}
		probe, cancel := t.probeContext(ctx)
		client, err := Dial(probe, t.opts, endpoint, login)
		cancel()
		if ctx.Err() != nil {
			if client != nil {
				_ = client.Close()
			}
			return nil, PrimaryLocation{}, ctx.Err()
		}
		if err != nil {
			switch {
			case loginRefused(err):
				t.group.refuse(address, err)
				refuse(err)
				continue
			case HasServerReason(err, "RATE_LIMITED", "auth_ban"):
				// It follows refused logins and says nothing about the others.
				if banned == nil {
					banned = fmt.Errorf("discover group at %s: %w", endpoint.Address(), err)
				}
			case HasServerReason(err, "AUTH_FAILED", "stale_login"), discoveryAdmissionLimited(err):
				undecided = true
			case !TransportFailure(err):
				return nil, PrimaryLocation{}, fmt.Errorf("discover group at %s: %w", endpoint.Address(), err)
			case proven:
				undecided = true
			}
			failures = append(failures, endpoint.Address()+": "+err.Error())
			continue
		}
		info := client.Info()
		if !info.Supports("quorum_failover") || info.Replication == nil || info.Replication.Group == nil {
			_ = client.Close()
			return nil, PrimaryLocation{}, fmt.Errorf("%s: missing managed replication HELLO", endpoint.Address())
		}
		g := info.Replication.Group
		if t.group.accept(address, g) {
			known = true
		}
		if g.State != "bootstrapped" {
			// It must not hide the members behind the other seeds.
			failures = append(failures, fmt.Sprintf("%s: in no group yet, state=%s reason=%s", endpoint.Address(), g.State, g.Reason))
			if observed != nil && waiting == nil {
				waiting = client
				location = PrimaryLocation{URI: endpoint}
			} else {
				_ = client.Close()
			}
			continue
		}
		if seen[g.Identity] || i == len(t.endpoints) && g.MemberID != hint.LeaderID {
			_ = client.Close()
			return nil, PrimaryLocation{}, fmt.Errorf("%s: duplicate or unexpected replication member %s", endpoint.Address(), g.MemberID)
		}
		if err := t.group.observe(g); err != nil {
			_ = client.Close()
			return nil, PrimaryLocation{}, fmt.Errorf("%s: %w", endpoint.Address(), err)
		}
		seen[g.Identity] = true
		removed := g.Role == "removed"
		// A joining member has no log of the group yet, but it knows the leader.
		outside := removed || g.Role == "joining"
		current := !outside && g.Term == t.group.term
		if !removed {
			named[g.MemberID] = true
			if hint != nil && hint.Role == "removed" {
				hint = nil
			}
		}
		// A removed member can still know the leader when every seed is gone.
		if g.LeaderID != "" && (current || removed && len(named) == 0 || g.Role == "joining" && hint == nil) {
			hint = g
		}
		if observed != nil {
			observed[g.Identity] = *g
		}
		serving := current && g.Serving() && !t.group.stale
		if !serving {
			failures = append(failures, fmt.Sprintf("%s: member %s role=%s term=%d writes_fenced=%t",
				endpoint.Address(), g.MemberID, g.Role, g.Term, g.WritesFenced))
		}
		inspect := observed != nil && (current && newerMembers(shown, g) || outside && shown == nil)
		if !serving && !inspect {
			_ = client.Close()
			continue
		}
		if selected != nil {
			_ = selected.Close()
		}
		selected, shown = client, g
		location = PrimaryLocation{URI: endpoint, Identity: g.Identity, Term: g.Term, group: g.GroupIdentity}
	}
	if selected == nil && waiting != nil {
		client := waiting
		waiting = nil
		return client, location, nil
	}
	if proven {
		refusal = nil // It can come from a server that has never known the user.
	}
	if err := cmp.Or(refusal, banned); selected == nil && !known && (changed != nil || err != nil && !undecided) {
		return nil, PrimaryLocation{}, cmp.Or(changed, err)
	}
	if selected == nil || location.Term < t.group.term {
		failure := &DiscoveryError{message: fmt.Sprintf("no serving replication leader in term %d (%s)", t.group.term, strings.Join(failures, "; "))}
		if !known {
			failure.refusal = cmp.Or(refusal, banned) // The final error is about the login if nobody accepts it.
		}
		return nil, PrimaryLocation{}, failure
	}
	if err := checkPositions(t.opts, selected.Info()); err != nil {
		return nil, PrimaryLocation{}, err
	}
	client := selected
	selected = nil
	return client, location, nil
}

// newerMembers reports whether g knows a later member list than the member
// chosen so far. A higher configuration index is always the later list. Among
// equal ones the leader also knows the progress of the others.
func newerMembers(shown, g *chunkclient.ReplicationGroup) bool {
	return shown == nil || shown.Role == "removed" || shown.Role == "joining" || shown.Term < g.Term || shown.ConfigurationIndex < g.ConfigurationIndex ||
		shown.ConfigurationIndex == g.ConfigurationIndex && g.Role == "leader"
}

// Follow at most one advisory URI per sweep, only from a verified TLS seed.
// The destination still has to prove its own identity and leadership.
func (t Target) hintedEndpoint(hint *chunkclient.ReplicationGroup, seen, named map[string]bool) (chunkuri.Parsed, bool) {
	endpoint := t.FirstEndpoint()
	if !endpoint.Secure || t.opts.TLSInsecure || hint == nil || hint.Role != "removed" && hint.Term != t.group.term ||
		named[hint.LeaderID] || seen[t.group.leader] {
		return chunkuri.Parsed{}, false
	}
	endpoint.Host, endpoint.Port = hint.LeaderEndpoint.Host, hint.LeaderEndpoint.Port
	endpoint.Alternates = nil
	for _, seed := range t.endpoints {
		if strings.EqualFold(seed.Address(), endpoint.Address()) {
			return chunkuri.Parsed{}, false
		}
	}
	return endpoint, true
}

// promotedEndpoint returns the seed of a member that refused the login a short
// time ago and leads now. It has joined the group meanwhile, and has its users.
func (t Target) promotedEndpoint(hint *chunkclient.ReplicationGroup) (chunkuri.Parsed, bool) {
	if hint == nil || hint.Role == "removed" || hint.Term != t.group.term {
		return chunkuri.Parsed{}, false
	}
	for _, seed := range t.endpoints {
		leader := seed
		leader.Host, leader.Port = hint.LeaderEndpoint.Host, hint.LeaderEndpoint.Port
		refusal, found := t.group.refused[strings.ToLower(seed.Address())]
		if found && strings.EqualFold(seed.Address(), leader.Address()) && hint.Term > refusal.term {
			return seed, true
		}
	}
	return chunkuri.Parsed{}, false
}

func compareText(a, b chunkclient.Value, field string) int {
	left, _ := a.Lookup(field)
	right, _ := b.Lookup(field)
	return bytes.Compare(left.Bulk, right.Bulk)
}

// InspectGroup adds only observed roles from the reported term. A member
// entry by itself says nothing about that member's current election role.
func (t Target) InspectGroup(ctx context.Context, login chunkclient.Login) (chunkclient.Value, error) {
	if t.group == nil {
		return chunkclient.Value{}, errors.New("group inspection requires managed discovery")
	}
	observed := make(map[string]chunkclient.ReplicationGroup)
	client, location, err := t.openGroup(ctx, login, observed)
	if err != nil {
		return chunkclient.Value{}, err
	}
	defer client.Close()
	var reply chunkclient.Value
	err = Call(ctx, client, func() error {
		var err error
		reply, err = client.Do("SHOW REPLICATION GROUP")
		return err
	})
	if err != nil {
		return chunkclient.Value{}, err
	}
	group, err := chunkclient.ParseReplicationGroup(reply)
	if err != nil {
		return chunkclient.Value{}, err
	}
	if location.Identity == "" {
		return reply, nil // It was in no group at login, and says what it waits for.
	}
	if group.GroupIdentity != t.group.identity || group.Identity != location.Identity || group.Term < location.Term {
		return chunkclient.Value{}, errors.New("SHOW REPLICATION GROUP disagrees with HELLO")
	}
	observed[group.Identity] = group.ReplicationGroup
	if joining, found := reply.Lookup("joining"); found {
		// The server lists them in the order of their identities.
		slices.SortFunc(joining.Items, func(a, b chunkclient.Value) int {
			return cmp.Or(compareText(a, b, "member_id"), compareText(a, b, "identity"))
		})
	}
	for _, key := range []string{"voters", "incoming_voters", "learners", "joining"} {
		list, _ := reply.Lookup(key)
		for i, item := range list.Items {
			if _, found := item.Lookup("role"); found {
				continue
			}
			identity, _ := item.Lookup("identity")
			member := observed[string(identity.Bulk)]
			role := "unknown"
			if member.Term == group.Term && member.Role != "" {
				role = member.Role
			}
			list.Items[i].Map = append(item.Map, chunkclient.MapEntry{
				Key:   chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte("role")},
				Value: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(role)},
			})
		}
	}
	return reply, nil
}
