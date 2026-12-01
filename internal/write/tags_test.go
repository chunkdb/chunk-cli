package write

import "testing"

func TestWriteTagParameterDoesNotMatchChunkFormNamedTag(t *testing.T) {
	for _, statement := range []string{
		"SET CHUNK 0 0 IN tag $1",
		"SET CHUNK 0 0 IN world COLUMNS tag $1",
		"SET CHUNK 0 0 IN world COLUMNS v,tag $1",
	} {
		if index, _ := writeTagParameter(statement); index != 0 {
			t.Fatalf("%s treated the chunk form as tag $%d", statement, index)
		}
		if _, ok := rawChunkShapeOf(statement); !ok {
			t.Fatalf("%s bypassed chunk-form validation", statement)
		}
	}
}
