package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

// Target copies share the identity and term established by the first sweep.
// A reconnect must never fall back to a different group or an older term.
type groupRoute struct {
	identity chunkclient.GroupIdentity
	term     uint64
	leader   string
	stale    bool
}

func (r *groupRoute) observe(g *chunkclient.ReplicationGroup) error {
	if g.State != "bootstrapped" {
		return errors.New("managed replication group requires bootstrap")
	}
	if r.identity.GroupID == "" {
		r.identity = g.GroupIdentity
	} else if r.identity != g.GroupIdentity {
		return errors.New("replication group ID, genesis or roster digest mismatch")
	}
	if g.Term > r.term {
		r.term, r.leader, r.stale = g.Term, "", false
	}
	if g.Term == r.term && g.Role == "leader" {
		if r.leader != "" && r.leader != g.MemberID {
			return fmt.Errorf("conflicting leaders in term %d", g.Term)
		}
		r.leader = g.MemberID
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
	defer func() {
		if selected != nil {
			_ = selected.Close()
		}
	}()
	var hint *chunkclient.ReplicationGroup
	var failures []string
	seen := make(map[string]bool)
	for i := 0; i <= len(t.endpoints); i++ {
		var endpoint chunkuri.Parsed
		if i == len(t.endpoints) {
			var ok bool
			endpoint, ok = t.hintedEndpoint(hint, seen)
			if !ok {
				break
			}
		} else {
			endpoint = t.endpoints[i]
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
			if !TransportFailure(err) && !discoveryAdmissionLimited(err) {
				return nil, PrimaryLocation{}, fmt.Errorf("discover group at %s: %w", endpoint.Address(), err)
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
		if seen[g.MemberID] || i == len(t.endpoints) && g.MemberID != hint.LeaderID {
			_ = client.Close()
			return nil, PrimaryLocation{}, fmt.Errorf("%s: duplicate or unexpected replication member %s", endpoint.Address(), g.MemberID)
		}
		if err := t.group.observe(g); err != nil {
			_ = client.Close()
			return nil, PrimaryLocation{}, fmt.Errorf("%s: %w", endpoint.Address(), err)
		}
		seen[g.MemberID] = true
		if g.LeaderID != "" && g.Term == t.group.term {
			hint = g
		}
		if observed != nil {
			observed[g.MemberID] = *g
		}
		current := g.Term == t.group.term
		serving := current && g.Serving() && !t.group.stale
		if !serving {
			failures = append(failures, fmt.Sprintf("%s: member %s role=%s term=%d writes_fenced=%t",
				endpoint.Address(), g.MemberID, g.Role, g.Term, g.WritesFenced))
		}
		inspect := observed != nil && current && (selected == nil || location.Term < g.Term || g.Role == "leader")
		if !serving && !inspect {
			_ = client.Close()
			continue
		}
		if selected != nil {
			_ = selected.Close()
		}
		selected = client
		location = PrimaryLocation{URI: endpoint, MemberID: g.MemberID, Term: g.Term, group: g.GroupIdentity}
	}
	if selected == nil || location.Term < t.group.term {
		return nil, PrimaryLocation{}, &DiscoveryError{fmt.Sprintf("no serving replication leader in term %d (%s)", t.group.term, strings.Join(failures, "; "))}
	}
	client := selected
	selected = nil
	return client, location, nil
}

// Follow at most one advisory URI per sweep, only from a verified TLS seed.
// The destination still has to prove its own identity and leadership.
func (t Target) hintedEndpoint(hint *chunkclient.ReplicationGroup, seen map[string]bool) (chunkuri.Parsed, bool) {
	endpoint := t.FirstEndpoint()
	if !endpoint.Secure || t.opts.TLSInsecure || hint == nil || hint.Term != t.group.term ||
		seen[hint.LeaderID] || seen[t.group.leader] {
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

// InspectGroup adds only observed roles from the reported term. A roster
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
	if group.GroupIdentity != t.group.identity || group.MemberID != location.MemberID || group.Term < location.Term {
		return chunkclient.Value{}, errors.New("SHOW REPLICATION GROUP disagrees with HELLO")
	}
	observed[group.MemberID] = group.ReplicationGroup
	for _, key := range []string{"voters", "incoming_voters", "learners"} {
		list, _ := reply.Lookup(key)
		for i, item := range list.Items {
			if _, found := item.Lookup("role"); found {
				continue
			}
			id, _ := item.Lookup("member_id")
			member := observed[string(id.Bulk)]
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
