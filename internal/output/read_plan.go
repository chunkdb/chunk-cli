package output

import (
	"encoding/hex"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// PrintReadPlan prints an EXPLAIN reply. The reply does not give the type of
// the index column, so bounds of text, bytes and bits print as literals that
// cannot be taken for a number or an open bound. In JSON, a bound that is not
// UTF-8 is an object with its bytes in hex.
func PrintReadPlan(w io.Writer, plan chunkclient.Value, json bool) error {
	bound := func(value chunkclient.Value) chunkclient.Value {
		if value.Kind != chunkclient.KindBulk {
			return value
		}
		literal := func(text string) chunkclient.Value {
			return chunkclient.Value{Kind: chunkclient.KindSimple, Text: text}
		}
		switch {
		case json && utf8.Valid(value.Bulk):
			return value
		case json:
			return chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{{Key: literal("hex"), Value: literal(hex.EncodeToString(value.Bulk))}}}
		case Printable(value.Bulk, false):
			return literal(TextLiteral(value.Bulk))
		}
		return literal(HexLiteral(value.Bulk))
	}
	plan = editField(plan, "index", func(index chunkclient.Value) chunkclient.Value {
		return editField(index, "ranges", func(ranges chunkclient.Value) chunkclient.Value {
			ranges.Items = slices.Clone(ranges.Items)
			for i, item := range ranges.Items {
				ranges.Items[i] = editField(editField(item, "low", bound), "high", bound)
			}
			return ranges
		})
	})
	return PrintReply(w, plan, json)
}

// editField returns a copy of a map reply with one field changed.
func editField(value chunkclient.Value, key string, edit func(chunkclient.Value) chunkclient.Value) chunkclient.Value {
	value.Map = slices.Clone(value.Map)
	for i, entry := range value.Map {
		if string(entry.Key.Bulk) == key {
			value.Map[i].Value = edit(entry.Value)
		}
	}
	return value
}
