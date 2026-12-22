package write

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

const (
	MaxTagBytes = 256
	// MaxIDBytes is the longest request ID the protocol takes.
	MaxIDBytes = 64
)

// writeTagParameter finds the final TAG $n clause, before any ID clause, and
// its byte offset.
func writeTagParameter(statement string) (index, offset int) {
	return finalClause(withoutID(statement), "TAG")
}

// IDParameter finds the final ID $n clause of a block or chunk write or of
// BEGIN, and its byte offset.
func IDParameter(statement string) (index, offset int) {
	return finalClause(statement, "ID")
}

func withoutID(statement string) string {
	if _, offset := IDParameter(statement); offset != 0 {
		return statement[:offset]
	}
	return statement
}

// finalClause finds a clause of one keyword and one parameter at the end of
// the statement.
func finalClause(statement, clause string) (index, offset int) {
	line := strings.TrimRight(statement, " \t")
	digits := len(line)
	for digits > 0 && line[digits-1] >= '0' && line[digits-1] <= '9' {
		digits--
	}
	if digits == len(line) || digits == 0 || line[digits-1] != '$' {
		return 0, 0
	}
	prefix := strings.TrimRight(line[:digits-1], " \t")
	start := len(prefix) - len(clause)
	if start <= 0 || !strings.EqualFold(prefix[start:], clause) {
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
	case clause == "TAG" && cql.AreaWrite(statement):
	case strings.EqualFold(verb, "SET") && strings.EqualFold(object, "CHUNK"):
		// A raw form parameter can follow a table or projected column
		// named like the clause without introducing it.
		last := tokens[len(tokens)-4]
		before := line[last[0]:last[1]]
		if before == "," || strings.EqualFold(before, "IN") || strings.EqualFold(before, "COLUMNS") {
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

func readIDFile(file string) ([]byte, error) {
	id, err := readBoundedWriteFile(file, "ID", MaxIDBytes)
	if err == nil {
		err = CheckID(id)
	}
	return id, err
}

// CheckID refuses an ID the server would refuse or could not frame.
func CheckID(id []byte) error {
	if len(id) == 0 {
		return errors.New("an ID needs at least one byte")
	}
	if len(id) > MaxIDBytes {
		return fmt.Errorf("ID takes at most %d bytes", MaxIDBytes)
	}
	return nil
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
