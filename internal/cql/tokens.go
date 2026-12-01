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

func ValidIdentifier(name string) bool {
	return name != "" && (name[0] < '0' || name[0] > '9') && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}
