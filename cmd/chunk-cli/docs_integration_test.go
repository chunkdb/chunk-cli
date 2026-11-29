package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

type docExample struct {
	kind, input, expected string
}

var docFence = regexp.MustCompile("(?ms)^```([^\\n]*)\\n(.*?)\\n```")

func parseDocExamples(source string) ([]docExample, error) {
	fences := docFence.FindAllStringSubmatchIndex(source, -1)
	var examples []docExample
	for i, fence := range fences {
		tag := source[fence[2]:fence[3]]
		if !strings.Contains(tag, "docs-check") {
			continue
		}
		if tag != "sh docs-check-shell" && tag != "sh docs-check-watch" && tag != "cql docs-check" && tag != "sh docs-check-error" {
			return nil, fmt.Errorf("unknown example marker %q", tag)
		}
		if i+1 == len(fences) {
			return nil, fmt.Errorf("missing expected output")
		}
		next := fences[i+1]
		if source[next[2]:next[3]] != "output" || strings.TrimSpace(source[fence[1]:next[0]]) != "" {
			return nil, fmt.Errorf("checked input must be followed immediately by an output fence")
		}
		examples = append(examples, docExample{tag, source[fence[4]:fence[5]], source[next[4]:next[5]]})
	}
	return examples, nil
}

// Replace only explicitly volatile metadata. Data values, revisions, chunk
// versions, counts, and every other byte remain part of the comparison.
func normalizeDocOutput(output string) string {
	output = strings.ReplaceAll(output, "\r\n", "\n")
	for _, rule := range []struct{ pattern, replacement string }{
		{`(?m)^((?:start |schema ))[0-9a-f]{32}(:)`, `${1}<epoch>${2}`},
		{`(?m)^([ \t]*\d+\) table = [a-z][a-z0-9_]*(?:, name = [a-z_][a-z0-9_]*)?, epoch = )[0-9a-f]{32}(,)`, `${1}<epoch>${2}`},
		{`(?m)^([1-9]\d*\)\n  table = [a-z_][a-z0-9_]*\n  name = [a-z_][a-z0-9_]*\n  epoch = )[0-9a-f]{32}(\n  acked = \d+\n(?:  revision = (?:\d+|NULL)\n  lag_revisions = (?:\d+|NULL)\n)?  retained_bytes = \d+\n(?:  attached = (?:true|false)\n)?(?:  peer = [^\n]+\n  last_ack_ms = (?:\d+|NULL)\n)?  lost = (?:true|false)\n  lost_reason = [^\n]+\n  filters:\n)`, `${1}<epoch>${2}`},
		{`(?m)^(change revision \d+ time_ms )-?\d+`, `${1}<time-ms>`},
		{`(?m)^([ \t]*version = (?:\d+|NULL)\n[ \t]*schema_version = \d+\n[ \t]*commit_time_ms = )\d+(\n[ \t]*present = \d+ of \d+ blocks\n)`, `${1}<time-ms>${2}`},
		{`(?m)^((?:chunks:\n(?:  \d+\) \[-?\d+, -?\d+(?:, -?\d+){1,2}\]\n)+|chunks = \[\]\n)more = (?:true|false)\nepoch = )[0-9a-f]{32}(\nposition = (?:\d+|NULL)\nretained_deletion_floor = \d+\n)`, `${1}<epoch>${2}`},
		{`(?m)^([1-9]\d*\)\n  name = [a-z_][a-z0-9_]*\n  applied_ms = )-?\d+(\n  user = [^\n]*\n  statement = [^\n]+\n  outcome = applied\n  steps = \[[^\n]*\]$)`, `${1}<time-ms>${2}`},
	} {
		output = regexp.MustCompile(rule.pattern).ReplaceAllString(output, rule.replacement)
	}
	return strings.TrimRight(output, "\n")
}

func TestDocExampleMarkers(t *testing.T) {
	for _, source := range []string{
		"```sh docs-check-shell\ntrue\n```",
		"```sh docs-check-shell\ntrue\n```\nexplanation\n```output\nOK\n```",
		"```sh docs-check-shell\ntrue\n```\n```text\nOK\n```",
		"```sh docs-check-unknown\ntrue\n```\n```output\nOK\n```",
	} {
		if _, err := parseDocExamples(source); err == nil {
			t.Fatalf("accepted malformed example: %s", source)
		}
	}
	source := "```sh docs-check-shell\nchunk-cli PING\n```\n\n```output\nPONG\n```"
	examples, err := parseDocExamples(source)
	if err != nil || len(examples) != 1 || examples[0].input != "chunk-cli PING" || examples[0].expected != "PONG" {
		t.Fatalf("parse: %#v, %v", examples, err)
	}
}

