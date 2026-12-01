package chunkclient

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// BeginWatch starts a stream on this connection. It must not be shared with
// ordinary requests. ReadWatch has no idle deadline.
func (c *Client) BeginWatch(statement string) (string, error) {
	reply, err := c.Do(statement)
	if err != nil {
		return "", err
	}
	if reply.Kind == KindMap {
		epoch, revision, err := WatchPositionMap(reply)
		if err != nil {
			return "", err
		}
		reply = Value{Kind: KindSimple, Text: "OK " + epoch + " " + strconv.FormatUint(revision, 10)}
	}
	if reply.Kind != KindSimple {
		return "", fmt.Errorf("WATCH: expected a start position, got %s", reply.Kind)
	}
	if err := c.conn.SetDeadline(time.Time{}); err != nil {
		return "", err
	}
	return reply.Text, nil
}

// BeginMemberWatch starts a slot member stream and returns its assignment.
func (c *Client) BeginMemberWatch(statement string, rejoining bool) (MemberAssignment, error) {
	reply, err := c.doMemberRequest(statement, rejoining)
	if err != nil {
		return MemberAssignment{}, err
	}
	assignment, err := parseMemberAssignment(reply)
	if err != nil {
		return MemberAssignment{}, err
	}
	if err := c.conn.SetDeadline(time.Time{}); err != nil {
		return MemberAssignment{}, err
	}
	return assignment, nil
}

// DescribeAfterMemberWatch refreshes a projection on the returned socket.
func (c *Client) DescribeAfterMemberWatch(table string) (*Schema, error) {
	reply, err := c.doMemberRequest("DESCRIBE "+table, true)
	if err != nil {
		return nil, err
	}
	return ParseDescribe(reply)
}

func (c *Client) doMemberRequest(statement string, rejoining bool) (Value, error) {
	reply, err := c.Do(statement)
	// An ACK buffered at the rebalance boundary can arrive after the
	// server has returned this socket to ordinary requests.
	for rejoining && isEndedWatchAck(err) {
		reply, err = c.ReadWatch()
	}
	return reply, err
}

func isEndedWatchAck(err error) bool {
	var server *ServerError
	return errors.As(err, &server) && server.Code == "INVALID_ARGUMENT" &&
		server.Keys["reason"] == "invalid_argument" && server.Message == "no slot watch is open"
}

func WatchPositionMap(reply Value) (string, uint64, error) {
	if err := ValidateFeedPosition("WATCH position", reply, false); err != nil {
		return "", 0, err
	}
	epoch, _ := reply.Lookup("epoch")
	revision, _ := reply.Lookup("revision")
	number, _ := revision.Uint64()
	return string(epoch.Bulk), number, nil
}

// ValidateFeedPosition checks a stream position or an applied catalog cut.
func ValidateFeedPosition(statement string, reply Value, nullable bool) error {
	if nullable && reply.Kind == KindNull {
		return nil
	}
	return validateReplyFields(statement, reply,
		replyField{"epoch", replyEpoch, false}, replyField{"revision", replyUint, false},
	)
}

// ReplaceWatchAreas sends an already parsed WATCH AREA command. The watch
// reader receives the position map after the pushes for the old areas.
func (c *Client) ReplaceWatchAreas(statement string) error {
	request := Request{Statement: statement}
	if err := c.checkRequest(request); err != nil {
		return err
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return err
	}
	if err := writeRequest(c.writer, request); err != nil {
		return err
	}
	if err := c.writer.Flush(); err != nil {
		return err
	}
	return c.conn.SetWriteDeadline(time.Time{})
}

// ReadWatch reads the next push or control acknowledgement. One caller owns
// reads and serializes the writers separately.
func (c *Client) ReadWatch() (Value, error) {
	for {
		value, err := readReply(c.reader)
		if server, ok := err.(*ServerError); ok && server.ClosesConnection() {
			c.RejectReply(server)
		}
		if err != nil || !UnknownPush(value) {
			return value, err
		}
	}
}

func ValidEpoch(epoch string) bool {
	return len(epoch) == 32 && strings.Trim(epoch, "0123456789abcdef") == ""
}

// UnknownPush recognizes fully decoded future kinds without assuming their envelope.
func UnknownPush(value Value) bool {
	if value.Kind != KindPush || len(value.Items) == 0 || value.Items[0].Kind != KindBulk {
		return false
	}
	switch string(value.Items[0].Bulk) {
	case "schema", "change", "chunks", "progress", "resync", "catalog", "replication", "collect", "compact", "rebalance":
		return false
	default:
		return true
	}
}

// AckWatch acknowledges a delivered change, chunks or progress frontier. Success has no
// reply; server errors are returned by ReadWatch. Serialize with EndWatch.
func (c *Client) AckWatch(revision uint64) error {
	return c.sendWatchAck("ACK " + strconv.FormatUint(revision, 10) + "\r\n")
}

// AckMemberWatch acknowledges only the partitions of the current generation.
func (c *Client) AckMemberWatch(revision uint64, generation string) error {
	if !validMemberGeneration(generation) {
		return fmt.Errorf("ACK: invalid watch generation")
	}
	return c.sendWatchAck("ACK " + strconv.FormatUint(revision, 10) +
		" GENERATION '" + strings.ReplaceAll(generation, "'", "''") + "'\r\n")
}

func (c *Client) sendWatchAck(line string) error {
	if err := c.conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return err
	}
	if _, err := c.writer.WriteString(line); err != nil {
		return err
	}
	if err := c.writer.Flush(); err != nil {
		return err
	}
	return c.conn.SetWriteDeadline(time.Time{})
}

// EndWatch sends UNWATCH and bounds the time spent draining queued pushes and
// its acknowledgement. Call once, then continue ReadWatch until +OK.
func (c *Client) EndWatch() error {
	if err := c.conn.SetDeadline(time.Now().Add(c.timeout)); err != nil {
		_ = c.conn.Close()
		return err
	}
	if _, err := c.writer.WriteString("UNWATCH\r\n"); err != nil {
		_ = c.conn.Close()
		return err
	}
	if err := c.writer.Flush(); err != nil {
		_ = c.conn.Close()
		return err
	}
	return nil
}
