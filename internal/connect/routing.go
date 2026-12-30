package connect

import (
	"errors"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

const (
	versionGuard = "IF VERSION"
	showGroup    = "SHOW REPLICATION GROUP"
	showCommit   = "SHOW COMMIT"
)

// CheckAvailable refuses the statements that only the members of a replication
// group send to each other.
func CheckAvailable(statement string) error {
	if verb, _ := cql.Word(statement); strings.EqualFold(verb, "REPLICATION") {
		return errors.New("statements between group members are not available in this client")
	}
	return nil
}

// routingPrefix recognizes a table or node-local command from the statement
// prefix. Writes also need a check for an epoch-specific version guard.
func routingPrefix(statement string) (table, local string) {
	equal := strings.EqualFold
	verb, rest := cql.Word(statement)
	if equal(verb, "EXPLAIN") {
		// It goes where the read behind it would go.
		statement = rest
		verb, rest = cql.Word(statement)
	}
	second, tail := cql.Word(rest)
	if (equal(verb, "SET") || equal(verb, "DELETE")) && cql.HasVersionGuard(tail) {
		return "", versionGuard
	}
	var clause string
	switch {
	case equal(verb, "COPY") && cql.AreaWrite(statement):
		// The write goes to the table after INTO. The source can have any name.
		for word := second; word != "" && !equal(word, "FROM"); {
			word, tail = cql.Word(tail)
		}
		_, tail = cql.Word(tail)
		if word, rest := cql.Word(tail); equal(word, "INTO") {
			table, _ = cql.Word(rest)
		}
		return table, ""
	case equal(verb, "SET") && (equal(second, "BLOCK") || equal(second, "CHUNK") || cql.AreaWrite(statement)),
		equal(verb, "MOVE") && cql.AreaWrite(statement):
		clause = "IN"
	case equal(verb, "DELETE") && (equal(second, "BLOCK") || cql.AreaWrite(statement)),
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
	case equal(verb, "HELLO"), equal(verb, "CANCEL"), equal(verb, "KILL"), equal(verb, "APPLY"),
		equal(verb, "PROMOTE"), equal(verb, "RELOAD"), equal(verb, "FLUSH"),
		equal(verb, "BACKUP"), equal(verb, "RESTORE"), equal(verb, "RECOVER"):
		return "", verb
	case equal(verb, "SHOW") && equal(second, "APPLIED"):
		return "", "SHOW APPLIED CATALOG"
	case equal(verb, "SHOW") && equal(second, "COMMIT"):
		return "", showCommit
	case equal(verb, "SHOW") && equal(second, "REPLICATION"):
		return "", showGroup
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