func TestDocOutputNormalization(t *testing.T) {
	epoch := "0123456789abcdef0123456789abcdef"
	source := "start " + epoch + ":2\nchange revision 3 time_ms 123 user admin\n"
	want := "start <epoch>:2\nchange revision 3 time_ms <time-ms> user admin"
	if got := normalizeDocOutput(source); got != want {
		t.Fatalf("normalized: %q; want %q", got, want)
	}
	data := "kind = 42\nname = '" + epoch + "'\nname = 'time_ms 123'\nversion = 2\n"
	if got := normalizeDocOutput(data); got != strings.TrimSuffix(data, "\n") {
		t.Fatalf("changed data values: %q", got)
	}
	const statement = "ALTER TABLE w ADD COLUMN note text(32) DEFAULT 'applied_ms = 456'"
	migration := "1)\n  name = step\n  applied_ms = 456\n  user = admin\n  statement = " + statement + "\n  outcome = applied\n  steps = [" + statement + "]"
	want = strings.Replace(migration, "\n  applied_ms = 456\n", "\n  applied_ms = <time-ms>\n", 1)
	if got := normalizeDocOutput(migration + "\n"); got != want {
		t.Fatalf("migration time normalization: %q; want %q", got, want)
	}
	chunk := "version = 7\nschema_version = 3\ncommit_time_ms = 123\npresent = 1 of 8 blocks\nblock 1 1 1\n  commit_time_ms = 456\n"
	if got := normalizeDocOutput(chunk); got != strings.TrimSuffix(strings.Replace(chunk, "commit_time_ms = 123", "commit_time_ms = <time-ms>", 1), "\n") {
		t.Fatalf("chunk time normalization: %q", got)
	}
	if got := normalizeDocOutput(strings.ReplaceAll(chunk, "\n", "\r\n")); got != normalizeDocOutput(chunk) {
		t.Fatalf("chunk CRLF normalization: %q", got)
	}
	scan := "chunks:\n  1) [-1, 0, -3, 37]\nmore = false\nepoch = " + epoch + "\nposition = 41\nretained_deletion_floor = 13\n"
	if got := normalizeDocOutput(scan); got != strings.TrimSuffix(strings.Replace(scan, epoch, "<epoch>", 1), "\n") {
		t.Fatalf("scan normalization: %q", got)
	}
	if got := normalizeDocOutput(strings.ReplaceAll(scan, "\n", "\r\n")); got != normalizeDocOutput(scan) {
		t.Fatalf("scan CRLF normalization: %q", got)
	}
	for _, unchanged := range []string{
		"commit_time_ms = 123\n", "epoch = " + epoch + "\n", "  applied_ms = 456\n",
		strings.Replace(chunk, "present = 1 of 8 blocks", "present = '1 of 8 blocks'", 1),
		strings.Replace(migration, "\n  outcome = applied", "", 1),
	} {
		if got := normalizeDocOutput(unchanged); got != strings.TrimSuffix(unchanged, "\n") {
			t.Fatalf("changed user data: %q", got)
		}
	}
}

