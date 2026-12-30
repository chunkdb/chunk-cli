package chunkuri

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseMultiAddressURI(t *testing.T) {
	parsed, err := Parse("chunks://bot:p%2Cw%40x@first:1234,[::1],third:4321/world")
	want := []Endpoint{{Host: "::1", Port: DefaultPort}, {Host: "third", Port: 4321}}
	if err != nil || !parsed.Secure || parsed.Address() != "first:1234" ||
		parsed.User != "bot" || parsed.Password != "p,w@x" || parsed.Table != "world" ||
		!reflect.DeepEqual(parsed.Alternates, want) {
		t.Fatalf("parsed %#v, error %v", parsed, err)
	}
	for _, authority := range []string{"first,", ",last", "first,,last", "first,::1", "first,[last]", "first,last:", "first,last:65536", strings.Repeat("host,", MaxEndpoints) + "last"} {
		_, err := Parse("chunk://bot:secret@" + authority + "/world")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: error %v", authority, err)
		}
	}
}

func TestParseChunkURI(t *testing.T) {
	parsed, err := Parse("chunk://token@localhost:4242/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if parsed.Secure {
		t.Fatalf("expected insecure URI")
	}
	if parsed.User != "token" || parsed.Password != "" {
		t.Fatalf("unexpected user: %q %q", parsed.User, parsed.Password)
	}
	if parsed.Host != "localhost" {
		t.Fatalf("unexpected host: %q", parsed.Host)
	}
	if parsed.Port != 4242 {
		t.Fatalf("unexpected port: %d", parsed.Port)
	}
}

func TestParseChunksDefaultPort(t *testing.T) {
	parsed, err := Parse("chunks://abc@example.com/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !parsed.Secure {
		t.Fatalf("expected secure URI")
	}
	if parsed.Port != DefaultPort {
		t.Fatalf("expected default port %d, got %d", DefaultPort, parsed.Port)
	}
}

func TestParseInvalidScheme(t *testing.T) {
	if _, err := Parse("http://localhost:4242/"); err == nil {
		t.Fatalf("expected error for unsupported scheme")
	}
}

func TestParseTablePath(t *testing.T) {
	for raw, want := range map[string]string{
		"chunk://t@h:1/":        "",
		"chunk://t@h:1":         "",
		"chunk://t@h:1/terrain": "terrain",
	} {
		parsed, err := Parse(raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", raw, err)
		}
		if parsed.Table != want {
			t.Fatalf("Parse(%q).Table = %q, want %q", raw, parsed.Table, want)
		}
	}
	if _, err := Parse("chunk://t@h:1/a/b"); err == nil {
		t.Fatal("expected an error for a two-segment path")
	}
}

func TestParseCredentials(t *testing.T) {
	cases := []struct {
		raw, user, password string
	}{
		{"chunk://h:1/", "", ""},
		{"chunk://bot@h:1/", "bot", ""},
		{"chunk://bot:pw@h:1/", "bot", "pw"},
		{"chunks://bot:p%3Aw%40x%2Fy%25@h:1/", "bot", "p:w@x/y%"},
		{"chunk://b%6Ft:@h:1/", "bot", ""},
	}
	for _, tc := range cases {
		parsed, err := Parse(tc.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.raw, err)
		}
		if parsed.User != tc.user || parsed.Password != tc.password || parsed.Host != "h" {
			t.Fatalf("Parse(%q) = %+v, want user %q, password %q", tc.raw, parsed, tc.user, tc.password)
		}
	}
	for _, raw := range []string{"chunk://:pw@h:1/", "chunk://bot:%zz@h:1/"} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("Parse(%q): expected an error", raw)
		}
	}
}

func TestParseErrorsShowTheForm(t *testing.T) {
	for raw, want := range map[string]string{
		"127.0.0.1:4242":              "the uri has no scheme; add chunk:// as in chunk://user@host:4242/, or chunks:// for TLS",
		"admin:secret@127.0.0.1:4242": "the uri has no scheme; add chunk:// as in chunk://user@host:4242/, or chunks:// for TLS",
		"http://127.0.0.1:4242/":      "unsupported scheme in the uri; use chunk://user@host:4242/, or chunks:// for TLS",
		"chunk:///":                   "missing host in uri; use chunk://user@host:4242/, or chunks:// for TLS",
		"chunk://h:99999/":            "invalid port; use a port from 1 to 65535, as in chunk://user@host:4242/, or chunks:// for TLS",
		"chunk://:pw@h:1/":            "the uri has a password but no user; use chunk://user:password@host:4242/",
		"chunk://t@h:1/a/b":           "the uri path must name one table; use chunk://user@host:4242/table",
	} {
		_, err := Parse(raw)
		if err == nil || err.Error() != want {
			t.Fatalf("Parse(%q) = %v, want %q", raw, err, want)
		}
	}
	if _, err := Parse("admin:secret@127.0.0.1:4242"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error repeats the password: %v", err)
	}
}

func TestParseRefusesUnescapedReservedCharacters(t *testing.T) {
	const want = "invalid uri; use chunk://user@host:4242/, or chunks:// for TLS; percent-encode reserved characters in the user and password, such as %2F for /, %3F for ? and %23 for #"
	for _, raw := range []string{
		"chunk://bot:s3cret%zz@h:1/", "chunks://bot:s3cret@h:x/", "chunk://bot:s3cret@h%zz:1/", "chunk://bot:s3cret@h:1/a b%zz/c",
		// Without the check, 12 becomes a port and the rest a path.
		"chunk://bot:12/x@h/world", "chunk://bot:12?x@h/world", "chunk://bot:12#x@h/world", "chunk://bot:12/x@a,b/world",
	} {
		if _, err := Parse(raw); err == nil || err.Error() != want {
			t.Errorf("Parse(%q) = %v, want %q", raw, err, want)
		}
	}
	parsed, err := Parse("chunk://bot:12%2Fx%3Fy%23z@h/world")
	if err != nil || parsed.Password != "12/x?y#z" || parsed.Table != "world" {
		t.Fatalf("escaped password: %+v, %v", parsed, err)
	}
}
