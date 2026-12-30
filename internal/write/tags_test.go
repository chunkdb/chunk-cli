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

func TestIDClause(t *testing.T) {
	for statement, want := range map[string][2]int{
		"SET BLOCK 0 0 IN w v = 1 ID $1":                                {1, 0},
		"SET BLOCK 0 0 IN w v = $1 TAG $2 ID $3":                        {3, 2},
		"DELETE BLOCK 0 0 FROM w IF v = 1 id $1":                        {1, 0},
		"SET CHUNK 0 0 IN w $1 IF ABSENT TAG $2 ID $3":                  {3, 2},
		"SET CHUNK 0 0 IN w META a = $1 ID $2":                          {2, 0},
		"BEGIN ID $1":                                                   {1, 0},
		"BEGIN TAG $1 ID $2":                                            {2, 1},
		"SET CHUNK 0 0 IN id $1":                                        {0, 0},
		"SET CHUNK 0 0 IN w COLUMNS a, id $1":                           {0, 0},
		"SET BLOCK 0 0 IN w id = $1":                                    {0, 0},
		"SET AREA 0 0 TO 1 1 IN w v = 1 TAG $1":                         {0, 1},
		"SET CHUNKS IN w (0 0 $1), (1 0 $2 IF ABSENT) TAG $3":           {0, 3},
		"COPY AREA 0 0 TO 1 1 FROM p INTO w AT 4 4 WHERE v = $1 TAG $2": {0, 2},
		"MOVE BLOCKS 0 0 TO 1 1 IN w AT 4 4 RETURNING * TAG $1":         {0, 1},
		"MOVE BLOCKS 0 0 TO 1 1 IN w AT 4 4 WHERE tag = $1":             {0, 0},
	} {
		id, _ := IDParameter(statement)
		tag, _ := writeTagParameter(statement)
		if id != want[0] || tag != want[1] {
			t.Errorf("%s: ID $%d TAG $%d", statement, id, tag)
		}
	}
	if shape, ok := rawChunkShapeOf("SET CHUNK 0 0 IN w $1 IF ABSENT TAG $2 ID $3"); !ok || shape.table != "w" || shape.parameter != 1 {
		t.Error("the ID clause hides the chunk form", shape, ok)
	}
	for statement, want := range map[string]int{
		"SET CHUNKS IN w (0 0 $2 IF VERSION 17), (-1 0$1 IF ABSENT) TAG $3": 2,
		"SET CHUNKS IN w (0 0 1 $1)":                                        1,
		"SET CHUNKS IN w (0 0 $1), (1 0 $1)":                                0,
		"SET CHUNKS IN w (0 0 $1),":                                         0,
		"SET CHUNKS IN w (0 0 $1 IF VERSION 1":                              0,
		"SET CHUNKS IN w (0 $1)":                                            0,
		"SET CHUNK 0 0 IN w $1":                                             0,
	} {
		if _, forms, _ := chunkListForms(statement); len(forms) != want {
			t.Errorf("%s: %v", statement, forms)
		}
	}
}
