package read

import (
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

// statementKind is what the CLI needs to know of a statement to print its
// reply.
type statementKind int

const (
	Other statementKind = iota
	statementGetBlock
	statementGetBlockPoints
	statementGetBlockValues
	statementGetChunk
	statementGetArea
	Describe
	ScanIndex
	statementScanChunks
	// Returning is SET, DELETE, COPY or MOVE with RETURNING.
	Returning
)

type Info struct {
	Kind statementKind
	// Table is the table of the reply: of COPY the target.
	Table string
	// Columns are the names after COLUMNS.
	Columns []string
	// AreaWrite is a Returning over AREA or BLOCKS, which reports counts and
	// versions instead of one chunk version.
	AreaWrite               bool
	withVersion, withSchema bool
	pointCount              int
	lookupLimit             uint64
	allowScan               bool
	// Coordinates retain explicit request arity, including a third zero axis.
	cx, cy, cz int64
	dims       int
	scanSince  *uint64
	scanAfter  *[3]int64
	// scanWhere reports a SCAN CHUNKS WHERE, whose reply carries after.
	scanWhere bool
	// blockSelection uses block bounds with chunk-coordinate replies.
	blockSelection bool
	areaPage       *areaPageRequest
	// scanArea is the AREA or AREA AROUND selector of a SCAN CHUNKS.
	scanArea *areaPageRequest
}

func Classify(statement string) Info {
	if isAreaReadStatement(statement) {
		return classifyGet(cql.ReplyTokens(statement))
	}
	tokens := cql.Tokens(statement, true)
	keyword := func(i int) string {
		if i < len(tokens) {
			return strings.ToUpper(tokens[i])
		}
		return ""
	}
	if (keyword(0) == "SET" || keyword(0) == "DELETE") && keyword(1) == "BLOCK" ||
		cql.AreaWrite(statement) && (keyword(1) == "AREA" || keyword(1) == "BLOCKS") {
		for _, token := range tokens[2:] {
			for at := 0; at+len("RETURNING") <= len(token); at++ {
				if strings.EqualFold(token[at:at+len("RETURNING")], "RETURNING") {
					return classifyReturning(cql.ReplyTokens(statement))
				}
			}
		}
		return Info{}
	}
	if keyword(0) == "DESCRIBE" && len(tokens) == 2 {
		return Info{Kind: Describe, Table: tokens[1]}
	}
	if keyword(0) == "SCAN" && keyword(1) == "CHUNKS" {
		return classifyScan(statement)
	}
	if keyword(0) != "GET" {
		return Info{}
	}
	info := classifyGet(tokens)
	if info.Kind == Other && (keyword(1) == "BLOCK" || keyword(1) == "CHUNK") {
		// The server lexer also accepts adjacent coordinates and keywords.
		return classifyGet(cql.RawTokens(statement, true))
	}
	return info
}

func classifyGet(tokens []string) Info {
	keyword := func(i int) string {
		if i < len(tokens) {
			return strings.ToUpper(tokens[i])
		}
		return ""
	}
	info := Info{}
	switch keyword(1) {
	case "BLOCK":
		info.Kind = statementGetBlock
	case "CHUNK":
		info.Kind = statementGetChunk
	case "AREA", "BLOCKS":
		if keyword(1) == "BLOCKS" && keyword(2) == "FROM" {
			return classifyBlockValues(tokens)
		}
		info.Kind = statementGetArea
		info.blockSelection = keyword(1) == "BLOCKS"
		if info.blockSelection && keyword(2) == "(" {
			info.Kind = statementGetBlockPoints
			info.blockSelection = false
		}
	default:
		return Info{}
	}
	from := -1
	for i := 2; i < len(tokens); i++ {
		if keyword(i) == "FROM" {
			from = i
			break
		}
	}
	if from < 0 || from+1 >= len(tokens) {
		return Info{}
	}
	if info.Kind == statementGetBlock || info.Kind == statementGetChunk {
		info.dims = from - 2
		if info.dims != 2 && info.dims != 3 {
			return Info{}
		}
		axes := []*int64{&info.cx, &info.cy, &info.cz}
		for axis := range info.dims {
			value, err := strconv.ParseInt(tokens[axis+2], 10, 64)
			if err != nil {
				return Info{}
			}
			*axes[axis] = value
		}
	}
	info.Table = tokens[from+1]
	if info.Kind == statementGetBlockPoints {
		info.pointCount = countBlockPoints(tokens[2:from])
		if info.pointCount == 0 {
			return Info{}
		}
	}
	var areaSelector *areaPageRequest
	if info.Kind == statementGetArea {
		areaSelector = parseAreaSelector(tokens[2:from])
		if areaSelector == nil || info.blockSelection && areaSelector.around {
			return Info{}
		}
	}
	where := false
	for i := from + 2; i < len(tokens); {
		switch keyword(i) {
		case "COLUMNS":
			start := i + 1
			i = start
			for i < len(tokens) {
				if info.Kind == statementGetArea && i > start && tokens[i-1] != "," && areaOptionAt(tokens, i) {
					break
				}
				if i > start && tokens[i-1] != "," && keyword(i) == "WITH" && (keyword(i+1) == "VERSION" || keyword(i+1) == "SCHEMA") {
					break
				}
				i++
			}
			if i == start || info.Columns != nil {
				return Info{}
			}
			var ok bool
			info.Columns, ok = readColumnNames(tokens[start:i])
			if !ok {
				return Info{}
			}
		case "WITH":
			if keyword(i+1) == "VERSION" && (info.Kind == statementGetBlock || info.Kind == statementGetBlockPoints) && !info.withVersion {
				info.withVersion = true
			} else if keyword(i+1) == "SCHEMA" && info.Kind != statementGetChunk && !info.withSchema {
				info.withSchema = true
			} else {
				return Info{}
			}
			i += 2
		case "LIMIT":
			if info.Kind != statementGetArea || areaSelector == nil || areaSelector.limit != 0 || i+1 >= len(tokens) {
				return Info{}
			}
			limit, err := strconv.ParseUint(tokens[i+1], 10, 64)
			if err != nil || limit == 0 {
				return Info{}
			}
			areaSelector.limit = limit
			info.areaPage = areaSelector
			i += 2
		case "SCALE":
			// SCALE k USING reduction: the forms carry their scale in section 7.
			if info.Kind != statementGetArea || i+3 >= len(tokens) || keyword(i+2) != "USING" {
				return Info{}
			}
			if _, err := strconv.ParseUint(tokens[i+1], 10, 32); err != nil {
				return Info{}
			}
			i += 4
		case "AFTER":
			if info.Kind != statementGetArea || areaSelector == nil || areaSelector.after != nil || i+areaSelector.dims >= len(tokens) {
				return Info{}
			}
			point := &[3]int64{}
			for axis := range areaSelector.dims {
				value, err := strconv.ParseInt(tokens[i+axis+1], 10, 64)
				if err != nil {
					return Info{}
				}
				point[axis] = value
			}
			areaSelector.after = point
			info.areaPage = areaSelector
			i += areaSelector.dims + 1
		case "WHERE":
			if info.Kind != statementGetArea || where || i+1 == len(tokens) {
				return Info{}
			}
			where = true
			i = conditionEnd(tokens, i+1, areaOptionAt)
		case "ALLOW":
			if !info.blockSelection || info.allowScan || keyword(i+1) != "SCAN" {
				return Info{}
			}
			info.allowScan = true
			i += 2
		default:
			return Info{}
		}
	}
	return info
}

func readColumnNames(tokens []string) ([]string, bool) {
	if len(tokens) == 0 || len(tokens)%2 == 0 {
		return nil, false
	}
	names := make([]string, 0, (len(tokens)+1)/2)
	for i, name := range tokens {
		if i%2 != 0 {
			if name != "," {
				return nil, false
			}
			continue
		}
		if name == "," {
			return nil, false
		}
		if strings.HasPrefix(name, "\"") {
			if len(name) < 2 || !strings.HasSuffix(name, "\"") {
				return nil, false
			}
			name = strings.ReplaceAll(name[1:len(name)-1], "\"\"", "\"")
		}
		names = append(names, name)
	}
	return names, true
}

// classifyReturning recognizes block and area writes with RETURNING,
// whose rows are decoded by the table's columns.
func classifyReturning(tokens []string) Info {
	// TAG and ID follow the reply-shaping clauses and take one binary parameter.
	for _, clause := range []string{"ID", "TAG"} {
		if end := len(tokens) - 3; end > 5 && cql.TokenIs(tokens, end, clause) && tokens[end+1] == "$" {
			tokens = tokens[:end]
		}
	}
	// PUBLISH follows RETURNING. A column named publish is still a column.
	for i := len(tokens) - 3; i > 5; i-- {
		if cql.TokenIs(tokens, i, "PUBLISH") && strings.HasPrefix(tokens[i+1], "'") {
			tokens = tokens[:i]
			break
		}
	}
	keyword := func(i int) string {
		if i < len(tokens) {
			return strings.ToUpper(tokens[i])
		}
		return ""
	}
	target := "IN"
	if keyword(0) == "DELETE" || keyword(0) == "COPY" {
		target = "FROM"
	}
	table := -1
	area := keyword(1) != "BLOCK"
	for i := 4; (area || i < 6) && i < len(tokens); i++ {
		if keyword(i) == target {
			table = i + 1
			break
		}
	}
	if table >= 0 && keyword(0) == "COPY" {
		// FROM source INTO target
		if keyword(table+1) != "INTO" {
			return Info{}
		}
		table += 2
	}
	if table < 0 || table >= len(tokens) {
		return Info{}
	}
	for at := len(tokens) - 2; at > table; at-- {
		if keyword(at) != "RETURNING" || tokens[at-1] == "," {
			continue
		}
		rest := tokens[at+1:]
		if strings.EqualFold(rest[0], "OLD") || strings.EqualFold(rest[0], "NEW") {
			rest = rest[1:]
		}
		info := Info{Kind: Returning, Table: tokens[table], AreaWrite: area}
		if len(rest) == 1 && rest[0] == "*" {
			return info
		}
		columns, ok := readColumnNames(rest)
		if ok {
			info.Columns = columns
			return info
		}
	}
	return Info{}
}
