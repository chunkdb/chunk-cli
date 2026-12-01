package watch_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestSlotMemberStopsAtRebalance(t *testing.T) {
	token := testwire.Epoch + "-1"
	start := testwire.MemberStart(":4\r\n", token, "*2\r\n:1\r\n:3\r\n")
	// Unknown map fields in the assignment do not change ACK handling.
	start = strings.Replace(start, "%4\r\n", "%5\r\n", 1) + testwire.Bulk("future") + "%0\r\n"
	end := ">3\r\n" + testwire.Bulk("rebalance") + testwire.Bulk(testwire.Epoch) + ":4\r\n"
	uri, done := testwire.ServeWatch(t, testwire.MemberStatement, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, start+end); err != nil {
			return err
		}
		if line, err := r.ReadString('\n'); !errors.Is(err, io.EOF) || line != "" {
			return fmt.Errorf("expected member to close after rebalance, got %q: %v", line, err)
		}
		return nil
	}, testwire.MemberHello())
	var out, failure bytes.Buffer
	args := append([]string{"--uri", uri, "watch"}, testwire.MemberArgs()...)
	exit := cli.Run(append(args, "--no-reconnect"), strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	want := fmt.Sprintf("start %s:4 generation '%s' partitions [1 3]\nrebalance %s:4\n", testwire.Epoch, token, testwire.Epoch)
	if exit != 0 || failure.Len() != 0 || out.String() != want {
		t.Fatal(exit, out.String(), failure.String())
	}
}
