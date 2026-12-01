package integration

import "testing"

func TestCLIDiskFloorError(t *testing.T) {
	s := startServerConfigured(t, false, false, 2, "--min-free-disk-bytes", "1152921504606846976")
	s.failsCode(t, 4, "DISK_FULL available=", "CREATE TABLE world (n u8)")
	s.failsCode(t, 4, `"limit":"1152921504606846976","reason":"min_free_disk"`,
		"--json", "CREATE TABLE world (n u8)")
	if got := s.ok(t, "SHOW TABLES"); got != "(empty)\n" {
		t.Fatal(got)
	}
}
