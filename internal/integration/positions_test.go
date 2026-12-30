package integration

import (
	"strings"
	"testing"
)

// A standalone server accepts --position and --after-latest, reports no
// position and belongs to no group.
func TestCLIReadPositions(t *testing.T) {
	s := startServer(t, false)
	if !strings.Contains(s.ok(t, "--json", "hello"), `"read_positions"`) {
		t.Skip("the server has no read positions")
	}
	s.ok(t, "CREATE TABLE world (n u8) CHUNK 2 x 2")
	if got := s.ok(t, "--json", "--position", "SET BLOCK 0 0 IN world n = 5"); !strings.HasPrefix(got, `{"position":null,"position_index":null,"reply":`) {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", "--after-latest", "GET BLOCK 0 0 FROM world"); got != "{\"n\":5}\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "AFTER LATEST WITHIN 0 GET BLOCK 0 0 FROM world"); !strings.Contains(got, "5") {
		t.Fatal(got)
	}
	s.fails(t, "position_group", "--after-position", "1:0123456789abcdef0123456789abcdef:1:7", "GET BLOCK 0 0 FROM world")
	s.fails(t, "position_version", "--after-position", "2:later", "GET BLOCK 0 0 FROM world")
	code, out, stderr := s.cli(t, "SET BLOCK 1 0 IN world n = 6\nGET BLOCK 1 0 FROM world\nquit\n", "--json", "--read-own-writes", "shell")
	if code != 0 || !strings.Contains(out, `{"n":6}`) || stderr != "" {
		t.Fatal(code, out, stderr)
	}
}
