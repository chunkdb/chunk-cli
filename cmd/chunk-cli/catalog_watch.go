package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

// catalogInventory decodes the optional inventory flag and the marker
// appended by servers that distinguish an incomplete inventory from a delta.
func catalogInventory(out *bytes.Buffer, fields []chunkclient.Value) (orderedMap, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	whole := fields[0]
	if whole.Kind != chunkclient.KindBool {
		return nil, errors.New("WATCH CATALOG: invalid whole inventory flag")
	}
	result := orderedMap{{"whole", whole.Bool}}
	fmt.Fprintf(out, " whole = %t", whole.Bool)
	if len(fields) > 1 {
		if fields[1].Kind != chunkclient.KindBulk {
			return nil, errors.New("WATCH CATALOG: invalid inventory marker")
		}
		marker := string(fields[1].Bulk)
		switch marker {
		case "snapshot", "delta", "incomplete":
			if whole.Bool != (marker == "snapshot") {
				return nil, errors.New("WATCH CATALOG: inventory flag and marker disagree")
			}
		default:
			return result, nil
		}
		fmt.Fprintf(out, " marker = %s", formatValue(fields[1], nil))
		result = append(result, jsonField{"marker", marker})
	}
	return result, nil
}

// advanceCatalogPosition uses only printed, validated catalog pushes. An
// empty position requires a complete inventory before a resume is safe.
func advanceCatalogPosition(delivered *watchPosition, push chunkclient.Value) {
	items := push.Items
	switch string(items[0].Bulk) {
	case "resync":
		*delivered = watchPosition{}
		return
	case "catalog":
		if len(items) >= 9 && string(items[8].Bulk) == "incomplete" {
			*delivered = watchPosition{}
			return
		}
		if delivered.Epoch == "" && (len(items) < 8 || !items[7].Bool) {
			return
		}
	case "progress":
		if delivered.Epoch == "" {
			return
		}
	default:
		return
	}
	revision, _ := items[2].Uint64()
	*delivered = watchPosition{Epoch: string(items[1].Bulk), Revision: revision}
}

// printCatalogEvent prints one push of WATCH CATALOG: a catalog event, a
// progress event, or a resync followed by a fresh snapshot.
func printCatalogEvent(w io.Writer, push chunkclient.Value, json bool) error {
	if chunkclient.UnknownPush(push) {
		return nil
	}
	if push.Kind != chunkclient.KindPush || len(push.Items) < 3 {
		return errors.New("WATCH CATALOG: invalid push")
	}
	kind, err := watchString(push.Items[0])
	if err != nil {
		return err
	}
	switch kind {
	case "catalog":
		return printWatchEvent(w, push, json, nil, nil)
	case "progress", "resync":
	default:
		return fmt.Errorf("WATCH CATALOG: unexpected %q event", kind)
	}
	epoch, err := watchString(push.Items[1])
	if err != nil {
		return err
	}
	revision, err := push.Items[2].Uint64()
	if err != nil {
		return err
	}
	position, err := parseWatchPosition(fmt.Sprintf("%s:%d", epoch, revision))
	if err != nil {
		return err
	}
	if json {
		return writeJSON(w, orderedMap{{"type", kind}, {"position", position}})
	}
	line := fmt.Sprintf("progress %s:%d\n", position.Epoch, position.Revision)
	if kind == "resync" {
		line = fmt.Sprintf("resync %s:%d; rebuild your catalog from the next snapshot\n", position.Epoch, position.Revision)
	}
	n, err := io.WriteString(w, line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	return err
}
