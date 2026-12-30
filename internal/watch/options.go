package watch

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

type Position struct {
	Epoch    string `json:"epoch"`
	Revision uint64 `json:"revision"`
}

func (p Position) MarshalJSON() ([]byte, error) {
	return json.Marshal(output.OrderedMap{{Key: "epoch", Value: p.Epoch}, {Key: "revision", Value: p.Revision}})
}

type Options struct {
	table       string
	statement   string
	columns     []string
	json        bool
	slot        string
	partitions  []uint8
	member      string
	takeover    bool
	ackEvery    uint64
	noReconnect bool
	delivered   *Position
	stderr      io.Writer
	initialArea string
	areaInput   bool
	areas       *watchAreaInput
	replication bool
	// catalog streams WATCH CATALOG instead of a table.
	catalog        bool
	rebuildCatalog bool
	after          Position
	// ackTimeout is how long a server keeps the place of a lost member.
	ackTimeout time.Duration
	// moves marks a slot watch in a managed group. Every member has the slot,
	// so the watch goes on at the next leader from the saved position. acked is
	// the highest revision that this command has acknowledged there.
	moves bool
	acked *uint64
}

// wantsCatalog reports whether watch arguments ask for WATCH CATALOG.
func wantsCatalog(args []string) bool {
	for _, arg := range args {
		if arg == "--catalog" || arg == "-catalog" {
			return true
		}
	}
	return false
}

// parseCatalogWatchArgs reads the catalog watch options.
func parseCatalogWatchArgs(args []string, json bool) (Options, error) {
	opts := Options{statement: "WATCH CATALOG", json: json, catalog: true}
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("catalog", true, "stream catalog changes")
	var after string
	fs.StringVar(&after, "after", "", "epoch:revision")
	fs.BoolVar(&opts.json, "json", json, "one JSON object per event")
	fs.BoolVar(&opts.noReconnect, "no-reconnect", false, "stop after losing the connection")
	if err := fs.Parse(args); err != nil {
		return Options{}, fmt.Errorf("watch --catalog takes only --after, --json and --no-reconnect: %w", err)
	}
	if fs.NArg() != 0 {
		return Options{}, errors.New("watch --catalog takes no table")
	}
	var afterSet bool
	fs.Visit(func(f *flag.Flag) { afterSet = afterSet || f.Name == "after" })
	if afterSet {
		position, err := ParsePosition(after)
		if err != nil {
			return Options{}, err
		}
		opts.after = position
		opts.statement = resumeWatchStatement(opts.statement, position)
	}
	return opts, nil
}

func ParsePosition(text string) (Position, error) {
	epoch, digits, ok := strings.Cut(text, ":")
	if !ok || len(epoch) != 32 || strings.Trim(epoch, "0123456789abcdefABCDEF") != "" || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return Position{}, fmt.Errorf("invalid position %q: expected 32 hex digits:revision", text)
	}
	rev, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return Position{}, fmt.Errorf("invalid revision: %w", err)
	}
	return Position{strings.ToLower(epoch), rev}, nil
}

// withURITable puts the URI path table in front of watch arguments that do not
// start with a table, so `watch --slot s` follows chunk://host:4242/world.
func withURITable(args []string, uriTable string) []string {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args
	}
	if uriTable == "" {
		return nil
	}
	return append([]string{uriTable}, args...)
}

