package chunkclient

import (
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

func WatchPositionMap(reply Value) (string, uint64, error) {
	if err := validateReplyFields("WATCH position", reply,
		replyField{"epoch", replyEpoch, false}, replyField{"revision", replyUint, false},
	); err != nil {
		return "", 0, err
	}
	epoch, _ := reply.Lookup("epoch")
	revision, _ := reply.Lookup("revision")
	number, _ := revision.Uint64()
	return string(epoch.Bulk), number, nil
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
	if err := c.conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return err
	}
	if _, err := c.writer.WriteString("ACK " + strconv.FormatUint(revision, 10) + "\r\n"); err != nil {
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
