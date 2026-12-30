package cql

// TransfersLeadership recognizes ALTER REPLICATION GROUP TRANSFER LEADERSHIP.
// Each repeat of a transfer that names no member moves the leadership again.
func TransfersLeadership(statement string) (transfers, named bool) {
	tokens := ReplyTokens(statement)
	for i, word := range []string{"ALTER", "REPLICATION", "GROUP", "TRANSFER", "LEADERSHIP"} {
		if !TokenIs(tokens, i, word) {
			return false, false
		}
	}
	return true, TokenIs(tokens, 5, "TO")
}
