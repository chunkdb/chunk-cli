package watch

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestWatchAreaReplacementWire(t *testing.T) {
	const old = "WATCH world AREA 0 0 TO 0 0"
	const first = "WATCH AREA 0 0 0 TO 0 0 0"
	const second = "WATCH AREA -1 0 TO 0 0, AREA 5 0 TO 5 0"
	for _, json := range []bool{false, true} {
		uri, done := testwire.ServeWatch(t, old, func(conn net.Conn, r *bufio.Reader) error {
			position := func(revision string) string {
				return testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", revision+"\r\n")
			}
			if _, err := io.WriteString(conn, position(":1")); err != nil {
				return err
			}
			if err := testwire.ExpectLine(r, first); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, "-ERR INVALID_ARGUMENT axes differ\r\n"); err != nil {
				return err
			}
			if err := testwire.ExpectLine(r, second); err != nil {
				return err
			}
			_, err := io.WriteString(conn, testwire.Progress(2)+position(":2")+testwire.Progress(3))
			return err
		})
		var stdout, stderr bytes.Buffer
		opts, err := parseWatchArgs([]string{"world", "--area", "0,0,0,0", "--area-input", "--no-reconnect"}, json)
		if err != nil {
			t.Fatal(err)
		}
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, opts,
			cliout.Console{In: strings.NewReader(first + "\n" + second + "\n"), Out: &stderr}, &stdout)
		testwire.Wait(t, done)
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		before, area, after := "progress "+testwire.Epoch+":2", "area "+testwire.Epoch+":2", "progress "+testwire.Epoch+":3"
		if json {
			before = `{"type":"progress","position":{"epoch":"` + testwire.Epoch + `","revision":2}}`
			area = `{"type":"area","position":{"epoch":"` + testwire.Epoch + `","revision":2}}`
			after = `{"type":"progress","position":{"epoch":"` + testwire.Epoch + `","revision":3}}`
		}
		if !errors.Is(err, io.EOF) || !strings.Contains(stderr.String(), "INVALID_ARGUMENT") ||
			len(lines) != 4 || lines[1] != before || lines[2] != area || lines[3] != after {
			t.Fatal(err, stdout.String(), stderr.String())
		}
	}
}

func TestInvalidWatchAreaControls(t *testing.T) {
	for _, line := range []string{"UNWATCH", "WATCH AREA", "WATCH AREA 1 0 TO 0 0", "WATCH AREA 0 0 TO 0 0, AREA 0 0 0 TO 0 0 0", "WATCH AREA 0 0 TO 0 0 CHUNKS",
		"WATCH AREA AROUND 0 0 RADIUS 1 WITHIN 0 0 TO 1 1", "WATCH AREA 0 0 TO 1 1 WITHIN 0 0 TO 1 1",
		"WATCH AREA 0 0 TO 0 0" + strings.Repeat(", AREA 0 0 TO 0 0", 64)} {
		if _, err := parseWatchAreaCommand(line); err == nil {
			t.Fatal("accepted", line)
		}
	}
	if _, err := parseWatchArgs([]string{"world", "--slot", "s", "--area-input"}, false); err == nil {
		t.Fatal("accepted area controls on a slot")
	}
}

func TestWatchAreaDisconnectBeforeResync(t *testing.T) {
	const first = "WATCH AREA 1 0 TO 1 0"
	const second = "WATCH AREA 2 0 TO 2 0"
	for _, twice := range []bool{false, true} {
		session := []testwire.Exchange{
			{Command: "WATCH world CHUNKS", Reply: "+OK " + testwire.Epoch + " 1\r\n" + testwire.Progress(2)},
			{Command: first, Reply: testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":3\r\n")},
		}
		input := first + "\n"
		if twice {
			session = append(session, testwire.Exchange{Command: second, Reply: testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":4\r\n")})
			input += second + "\n"
		}
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}}, session})
		opts, err := parseWatchArgs([]string{"world", "--chunks", "--area-input"}, false)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, opts, cliout.Console{In: strings.NewReader(input), Out: io.Discard}, &out)
		testwire.Wait(t, done)
		if err == nil || !strings.Contains(err.Error(), "rebuild") || strings.Count(out.String(), "area ") != len(session)-1 {
			t.Fatal(err, out.String())
		}
	}
}

func TestWatchAreaAdmissionRefusalKeepsOldFilter(t *testing.T) {
	const old = "WATCH world AREA 0 0 TO 0 0"
	const first = "WATCH AREA 1 0 TO 1 0"
	const second = "WATCH AREA 2 0 TO 2 0"
	for _, refusal := range []string{"RATE_LIMITED reason=statements_per_sec", "BUSY reason=user_admission_memory"} {
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
			{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
			{{Command: old, Reply: "+OK " + testwire.Epoch + " 1\r\n"},
				{Command: first, Reply: "-ERR " + refusal + " refused\r\n" + testwire.SlotChange(2)},
				{Command: second, Reply: testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":2\r\n") + testwire.Progress(3)}},
		})
		opts, err := parseWatchArgs([]string{"world", "--area", "0,0,0,0", "--area-input", "--no-reconnect"}, false)
		if err != nil {
			t.Fatal(err)
		}
		var out, failure bytes.Buffer
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, opts,
			cliout.Console{In: strings.NewReader(first + "\n" + second + "\n"), Out: &failure}, &out)
		testwire.Wait(t, done)
		if !errors.Is(err, io.EOF) || !strings.Contains(failure.String(), refusal) || !strings.Contains(out.String(), "change revision 2 ") ||
			strings.Count(out.String(), "area ") != 1 || !strings.Contains(out.String(), "progress "+testwire.Epoch+":3") {
			t.Fatal(err, out.String(), failure.String())
		}
	}
}
