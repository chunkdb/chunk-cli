package chunkclient

import (
	"bufio"
	"fmt"
	"strings"
	"testing"
)

func TestBlockValueReplyBudgetAcceptsMaximumRowsAndColumns(t *testing.T) {
	const rows = 1024
	const width = MaxBlockColumns + 2
	row := fmt.Sprintf("*%d\r\n", width) + strings.Repeat(":0\r\n", width)
	page := fmt.Sprintf("%%3\r\n$4\r\nrows\r\n*%d\r\n", rows) +
		strings.Repeat(row, rows) + "$4\r\nmore\r\n#f\r\n$5\r\nafter\r\n_\r\n"
	reader := bufio.NewReader(strings.NewReader(page + "+PONG\r\n"))
	limits := ReplyLimits{MaxBytes: uint64(len(page)), MaxAreaChunks: rows, BlockValueColumns: MaxBlockColumns}
	reply, err := readReplyLimited(reader, &limits)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := reply.Lookup("rows")
	if len(result.Items) != rows || len(result.Items[rows-1].Items) != width {
		t.Fatal("incomplete lookup page")
	}
	if next, err := readReply(reader); err != nil || next.Text != "PONG" {
		t.Fatal(next, err)
	}
}
