package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIApplyProgress(t *testing.T) {
	s := startServerWith(t, false, false)
	s.ok(t, "CREATE TABLE copy (n u8) CHUNK 2 x 2 WITH follower = '"+watchEpoch+"'")
	input := filepath.Join(t.TempDir(), "progress.resp")
	if err := os.WriteFile(input, []byte(">3\r\n"+watchWireBulk("progress")+watchWireBulk(watchEpoch)+":7\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.ok(t, "--in", input, "APPLY $1"); got != "applied\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", "--in", input, "APPLY $1"); got != "\"skipped\"\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", "DESCRIBE copy"); !strings.Contains(got, `"revision":7`) {
		t.Fatal(got)
	}
}
