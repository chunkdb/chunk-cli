package chunkclient

import "fmt"

// ValidateReadPlan checks the known fields of an EXPLAIN reply. A newer server
// can add fields and other access, reason and allow_scan values.
func ValidateReadPlan(reply Value) error {
	const statement = "EXPLAIN"
	if err := validateReplyFields(statement, reply,
		replyField{"statement", KindBulk, false}, replyField{"table", KindBulk, false},
		replyField{"access", KindBulk, false}, replyField{"index", KindMap, true},
		replyField{"residual", KindBulk, true}, replyField{"reason", KindBulk, true},
		replyField{"detail", KindBulk, true}, replyField{"allow_scan", KindBulk, false},
		replyField{"refused", KindBool, false},
	); err != nil {
		return err
	}
	index, _ := reply.Lookup("index")
	if index.Kind == KindNull {
		if access, _ := reply.Lookup("access"); string(access.Bulk) == "index" {
			return fmt.Errorf("%s: an indexed read without an index", statement)
		}
		return nil
	}
	if err := validateReplyFields(statement+" index", index,
		replyField{"name", KindBulk, false}, replyField{"column", KindBulk, false},
		replyField{"prefix", replyUint, true}, replyField{"ranges", KindArray, false},
	); err != nil {
		return err
	}
	ranges, _ := index.Lookup("ranges")
	for _, bounds := range ranges.Items {
		if err := validateReplyFields(statement+" range", bounds,
			replyField{"low", replyScalar, false}, replyField{"include_low", KindBool, false},
			replyField{"high", replyScalar, false}, replyField{"include_high", KindBool, false},
		); err != nil {
			return err
		}
	}
	return nil
}
