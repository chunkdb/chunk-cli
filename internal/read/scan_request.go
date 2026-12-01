package read

import (
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

func classifyScan(statement string) Info {
	tokens := cql.ReplyTokens(statement)
	if len(tokens) < 4 || !cql.TokenIs(tokens, 2, "FROM") {
		return Info{}
	}
	info := Info{Kind: ScanIndex, Table: tokens[3]}
	i := 4
	if cql.TokenIs(tokens, i, "AREA") {
		// AREA is a selector directly after the table, before any options.
		end := i + 1
		for end < len(tokens) && !scanOptionAt(tokens, end) {
			end++
		}
		info.scanArea = parseAreaSelector(tokens[i+1 : end])
		if info.scanArea == nil {
			return Info{}
		}
		i = end
	}
	for i < len(tokens) {
		switch {
		case cql.TokenIs(tokens, i, "AFTER"):
			i++
			point := &[3]int64{}
			for axis := range point {
				if i == len(tokens) {
					break
				}
				n, err := strconv.ParseInt(tokens[i], 10, 64)
				if err != nil {
					break
				}
				point[axis] = n
				info.dims++
				i++
			}
			if info.dims != 2 && info.dims != 3 {
				return Info{}
			}
			info.scanAfter = point
		case cql.TokenIs(tokens, i, "SINCE") || cql.TokenIs(tokens, i, "LIMIT"):
			if i+1 >= len(tokens) {
				return Info{}
			}
			value, err := strconv.ParseUint(strings.TrimPrefix(tokens[i+1], "-"), 10, 64)
			if err != nil || strings.HasPrefix(tokens[i+1], "-") && value != 0 {
				return Info{}
			}
			if cql.TokenIs(tokens, i, "SINCE") {
				info.scanSince = &value
			}
			i += 2
		case cql.TokenIs(tokens, i, "WITH") && cql.TokenIs(tokens, i+1, "DATA"):
			info.Kind = statementScanChunks
			i += 2
		case cql.TokenIs(tokens, i, "COLUMNS"):
			i++
			enclosed := i < len(tokens) && tokens[i] == "("
			if enclosed {
				i++
			}
			start := i
			for i < len(tokens) {
				i++
				if i == len(tokens) || tokens[i] != "," {
					break
				}
				i++
			}
			var ok bool
			info.Columns, ok = readColumnNames(tokens[start:i])
			if !ok {
				return Info{}
			}
			if enclosed {
				if i == len(tokens) || tokens[i] != ")" {
					return Info{}
				}
				i++
			}
		case cql.TokenIs(tokens, i, "WHERE"):
			info.scanWhere = true
			i = conditionEnd(tokens, i+1, scanOptionAt)
		case cql.TokenIs(tokens, i, "BLOCKS"):
			start := i + 1
			i = start
			for i < len(tokens) && !scanOptionAt(tokens, i) {
				i++
			}
			if info.scanArea != nil {
				return Info{}
			}
			info.scanArea = parseAreaSelector(tokens[start:i])
			if info.scanArea == nil || info.scanArea.around {
				return Info{}
			}
			info.blockSelection = true
		default:
			return Info{}
		}
	}
	return info
}

// A trailing option starts at the top level, after an expression operand.
// An option word can also be a column name, including after an operator.
func conditionEnd(tokens []string, start int, optionAt func([]string, int) bool) int {
	depth := 0
	for i := start; i < len(tokens); i++ {
		if depth == 0 && i > start && canEndScanCondition(tokens[i-1]) && optionAt(tokens, i) {
			return i
		}
		switch tokens[i] {
		case "(":
			depth++
		case ")":
			depth--
		}
	}
	return len(tokens)
}

func scanOptionAt(tokens []string, i int) bool {
	return cql.TokenIs(tokens, i, "WITH") && cql.TokenIs(tokens, i+1, "DATA") ||
		cql.TokenIs(tokens, i, "AFTER") || cql.TokenIs(tokens, i, "SINCE") ||
		cql.TokenIs(tokens, i, "LIMIT") || cql.TokenIs(tokens, i, "COLUMNS") || cql.TokenIs(tokens, i, "WHERE") ||
		cql.TokenIs(tokens, i, "BLOCKS")
}

func areaOptionAt(tokens []string, i int) bool {
	return cql.TokenIs(tokens, i, "WITH") && cql.TokenIs(tokens, i+1, "SCHEMA") ||
		cql.TokenIs(tokens, i, "ALLOW") && cql.TokenIs(tokens, i+1, "SCAN") ||
		cql.TokenIs(tokens, i, "AFTER") || cql.TokenIs(tokens, i, "LIMIT") ||
		cql.TokenIs(tokens, i, "SCALE") || cql.TokenIs(tokens, i, "COLUMNS") || cql.TokenIs(tokens, i, "WHERE")
}

func canEndScanCondition(token string) bool {
	switch strings.ToUpper(token) {
	case "AND", "OR", "NOT", "IS", "BETWEEN", "IN", "=", "<", ">", "+", "-", "*", "/", "%", ".", "$":
		return false
	default:
		return true
	}
}
