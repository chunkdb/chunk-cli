package statement

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
)

// The server has already parsed the statement. Read just the selector's
// arity, function list and grouping clause to check the returned values.
func validateAggregate(statement string, reply chunkclient.Value) error {
	tokens := cql.ReplyTokens(statement)
	bad := func(detail string) error { return fmt.Errorf("AGGREGATE: %s", detail) }
	first := 2
	if cql.TokenIs(tokens, first, "AROUND") {
		first++
	}
	i := first
	for i < len(tokens) {
		if _, err := strconv.ParseInt(tokens[i], 10, 64); err != nil {
			break
		}
		i++
	}
	dims := i - first
	for i < len(tokens) && !cql.TokenIs(tokens, i, "FROM") {
		i++
	}
	if (dims != 2 && dims != 3) || i+2 >= len(tokens) {
		return bad("cannot determine the requested reply shape")
	}
	i += 2 // FROM and table name.
	var functions []string
	for i+3 < len(tokens) && tokens[i+1] == "(" && tokens[i+3] == ")" {
		functions = append(functions, strings.ToLower(tokens[i])+"("+tokens[i+2]+")")
		i += 4
		if i == len(tokens) || tokens[i] != "," {
			break
		}
		i++
	}
	if len(functions) == 0 {
		return bad("cannot determine the requested functions")
	}
	byChunk := false
	for ; i+1 < len(tokens); i++ {
		if cql.TokenIs(tokens, i, "BY") && cql.TokenIs(tokens, i+1, "CHUNK") {
			byChunk = true
			break
		}
	}
	if !byChunk {
		if reply.Kind != chunkclient.KindMap {
			return bad("expected a map of the requested functions")
		}
		next := 0
		for _, entry := range reply.Map {
			if entry.Key.Kind != chunkclient.KindBulk {
				return bad("expected a bulk string result key")
			}
			name := string(entry.Key.Bulk)
			if next == len(functions) || name != functions[next] {
				if slices.Contains(functions, name) {
					return bad("duplicate or out-of-order result for " + name)
				}
				continue
			}
			if !validAggregateResult(name, entry.Value) {
				return bad("invalid result for " + name)
			}
			next++
		}
		if next != len(functions) {
			return bad("missing result for " + functions[next])
		}
		return nil
	}
	if reply.Kind != chunkclient.KindArray {
		return bad("BY CHUNK expected an array")
	}
	var prev [3]int64
	for i, row := range reply.Items {
		if row.Kind != chunkclient.KindArray || len(row.Items) != dims+len(functions) {
			return bad("BY CHUNK row does not match the coordinate and function count")
		}
		point, err := read.ScanPoint(row.Items[:dims])
		if err != nil || i > 0 && !read.CoordLess(prev, point, dims) {
			return bad("invalid or unordered BY CHUNK coordinate")
		}
		prev = point
		for i, function := range functions {
			if !validAggregateResult(function, row.Items[dims+i]) {
				return bad("invalid result for " + function)
			}
		}
	}
	return nil
}

func validAggregateResult(function string, value chunkclient.Value) bool {
	if function == "count(*)" {
		_, err := value.Uint64()
		return err == nil
	}
	if value.Kind == chunkclient.KindNull || value.Kind == chunkclient.KindDouble {
		return true
	}
	return !strings.HasPrefix(function, "avg(") && (value.Kind == chunkclient.KindInteger || value.Kind == chunkclient.KindBigNumber)
}
