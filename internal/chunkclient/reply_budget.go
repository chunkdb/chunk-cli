package chunkclient

import (
	"bufio"
	"fmt"
	"strings"
	"unsafe"
)

// ReplyLimits bounds successful area or block value replies on this request only.
// Error replies and unrelated pushes retain their ordinary framing contract.
type ReplyLimits struct {
	MaxBytes          uint64
	MaxAreaChunks     uint64
	Page              bool
	WithSchema        bool
	UnknownShape      bool
	BlockValueColumns int // positive for a block value lookup
}

type replyLimitError struct{ message string }

func (e *replyLimitError) Error() string { return e.message }

type replyShape uint8

const (
	replyShapeNone replyShape = iota
	replyShapeRows
	replyShapePage
	replyShapeSchema
)

type replyBudget struct {
	limits    ReplyLimits
	remaining uint64
	slots     uint64
	// attribute marks the budget of an attribute before a reply.
	attribute bool
}

func (b *replyBudget) exceed(reason string) error {
	if b.attribute {
		return fmt.Errorf("the attribute before a reply exceeds %d bytes", maxAttributeBytes)
	}
	if b.limits.BlockValueColumns > 0 {
		return &replyLimitError{fmt.Sprintf("GET BLOCKS reply exceeds its %d-byte or %d-row bound: %s", b.limits.MaxBytes, b.limits.MaxAreaChunks, reason)}
	}
	return &replyLimitError{fmt.Sprintf("GET AREA reply exceeds its negotiated %d-byte or %d-cell bound: %s", b.limits.MaxBytes, b.limits.MaxAreaChunks, reason)}
}

func (b *replyBudget) consume(bytes uint64) error {
	if bytes > b.remaining {
		return b.exceed("encoded response bytes")
	}
	b.remaining -= bytes
	return nil
}

func (b *replyBudget) aggregate(count uint64, pairs bool, shape replyShape) error {
	if shape == replyShapeRows && count > b.limits.MaxAreaChunks {
		if b.limits.BlockValueColumns > 0 {
			return b.exceed("row array cardinality")
		}
		return b.exceed("chunk array cardinality")
	}
	multiplier := uint64(1)
	if pairs {
		multiplier = 2
	}
	if count > b.remaining/(3*multiplier) {
		return b.exceed("aggregate cannot fit its remaining encoded bytes")
	}
	if count > b.slots/multiplier {
		return b.exceed("decoded reply aggregate storage")
	}
	b.slots -= count * multiplier
	return nil
}

func (b *replyBudget) line(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		if b.remaining == 0 {
			return "", b.exceed("unterminated reply line")
		}
		value, err := reader.ReadByte()
		if err != nil {
			return "", fmt.Errorf("read reply: %w", err)
		}
		if err := b.consume(1); err != nil {
			return "", err
		}
		if len(line) == maxReplyLineBytes {
			return "", fmt.Errorf("reply line exceeds %d bytes", maxReplyLineBytes)
		}
		line = append(line, value)
		if value == '\n' {
			text, valid := strings.CutSuffix(string(line), "\r\n")
			if !valid {
				return "", fmt.Errorf("reply line is not terminated by CRLF")
			}
			return text, nil
		}
	}
}

func readReplyLimited(reader *bufio.Reader, limits *ReplyLimits) (Value, error) {
	if limits == nil {
		return readReply(reader)
	}
	prefix, err := reader.Peek(1)
	if err != nil {
		return Value{}, err
	}
	if prefix[0] == '-' || prefix[0] == '>' {
		return readReply(reader)
	}
	slots := (64 * 1024 * 1024) / uint64(unsafe.Sizeof(Value{}))
	shape := replyShapeRows
	if limits.BlockValueColumns > 0 {
		// One array entry per row, up to three coordinates and the
		// projected values. Keep the general allowance for extensions,
		// bounded by the minimum three encoded bytes per value.
		perRow := uint64(limits.BlockValueColumns) + 4
		wireSlots := limits.MaxBytes / 3
		slots = min(wireSlots, slots+min(limits.MaxAreaChunks, wireSlots/perRow)*perRow)
	}
	budget := &replyBudget{limits: *limits, remaining: limits.MaxBytes, slots: slots}
	if limits.Page || limits.BlockValueColumns > 0 {
		shape = replyShapePage
	}
	if limits.WithSchema {
		shape = replyShapeSchema
	}
	if limits.UnknownShape {
		shape = replyShapeNone
	}
	return readValueLimited(reader, 0, budget, shape)
}
