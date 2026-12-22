package write

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
)

// MaxMessageBytes is the CLI's upper bound for PUBLISH and change messages.
const MaxMessageBytes = 16384

// ReadParameters reads the file inputs, including raw-chunk admission checks.
func ReadParameters(client *chunkclient.Client, statement string, files []string) ([][]byte, error) {
	var parameters [][]byte
	tagIndex, tagOffset := writeTagParameter(statement)
	beforeTag := withoutID(statement)
	if tagOffset != 0 {
		beforeTag = statement[:tagOffset]
	}
	messageIndex := publishFileParameter(beforeTag)
	var message []byte
	var err error
	if messageIndex > 0 && messageIndex <= len(files) && files[messageIndex-1] != "" {
		file := files[messageIndex-1]
		limit := uint64(MaxMessageBytes)
		if info := client.Info(); info != nil {
			if advertised, ok := info.Limits["max_message_bytes"]; ok {
				limit = min(limit, advertised)
			}
		}
		message, err = readBoundedWriteFile(file, "PUBLISH", int(limit))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
	}
	var tag []byte
	if tagIndex > 0 && tagIndex <= len(files) && files[tagIndex-1] != "" {
		tag, err = ReadTagFile(files[tagIndex-1])
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", files[tagIndex-1], err)
		}
	}
	var id []byte
	idIndex, _ := IDParameter(statement)
	if idIndex > 0 && idIndex <= len(files) && files[idIndex-1] != "" {
		id, err = readIDFile(files[idIndex-1])
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", files[idIndex-1], err)
		}
	}
	forms := map[int]bool{}
	var columns []string
	table, list, isList := chunkListForms(statement)
	if isList {
		forms = list
	} else if shape, rawChunk := rawChunkShapeOf(statement); rawChunk {
		table, columns = shape.table, shape.columns
		forms[shape.parameter] = true
	}
	// Forms of one statement share a description of their table.
	var form *chunkImport
	for i, file := range files {
		var data []byte
		switch {
		case file == "":
			// A nil frame is the protocol's NULL parameter.
		case i+1 == tagIndex:
			data = tag
		case i+1 == messageIndex:
			data = message
		case i+1 == idIndex:
			data = id
		case forms[i+1]:
			if form == nil {
				form, err = newChunkImport(client, table, columns...)
			}
			if err == nil {
				data, err = form.read(file)
			}
		default:
			data, err = os.ReadFile(file)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		parameters = append(parameters, data)
	}
	return parameters, nil
}

// publishFileParameter finds the final PUBLISH 'channel' $n before any TAG.
func publishFileParameter(statement string) int {
	dollar := strings.LastIndexByte(statement, '$')
	if dollar < 1 || !strings.HasSuffix(strings.TrimRight(statement[:dollar], " \t"), "'") {
		return 0
	}
	verb, tail := cql.Word(statement)
	object, _ := cql.Word(tail)
	if !(strings.EqualFold(verb, "SET") && (strings.EqualFold(object, "BLOCK") || strings.EqualFold(object, "CHUNK")) ||
		strings.EqualFold(verb, "DELETE") && strings.EqualFold(object, "BLOCK")) {
		return 0
	}
	tokens := cql.ReplyTokens(statement)
	i := len(tokens) - 4
	if i < 0 || !cql.TokenIs(tokens, i, "PUBLISH") || !strings.HasPrefix(tokens[i+1], "'") || tokens[i+2] != "$" {
		return 0
	}
	number, err := strconv.ParseUint(tokens[i+3], 10, 16)
	if err != nil {
		return 0
	}
	return int(number)
}
