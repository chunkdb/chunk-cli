package connect

import "testing"

func TestAreaWriteAndCommitRouting(t *testing.T) {
	for statement, want := range map[string][2]string{
		"SET AREA AROUND 0 0 RADIUS 1 IN world v = 1":                                      {"world", ""},
		"SET BLOCKS 0 0 TO 1 1 IN world v = 1 WHERE EXISTS":                                {"world", ""},
		"DELETE AREA 0 0 TO 1 1 FROM world":                                                {"world", ""},
		"DELETE BLOCKS 0 0 TO 1 1 FROM world":                                              {"world", ""},
		"SET CHUNKS IN world (0 0 $1 IF ABSENT), (1 0 $2) TAG $3":                          {"world", ""},
		"SET CHUNKS IN world (0 0 $1), (1 0 $2 IF VERSION 17)":                             {"", versionGuard},
		"COPY AREA 0 0 TO 1 1 FROM plans INTO world AT 4 4":                                {"world", ""},
		"copy area around 0 0 radius 1 from into into world at 4 4 where a=1":              {"world", ""},
		"COPY BLOCKS 0 0 0TO 1 1 1FROM plans INTO world AT 4 4 4 TAG $1":                   {"world", ""},
		"COPY BLOCKS 0 0 TO 1 1 INTO world":                                                {"", ""},
		"MOVE BLOCKS 0 0 TO 1 1 IN world AT 4 4 CLEAR ABSENT":                              {"world", ""},
		"MOVE AREA AROUND 0 0 RADIUS 1 IN world AT 4 4 RETURNING *":                        {"world", ""},
		"SET AREA AROUND 0 0 RADIUS 1WITHIN 0 0 TO 1 1IN world v = 1":                      {"world", ""},
		"DELETE AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world":                     {"world", ""},
		"COPY AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM a INTO world AT 4 4":         {"world", ""},
		"MOVE AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 IN world AT 4 4":                  {"world", ""},
		"GET AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world":                        {"world", ""},
		"SCAN CHUNKS FROM world AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1":                {"world", ""},
		"EXPLAIN AGGREGATE AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1 FROM world COUNT(*)": {"world", ""},
		"explain GET BLOCKS FROM world WHERE v = 1":                                        {"world", ""},
		"EXPLAIN AGGREGATE AREA 0 0 TO 1 1 FROM world COUNT(*)":                            {"world", ""},
		"EXPLAIN SCAN CHUNKS FROM world":                                                   {"world", ""},
		"SHOW COMMIT $1":                                                                   {"", showCommit},
		"RESTORE TABLE world FROM 'b' AS restored ALLOW SPLIT":                             {"", "RESTORE"},
		"SET BLOCK 0 0 IN world v = 1 TAG $1 ID $2":                                        {"world", ""},
	} {
		if table, local := routingPrefix(statement); table != want[0] || local != want[1] {
			t.Errorf("%s: %q %q", statement, table, local)
		}
	}
	if err := (Target{group: &groupRoute{}}).CheckStatement("SHOW COMMIT $1"); err != nil {
		t.Error("a group shares its request IDs", err)
	}
}
