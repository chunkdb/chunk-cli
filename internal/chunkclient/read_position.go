package chunkclient

import (
	"bufio"
	"errors"
	"fmt"
	"unsafe"
)

// ReadPositions is the HELLO feature of AFTER and of the option positions.
const ReadPositions = "read_positions"

const (
	maxAttributeBytes = 64 << 10
	maxPositionBytes  = 1024
)

// ReadPosition is a place in the log of a replication group. Text names it
// for the server, and Index orders the positions of one group.
type ReadPosition struct {
	Text  string
	Index uint64
}

// ValidReadPosition reports whether text can be sent as a position.
func ValidReadPosition(text string) bool {
	if text == "" || len(text) > maxPositionBytes {
		return false
	}
	for i := range len(text) {
		if text[i] <= ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// Position returns the highest position in the replies of this connection. It
// is zero without the HELLO option positions and on a standalone server.
func (c *Client) Position() ReadPosition { return c.position }

// readMessage reads the next reply and the position in the attribute before
// it, if there is one. The limits are those of the reply alone.
func readMessage(reader *bufio.Reader, limits *ReplyLimits) (ReadPosition, Value, error) {
	position, err := readPosition(reader)
	if err != nil {
		return ReadPosition{}, Value{}, err
	}
	value, err := readReplyLimited(reader, limits)
	return position, value, err
}

func readPosition(reader *bufio.Reader) (ReadPosition, error) {
	prefix, err := reader.Peek(1)
	if err != nil {
		return ReadPosition{}, readFailure(err)
	}
	if prefix[0] != '|' {
		return ReadPosition{}, nil
	}
	budget := &replyBudget{remaining: maxAttributeBytes, slots: maxAttributeBytes / uint64(unsafe.Sizeof(Value{})), attribute: true}
	line, err := budget.line(reader)
	if err != nil {
		return ReadPosition{}, err
	}
	count, err := aggregateCount(line[1:])
	if err != nil {
		return ReadPosition{}, err
	}
	if err := budget.aggregate(uint64(count), true, replyShapeNone); err != nil {
		return ReadPosition{}, err
	}
	attribute := Value{Kind: KindMap}
	for range count {
		key, err := readValueLimited(reader, 1, budget, replyShapeNone)
		if err != nil {
			return ReadPosition{}, err
		}
		value, err := readValueLimited(reader, 1, budget, replyShapeNone)
		if err != nil {
			return ReadPosition{}, err
		}
		attribute.Map = append(attribute.Map, MapEntry{Key: key, Value: value})
	}
	text, found := attribute.Lookup("position")
	if !found {
		return ReadPosition{}, nil
	}
	number, _ := attribute.Lookup("position_index")
	index, err := number.Uint64()
	if err != nil {
		return ReadPosition{}, fmt.Errorf("invalid position_index of a reply: %w", err)
	}
	if text.Kind != KindBulk || !ValidReadPosition(string(text.Bulk)) {
		return ReadPosition{}, errors.New("invalid position of a reply")
	}
	return ReadPosition{Text: string(text.Bulk), Index: index}, nil
}
