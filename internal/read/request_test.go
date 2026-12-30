package read

import (
	"reflect"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := map[string]Info{
		"GET BLOCK 10 4 FROM world":                        {Kind: statementGetBlock, Table: "world", cx: 10, cy: 4, dims: 2},
		"get block -1 4 from world columns id, name":       {Kind: statementGetBlock, Table: "world", Columns: []string{"id", "name"}, cx: -1, cy: 4, dims: 2},
		"GET CHUNK -2 3 FROM world COLUMNS a":              {Kind: statementGetChunk, Table: "world", Columns: []string{"a"}, cx: -2, cy: 3, dims: 2},
		"GET AREA 0 0 TO 1 1 FROM w":                       {Kind: statementGetArea, Table: "w"},
		"GET AREA AROUND 0 0 RADIUS 2 FROM w COLUMNS a,b":  {Kind: statementGetArea, Table: "w", Columns: []string{"a", "b"}},
		"DESCRIBE world":                                   {Kind: Describe, Table: "world"},
		"SET BLOCK 0 0 IN world name = 'GET BLOCK FROM x'": {},
		"GET CHUNK x 0 FROM world":                         {},
		"GET BLOCK 0 0 FROM":                               {},
		"GET BLOCK 0 0 FROM w LIMIT":                       {},
		"SHOW TABLES":                                      {},
		"PING":                                             {},
		"":                                                 {},
		"DESCRIBE":                                         {},
		"GET BLOCK 0 0 FROM w COLUMNS":                     {},
		"GET SOMETHING 0 0 FROM w":                         {},
	}
	for statement, want := range cases {
		if got := Classify(statement); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v, want %+v", statement, got, want)
		}
	}
}

func TestStatementReplyClassification(t *testing.T) {
	scan := Classify(`SCAN CHUNKS FROM world WHERE n > limit AND tag = 'WITH DATA' COLUMNS (kind, columns) WITH DATA SINCE 3LIMIT 10 AFTER 0 1 0`)
	if scan.Kind != statementScanChunks || !scan.scanWhere || scan.scanSince == nil || *scan.scanSince != 3 ||
		scan.scanAfter == nil || *scan.scanAfter != [3]int64{0, 1, 0} || strings.Join(scan.Columns, ",") != "kind,columns" {
		t.Fatalf("data scan: %+v", scan)
	}
	if scan := Classify(`SCAN CHUNKS FROM world WHERE tag = 'WITH DATA' AND columns`); scan.Kind != ScanIndex || !scan.scanWhere {
		t.Fatalf("metadata scan: %+v", scan)
	}
	for _, statement := range []string{
		"SET BLOCK 0 0IN world returning=42RETURNING returning, kind",
		"DELETE BLOCK 0 0FROM world RETURNING OLD returning, kind",
	} {
		got := Classify(statement)
		if got.Kind != Returning || got.Table != "world" || strings.Join(got.Columns, ",") != "returning,kind" {
			t.Errorf("%s: %+v", statement, got)
		}
	}
	// COPY returns rows of its target.
	for statement, columns := range map[string]string{
		"COPY AREA 0 0 TO 1 1 FROM plans INTO world AT 4 4 CLEAR ABSENT WHERE kind = 1 RETURNING kind, n TAG $1": "kind,n",
		"copy blocks 0 0 TO 1 1FROM into into world at 4 4 returning old *":                                      "",
		"COPY AREA AROUND 0 0 0 RADIUS 1 FROM returning INTO world AT 0 0 0 RETURNING NEW n":                     "n",
		"MOVE BLOCKS 0 0 TO 1 1 IN world AT 4 4 WHERE returning = 1 RETURNING returning":                         "returning",
	} {
		got := Classify(statement)
		if got.Kind != Returning || !got.AreaWrite || got.Table != "world" || strings.Join(got.Columns, ",") != columns {
			t.Errorf("%s: %+v", statement, got)
		}
	}
	for _, statement := range []string{
		"COPY AREA 0 0 TO 1 1 FROM returning INTO world AT 4 4",
		"COPY AREA 0 0 TO 1 1 FROM plans RETURNING *", "MOVE BLOCK 0 0 IN world AT 1 1 RETURNING *",
	} {
		if got := Classify(statement); got.Kind != Other {
			t.Errorf("%s: %+v", statement, got)
		}
	}
	if got := Classify(`SET BLOCK 0 0 IN world returning = kind`); got.Kind != Other {
		t.Fatalf("plain write: %+v", got)
	}
	if got := Classify("GET BLOCK 0 0FROM world"); got.Kind != statementGetBlock || got.Table != "world" {
		t.Fatalf("compact block: %+v", got)
	}
}

func TestPublishReplyForms(t *testing.T) {
	for _, statement := range []string{
		"SET BLOCK 0 0 IN world n = 1 RETURNING NEW n PUBLISH 'events' $1",
		"DELETE BLOCK 0 0 FROM world RETURNING OLD n PUBLISH 'events' x'00'",
	} {
		info := Classify(statement)
		if info.Kind != Returning || strings.Join(info.Columns, ",") != "n" {
			t.Fatal(statement, info)
		}
	}
}