func TestDocSlotTranscript(t *testing.T) {
	// Use the production formatter, including the nested filters map. The
	// docs fence must keep every field and value rather than flattening it.
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	area := watchArray(watchInt("0"), watchInt("0"), watchInt("0"), watchInt("0"))
	filters := foundationMapValue(
		watchBulk("area"), area, watchBulk("areas"), watchArray(area),
		watchBulk("column_ids"), null, watchBulk("columns"), null,
		watchBulk("no_before"), chunkclient.Value{Kind: chunkclient.KindBool},
		watchBulk("chunks"), chunkclient.Value{Kind: chunkclient.KindBool},
		watchBulk("channels"), null,
	)
	partition := foundationMapValue(
		watchBulk("partition"), watchInt("0"), watchBulk("acked"), watchInt("2"),
		watchBulk("attached"), chunkclient.Value{Kind: chunkclient.KindBool},
		watchBulk("peer"), null, watchBulk("last_ack_ms"), null,
	)
	slot := foundationMapValue(
		watchBulk("table"), watchBulk("world"), watchBulk("name"), watchBulk("consumer"),
		watchBulk("epoch"), watchBulk(watchEpoch), watchBulk("acked"), watchInt("2"),
		watchBulk("revision"), watchInt("2"), watchBulk("lag_revisions"), watchInt("0"),
		watchBulk("retained_bytes"), watchInt("0"), watchBulk("attached"), chunkclient.Value{Kind: chunkclient.KindBool},
		watchBulk("peer"), null, watchBulk("last_ack_ms"), null,
		watchBulk("lost"), chunkclient.Value{Kind: chunkclient.KindBool},
		watchBulk("lost_reason"), null, watchBulk("filters"), filters,
		watchBulk("owner"), watchBulk("admin"), watchBulk("partitions"), watchArray(partition),
	)
	var out bytes.Buffer
	if err := printReply(&out, watchArray(slot), statementOptions{}); err != nil {
		t.Fatal(err)
	}
	out.WriteString("OK\n")
	source, err := os.ReadFile(filepath.Join("..", "..", "docs", "FEED.md"))
	if err != nil {
		t.Fatal(err)
	}
	examples, err := parseDocExamples(string(source))
	if err != nil {
		t.Fatal(err)
	}
	var expected string
	for _, example := range examples {
		if strings.Contains(example.input, "SHOW SLOTS ON world") {
			expected = example.expected
		}
	}
	if expected == "" || normalizeDocOutput(out.String()) != expected {
		t.Fatalf("formatted SHOW SLOTS:\n%s\nexpected marked transcript:\n%s", normalizeDocOutput(out.String()), expected)
	}
	t.Logf("Synthetic production formatter transcript:\n%s", out.String())
	for _, replacement := range [][2]string{
		{"acked = 2", "acked = 3"}, {"retained_bytes = 0", "retained_bytes = 7"},
		{"peer = NULL", "peer = [127.0.0.1]:4242"}, {"last_ack_ms = NULL", "last_ack_ms = 17"},
		{"lost = false", "lost = true"}, {"area = [0, 0, 0, 0]", "area = [0, 0, 1, 1]"},
		{"1) [0, 0, 0, 0]", "1) [0, 0, 1, 1]"},
		{"columns = NULL", "columns = [kind]"}, {"column_ids = NULL", "column_ids = [1]"},
		{"no_before = false", "no_before = true"}, {"chunks = false", "chunks = true"},
		{"lost_reason = NULL", "lost_reason = schema_filter"},
		{"owner = admin", "owner = reader"},
		{"partition = 0, acked = 2", "partition = 0, acked = 3"},
	} {
		changed := strings.Replace(out.String(), replacement[0], replacement[1], 1)
		want := strings.Replace(expected, replacement[0], replacement[1], 1)
		if got := normalizeDocOutput(changed); got != want {
			t.Fatalf("normalization of changed metadata %v:\ngot:\n%s\nwant:\n%s", replacement, got, want)
		}
	}
	for _, data := range []string{
		"epoch = " + watchEpoch + "\n",
		"  epoch = " + watchEpoch + "\n",
		"value = 'epoch = " + watchEpoch + "'\n",
		"1)\n  table = world\n  name = consumer\n  epoch = " + watchEpoch + "\n  value = 3\n",
		"1)\n  table = world\n  name = consumer\n  epoch = " + watchEpoch + " extra\n  acked = 3\n  retained_bytes = 0\n  lost = false\n  filters:\n",
	} {
		if got := normalizeDocOutput(data); got != strings.TrimSuffix(data, "\n") {
			t.Fatalf("normalization changed epoch-like data: %q -> %q", data, got)
		}
	}
}

type docWatch struct {
	command      *exec.Cmd
	lines        chan string
	done         chan error
	stderr       bytes.Buffer
	stdout       io.ReadCloser
	cancel       context.CancelFunc
	backpressure chan struct{}
	finished     bool
}

func (w *docWatch) line(t *testing.T, label string) string {
	t.Helper()
	select {
	case line, ok := <-w.lines:
		if !ok {
			// Wait publishes stderr and the exit status before reading them.
			err := <-w.done
			w.finished = true
			t.Fatalf("docs watch ended waiting for %s: %v; %s", label, err, w.stderr.String())
		}
		return line + "\n"
	case <-time.After(15 * time.Second):
		t.Fatalf("docs watch timed out waiting for %s", label)
		return ""
	}
}

