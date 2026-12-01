package output

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func TestPrintSchemaChecksAndFence(t *testing.T) {
	schema := &chunkclient.Schema{Table: "units", Version: 2, Dims: 2, ChunkWidth: 2, ChunkHeight: 2, LargeWidth: 8, LargeHeight: 8}
	schema.Columns = []chunkclient.Column{{Name: "hp", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnSigned, Size: 16}, Default: chunkclient.Value{Kind: chunkclient.KindNull}}}
	schema.Checks = []chunkclient.Check{{Name: "hp_check", Expression: "hp >= 0"}, {Name: "hp_max", Expression: "hp <= 100"}}
	schema.Fenced = "recovery failed"
	var out bytes.Buffer
	if err := PrintSchema(&out, schema); err != nil {
		t.Fatal(err)
	}
	if want := "columns:\n  hp i16\nchecks:\n  hp_check (hp >= 0)\n  hp_max (hp <= 100)\noptions:\nfenced = recovery failed\n"; !strings.HasSuffix(out.String(), want) {
		t.Fatalf("got %q, want suffix %q", out.String(), want)
	}
	schema.Checks, schema.Fenced = nil, ""
	out.Reset()
	if err := PrintSchema(&out, schema); err != nil || strings.Contains(out.String(), "checks") || strings.Contains(out.String(), "fenced") {
		t.Fatalf("%q %v", out.String(), err)
	}
}

func TestColumnDefaultAcceptsRoundTripFloat32(t *testing.T) {
	column := chunkclient.Column{
		Name:    "weight",
		Type:    chunkclient.ColumnType{Kind: chunkclient.ColumnFloat32},
		Default: chunkclient.Value{Kind: chunkclient.KindDouble, Text: "3.4028235e+38"},
	}
	if err := ValidateColumnDefaults("DESCRIBE", []chunkclient.Column{column}, true); err != nil {
		t.Fatal(err)
	}
	column.Default.Text = "1e39"
	if err := ValidateColumnDefaults("DESCRIBE", []chunkclient.Column{column}, true); err == nil {
		t.Fatal("accepted finite f32 overflow")
	}
}