func parseWatchArgs(args []string, json bool) (Options, error) {
	if wantsCatalog(args) {
		return parseCatalogWatchArgs(args, json)
	}
	if len(args) == 0 {
		return Options{}, errors.New("watch needs a table; name one, or select it with the URI path as in chunk://user@host:4242/world")
	}
	table := args[0]
	if table == "" || (table[0] != '_' && (table[0] < 'a' || table[0] > 'z')) || strings.Trim(table, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return Options{}, errors.New("invalid table name: names are [a-z_][a-z0-9_]*")
	}
	opts := Options{table: table, statement: "WATCH " + table, json: json, ackEvery: 1}
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var areas areaFlags
	var after string
	var columns string
	var partitions string
	var noBefore, chunks bool
	var ackTimeout uint64
	var channels []string
	fs.Var(&areas, "area", "inclusive chunk rectangle; repeat for several")
	fs.BoolVar(&opts.areaInput, "area-input", false, "read WATCH AREA lines from stdin")
	fs.StringVar(&after, "after", "", "epoch:revision")
	fs.StringVar(&opts.slot, "slot", "", "durable slot name")
	fs.StringVar(&partitions, "partition", "", "comma-separated slot partition numbers")
	fs.StringVar(&opts.member, "member", "", "member name for server-assigned slot partitions")
	fs.BoolVar(&opts.replication, "replication", false, "stream single-table replication events")
	fs.StringVar(&columns, "columns", "", "comma-separated projected column names")
	fs.Func("channel", "only commits published on this channel; repeat for several", func(name string) error {
		if !chunkclient.ValidFeedChannel([]byte(name)) {
			return errors.New("channel names must match [a-z_][a-z0-9_.]* and have 1 to 63 bytes")
		}
		if len(channels) == chunkclient.MaxFeedChannels {
			return fmt.Errorf("watch takes at most %d channels", chunkclient.MaxFeedChannels)
		}
		channels = append(channels, "'"+name+"'")
		return nil
	})
	fs.BoolVar(&noBefore, "no-before", false, "omit before rows")
	fs.BoolVar(&chunks, "chunks", false, "stream committed chunk forms")
	fs.BoolVar(&opts.takeover, "takeover", false, "replace a slot's active consumer")
	fs.Uint64Var(&ackTimeout, "ack-timeout-ms", 0, "mutation acknowledgement deadline (requires --slot)")
	fs.Uint64Var(&opts.ackEvery, "ack-every", 1, "acknowledge every n printed changes (requires --slot)")
	fs.BoolVar(&opts.json, "json", json, "one JSON object per event")
	fs.BoolVar(&opts.noReconnect, "no-reconnect", false, "stop after losing the connection")
	if err := fs.Parse(args[1:]); err != nil {
		return Options{}, err
	}
	var emptyFlag string
	var ackEverySet, ackTimeoutSet bool
	fs.Visit(func(f *flag.Flag) {
		if (f.Name == "after" || f.Name == "slot" || f.Name == "columns" || f.Name == "partition" || f.Name == "member") && f.Value.String() == "" {
			emptyFlag = f.Name
		}
		if f.Name == "ack-every" {
			ackEverySet = true
		}
		if f.Name == "ack-timeout-ms" {
			ackTimeoutSet = true
		}
	})
	if emptyFlag != "" {
		return Options{}, fmt.Errorf("--%s needs a value", emptyFlag)
	}
	if opts.replication && (opts.slot != "" || partitions != "" || opts.member != "" || len(areas) != 0 || opts.areaInput || columns != "" || len(channels) != 0 || noBefore || chunks || opts.takeover || ackEverySet || ackTimeoutSet) {
		return Options{}, errors.New("watch --replication takes only --after, --json and --no-reconnect")
	}
	if opts.member != "" {
		if !cql.ValidIdentifier(opts.member) || len(opts.member) > 63 {
			return Options{}, fmt.Errorf("invalid member %q: expected [a-z_][a-z0-9_]*, 1-63 bytes", opts.member)
		}
		if opts.slot == "" || ackTimeout == 0 || ackTimeout > math.MaxInt32 {
			return Options{}, errors.New("--member requires --slot and --ack-timeout-ms from 1 to 2147483647")
		}
		if partitions != "" || after != "" || opts.takeover {
			return Options{}, errors.New("--member cannot be combined with --partition, --after or --takeover")
		}
	}
	if partitions != "" && opts.slot == "" {
		return Options{}, errors.New("--partition requires --slot")
	}
	if ackEverySet && opts.slot == "" {
		return Options{}, errors.New("--ack-every requires --slot")
	}
	if (opts.takeover || ackTimeoutSet) && opts.slot == "" {
		return Options{}, errors.New("--takeover and --ack-timeout-ms require --slot")
	}
	if ackTimeoutSet && ackTimeout == 0 {
		return Options{}, errors.New("--ack-timeout-ms must be positive")
	}
	if fs.NArg() != 0 {
		return Options{}, errors.New("unexpected watch argument: watch takes one table, then its options")
	}
	if opts.ackEvery == 0 {
		return Options{}, errors.New("--ack-every must be positive")
	}
	if len(areas) > 64 {
		return Options{}, errors.New("watch takes at most 64 areas")
	}
	if opts.replication {
		opts.statement += " REPLICATION"
	}
	if opts.slot != "" {
		if opts.areaInput {
			return Options{}, errors.New("--area-input requires a watch without --slot")
		}
		name := opts.slot
		if len(name) > 63 || (name[0] != '_' && (name[0] < 'a' || name[0] > 'z')) || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
			return Options{}, fmt.Errorf("invalid slot %q: expected [a-z_][a-z0-9_]*, 1-63 bytes", name)
		}
		opts.statement += " SLOT '" + name + "'"
		if opts.member != "" {
			opts.statement += " MEMBER '" + opts.member + "'"
		}
		if partitions != "" {
			clause, selected, err := watchPartitionClause(partitions)
			if err != nil {
				return Options{}, err
			}
			opts.statement += clause
			opts.partitions = selected
		}
	}
	var areaClause strings.Builder
	for i, area := range areas {
		if len(area) != len(areas[0]) {
			return Options{}, errors.New("--area values need the same axes")
		}
		axes := len(area) / 2
		if i > 0 {
			areaClause.WriteByte(',')
		}
		areaClause.WriteString(" AREA " + strings.Join(area[:axes], " ") + " TO " + strings.Join(area[axes:], " "))
	}
	opts.initialArea = areaClause.String()
	opts.statement += opts.initialArea
	if after != "" {
		p, err := ParsePosition(after)
		if err != nil {
			return Options{}, err
		}
		opts.after = p
		opts.statement += fmt.Sprintf(" AFTER %s %d", p.Epoch, p.Revision)
	}
	if columns != "" {
		names := strings.Split(columns, ",")
		for _, name := range names {
			if !cql.ValidIdentifier(name) {
				return Options{}, fmt.Errorf("invalid column %q", name)
			}
		}
		opts.statement += " COLUMNS " + strings.Join(names, ", ")
		opts.columns = names
	}
	if noBefore {
		opts.statement += " NO BEFORE"
	}
	if chunks {
		opts.statement += " CHUNKS"
	}
	if opts.takeover {
		opts.statement += " TAKEOVER"
	}
	if ackTimeoutSet {
		opts.statement += fmt.Sprintf(" ACK TIMEOUT %d", ackTimeout)
		opts.ackTimeout = time.Duration(min(ackTimeout, math.MaxInt32)) * time.Millisecond
	}
	if len(channels) > 0 {
		opts.statement += " CHANNEL " + strings.Join(channels, ", ")
	}
	return opts, nil
}

