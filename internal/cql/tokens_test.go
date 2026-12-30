package cql

import "testing"

func TestCutAfter(t *testing.T) {
	for statement, want := range map[string][2]string{
		"GET BLOCK 0 0 FROM t":                            {"", "GET BLOCK 0 0 FROM t"},
		"  after latest PING":                             {"after latest", "PING"},
		"AFTER LATEST WITHIN 5PING":                       {"AFTER LATEST WITHIN 5", "PING"},
		"AFTER POSITION'a''b'WITHIN 20 BEGIN READ ONLY":   {"AFTER POSITION'a''b'WITHIN 20", "BEGIN READ ONLY"},
		"AFTER\tPOSITION 'WITHIN 1 BEGIN' SHOW COMMIT $1": {"AFTER\tPOSITION 'WITHIN 1 BEGIN'", "SHOW COMMIT $1"},
	} {
		if prefix, _, rest, ok := CutAfter(statement); !ok || prefix != want[0] || rest != want[1] {
			t.Errorf("%s: %q %q %v", statement, prefix, rest, ok)
		}
	}
	for _, statement := range []string{"AFTER", "AFTER LATEST", "AFTER 5 LATEST PING", "AFTER LATEST WITHIN 5", "AFTER PING", "AFTER POSITION PING",
		"AFTER POSITION 'x", "AFTER POSITION 'x'", "AFTER LATEST AFTER LATEST PING"} {
		if _, _, _, ok := CutAfter(statement); ok {
			t.Errorf("accepted %s", statement)
		}
	}
}
