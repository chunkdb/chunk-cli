package output

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// FormatValue writes a value; typ is the column type when the value is a
// column's, else nil.
func FormatValue(v chunkclient.Value, typ *chunkclient.ColumnType) string {
	switch v.Kind {
	case chunkclient.KindNull:
		return "NULL"
	case chunkclient.KindBool:
		return strconv.FormatBool(v.Bool)
	case chunkclient.KindSimple, chunkclient.KindInteger, chunkclient.KindBigNumber, chunkclient.KindDouble:
		return v.Text
	case chunkclient.KindBulk:
		if typ == nil {
			if Printable(v.Bulk, false) {
				return string(v.Bulk)
			}
			return HexLiteral(v.Bulk)
		}
		switch typ.Kind {
		case chunkclient.ColumnText:
			return TextLiteral(v.Bulk)
		case chunkclient.ColumnBits:
			return "b'" + bitDigits(v.Bulk, typ.Size) + "'"
		default:
			return HexLiteral(v.Bulk)
		}
	case chunkclient.KindArray:
		parts := make([]string, len(v.Items))
		for i, item := range v.Items {
			parts[i] = FormatValue(item, nil)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case chunkclient.KindMap:
		parts := make([]string, len(v.Map))
		for i, entry := range v.Map {
			parts[i] = FormatValue(entry.Key, nil) + " = " + FormatValue(entry.Value, nil)
		}
		return strings.Join(parts, ", ")
	}
	return "?"
}

// Printable reports whether data is UTF-8 without control characters
// (newlines and tabs allowed when multiline).
func Printable(data []byte, multiline bool) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, r := range string(data) {
		if r == 0x7f || (r < 0x20 && !(multiline && (r == '\n' || r == '\t'))) {
			return false
		}
	}
	return true
}

// TextLiteral quotes text as CQL does ('it”s'); text with control
// characters, which a CQL line cannot hold, is quoted with escapes instead.
func TextLiteral(data []byte) string {
	if Printable(data, false) {
		return "'" + strings.ReplaceAll(string(data), "'", "''") + "'"
	}
	return strconv.Quote(string(data))
}

func HexLiteral(data []byte) string {
	return "x'" + hex.EncodeToString(data) + "'"
}

// bitDigits writes n bits, the lowest bit first, as b'..' takes them.
func bitDigits(data []byte, n int) string {
	var out strings.Builder
	for i := range n {
		if i/8 < len(data) && data[i/8]>>(i%8)&1 == 1 {
			out.WriteByte('1')
		} else {
			out.WriteByte('0')
		}
	}
	return out.String()
}

func scalar(v chunkclient.Value) bool {
	return v.Kind != chunkclient.KindArray && v.Kind != chunkclient.KindMap
}

// inline reports whether an aggregate fits on one line: its items are
// scalars.
func inline(v chunkclient.Value) bool {
	for _, item := range v.Items {
		if !scalar(item) {
			return false
		}
	}
	for _, entry := range v.Map {
		if !scalar(entry.Value) {
			return false
		}
	}
	return true
}

// PrintPosition prints a printed reply with its position, which is NULL when
// the server reports none.
func PrintPosition(w io.Writer, reply []byte, position chunkclient.ReadPosition, json bool) error {
	if !json {
		text := position.Text
		if text == "" {
			text = "NULL"
		}
		_, err := fmt.Fprintf(w, "%sposition = %s\n", reply, text)
		return err
	}
	fields := OrderedMap{{Key: "position"}, {Key: "position_index"}, {Key: "reply", Value: rawJSON(bytes.TrimSpace(reply))}}
	if position.Text != "" {
		fields[0].Value, fields[1].Value = position.Text, position.Index
	}
	return WriteJSON(w, fields)
}

type rawJSON = json.RawMessage

func PrintReply(w io.Writer, v chunkclient.Value, json bool) error {
	if json {
		return WriteJSON(w, JSONValue(v, nil))
	}
	var out bytes.Buffer
	WriteHuman(&out, v, "")
	_, err := w.Write(out.Bytes())
	return err
}

