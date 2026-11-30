package chunkclient

import (
	"bufio"
	"strings"
	"testing"
)

func TestMemberAssignmentWire(t *testing.T) {
	const position = "$5\r\nepoch\r\n$32\r\n0123456789abcdef0123456789abcdef\r\n$8\r\nrevision\r\n(18446744073709551615\r\n"
	const generation = "$10\r\ngeneration\r\n$3\r\na'b\r\n"
	const partitions = "$10\r\npartitions\r\n"
	const good = "%4\r\n" + position + generation + partitions + "*2\r\n:0\r\n:255\r\n"
	client := newScriptedClient(t, good)
	assignment, err := client.BeginMemberWatch("WATCH world SLOT 's' MEMBER 'm' ACK TIMEOUT 1", false)
	if err != nil || assignment.Revision != ^uint64(0) || len(assignment.Partitions) != 2 || assignment.Partitions[1] != 255 {
		t.Fatal(assignment, err)
	}
	if err := client.AckMemberWatch(assignment.Revision, assignment.Generation); err != nil {
		t.Fatal(err)
	}
	if sent := client.sentText(); sent != "WATCH world SLOT 's' MEMBER 'm' ACK TIMEOUT 1\r\nACK 18446744073709551615 GENERATION 'a''b'\r\n" {
		t.Fatal(sent)
	}
	for _, wire := range []string{
		"%2\r\n" + position,
		"%4\r\n" + position + "$10\r\ngeneration\r\n$0\r\n\r\n" + partitions + "*1\r\n:0\r\n",
		"%4\r\n" + position + generation + partitions + "*0\r\n",
		"%4\r\n" + position + generation + partitions + "*2\r\n:1\r\n:1\r\n",
		"%4\r\n" + position + generation + partitions + "*2\r\n:2\r\n:1\r\n",
		"%4\r\n" + position + generation + partitions + "*1\r\n:256\r\n",
	} {
		reply, err := readReply(bufio.NewReader(strings.NewReader(wire)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseMemberAssignment(reply); err == nil {
			t.Errorf("accepted %q", wire)
		}
	}
}
