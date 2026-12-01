package testwire

import "strings"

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
