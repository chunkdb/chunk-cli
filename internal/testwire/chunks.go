package testwire

import (
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func SparseAreaForm(blocks int) []byte {
	presence := make([]byte, (blocks+7)/8)
	presence[0] = 1
	data := make([]byte, 60)
	copy(data, "CKCF")
	data[4], data[6] = 1, 1
	binary.LittleEndian.PutUint64(data[8:], 9)
	binary.LittleEndian.PutUint64(data[16:], 7)
	binary.LittleEndian.PutUint64(data[24:], 11)
	binary.LittleEndian.PutUint16(data[32:], 2)
	binary.LittleEndian.PutUint16(data[36:], 1)
	binary.LittleEndian.PutUint32(data[40:], 60)
	binary.LittleEndian.PutUint32(data[44:], uint32(len(presence)))
	binary.LittleEndian.PutUint16(data[48:], 6)
	binary.LittleEndian.PutUint32(data[52:], uint32(60+len(presence)))
	binary.LittleEndian.PutUint32(data[56:], 4)
	data = append(data, presence...)
	return append(data, 0, 0, 0, 0)
}

const modelLiteral = "434b434601000000090000000000000007000000000000000b000000000000000500000001000000600000000100000002000000610000000200000004000000630000000c000000050000006f0000002500000006000000940000001c0000000200070200000001000000000000000200000001000000000000002400000001000000020000000100000025000000000000000101000000010000000800000000000000020000000000000000000000"

func ModelForm(t *testing.T) []byte {
	t.Helper()
	data, err := hex.DecodeString(modelLiteral)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func ModelChunk(t *testing.T) *chunkclient.Chunk {
	t.Helper()
	data, err := hex.DecodeString(modelLiteral)
	if err != nil {
		t.Fatal(err)
	}
	schema := &chunkclient.Schema{Version: 7, Dims: 3, ChunkWidth: 2, ChunkHeight: 1, ChunkDepth: 1,
		Columns:      []chunkclient.Column{{ID: 1, Name: "n", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}, {ID: 2, Name: "text", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnText, Size: 8}, Null: true}},
		ChunkColumns: []chunkclient.Column{{ID: 1, Name: "flag", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnBool, Size: 1}}, {ID: 2, Name: "label", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnText, Size: 8}, Null: true}}}
	chunk, err := chunkclient.DecodeSectionedChunkForm(schema, nil, data)
	if err != nil {
		t.Fatal(err)
	}
	return chunk
}

func ImportSpelling(mode, table string) string {
	switch mode {
	case "leading-zero", "out-leading-zero", "known-leading-zero":
		return "SET CHUNK 0 0 IN " + table + " $01"
	case "adjacent", "transaction-adjacent", "known-adjacent", "quoted-adjacent":
		return "SET CHUNK 0 0 IN " + table + "$1"
	case "coordinate-in", "known-coordinate-in":
		return "SET CHUNK 0-1IN " + table + "$01"
	case "parameter-if", "known-parameter-if":
		return "SET CHUNK 0 0 IN " + table + "$01IF VERSION 9"
	case "negative-zero", "out-negative-zero", "transaction-negative-zero", "known-negative-zero":
		return "SET CHUNK 0 0 IN " + table + " $1 IF VERSION -0"
	case "negative-zeros", "known-negative-zeros":
		return "SET CHUNK 0 0 IN " + table + " $1 IF VERSION -00"
	case "negative-zero-adjacent", "known-negative-zero-adjacent":
		return "SET CHUNK 0 0 IN " + table + "$01IF VERSION-00"
	default:
		return "SET CHUNK 0 0 IN " + table + " $1"
	}
}

func AdmissionForm() []byte {
	var data []byte
	for i, value := range [][]byte{[]byte("a\x00b"), {0, 255, 13, 10}} {
		header := make([]byte, 12)
		binary.LittleEndian.PutUint32(header, uint32(i+1))
		binary.LittleEndian.PutUint32(header[8:], uint32(len(value)))
		data = append(append(data, header...), value...)
	}
	return ChunkForm(1, 9, []uint16{1, 4, 6}, [][]byte{{1}, data, {0, 0, 0, 0}})
}

// checkedWireFixture writes independent directory records for wire fixtures.
func ChunkForm(schema, version uint64, kinds []uint16, bodies [][]byte) []byte {
	data := make([]byte, 36+12*len(kinds))
	copy(data, "CKCF")
	data[4] = 1
	binary.LittleEndian.PutUint64(data[8:], version)
	binary.LittleEndian.PutUint64(data[16:], schema)
	binary.LittleEndian.PutUint16(data[32:], uint16(len(kinds)))
	for i, kind := range kinds {
		at := 36 + 12*i
		binary.LittleEndian.PutUint16(data[at:], kind)
		binary.LittleEndian.PutUint32(data[at+4:], uint32(len(data)))
		binary.LittleEndian.PutUint32(data[at+8:], uint32(len(bodies[i])))
		data = append(data, bodies[i]...)
	}
	return data
}
