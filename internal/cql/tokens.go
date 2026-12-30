package cql

import (
	"regexp"
	"strings"
)

// Tokens splits a statement into words, skipping quoted values and the
// punctuation `,`, `(`, `)`, `=`; it is only used to recognise the reads
// whose replies are decoded with the table's schema.
func Tokens(statement string, keepCommas ...bool) []string {
	var tokens []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	quoted := false
	for i := 0; i < len(statement); i++ {
		c := statement[i]
		switch {
		case c == '\'':
			quoted = !quoted
			flush()
		case !quoted && c == '"':
			flush()
			start := i
			for i++; i < len(statement); i++ {
				if statement[i] == '"' {
					if i+1 < len(statement) && statement[i+1] == '"' {
						i++
						continue
					}
					break
				}
			}
			if i == len(statement) {
				return nil
			}
			tokens = append(tokens, statement[start:i+1])
		case quoted:
		case c == ',' && len(keepCommas) != 0:
			flush()
			tokens = append(tokens, ",")
		case c == ' ' || c == '\t' || c == ',' || c == '(' || c == ')' || c == '=':
			flush()
		default:
			current.WriteByte(c)
		}
	}
	flush()
	return tokens
}

// RawTokens separates adjacent CQL words, integer coordinates and numbered
// parameters. It keeps quoted identifiers intact.
func RawTokens(statement string, keepCommas ...bool) []string {
	var result []string
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	word := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' }
	for _, token := range Tokens(statement, keepCommas...) {
		if token == "," && len(keepCommas) != 0 {
			result = append(result, token)
			continue
		}
		if strings.HasPrefix(token, "\"") {
			result = append(result, token)
			continue
		}
		for len(token) > 0 {
			end := 1
			switch {
			case token[0] == '$', digit(token[0]), token[0] == '-' && len(token) > 1 && digit(token[1]):
				for end < len(token) && digit(token[end]) {
					end++
				}
			case word(token[0]):
				for end < len(token) && (word(token[end]) || digit(token[end])) {
					end++
				}
			default:
				return nil
			}
			result = append(result, token[:end])
			token = token[end:]
		}
	}
	return result
}

// Keep expression operators and parentheses, and keep quoted strings whole,
// so words inside an expression value cannot become reply-shaping clauses.
var replyTokenPattern = regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"|[a-zA-Z_][a-zA-Z_0-9]*|-?[0-9]+(?:\.[0-9]*)?(?:[eE][+-]?[0-9]+)?|[^ \t]`)

func ReplyTokens(statement string) []string {
	return replyTokenPattern.FindAllString(statement, -1)
}

// ReplyTokenOffsets returns the byte ranges of the tokens used to shape replies.
func ReplyTokenOffsets(statement string) [][]int {
	return replyTokenPattern.FindAllStringIndex(statement, -1)
}

func TokenIs(tokens []string, i int, keyword string) bool {
	return i < len(tokens) && strings.EqualFold(tokens[i], keyword)
}

// Word skips numeric coordinates and punctuation to find the next
// ASCII CQL identifier. The server still parses the complete statement.
func Word(text string) (word, rest string) {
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

// HasVersionGuard recognizes IF VERSION with an integer or parameter, skipping
// quoted text and conditions on a column named version.
func HasVersionGuard(text string) bool {
	for len(text) > 0 {
		switch {
		case text[0] == '\'' || text[0] == '"':
			// Doubled quotes start another quoted span.
			end := strings.IndexByte(text[1:], text[0])
			if end < 0 {
				return false
			}
			text = text[end+2:]
		case text[0] >= '0' && text[0] <= '9':
			// A floating-point literal can end immediately before IF.
			text = strings.TrimLeft(text, "0123456789.eE")
		case routingLetter(text[0]):
			word, rest := Word(text)
			text = rest
			if !strings.EqualFold(word, "IF") {
				continue
			}
			rest = strings.TrimLeft(rest, " \t")
			if len(rest) == 0 || !routingLetter(rest[0]) {
				continue
			}
			keyword, tail := Word(rest)
			if !strings.EqualFold(keyword, "VERSION") {
				continue
			}
			value := strings.TrimLeft(tail, " \t")
			if len(value) > 1 && value[0] == '-' && value[1] != '$' {
				value = value[1:] // Part of the integer only directly before a digit.
			}
			if len(value) > 0 && (value[0] == '$' || value[0] >= '0' && value[0] <= '9') {
				return true
			}
		default:
			text = text[1:]
		}
	}
	return false
}

func ValidIdentifier(name string) bool {
	return name != "" && (name[0] < '0' || name[0] > '9') && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// AreaWrite recognizes SET, DELETE, COPY and MOVE over AREA or BLOCKS, and SET
// CHUNKS.
func AreaWrite(statement string) bool {
	verb, rest := Word(statement)
	object, _ := Word(rest)
	switch {
	case strings.EqualFold(verb, "SET"):
		return strings.EqualFold(object, "AREA") || strings.EqualFold(object, "BLOCKS") || strings.EqualFold(object, "CHUNKS")
	case strings.EqualFold(verb, "DELETE"), AreaCopy(statement):
		return strings.EqualFold(object, "AREA") || strings.EqualFold(object, "BLOCKS")
	}
	return false
}

// ClipsBall recognizes WITHIN after the radius of an AREA AROUND.
func ClipsBall(statement string) bool {
	tokens := ReplyTokens(statement)
	for i := range tokens {
		if !TokenIs(tokens, i, "WITHIN") || i < 6 || !TokenIs(tokens, i-2, "RADIUS") {
			continue
		}
		if TokenIs(tokens, i-5, "AROUND") && TokenIs(tokens, i-6, "AREA") ||
			i > 6 && TokenIs(tokens, i-6, "AROUND") && TokenIs(tokens, i-7, "AREA") {
			return true
		}
	}
	return false
}

// AreaCopy recognizes COPY and MOVE.
func AreaCopy(statement string) bool {
	verb, _ := Word(statement)
	return strings.EqualFold(verb, "COPY") || strings.EqualFold(verb, "MOVE")
}

// CutAfter splits an AFTER clause, which requires a read position, from the
// statement behind it. The prefix is empty without such a clause. It reports
// false for a clause that it cannot split.
func CutAfter(statement string) (prefix string, latest bool, rest string, ok bool) {
	line := strings.TrimLeft(statement, " \t")
	rest = line
	word := func(name string) bool {
		trimmed := strings.TrimLeft(rest, " \t")
		if trimmed == "" || !routingLetter(trimmed[0]) {
			return false
		}
		found, tail := Word(trimmed)
		if !strings.EqualFold(found, name) {
			return false
		}
		rest = tail
		return true
	}
	if !word("AFTER") {
		return "", false, statement, true
	}
	if latest = word("LATEST"); !latest {
		if !word("POSITION") {
			return "", false, "", false
		}
		text := afterText.FindString(rest)
		if text == "" {
			return "", false, "", false
		}
		rest = rest[len(text):]
	}
	if word("WITHIN") {
		rest = strings.TrimLeft(rest, " \t")
		tail := strings.TrimLeft(rest, "0123456789")
		if len(tail) == len(rest) {
			return "", false, "", false
		}
		rest = tail
	}
	prefix = line[:len(line)-len(rest)]
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" || !routingLetter(rest[0]) {
		return "", false, "", false
	}
	if next, _ := Word(rest); strings.EqualFold(next, "AFTER") {
		return "", false, "", false
	}
	return prefix, latest, rest, true
}

var afterText = regexp.MustCompile(`^[ \t]*'(?:[^']|'')*'`)
