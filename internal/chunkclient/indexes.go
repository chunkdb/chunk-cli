package chunkclient

import "fmt"

// Index is a secondary index definition shared by DESCRIBE and WATCH CATALOG.
type Index struct {
	Name        string
	Column      string
	State       string
	Prefix      uint64 // zero when the wire prefix is null
	ChunksDone  uint64
	ChunksTotal uint64
}

func parseIndexes(value Value) ([]Index, error) {
	const statement = "DESCRIBE indexes"
	if value.Kind != KindArray {
		return nil, fmt.Errorf("%s: expected an array", statement)
	}
	indexes := make([]Index, 0, len(value.Items))
	for _, item := range value.Items {
		if err := validateReplyFields(statement, item,
			replyField{"name", KindBulk, false}, replyField{"column", KindBulk, false},
			replyField{"prefix", replyUint, true}, replyField{"state", KindBulk, false},
		); err != nil {
			return nil, err
		}
		name, _ := item.Lookup("name")
		column, _ := item.Lookup("column")
		state, _ := item.Lookup("state")
		prefix, _ := item.Lookup("prefix")
		var prefixBytes uint64
		if prefix.Kind != KindNull {
			prefixBytes, _ = prefix.Uint64()
			if prefixBytes == 0 || prefixBytes > 256 {
				return nil, fmt.Errorf("%s: invalid index prefix length", statement)
			}
		}
		if len(name.Bulk) == 0 || len(column.Bulk) == 0 {
			return nil, fmt.Errorf("%s: invalid index definition", statement)
		}
		index := Index{Name: string(name.Bulk), Column: string(column.Bulk), State: string(state.Bulk), Prefix: prefixBytes}
		switch index.State {
		case "ready":
		case "building":
			if err := validateReplyFields(statement, item,
				replyField{"chunks_done", replyUint, false}, replyField{"chunks_total", replyUint, false},
			); err != nil {
				return nil, err
			}
			done, _ := item.Lookup("chunks_done")
			total, _ := item.Lookup("chunks_total")
			index.ChunksDone, _ = done.Uint64()
			index.ChunksTotal, _ = total.Uint64()
			if index.ChunksDone > index.ChunksTotal {
				return nil, fmt.Errorf("%s: chunks_done exceeds chunks_total", statement)
			}
		default:
			return nil, fmt.Errorf("%s: invalid index state", statement)
		}
		indexes = append(indexes, index)
	}
	return indexes, nil
}

func validateIndexProgress(progress Value) error {
	_, done := progress.Lookup("chunks_done")
	_, total := progress.Lookup("chunks_total")
	if !done && !total {
		return nil
	}
	return validateReplyFields("SHOW CONNECTIONS index progress", progress,
		replyField{"chunks_done", replyUint, false}, replyField{"chunks_total", replyUint, false},
	)
}