func WriteHuman(out *bytes.Buffer, v chunkclient.Value, indent string) {
	switch v.Kind {
	case chunkclient.KindArray:
		if len(v.Items) == 0 {
			fmt.Fprintf(out, "%s(empty)\n", indent)
		}
		for i, item := range v.Items {
			if scalar(item) || inline(item) {
				fmt.Fprintf(out, "%s%d) %s\n", indent, i+1, FormatValue(item, nil))
				continue
			}
			fmt.Fprintf(out, "%s%d)\n", indent, i+1)
			WriteHuman(out, item, indent+"  ")
		}
	case chunkclient.KindMap:
		for _, entry := range v.Map {
			key := FormatValue(entry.Key, nil)
			if scalar(entry.Value) || (entry.Value.Kind == chunkclient.KindArray && inline(entry.Value)) {
				fmt.Fprintf(out, "%s%s = %s\n", indent, key, FormatValue(entry.Value, nil))
				continue
			}
			fmt.Fprintf(out, "%s%s:\n", indent, key)
			WriteHuman(out, entry.Value, indent+"  ")
		}
	case chunkclient.KindBulk:
		// Text such as SHOW METRICS prints as it is.
		if Printable(v.Bulk, true) {
			out.Write(v.Bulk)
			if !bytes.HasSuffix(v.Bulk, []byte("\n")) {
				out.WriteByte('\n')
			}
			return
		}
		fmt.Fprintf(out, "%s%s\n", indent, HexLiteral(v.Bulk))
	default:
		fmt.Fprintf(out, "%s%s\n", indent, FormatValue(v, nil))
	}
}

type Field struct {
	Key   string
	Value any
}

// OrderedMap is a JSON object that keeps its keys in order.
type OrderedMap []Field

func (m OrderedMap) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, field := range m {
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := json.Marshal(field.Key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(exactJSON(field.Value))
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func WriteJSON(w io.Writer, value any) error {
	data, err := json.Marshal(exactJSON(value))
	if err != nil {
		return err
	}
	n, err := fmt.Fprintf(w, "%s\n", data)
	if err == nil && n != len(data)+1 {
		return io.ErrShortWrite
	}
	return err
}

func JSONValue(v chunkclient.Value, typ *chunkclient.ColumnType) any {
	switch v.Kind {
	case chunkclient.KindNull:
		return nil
	case chunkclient.KindBool:
		return v.Bool
	case chunkclient.KindSimple:
		return v.Text
	case chunkclient.KindInteger, chunkclient.KindBigNumber:
		return integerJSON(v.Text)
	case chunkclient.KindDouble:
		if value, err := v.Float64(); err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
			return v.Text
		}
		return json.Number(v.Text)
	case chunkclient.KindBulk:
		switch {
		case typ == nil && utf8.Valid(v.Bulk):
			return string(v.Bulk)
		case typ == nil:
			return hex.EncodeToString(v.Bulk)
		case typ.Kind == chunkclient.ColumnText:
			return string(v.Bulk)
		case typ.Kind == chunkclient.ColumnBits:
			return bitDigits(v.Bulk, typ.Size)
		default:
			return hex.EncodeToString(v.Bulk)
		}
	case chunkclient.KindArray:
		items := make([]any, len(v.Items))
		for i, item := range v.Items {
			items[i] = JSONValue(item, nil)
		}
		return items
	case chunkclient.KindMap:
		fields := make(OrderedMap, len(v.Map))
		for i, entry := range v.Map {
			fields[i] = Field{Key: FormatValue(entry.Key, nil), Value: JSONValue(entry.Value, nil)}
		}
		return fields
	}
	return nil
}

// Integer JSON values outside the inclusive JavaScript exact range are decimal strings.
func integerJSON(text string) any {
	number, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return text
	}
	cutoff := big.NewInt(9007199254740991)
	if new(big.Int).Abs(new(big.Int).Set(number)).Cmp(cutoff) > 0 {
		return number.String()
	}
	return json.Number(number.String())
}

func exactJSON(value any) any {
	if value == nil {
		return nil
	}
	if items, ok := value.([]any); ok {
		result := make([]any, len(items))
		for i, item := range items {
			result[i] = exactJSON(item)
		}
		return result
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return integerJSON(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return integerJSON(strconv.FormatUint(v.Uint(), 10))
	}
	return value
}
