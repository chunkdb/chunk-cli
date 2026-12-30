package chunkclient

import (
	"bufio"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestAttributeBeforeEveryReply(t *testing.T) {
	const attribute = "|3\r\n$8\r\nposition\r\n$1\r\nx\r\n$14\r\nposition_index\r\n:7\r\n+later\r\n*2\r\n_\r\n#t\r\n"
	bounded := &ReplyLimits{MaxBytes: 32, MaxAreaChunks: 4, UnknownShape: true}
	for _, reply := range []string{"+OK\r\n", ":1\r\n", "(18446744073709551615\r\n", ",1.5\r\n", "#t\r\n", "_\r\n", "$2\r\nab\r\n",
		"*1\r\n:1\r\n", "%1\r\n+a\r\n:1\r\n", ">1\r\n+change\r\n", "-ERR BUSY full\r\n"} {
		for _, limits := range []*ReplyLimits{nil, bounded} {
			reader := bufio.NewReader(iotest.OneByteReader(strings.NewReader(attribute + reply + reply)))
			position, first, firstErr := readMessage(reader, limits)
			if position != (ReadPosition{"x", 7}) {
				t.Fatalf("%q: %+v %v", reply, position, firstErr)
			}
			position, second, secondErr := readMessage(reader, limits)
			if position != (ReadPosition{}) || !reflect.DeepEqual(first, second) || !reflect.DeepEqual(firstErr, secondErr) || (firstErr != nil) != (reply[0] == '-') {
				t.Fatalf("%q: %+v %+v %v", reply, first, second, secondErr)
			}
		}
	}
	if _, _, err := readMessage(bufio.NewReader(strings.NewReader(attribute+"$40\r\n"+strings.Repeat("a", 40)+"\r\n")), bounded); err == nil {
		t.Fatal("the reply limit was not applied")
	}
	for _, input := range []string{"|-1\r\n+OK\r\n", "|1\r\n+a\r\n-ERR BUSY\r\n+OK\r\n", "|0\r\n|0\r\n+OK\r\n", "*1\r\n|0\r\n:1\r\n", "|1\r\n+a\r\n$70000\r\n",
		"|99999999\r\n", "|1\r\n+position\r\n$1\r\nx\r\n+OK\r\n", "|2\r\n+position\r\n$3\r\na b\r\n+position_index\r\n:1\r\n+OK\r\n"} {
		if _, value, err := readMessage(bufio.NewReader(strings.NewReader(input)), nil); err == nil {
			t.Fatalf("accepted %q as %+v", input, value)
		}
	}
}
