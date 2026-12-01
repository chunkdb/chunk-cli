package main

import "strings"

// routingPrefix recognizes a table or node-local command from the statement
// prefix. It returns slices of the input and stops at the table name, before
// any assignments, filters or other values.
func routingPrefix(statement string) (table, local string) {
	verb, rest := routingWord(statement)
	second, tail := routingWord(rest)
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
		tokens := replyTokens(statement)
		name := 2
		if tokenIs(tokens, name, "IF") {
			if equal(verb, "CREATE") && tokenIs(tokens, name+1, "NOT") && tokenIs(tokens, name+2, "EXISTS") {
				name += 3
			} else if equal(verb, "DROP") && tokenIs(tokens, name+1, "EXISTS") {
				name += 2
			}
		}
		if name+2 < len(tokens) && tokenIs(tokens, name+1, "ON") {
			table, _ = routingWord(tokens[name+2])
		}
		return table, ""
	case equal(verb, "SHOW") && equal(second, "TABLE"):
		field, rest := routingWord(tail)
		if equal(field, "STATS") {
			table, _ = routingWord(rest)
		}
		return table, ""
	case equal(verb, "COMPACT") && equal(second, "TOMBSTONES"):
		table, _ = routingWord(tail)
		return table, ""
	case equal(verb, "HELLO"), equal(verb, "CANCEL"), equal(verb, "KILL"), equal(verb, "APPLY"),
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
	for word := second; word != ""; word, tail = routingWord(tail) {
		if equal(word, clause) {
			table, _ = routingWord(tail)
			return table, ""
		}
	}
	return "", ""
}

// routingWord skips numeric coordinates and punctuation to find the next
// ASCII CQL identifier. The server still parses the complete statement.
func routingWord(text string) (word, rest string) {
	start := 0
	for start < len(text) && !routingLetter(text[start]) {
		start++
	}
	end := start
	for end < len(text) && (routingLetter(text[end]) || text[end] >= '0' && text[end] <= '9') {
		end++
	}
	return text[start:end], text[end:]
}

func routingLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}
