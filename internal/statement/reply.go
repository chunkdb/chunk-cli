package statement

import (
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
)

// validateStatementReply checks replies that use the common text and JSON
// formatter. Schema-dependent replies have their own renderers.
func validateStatementReply(statement string, words []string, info read.Info, reply chunkclient.Value, inTxn bool) error {
	if info.Kind == read.ScanIndex {
		return read.ValidateIndexScan(info, reply)
	}
	if len(words) == 0 {
		return nil
	}
	verb, _, _ := strings.Cut(words[0], "'")
	verb, _, _ = strings.Cut(verb, "$")
	if cql.AreaWrite(statement) {
		return chunkclient.ValidateAreaWrite(strings.ToUpper(verb), reply, inTxn, false)
	}
	if strings.EqualFold(verb, "SET") || strings.EqualFold(verb, "DELETE") {
		if inTxn {
			return chunkclient.ValidateNull(verb, reply)
		}
		return chunkclient.ValidateRevision(verb, reply, false)
	}
	if transfers, _ := cql.TransfersLeadership(statement); transfers {
		_, err := chunkclient.ParseLeadershipTransfer(reply)
		return err
	}
	switch strings.ToUpper(verb) {
	case "PING":
		return chunkclient.ValidatePing(reply)
	case "COMPACT":
		return chunkclient.ValidateRevision("COMPACT TOMBSTONES", reply, false)
	case "CREATE", "ALTER", "DROP", "RECOVER", "SWAP", "ENABLE", "GRANT", "REVOKE", "FLUSH", "RELOAD", "UNWATCH":
		return chunkclient.ValidateOK(verb, reply)
	case "BACKUP":
		tokens := cql.ReplyTokens(statement)
		return chunkclient.ValidateBackup(reply, cql.TokenIs(tokens, 3, "SKIP") && cql.TokenIs(tokens, 4, "DAMAGED"))
	case "CHECK":
		return chunkclient.ValidateCheckTable(reply)
	case "RESTORE":
		return chunkclient.ValidateRestoreTable(reply)
	case "PROMOTE":
		return chunkclient.ValidatePromoteTable(reply)
	case "MIGRATE":
		return chunkclient.ValidateMigration(reply)
	case "APPLY":
		_, tail := cql.Word(statement)
		kind, _ := cql.Word(tail)
		switch {
		case strings.EqualFold(kind, "CATALOG"):
			return chunkclient.ValidateFeedPosition("APPLY CATALOG", reply, false)
		default:
			return chunkclient.ValidateApply(reply)
		}
	case "CANCEL":
		_, err := chunkclient.ParseConnectionControl("CANCEL", "cancelled", reply)
		return err
	case "KILL":
		_, err := chunkclient.ParseConnectionControl("KILL CONNECTION", "killed", reply)
		return err
	case "EXPLAIN":
		return chunkclient.ValidateReadPlan(reply)
	case "AGGREGATE":
		return validateAggregate(statement, reply)
	case "SHOW":
		if len(words) < 2 {
			return nil
		}
		switch strings.ToUpper(words[1]) {
		case "COMMIT":
			return chunkclient.ValidateShowCommit(reply)
		case "APPLIED":
			return chunkclient.ValidateFeedPosition("SHOW APPLIED CATALOG", reply, true)
		case "TABLES":
			return chunkclient.ValidateTables(reply)
		case "USERS":
			return chunkclient.ValidateUsers(reply)
		case "STATUS":
			return chunkclient.ValidateStatus(reply)
		case "REPLICATION":
			_, err := chunkclient.ParseReplicationGroup(reply)
			return err
		case "TABLE":
			return chunkclient.ValidateTableStats(reply)
		case "SLOTS":
			return chunkclient.ValidateSlots(reply)
		case "MIGRATIONS":
			return chunkclient.ValidateMigrations(reply)
		case "CONNECTIONS":
			return chunkclient.ValidateConnections(reply)
		case "METRICS":
			return chunkclient.ValidateMetrics(reply)
		}
	}
	return nil
}