func watchPartitionClause(partitions string) (string, []uint8, error) {
	numbers := strings.Split(partitions, ",")
	var selected []uint8
	var seen [256]bool
	for i, number := range numbers {
		id, err := strconv.ParseUint(number, 10, 8)
		if err != nil {
			return "", nil, fmt.Errorf("--partition: expected a number from 0 to 255, got %q", number)
		}
		if seen[id] {
			return "", nil, fmt.Errorf("--partition: duplicate partition %d", id)
		}
		seen[id] = true
		selected = append(selected, uint8(id))
		numbers[i] = strconv.FormatUint(id, 10)
	}
	return " PARTITION " + strings.Join(numbers, ", "), selected, nil
}

// Parse combines watch flags with the default routing table and JSON setting.
func Parse(watchArgs []string, uriText, routeTable string, json bool) (Options, error) {
	if !wantsCatalog(watchArgs) && (len(watchArgs) == 0 || strings.HasPrefix(watchArgs[0], "-")) {
		uri, err := chunkuri.Parse(uriText)
		if err != nil {
			return Options{}, err
		}
		table := routeTable
		if table == "" {
			table = uri.Table
		}
		watchArgs = withURITable(watchArgs, table)
	}
	return parseWatchArgs(watchArgs, json)
}

func (opts Options) JSON() bool { return opts.json }

// areaFlags collects repeated --area values as decimal bounds.
type areaFlags [][]string

func (a *areaFlags) String() string {
	parts := make([]string, len(*a))
	for i, area := range *a {
		parts[i] = strings.Join(area, ",")
	}
	return strings.Join(parts, " ")
}

func (a *areaFlags) Set(value string) error {
	if value == "" {
		return errors.New("--area needs a value")
	}
	// Two-axis tables take four bounds, three-axis tables six.
	parts := strings.Split(value, ",")
	if len(parts) != 4 && len(parts) != 6 {
		return errors.New("--area needs cx0,cy0,cx1,cy1 or cx0,cy0,cz0,cx1,cy1,cz1")
	}
	bounds := make([]int64, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return fmt.Errorf("--area: %w", err)
		}
		bounds[i] = n
		parts[i] = strconv.FormatInt(n, 10)
	}
	axes := len(parts) / 2
	for axis := 0; axis < axes; axis++ {
		if bounds[axis] > bounds[axis+axes] {
			return errors.New("--area bounds are reversed")
		}
	}
	*a = append(*a, parts)
	return nil
}
