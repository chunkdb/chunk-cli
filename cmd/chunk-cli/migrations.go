package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

type migrationStep struct {
	name, statement string
}

func checkMigrationOptions(opts statementOptions) error {
	if opts.blocks || opts.hasIn() || opts.out != "" || opts.newPasswordFile != "" {
		return errors.New("migrate and migrations take only connection options and --json")
	}
	return nil
}

func validMigrationName(name string) bool {
	if len(name) == 0 || len(name) > 63 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c != '_' && (c < 'a' || c > 'z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func readMigrationFile(path string) ([]migrationStep, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read migrations %s: %w", path, err)
	}
	defer file.Close()
	steps, err := parseMigrations(file)
	if err != nil {
		return nil, fmt.Errorf("read migrations %s: %w", path, err)
	}
	return steps, nil
}

// parseMigrations joins trimmed statement lines with one space. Quotes cannot
// span lines, so joining never changes the contents of a CQL literal.
func parseMigrations(r io.Reader) ([]migrationStep, error) {
	steps := make([]migrationStep, 0)
	seen := make(map[string]bool)
	current := migrationStep{}
	finish := func() error {
		if current.name == "" {
			return nil
		}
		if current.statement == "" {
			return fmt.Errorf("migration %q has no statement", current.name)
		}
		if err := validateMigrationUnit(current.statement); err != nil {
			return fmt.Errorf("migration %q: %w", current.name, err)
		}
		steps = append(steps, current)
		return nil
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 65537)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if strings.ContainsAny(line, "\x00\r\n") {
			return nil, fmt.Errorf("line %d contains NUL, CR or LF", lineNumber)
		}
		if strings.HasPrefix(line, "-- migrate:") {
			if err := finish(); err != nil {
				return nil, err
			}
			name := strings.TrimSpace(strings.TrimPrefix(line, "-- migrate:"))
			if !validMigrationName(name) {
				return nil, fmt.Errorf("line %d: migration name must match [a-z_][a-z0-9_]*, 1–63 bytes", lineNumber)
			}
			if seen[name] {
				return nil, fmt.Errorf("line %d: duplicate migration %q", lineNumber, name)
			}
			seen[name] = true
			current = migrationStep{name: name}
			continue
		}
		if strings.HasPrefix(line, "--") {
			words := strings.Fields(strings.TrimPrefix(line, "--"))
			if len(words) > 0 {
				word, _, _ := strings.Cut(words[0], ":")
				if strings.EqualFold(word, "migrate") {
					return nil, fmt.Errorf("line %d: invalid migration marker; use -- migrate: <name>", lineNumber)
				}
			}
			continue
		}
		if line == "" {
			continue
		}
		if current.name == "" {
			return nil, fmt.Errorf("line %d: statement needs a preceding -- migrate: <name>", lineNumber)
		}
		var quote byte
		for i := range len(line) {
			c := line[i]
			switch {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '\'' || c == '"':
				quote = c
			case c == '$':
				return nil, fmt.Errorf("migration %q: parameters are not supported", current.name)
			}
		}
		if quote != 0 {
			return nil, fmt.Errorf("migration %q: quoted values must fit on one line", current.name)
		}
		if current.statement != "" {
			current.statement += " "
		}
		current.statement += line
		if len(current.statement) > 65536 {
			return nil, fmt.Errorf("migration %q exceeds 65536 statement bytes", current.name)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read line %d: %w", lineNumber+1, err)
	}
	if err := finish(); err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, errors.New("migration file has no steps")
	}
	return steps, nil
}

func validateMigrationUnit(statement string) error {
	tokens := replyTokenPattern.FindAllString(statement, -1)
	steps, start := 0, 0
	dropTable := false
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) && tokens[i] != ";" {
			continue
		}
		steps++
		if steps > 64 {
			return errors.New("a unit takes at most 64 steps")
		}
		step := tokens[start:i]
		start = i + 1
		if len(step) == 0 {
			return errors.New("empty step; use ';' between statements")
		}
		switch {
		case tokenIs(step, 0, "DROP") && tokenIs(step, 1, "TABLE"):
			dropTable = true
		case tokenIs(step, 0, "CREATE") && tokenIs(step, 1, "TABLE"):
			if steps != 1 {
				return errors.New("CREATE TABLE must be the first step")
			}
		case tokenIs(step, 0, "ALTER") && tokenIs(step, 1, "TABLE"),
			(tokenIs(step, 0, "CREATE") || tokenIs(step, 0, "DROP")) && tokenIs(step, 1, "SLOT"),
			tokenIs(step, 0, "GRANT"), tokenIs(step, 0, "REVOKE"):
		default:
			return errors.New("each step needs CREATE/ALTER/DROP TABLE, GRANT/REVOKE or CREATE/DROP SLOT")
		}
	}
	if dropTable && steps != 1 {
		return errors.New("DROP TABLE must run in a migration of its own")
	}
	return nil
}

func runMigrations(client *chunkclient.Client, steps []migrationStep, stdout io.Writer, json bool) error {
	if info := client.Info(); info != nil {
		for _, step := range steps {
			if size := len("MIGRATE '' \r\n") + len(step.name) + len(step.statement); uint64(size) > info.MaxLineBytes {
				return fmt.Errorf("migration %q: the statement is %d bytes, the server takes lines of at most %d bytes", step.name, size, info.MaxLineBytes)
			}
		}
	}
	for _, step := range steps {
		reply, err := client.Do("MIGRATE '" + step.name + "' " + step.statement)
		if err != nil {
			return fmt.Errorf("migration %q: %w", step.name, err)
		}
		if err := chunkclient.ValidateMigration(reply); err != nil {
			return fmt.Errorf("migration %q: %w", step.name, err)
		}
		if json {
			err = writeJSON(stdout, orderedMap{{"name", step.name}, {"status", reply.Text}})
		} else {
			_, err = fmt.Fprintf(stdout, "%s %s\n", step.name, reply.Text)
		}
		if err != nil {
			return fmt.Errorf("print migration %q: %w", step.name, err)
		}
	}
	return nil
}

func listMigrations(client *chunkclient.Client, stdout io.Writer, opts statementOptions) error {
	reply, err := client.Do("SHOW MIGRATIONS")
	if err != nil {
		return err
	}
	if err := chunkclient.ValidateMigrations(reply); err != nil {
		return err
	}
	return printReply(stdout, reply, opts)
}