func startDocWatch(t *testing.T, code, directory string, env []string) *docWatch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &docWatch{lines: make(chan string, 16), done: make(chan error, 1), cancel: cancel,
		backpressure: make(chan struct{}, 1)}
	w.command = exec.Command("bash", "-eu", "-o", "pipefail", "-c", "exec "+code)
	w.command.Dir, w.command.Env, w.command.Stderr = directory, env, &w.stderr
	stdout, err := w.command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	w.stdout = stdout
	if err := w.command.Start(); err != nil {
		cancel()
		_ = stdout.Close()
		t.Fatal(err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
	scan:
		for scanner.Scan() {
			// Normal reads are lossless. Once a failed consumer cancels,
			// neither a full output channel nor a blocked pipe read can
			// prevent the owned child from being reaped.
			select {
			case w.lines <- scanner.Text():
				continue
			default:
			}
			select {
			case w.backpressure <- struct{}{}:
			default:
			}
			select {
			case w.lines <- scanner.Text():
			case <-ctx.Done():
				break scan
			}
		}
		err := scanner.Err()
		if waitErr := w.command.Wait(); err == nil {
			err = waitErr
		}
		close(w.lines)
		w.done <- err
	}()
	t.Cleanup(func() {
		if err := w.cleanup(); err != nil {
			t.Error(err)
		}
	})
	return w
}

// cleanup abandons output only after the test stops consuming it. Closing
// the pipe interrupts Scan; cancelling the channel send interrupts backpressure.
func (w *docWatch) cleanup() error {
	w.cancel()
	if w.finished {
		return nil
	}
	_ = w.stdout.Close()
	_ = w.command.Process.Signal(os.Interrupt)
	select {
	case <-w.done:
		w.finished = true
		return nil
	case <-time.After(5 * time.Second):
		_ = w.command.Process.Kill()
	}
	select {
	case <-w.done:
		w.finished = true
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("docs watch cleanup timed out waiting to reap killed child")
	}
}

