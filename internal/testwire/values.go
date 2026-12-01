package testwire

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// Position is the position captured in rendered WATCH JSON.
type Position struct {
	Epoch    string
	Revision uint64
}

func ReadJSON[T any](t *testing.T, output string) T {
	t.Helper()
	var result T
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	return result
}

func MapValue(pairs ...chunkclient.Value) chunkclient.Value {
	result := chunkclient.Value{Kind: chunkclient.KindMap}
	for i := 0; i < len(pairs); i += 2 {
		result.Map = append(result.Map, chunkclient.MapEntry{Key: pairs[i], Value: pairs[i+1]})
	}
	return result
}

func Uint(raw json.RawMessage) (uint64, error) {
	text := string(raw)
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, err
		}
	}
	if text == "" || strings.Trim(text, "0123456789") != "" {
		return 0, fmt.Errorf("invalid unsigned metadata %s", raw)
	}
	return strconv.ParseUint(text, 10, 64)
}

func WatchEvent(line string) (map[string]json.RawMessage, string, Position, error) {
	var event map[string]json.RawMessage
	var kind string
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		return nil, "", Position{}, err
	}
	if err := json.Unmarshal(event["type"], &kind); err != nil {
		return nil, "", Position{}, err
	}
	var position struct {
		Epoch    string
		Revision json.RawMessage
	}
	if err := json.Unmarshal(event["position"], &position); err != nil {
		return nil, "", Position{}, err
	}
	n, err := Uint(position.Revision)
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(position.Epoch) {
		return nil, "", Position{}, fmt.Errorf("invalid WATCH position: %s", line)
	}
	return event, kind, Position{Epoch: position.Epoch, Revision: n}, nil
}

const Epoch = "0123456789abcdef0123456789abcdef"

func BulkValue(s string) chunkclient.Value {
	return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(s)}
}

func IntValue(n string) chunkclient.Value {
	return chunkclient.Value{Kind: chunkclient.KindInteger, Text: n}
}

func ArrayValue(values ...chunkclient.Value) chunkclient.Value {
	return chunkclient.Value{Kind: chunkclient.KindArray, Items: values}
}
