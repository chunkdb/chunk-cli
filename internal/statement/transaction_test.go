package statement

import "testing"

func TestTxnStatements(t *testing.T) {
	for statement, want := range map[string]txnControl{
		"BEGIN":                             Begin,
		" begin ":                           Begin,
		"Commit":                            Commit,
		"ROLLBACK":                          Rollback,
		"COMMIT x":                          Commit,
		"BEGINS":                            NoControl,
		"PING":                              NoControl,
		"":                                  NoControl,
		"SET BLOCK 0 0 IN w name = 'BEGIN'": NoControl,
	} {
		if got := ControlOf(statement); got != want {
			t.Errorf("txnControlOf(%q) = %q, want %q", statement, got, want)
		}
	}
	for statement, want := range map[string]bool{
		"SET BLOCK 0 0 IN w a = 1":                  true,
		"set chunk 0 0 in w $1":                     true,
		"DELETE BLOCK 0 0 FROM w":                   true,
		"COPY AREA 0 0 TO 1 1 FROM p INTO w AT 4 4": true,
		"move blocks 0 0 TO 1 1 IN w AT 4 4":        true,
		"GET BLOCK 0 0 FROM w":                      false,
		"CREATE TABLE w (a u8)":                     false,
		"":                                          false,
	} {
		if got := isWrite(statement); got != want {
			t.Errorf("isWrite(%q) = %v, want %v", statement, got, want)
		}
	}
}

func TestTransactionFileValidation(t *testing.T) {
	for _, source := range []string{"", "BEGIN\nPING\n", "PING\nCOMMIT\n", "BEGIN\nBEGIN\nPING\nCOMMIT\n", "ROLLBACK\n", "CREATE USER bot PASSWORD\n"} {
		if _, err := transactionStatements([]byte(source)); err == nil {
			t.Fatalf("accepted %q", source)
		}
	}
	statements, err := transactionStatements([]byte("-- comment\n\nPING\n"))
	if err != nil || len(statements) != 1 || statements[0] != "PING" {
		t.Fatal(statements, err)
	}
}

func TestTransactionFileReadOnlyBegin(t *testing.T) {
	begin, statements, err := parseTransactionFile([]byte("begin  read only\nPING\nCOMMIT\n"))
	if err != nil || begin != "BEGIN READ ONLY" || len(statements) != 1 {
		t.Fatal(begin, statements, err)
	}
	if begin, _, err := parseTransactionFile([]byte("PING\n")); err != nil || begin != "BEGIN" {
		t.Fatal(begin, err)
	}
}
