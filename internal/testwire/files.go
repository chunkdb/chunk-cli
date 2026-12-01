package testwire

import (
	"os"
	"path/filepath"
	"testing"
)

func WriteMigrationFile(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "migrations.cql")
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func WriteTransactionFile(t *testing.T, source string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "transaction.cql")
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}
