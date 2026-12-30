package testwire

import (
	"fmt"
	"strings"
)

const (
	SuccessorEpoch         = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	FirstWrite             = "SET BLOCK 0 0 IN world v = 7"
	NextWrite              = "SET BLOCK 0 1 IN world v = 8"
	StatusPermissionDenied = "-ERR PERMISSION_DENIED reason=permission_denied right=MONITOR%20or%20ADMIN table=* MONITOR or ADMIN on *; ask an administrator to grant this right\r\n"
)

func PrimaryHello(role, readOnly string) Exchange {
	hello := strings.Replace(Hello(), "%8\r\n", "%10\r\n", 1)
	hello += Bulk("features") + "*1\r\n" + Bulk("failover")
	hello += Bulk("replication") + Map("role", Bulk(role), "read_only", readOnly)
	return Exchange{Command: "HELLO 3", Reply: hello}
}

// MemberIdentity is the identity of a member in these tests, unless a test
// replaces the member.
func MemberIdentity(member string) string {
	name := fmt.Sprintf("%x", member)
	return strings.Repeat("0", 32-len(name)) + name
}

// GroupMember is an entry of the member lists. The extra fields follow.
func GroupMember(member string, extra ...string) string {
	return Map(append([]string{"member_id", Bulk(member), "identity", Bulk(MemberIdentity(member)),
		"endpoint", Bulk("chunks://" + member + ".example:4242/")}, extra...)...)
}

func GroupFields(member, role, leader string, term uint64) []string {
	writes, elections, endpoint := "#t\r\n", "#f\r\n", ""
	if role == "leader" {
		writes = "#f\r\n"
	}
	if role == "" || role == "fenced" {
		elections = "#t\r\n"
	}
	if leader != "" {
		endpoint = "chunks://" + leader + ".example:4242/"
	}
	fields := []string{"state", Bulk("bootstrapped"), "writes_fenced", writes, "elections_fenced", elections,
		"group_id", Bulk(Epoch), "member_id", Bulk(member), "identity", Bulk(MemberIdentity(member)),
		"genesis", Bulk(strings.Repeat("b", 64)), "configuration_index", ":1\r\n"}
	if role != "" {
		fields = append(fields, "term", fmt.Sprintf(":%d\r\n", term), "role", Bulk(role),
			"leader_id", Bulk(leader), "leader_endpoint", Bulk(endpoint))
	}
	return fields
}

func GroupHello(member, role, leader string, term uint64) Exchange {
	hello := strings.Replace(Hello(), "%8\r\n", "%10\r\n", 1)
	hello += Bulk("features") + "*2\r\n" + Bulk("failover") + Bulk("quorum_failover")
	hello += Bulk("replication") + Map("role", Bulk("unknown"), "read_only", "#t\r\n",
		"group", Map(GroupFields(member, role, leader, term)...))
	return Exchange{Command: "HELLO 3", Reply: hello}
}

const statusFlags = "*0\r\n"

func StatusTable(name, state, role, epoch string) string {
	return Map("name", Bulk(name), "state", Bulk(state), "reason", "_\r\n",
		"role", Bulk(role), "epoch", Bulk(epoch),
		"enabled", statusFlags, "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
}

func PrimaryStatus(tables string) Exchange {
	flags := Map("enabled", statusFlags, "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n")
	return Exchange{Command: "SHOW STATUS", Reply: Map("directory", flags, "tables", tables,
		"read_only", "#f\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n")}
}

func WorldStatus(state, role, epoch string) Exchange {
	return PrimaryStatus("*1\r\n" + StatusTable("world", state, role, epoch))
}

func Endpoint(uri string) string {
	return strings.TrimSuffix(strings.TrimPrefix(uri, "chunk://"), "/")
}

func MultiURI(first, second string) string {
	return "chunk://" + Endpoint(first) + "," + Endpoint(second) + "/"
}
