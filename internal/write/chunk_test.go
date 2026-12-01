package write

import (
	"strings"
	"testing"
)

func TestRawChunkTableRecognition(t *testing.T) {
	for _, tc := range []struct{ s, table string }{
		{"SET CHUNK 0 0 IN world $1", "world"}, {"set chunk -2 4 in world $1 IF VERSION 9", "world"}, {"SET CHUNK 0 0 IN \"my \"\"in\"\" table\" $1", "\"my \"\"in\"\" table\""},
		{"SET CHUNK 0 0 IN world $01", "world"}, {"SET CHUNK 0 0 IN world$1", "world"}, {"SET CHUNK 0-1IN world$01IF VERSION 9", "world"},
		{"SET CHUNK 0 0 IN world $1 IF VERSION -0", "world"}, {"SET CHUNK 0 0 IN world$01IF VERSION-00", "world"},
		{"SET CHUNK 0 0 IN world $1 IF VERSION 000", "world"}, {"SET CHUNK 0 0 IN world $1 IF VERSION 18446744073709551615", "world"},
		{"SET CHUNK 0 0 IN world $1 IF VERSION -0000000000000000000000000000000000000000", "world"},
		{"SET CHUNK 0 0 IN \"my \"\"in\"\" table\"$01", "\"my \"\"in\"\" table\""},
		{"SET BLOCK 0 0 IN world name = 'it''s SET CHUNK IN other', blob = $1", ""}, {"SET CHUNK 0 0 \"IN\" world $1", ""}, {"CREATE USER alice VERIFIER $1", ""}, {"SET CHUNK 0 0 IN world '$1'", ""},
		{"SET CHUNK 0 0 IN world $2", ""}, {"SET CHUNK 0 0 IN world $0", ""}, {"SET CHUNK 0 0 IN world $18446744073709551616", ""},
		{"SET CHUNK 0 0 IN world $", ""}, {"SET CHUNK 0 0 IN world $-1", ""}, {"SET CHUNK 0 0 IN world $1$2", ""}, {"SET CHUNK 0 0 IN world $1x", ""},
		{"SET CHUNK 0 0 IN world $1 IF VERSION -1", ""}, {"SET CHUNK 0 0 IN world $1 IF VERSION 18446744073709551616", ""},
		{"SET CHUNK 0 0 IN world $1 IF VERSION +0", ""}, {"SET CHUNK 0 0 IN world $1 IF VERSION 0.0", ""}, {"SET CHUNK 0 0 IN world $1 IF VERSION 0e0", ""},
		{"SET CHUNK 0 0 IN world $1 IF VERSION '0'", ""}, {"SET CHUNK 0 0 IN world $1 IF VERSION x'00'", ""}, {"SET CHUNK 0 0 IN world $1 IF VERSION b'0'", ""},
	} {
		got, ok := rawChunkTable(tc.s)
		if got != tc.table || ok != (tc.table != "") {
			t.Fatalf("%q: %q %t", tc.s, got, ok)
		}
	}
}

func TestChunkModelRawImportShape(t *testing.T) {
	for _, statement := range []string{
		`SET CHUNK -1 2 0 IN world $1 IF ABSENT`,
		`SET CHUNK -1 2 -3 IN "my table" COLUMNS "with", "a""b" $01 IF VERSION 9`,
		`SET CHUNK 0 0 IN world COLUMNS a $1 IF ABSENT`,
	} {
		shape, ok := rawChunkShapeOf(statement)
		if !ok || shape.table == "" {
			t.Fatal("unbounded chunk mutation", statement)
		}
		if strings.Contains(statement, `"my table"`) && (shape.dims != 3 || strings.Join(shape.columns, ",") != "with,a\"b") {
			t.Fatal(shape)
		}
	}
	for _, statement := range []string{
		`SET CHUNK 0 0 0 0 IN world $1`,
		`SET CHUNK 0 0 0 IN world META owner=$1`,
		`SET CHUNK 0 0 IN world COLUMNS $1`,
		`SET CHUNK 0 0 IN world $1 IF ABSENT IF VERSION 1`,
	} {
		if shape, ok := rawChunkShapeOf(statement); ok {
			t.Fatal("non-form import admitted", statement, shape)
		}
	}
}

func TestPublishRawChunkForms(t *testing.T) {
	for _, statement := range []string{
		"SET CHUNK -1 0 IN world COLUMNS n $1 IF ABSENT PUBLISH 'events' $2",
		"SET CHUNK -1 0 IN world COLUMNS n $1PUBLISH'events'$2",
	} {
		if shape, ok := rawChunkShapeOf(statement); !ok || shape.table != "world" || strings.Join(shape.columns, ",") != "n" {
			t.Fatal(statement, shape, ok)
		}
	}
}
