package output

import (
	"bytes"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func TestFormatValue(t *testing.T) {
	typ := func(text string) *chunkclient.ColumnType {
		parsed, err := chunkclient.ParseColumnType(text)
		if err != nil {
			t.Fatal(err)
		}
		return &parsed
	}
	bulk := func(s string) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte(s)}
	}
	for _, tc := range []struct {
		value chunkclient.Value
		typ   *chunkclient.ColumnType
		want  string
	}{
		{chunkclient.Value{Kind: chunkclient.KindNull}, typ("u8"), "NULL"},
		{chunkclient.Value{Kind: chunkclient.KindBool, Bool: true}, typ("bool"), "true"},
		{chunkclient.Value{Kind: chunkclient.KindInteger, Text: "18446744073709551615"}, typ("u64"), "18446744073709551615"},
		{chunkclient.Value{Kind: chunkclient.KindDouble, Text: "-inf"}, typ("f64"), "-inf"},
		{bulk("it's"), typ("text(8)"), "'it''s'"},
		{bulk("a\nb"), typ("text(8)"), `"a\nb"`},
		{bulk("\x00\r\n"), typ("bytes(8)"), "x'000d0a'"},
		{bulk(""), typ("bytes(8)"), "x''"},
		{bulk("\x05"), typ("bits(5)"), "b'10100'"},
		{bulk("default"), nil, "default"},
		{bulk("\xff"), nil, "x'ff'"},
		{chunkclient.Value{Kind: chunkclient.KindSimple, Text: "OK"}, nil, "OK"},
	} {
		if got := FormatValue(tc.value, tc.typ); got != tc.want {
			t.Errorf("formatValue(%+v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestPrintReply(t *testing.T) {
	scan := chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{
		{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte("chunks")}, Value: chunkclient.Value{Kind: chunkclient.KindArray, Items: []chunkclient.Value{
			{Kind: chunkclient.KindArray, Items: []chunkclient.Value{{Kind: chunkclient.KindInteger, Text: "0"}, {Kind: chunkclient.KindInteger, Text: "-1"}}},
		}}},
		{Key: chunkclient.Value{Kind: chunkclient.KindBulk, Bulk: []byte("more")}, Value: chunkclient.Value{Kind: chunkclient.KindBool}},
	}}
	var out bytes.Buffer
	if err := PrintReply(&out, scan, false); err != nil {
		t.Fatal(err)
	}
	if want := "chunks:\n  1) [0, -1]\nmore = false\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := PrintReply(&out, scan, true); err != nil {
		t.Fatal(err)
	}
	if want := `{"chunks":[[0,-1]],"more":false}` + "\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := PrintReply(&out, chunkclient.Value{Kind: chunkclient.KindArray}, false); err != nil || out.String() != "(empty)\n" {
		t.Fatalf("got %q, %v", out.String(), err)
	}
}
