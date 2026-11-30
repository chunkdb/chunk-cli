package chunkclient

import "fmt"

// Index is a secondary index definition shared by DESCRIBE and WATCH CATALOG.
type Index struct {
	Name   string
	Column string
	State  string
	Prefix uint64 // zero when the wire prefix is null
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
		if len(name.Bulk) == 0 || len(column.Bulk) == 0 || string(state.Bulk) != "ready" {
			return nil, fmt.Errorf("%s: invalid index definition", statement)
		}
		indexes = append(indexes, Index{Name: string(name.Bulk), Column: string(column.Bulk), State: string(state.Bulk), Prefix: prefixBytes})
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
