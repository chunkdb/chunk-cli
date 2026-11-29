package chunkuri

import (
	"fmt"
	"net"
	"net/netip"
	neturl "net/url"
	"strconv"
	"strings"
)

const DefaultPort = 4242
const MaxEndpoints = 8

// form is the URI shape that the errors below point to.
const form = "chunk://user@host:4242/, or chunks:// for TLS"

type Parsed struct {
	Scheme string
	Host   string
	Port   int
	// User and Password are the login of chunk://user:password@host/,
	// percent-decoded.
	User     string
	Password string
	Secure   bool
	// Table is the table the path names (chunk://host:4242/terrain), empty
	// for / (the client's default table name).
	Table string
	// Alternates holds the hosts after the first host in the URI.
	Alternates []Endpoint
}

type Endpoint struct {
	Host string
	Port int
}

func Parse(raw string) (Parsed, error) {
	// Without a scheme the parser reports an unrelated path error, and its
	// text would repeat a password in the URI.
	scheme, rest, found := strings.Cut(raw, "://")
	if !found {
		return Parsed{}, fmt.Errorf("the uri has no scheme; add chunk:// as in %s", form)
	}
	authority, tail := rest, ""
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority, tail = rest[:end], rest[end:]
	}
	credentials, hosts := "", authority
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		credentials, hosts = authority[:at+1], authority[at+1:]
	}
	var alternates []Endpoint
	first := raw
	if strings.Contains(hosts, ",") {
		if strings.Count(hosts, ",") >= MaxEndpoints {
			return Parsed{}, fmt.Errorf("a connection target takes at most %d endpoints", MaxEndpoints)
		}
		list := strings.Split(hosts, ",")
		for i, host := range list {
			endpoint, err := ParseEndpoint(host)
			if err != nil {
				return Parsed{}, fmt.Errorf("invalid URI endpoint %d: %w", i+1, err)
			}
			if i != 0 {
				alternates = append(alternates, endpoint)
			}
		}
		first = scheme + "://" + credentials + list[0] + tail
	}
	u, err := neturl.Parse(first)
	if err != nil {
		// The parser's error repeats the URI, password included.
		return Parsed{}, fmt.Errorf("invalid uri %s; use %s and percent-encode reserved characters in the user and password", redact(raw), form)
	}

	if u.Scheme != "chunk" && u.Scheme != "chunks" {
		return Parsed{}, fmt.Errorf("unsupported scheme %q; use %s", u.Scheme, form)
	}

	endpoint, err := endpointFromURL(u)
	if err != nil {
		return Parsed{}, err
	}

	user, password, hasPassword := "", "", false
	if u.User != nil {
		user = u.User.Username()
		password, hasPassword = u.User.Password()
	}
	if user == "" && hasPassword {
		return Parsed{}, fmt.Errorf("the uri has a password but no user; use chunk://user:password@host:4242/")
	}

	table := strings.TrimPrefix(u.Path, "/")
	if strings.Contains(table, "/") {
		return Parsed{}, fmt.Errorf("uri path must name one table: %q; use chunk://user@host:4242/table", u.Path)
	}

	return Parsed{
		Scheme:     u.Scheme,
		Host:       endpoint.Host,
		Port:       endpoint.Port,
		User:       user,
		Password:   password,
		Secure:     u.Scheme == "chunks",
		Table:      table,
		Alternates: alternates,
	}, nil
}

// ParseEndpoint accepts a bare hostname or bracketed IPv6 address with an
// optional port. The enclosing URI supplies the scheme and credentials.
func ParseEndpoint(raw string) (Endpoint, error) {
	u, err := neturl.Parse("chunk://" + raw)
	if err != nil || strings.ContainsAny(raw, "/?#@,") ||
		strings.HasSuffix(raw, ":") || !strings.HasPrefix(raw, "[") && strings.Count(raw, ":") > 1 {
		return Endpoint{}, fmt.Errorf("expected host[:port] or [IPv6][:port]")
	}
	if strings.HasPrefix(raw, "[") {
		address, err := netip.ParseAddr(u.Hostname())
		if err != nil || !address.Is6() {
			return Endpoint{}, fmt.Errorf("brackets require an IPv6 address")
		}
	}
	return endpointFromURL(u)
}

func endpointFromURL(u *neturl.URL) (Endpoint, error) {
	host := u.Hostname()
	if host == "" {
		return Endpoint{}, fmt.Errorf("missing host in uri; use %s", form)
	}

	port := DefaultPort
	if p := u.Port(); p != "" {
		parsed, err := strconv.Atoi(p)
		if err != nil || parsed <= 0 || parsed > 65535 {
			return Endpoint{}, fmt.Errorf("invalid port %q; use a port from 1 to 65535, as in %s", p, form)
		}
		port = parsed
	}

	return Endpoint{Host: host, Port: port}, nil
}

func (p Parsed) Address() string {
	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// redact replaces the password in raw with xxxxx, so that an error can
// show the URI without its password.
func redact(raw string) string {
	prefix, rest := "", raw
	if i := strings.Index(raw, "://"); i >= 0 {
		prefix, rest = raw[:i+3], raw[i+3:]
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return raw
	}
	user, _, hasPassword := strings.Cut(rest[:at], ":")
	if !hasPassword {
		return raw
	}
	return prefix + user + ":xxxxx" + rest[at:]
}
