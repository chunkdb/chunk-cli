package write

import (
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

// Only the advertised binary SET CHUNK path has chunk-form admission.
// Preserve the original table token, including doubled identifier quotes.
func rawChunkTable(statement string) (string, bool) {
	shape, ok := rawChunkShapeOf(statement)
	return shape.table, ok
}

type rawChunkShape struct {
	table     string
	columns   []string
	dims      int
	parameter int
}

var chunkWritePrefix = regexp.MustCompile(`(?i)^[ \t]*SET[ \t]+CHUNK\b`)

func rawChunkShapeOf(statement string) (rawChunkShape, bool) {
	fullStatement := statement
	statement = withoutID(statement)
	if _, offset := writeTagParameter(statement); offset != 0 {
		statement = statement[:offset]
	}
	// Keep chunk-form admission when PUBLISH adds its own
	// literal or parameter. The server validates the message clause.
	if strings.ContainsRune(statement, '\'') && chunkWritePrefix.MatchString(statement) {
		tokens := cql.ReplyTokenOffsets(statement)
		for i := len(tokens) - 3; i >= 0; i-- {
			token := tokens[i]
			if strings.EqualFold(statement[token[0]:token[1]], "PUBLISH") && statement[tokens[i+1][0]] == '\'' {
				statement = statement[:token[0]]
				break
			}
		}
	}
	words := cql.RawTokens(statement)
	bad := func() (rawChunkShape, bool) { return rawChunkShape{}, false }
	if len(words) < 7 || !strings.EqualFold(words[0], "SET") || !strings.EqualFold(words[1], "CHUNK") {
		return bad()
	}
	i := 2
	for i < len(words) {
		if _, err := strconv.ParseInt(words[i], 10, 64); err != nil {
			break
		}
		i++
	}
	shape := rawChunkShape{dims: i - 2}
	if shape.dims != 2 && shape.dims != 3 || i+2 >= len(words) || !strings.EqualFold(words[i], "IN") {
		return bad()
	}
	shape.table = words[i+1]
	i += 2
	if strings.EqualFold(words[i], "COLUMNS") {
		i++
		for i < len(words) && !strings.HasPrefix(words[i], "$") {
			name := words[i]
			if strings.HasPrefix(name, "\"") {
				name = strings.ReplaceAll(name[1:len(name)-1], "\"\"", "\"")
			}
			shape.columns = append(shape.columns, name)
			i++
		}
		if len(shape.columns) == 0 {
			return bad()
		}
	}
	if i >= len(words) || !strings.HasPrefix(words[i], "$") {
		return bad()
	}
	index, err := strconv.ParseUint(words[i][1:], 10, 16)
	if err != nil || index == 0 || index > 1 && int(index) > chunkclient.ParameterCount(fullStatement) {
		return bad()
	}
	shape.parameter = int(index)
	i++
	if i == len(words) {
		return shape, true
	}
	if i+2 == len(words) && strings.EqualFold(words[i], "IF") && strings.EqualFold(words[i+1], "ABSENT") {
		return shape, true
	}
	if i+3 == len(words) {
		if !strings.EqualFold(words[i], "IF") || !strings.EqualFold(words[i+1], "VERSION") {
			return bad()
		}
		// Core integer parsing canonicalizes negative zero before its
		// unsigned check. Preserve the suffix bytes sent to the server.
		version, err := strconv.ParseUint(strings.TrimPrefix(words[i+2], "-"), 10, 64)
		if err != nil || strings.HasPrefix(words[i+2], "-") && version != 0 {
			return bad()
		}
		return shape, true
	}
	return bad()
}

// chunkListForms returns the table and the form parameters of SET CHUNKS.
func chunkListForms(statement string) (table string, forms map[int]bool, ok bool) {
	if _, offset := writeTagParameter(statement); offset != 0 {
		statement = statement[:offset]
	}
	tokens := cql.ReplyTokens(statement)
	if len(tokens) < 5 || !cql.TokenIs(tokens, 0, "SET") || !cql.TokenIs(tokens, 1, "CHUNKS") || !cql.TokenIs(tokens, 2, "IN") {
		return "", nil, false
	}
	forms = map[int]bool{}
	for i := 4; ; i++ {
		if !cql.TokenIs(tokens, i, "(") {
			return "", nil, false
		}
		i++
		first := i
		for i < len(tokens) {
			if _, err := strconv.ParseInt(tokens[i], 10, 64); err != nil {
				break
			}
			i++
		}
		if dims := i - first; dims != 2 && dims != 3 || !cql.TokenIs(tokens, i, "$") || i+1 >= len(tokens) {
			return "", nil, false
		}
		index, err := strconv.ParseUint(tokens[i+1], 10, 16)
		if err != nil || index == 0 || forms[int(index)] {
			return "", nil, false
		}
		forms[int(index)] = true
		i += 2
		if cql.TokenIs(tokens, i, "IF") {
			if cql.TokenIs(tokens, i+1, "ABSENT") {
				i += 2
			} else if cql.TokenIs(tokens, i+1, "VERSION") {
				i += 3
			}
		}
		if !cql.TokenIs(tokens, i, ")") {
			return "", nil, false
		}
		if i++; i == len(tokens) {
			return tokens[3], forms, true
		}
		if tokens[i] != "," {
			return "", nil, false
		}
	}
}

// chunkImport checks chunk forms against one description of their table.
type chunkImport struct {
	schema  *chunkclient.Schema
	limit   uint64
	columns []string
}

func newChunkImport(client *chunkclient.Client, table string, columns ...string) (*chunkImport, error) {
	schema, err := client.Describe(table)
	if err != nil {
		return nil, err
	}
	limit, err := chunkclient.ChunkFormLimit(schema)
	if err != nil {
		return nil, err
	}
	return &chunkImport{schema, limit, columns}, nil
}

func (c *chunkImport) read(file string) ([]byte, error) {
	limit := c.limit
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Read at most one byte past the schema bound, without narrowing a u64
	// limit to a negative int64 or changing any admitted payload byte.
	readLimit := int64(math.MaxInt64)
	if limit < math.MaxInt64 {
		readLimit = int64(limit + 1)
	}
	data, err := io.ReadAll(io.LimitReader(f, readLimit))
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) > limit {
		return nil, fmt.Errorf("SET CHUNK: form exceeds schema size bound %d bytes", limit)
	}
	if err := chunkclient.ValidateSectionedChunkMutation(c.schema, c.columns, data); err != nil {
		return nil, err
	}
	return data, nil
}
