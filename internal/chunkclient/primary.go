package chunkclient

import (
	"errors"
	"fmt"
)

// ReplicationInfo is the local directory state reported at login.
type ReplicationInfo struct {
	Role     string
	ReadOnly bool
}

// PrimaryEpoch inspects the serving state of table on this connection. It
// returns the epoch of a writable primary or the reason it was excluded.
func (c *Client) PrimaryEpoch(table string) (epoch, refusal string, err error) {
	info := c.Info()
	if info == nil || !info.Supports("failover") || info.Replication == nil {
		return "", "HELLO did not report failover metadata", nil
	}
	switch info.Replication.Role {
	case "primary", "follower", "mixed", "unknown":
	default:
		return "", "HELLO reported an unrecognized replication role", nil
	}
	if info.Replication.ReadOnly {
		return "", "server is read-only", nil
	}

	status, err := c.Do("SHOW STATUS")
	if err != nil {
		var server *ServerError
		if errors.As(err, &server) && server.Code == "PERMISSION_DENIED" {
			if info.Replication.Role == "unknown" {
				return "", "SHOW STATUS requires MONITOR or ADMIN on * to resolve the unknown directory role", nil
			}
			return c.describePrimary(table)
		}
		return "", "", err
	}
	if err := ValidateStatus(status); err != nil {
		return "", "", err
	}
	readOnly, hasReadOnly := status.Lookup("read_only")
	fenced, hasFenced := status.Lookup("fenced")
	if !hasReadOnly || !hasFenced {
		return "", "SHOW STATUS omitted serving metadata", nil
	}
	pending, _ := status.Lookup("activation_pending")
	if readOnly.Bool || pending.Bool {
		return "", "server is read-only or feature activation is pending", nil
	}
	for _, entry := range fenced.Items {
		name, _ := entry.Lookup("name")
		if string(name.Bulk) == table {
			return "", "table is fenced", nil
		}
	}
	tables, _ := status.Lookup("tables")
	refusal, found := "table is missing", false
	for _, entry := range tables.Items {
		name, _ := entry.Lookup("name")
		if string(name.Bulk) != table {
			continue
		}
		if found {
			return "", "", errors.New("SHOW STATUS: duplicate target table")
		}
		found = true
		state, _ := entry.Lookup("state")
		role, _ := entry.Lookup("role")
		tableEpoch, _ := entry.Lookup("epoch")
		switch {
		case role.Kind != KindBulk || tableEpoch.Kind != KindBulk || !ValidEpoch(string(tableEpoch.Bulk)):
			refusal = "SHOW STATUS omitted valid table role or epoch"
		case state.Kind != KindBulk || string(state.Bulk) != "ok":
			refusal = "table is out of service"
		case string(role.Bulk) != "primary":
			refusal = fmt.Sprintf("table has role %q", role.Bulk)
		default:
			epoch, refusal = string(tableEpoch.Bulk), ""
		}
	}
	return epoch, refusal, nil
}

// DESCRIBE can prove that the table serves under a login with table READ
// where SHOW STATUS needs a directory-wide right.
func (c *Client) describePrimary(table string) (epoch, refusal string, err error) {
	schema, err := c.Describe(table)
	if err != nil {
		var server *ServerError
		if errors.As(err, &server) {
			switch server.Code {
			case "NO_TABLE":
				return "", "table is missing", nil
			case "PERMISSION_DENIED":
				return "", "", discoveryPermissionError(server, "grant MONITOR or ADMIN on * for SHOW STATUS, or READ on "+table+" for DESCRIBE")
			}
		}
		return "", "", err
	}
	if schema.Table != table || schema.Epoch == "" {
		return "", "", errors.New("DESCRIBE: missing target table identity")
	}
	if schema.Fenced != "" || schema.Revision == nil {
		return "", "table is out of service", nil
	}
	options := Value{Kind: KindMap, Map: schema.Options}
	if follower, found := options.Lookup("follower"); found {
		if follower.Kind != KindBool || !follower.Bool {
			return "", "", errors.New("DESCRIBE: invalid follower option")
		}
		return "", "table has role follower", nil
	}
	return schema.Epoch, "", nil
}

func discoveryPermissionError(server *ServerError, detail string) error {
	denied := *server
	denied.Message = "multi-address discovery: " + detail + " (" + server.Message + ")"
	return &denied
}