func TestDocWatchCleanupAfterBackpressure(t *testing.T) {
	code := `bash -c 'for ((i=0; i<40; i++)); do printf "unexpected %d\n" "$i"; done'`
	t.Run("abandoned_output", func(t *testing.T) {
		w := startDocWatch(t, code, t.TempDir(), os.Environ())
		// A real full-channel signal reproduces the failed-consumer path.
		// No more lines are consumed after this point.
		if line := w.line(t, "first unexpected line"); line != "unexpected 0\n" {
			t.Fatalf("unexpected synthetic output: %q", line)
		}
		select {
		case <-w.backpressure:
		case <-time.After(5 * time.Second):
			t.Fatal("synthetic watch did not fill its output channel")
		}
		if err := w.cleanup(); err != nil {
			t.Fatal(err)
		}
		if !w.finished || w.command.ProcessState == nil {
			t.Fatal("cleanup returned before reaping the synthetic watch")
		}
	})
	t.Run("complete_output", func(t *testing.T) {
		w := startDocWatch(t, code, t.TempDir(), os.Environ())
		for i := 0; i < 40; i++ {
			if got, want := w.line(t, "complete synthetic transcript"), fmt.Sprintf("unexpected %d\n", i); got != want {
				t.Fatalf("synthetic transcript: got %q; want %q", got, want)
			}
		}
		select {
		case err := <-w.done:
			w.finished = true
			if err != nil {
				t.Fatalf("synthetic watch exit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("synthetic watch did not exit after its complete transcript")
		}
	})
}

func (w *docWatch) finish(t *testing.T, observe func(string) error) {
	t.Helper()
	if err := w.command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := drainWatchFixture(w.lines, w.done, time.Now().Add(15*time.Second), observe, func() { w.finished = true })
	if !w.finished {
		t.Fatalf("docs WATCH shutdown deadline before reaping child: %v", err)
	}
	if err != nil || w.stderr.Len() != 0 {
		t.Fatalf("docs WATCH drain: %v; %s", err, w.stderr.String())
	}
}

func TestCLIDocExamples(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cliDirectory := t.TempDir()
	binary := filepath.Join(cliDirectory, "chunk-cli")
	build := exec.Command("go", "build", "-o", binary, "./cmd/chunk-cli")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build docs CLI: %v\n%s", err, out)
	}
	pages, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	pages = append([]string{filepath.Join(root, "README.md")}, pages...)
	for _, page := range pages {
		t.Run(filepath.Base(page), func(t *testing.T) {
			source, err := os.ReadFile(page)
			if err != nil {
				t.Fatal(err)
			}
			examples, err := parseDocExamples(string(source))
			if err != nil || len(examples) == 0 {
				t.Fatalf("docs examples: %v; found %d", err, len(examples))
			}
			work := t.TempDir()
			backups, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s := startServerConfigured(t, false, true, 2, "--backup-dir", backups)
			watchURI, watchWire := watchProxy(t, s)
			parsedURI, err := url.Parse(watchURI)
			if err != nil {
				t.Fatal(err)
			}
			// Keep passwords in the environment so examples can override them.
			parsedURI.User = url.User(adminUser)
			watchURI = parsedURI.String()
			env := append(os.Environ(), "PATH="+cliDirectory+string(os.PathListSeparator)+os.Getenv("PATH"),
				"CHUNKDB_URI="+watchURI, "CHUNKDB_PASSWORD="+adminPassword)
			var watch *docWatch
			var trace *watchFixture
			watchIndex := -1
			outputs := make([]string, len(examples))
			for i, example := range examples {
				if example.kind == "sh docs-check-watch" {
					if watch != nil {
						t.Fatal("docs watch requires a following writer example")
					}
					watch = startDocWatch(t, example.input, work, env)
					trace, err = newWatchFixture(strings.TrimSuffix(watch.line(t, "WATCH start"), "\n"), false)
					if err != nil {
						t.Fatal(err)
					}
					watchIndex = i
					defer func(trace *watchFixture) { t.Logf("Raw Markdown WATCH stream:\n%s", strings.Join(trace.raw, "\n")) }(trace)
					continue
				}
				if example.kind == "cql docs-check" {
					code, out, errout := s.cli(t, example.input+"\nexit\n", "shell")
					if code != 0 || errout != "" {
						t.Fatalf("example %d shell: exit %d; stderr %q", i+1, code, errout)
					}
					// CQL fences show replies without the shell's UI prompts.
					out = strings.TrimSuffix(out, "chunk> ")
					out = regexp.MustCompile(`(?m)^chunk\*?> `).ReplaceAllString(out, "")
					outputs[i] = out
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				command := exec.CommandContext(ctx, "bash", "-eu", "-o", "pipefail", "-c", example.input)
				command.Dir, command.Env = work, env
				var stdout, stderr bytes.Buffer
				command.Stdout, command.Stderr = &stdout, &stderr
				err := command.Run()
				cancel()
				if example.kind == "sh docs-check-error" {
					exit, ok := err.(*exec.ExitError)
					if !ok || exit.ExitCode() != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
						t.Fatalf("example %d expected exit 1 and stderr: %v; stderr %q; stdout %q", i+1, err, stderr.String(), stdout.String())
					}
					outputs[i] = stderr.String()
				} else {
					if err != nil || stderr.Len() != 0 {
						t.Fatalf("example %d: %v; stderr %q; stdout %q", i+1, err, stderr.String(), stdout.String())
					}
					outputs[i] = stdout.String()
				}
				if watch != nil {
					// The illustrated complete mutation establishes the output frontier.
					// Its captured wire ACK proves registration before cancellation.
					// Valid periodic progress is retained raw and checked against this
					// mutation's frontier, rather than normalized as arbitrary output.
					revision, schemaVersion, err := fixtureDocMutation(examples[watchIndex].expected)
					if err != nil {
						t.Fatal(err)
					}
					_, _, err = trace.mutation(func(deadline time.Time) (string, error) {
						line, err := readWatchFixtureLine(watch.lines, deadline)
						return strings.TrimSuffix(line, "\n"), err
					}, "change", revision, schemaVersion)
					if err != nil {
						t.Fatalf("%v; raw WATCH: %s", err, strings.Join(trace.raw, "\n"))
					}
					// Only a slot consumer acknowledges; an ordinary watch has printed
					// the change, which proves its registration.
					if strings.Contains(examples[watchIndex].input, "--slot") {
						trace.awaitACK(t, watchWire, watch.lines, revision, schemaVersion)
					}
					watch.finish(t, func(line string) error { return trace.drain(strings.TrimSuffix(line, "\n"), revision, schemaVersion) })
					outputs[watchIndex] = strings.Join(trace.semantic, "\n") + "\n"
					watch = nil
				}
			}
			if watch != nil {
				t.Fatal("docs watch has no following writer example")
			}
			for i, example := range examples {
				if actual := normalizeDocOutput(outputs[i]); actual != example.expected {
					t.Errorf("example %d output differs\nexpected:\n%s\nactual:\n%s", i+1, example.expected, actual)
				}
			}
			t.Logf("checked %d Markdown examples", len(examples))
		})
	}
}
