package connect

import (
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

// routingPrefix recognizes a table or node-local command from the statement
// prefix. It returns slices of the input and stops at the table name, before
// any assignments, filters or other values.
func routingPrefix(statement string) (table, local string) {
	verb, rest := cql.Word(statement)
	second, tail := cql.Word(rest)
	equal := strings.EqualFold
	var clause string
	switch {
	case equal(verb, "SET") && (equal(second, "BLOCK") || equal(second, "CHUNK")):
		clause = "IN"
	case equal(verb, "DELETE") && equal(second, "BLOCK"),
		equal(verb, "GET"), equal(verb, "AGGREGATE"),
		equal(verb, "SCAN") && equal(second, "CHUNKS"):
		clause = "FROM"
	case equal(verb, "DESCRIBE"):
		return second, ""
	case (equal(verb, "CREATE") || equal(verb, "DROP")) && equal(second, "INDEX"):
		tokens := cql.ReplyTokens(statement)
		name := 2
		if cql.TokenIs(tokens, name, "IF") {
			if equal(verb, "CREATE") && cql.TokenIs(tokens, name+1, "NOT") && cql.TokenIs(tokens, name+2, "EXISTS") {
				name += 3
			} else if equal(verb, "DROP") && cql.TokenIs(tokens, name+1, "EXISTS") {
				name += 2
			}
		}
		if name+2 < len(tokens) && cql.TokenIs(tokens, name+1, "ON") {
			table, _ = cql.Word(tokens[name+2])
		}
		return table, ""
	case equal(verb, "SHOW") && equal(second, "TABLE"):
		field, rest := cql.Word(tail)
		if equal(field, "STATS") {
			table, _ = cql.Word(rest)
		}
		return table, ""
	case equal(verb, "COMPACT") && equal(second, "TOMBSTONES"):
		table, _ = cql.Word(tail)
		return table, ""
	case equal(verb, "HELLO"), equal(verb, "REPLICATION"), equal(verb, "CANCEL"), equal(verb, "KILL"), equal(verb, "APPLY"),
		equal(verb, "PROMOTE"), equal(verb, "RELOAD"), equal(verb, "FLUSH"),
		equal(verb, "BACKUP"), equal(verb, "RESTORE"), equal(verb, "RECOVER"):
		return "", verb
	case equal(verb, "SHOW") && equal(second, "APPLIED"):
		return "", "SHOW APPLIED CATALOG"
	case equal(verb, "SHOW") && (equal(second, "CONNECTIONS") || equal(second, "STATUS") || equal(second, "METRICS")):
		return "", "SHOW " + second
	case equal(verb, "WATCH") && equal(second, "CATALOG"):
		return "", "WATCH CATALOG"
	default:
		return "", ""
	}
	for word := second; word != ""; word, tail = cql.Word(tail) {
		if equal(word, clause) {
			table, _ = cql.Word(tail)
			return table, ""
		}
	}
	return "", ""
}
