package write

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

const MaxTagBytes = 256

// writeTagParameter finds the final TAG $n clause and its byte offset.
func writeTagParameter(statement string) (index, offset int) {
	line := strings.TrimRight(statement, " \t")
	digits := len(line)
	for digits > 0 && line[digits-1] >= '0' && line[digits-1] <= '9' {
		digits--
	}
	if digits == len(line) || digits == 0 || line[digits-1] != '$' {
		return 0, 0
	}
	prefix := strings.TrimRight(line[:digits-1], " \t")
	start := len(prefix) - len("TAG")
	if start <= 0 || !strings.EqualFold(prefix[start:], "TAG") {
		return 0, 0
	}
	tokens := cql.ReplyTokenOffsets(line)
	if len(tokens) < 4 || tokens[len(tokens)-3][0] != start || tokens[len(tokens)-3][1] != len(prefix) ||
		tokens[len(tokens)-2][0] != digits-1 || tokens[len(tokens)-1][0] != digits {
		return 0, 0
	}
	verb, rest := cql.Word(prefix[:start])
	object, _ := cql.Word(rest)
	switch {
	case strings.EqualFold(verb, "BEGIN"):
	case strings.EqualFold(object, "BLOCK") && (strings.EqualFold(verb, "SET") || strings.EqualFold(verb, "DELETE")):
	case strings.EqualFold(verb, "SET") && strings.EqualFold(object, "CHUNK"):
		// A raw form parameter can follow a table or projected column
		// named tag without introducing a TAG clause.
		last := tokens[len(tokens)-4]
		beforeTag := line[last[0]:last[1]]
		if beforeTag == "," || strings.EqualFold(beforeTag, "IN") || strings.EqualFold(beforeTag, "COLUMNS") {
			return 0, 0
		}
	default:
		return 0, 0
	}
	number, err := strconv.ParseUint(line[digits:], 10, 16)
	if err != nil || number == 0 {
		return 0, 0
	}
	return int(number), start
}

func ReadTagFile(file string) ([]byte, error) {
	return readBoundedWriteFile(file, "TAG", MaxTagBytes)
}

func readBoundedWriteFile(file, clause string, limit int) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	payload, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > limit {
		return nil, fmt.Errorf("%s takes at most %d bytes", clause, limit)
	}
	return payload, nil
}
