package statement

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
)

// Options are given as global flags
// for a one-shot statement, or before the statement on a shell line.
type Options struct {
	JSON   bool
	Blocks bool
	// in is a file sent as the parameter $1 (a chunk form for SET CHUNK).
	in string
	// inMore holds the files of the parameters $2 and up, by number.
	inMore map[int]string
	inNull map[int]bool
	// Out is a file the reply's bytes are written to (a chunk form of GET
	// CHUNK).
	Out string
	// ID is the request ID of a write, a transaction or SHOW COMMIT.
	ID string
	// RetryID is how long a request with an ID is repeated after its outcome
	// became unknown; zero never repeats it. In a managed group the search for
	// a leader before the first attempt can take as long.
	RetryID time.Duration
	// NewPasswordFile holds the password of CREATE USER / ALTER USER ...
	// PASSWORD.
	NewPasswordFile string
	// After is what the server must have before it runs a read or BEGIN.
	After connect.Requirement
	// Position prints the position of the reply after it.
	Position bool
}

// parseLineOptions takes the options at the start of a shell line
// (`--json`, `--blocks`, `--in <file>`, `--in-null <n>`, `--id <id>`,
// `--out <file>`, `--new-password-file <file>`, `--after-position <position>`,
// `--after-latest`, `--within <duration>`, `--position`) and returns them with
// the statement that follows, without an AFTER clause before it.
func parseLineOptions(line string, defaults Options) (Options, string, error) {
	opts := defaults
	lineIn := false
	rest := strings.TrimSpace(line)
	for strings.HasPrefix(rest, "--") {
		word, after, _ := strings.Cut(rest, " ")
		after = strings.TrimSpace(after)
		switch word {
		case "--json":
			opts.JSON = true
		case "--blocks":
			opts.Blocks = true
		case "--position":
			opts.Position = true
		case "--after-latest":
			opts.After.Latest = true
		case "--in", "--in-null", "--id", "--out", "--new-password-file", "--after-position", "--within":
			file, remaining, _ := strings.Cut(after, " ")
			if file == "" {
				if word == "--in-null" {
					return opts, "", errors.New("--in-null needs a parameter number")
				}
				if word == "--id" {
					return opts, "", errors.New("--id needs a request ID")
				}
				if word == "--after-position" || word == "--within" {
					return opts, "", fmt.Errorf("%s needs a value", word)
				}
				return opts, "", fmt.Errorf("%s needs a file", word)
			}
			switch word {
			case "--in", "--in-null":
				if !lineIn {
					// A line's own inputs replace the global ones.
					opts.in, opts.inMore, opts.inNull, lineIn = "", nil, nil, true
				}
				add := opts.AddIn
				if word == "--in-null" {
					add = opts.AddInNull
				}
				if err := add(file); err != nil {
					return opts, "", err
				}
			case "--after-position":
				if err := opts.After.SetPosition(file); err != nil {
					return opts, "", err
				}
			case "--within":
				if err := opts.After.SetWithin(file); err != nil {
					return opts, "", err
				}
			case "--id":
				opts.ID = file
			case "--out":
				opts.Out = file
			default:
				opts.NewPasswordFile = file
			}
			after = strings.TrimSpace(remaining)
		default:
			return opts, "", fmt.Errorf("unknown option %q", word)
		}
		rest = after
	}
	if rest == "" {
		return opts, "", errors.New("no statement after the options")
	}
	if err := opts.CheckAfter(); err != nil {
		return opts, "", err
	}
	rest, err := opts.After.Cut(rest)
	return opts, rest, err
}

// CheckAfter refuses options that contradict each other.
func (o Options) CheckAfter() error {
	if o.After.Latest && o.After.Position != "" {
		return errors.New("use --after-position or --after-latest, not both")
	}
	return nil
}

const maxInParameter = 65535

// HasIn reports whether any parameter input was given.
func (o Options) HasIn() bool { return o.in != "" || len(o.inMore) > 0 || len(o.inNull) > 0 }

// AddIn records an --in value: a file for the parameter $1, or n=file for the
// parameter $n.
func (o *Options) AddIn(spec string) error {
	number, file := 1, spec
	if digits, rest, found := strings.Cut(spec, "="); found {
		if n, err := strconv.Atoi(digits); err == nil {
			if n < 1 {
				return fmt.Errorf("--in %s: parameters are numbered from $1", spec)
			}
			if n > maxInParameter {
				return fmt.Errorf("--in %s: parameters are numbered up to $%d; write ./%s for a file name that starts with digits and =", spec, maxInParameter, spec)
			}
			number, file = n, rest
		}
	}
	if file == "" {
		return errors.New("--in needs a file")
	}
	if o.inNull[number] {
		return fmt.Errorf("--in gives parameter $%d twice", number)
	}
	if number == 1 {
		if o.in != "" {
			return errors.New("--in gives parameter $1 twice")
		}
		o.in = file
		return nil
	}
	if _, found := o.inMore[number]; found {
		return fmt.Errorf("--in gives parameter $%d twice", number)
	}
	if o.inMore == nil {
		o.inMore = map[int]string{}
	}
	o.inMore[number] = file
	return nil
}

// AddInNull records a NULL frame for the given parameter number.
func (o *Options) AddInNull(spec string) error {
	number, err := strconv.ParseUint(spec, 10, 16)
	if err != nil || number == 0 {
		return fmt.Errorf("--in-null needs a parameter number from 1 to %d", maxInParameter)
	}
	n := int(number)
	if n == 1 && o.in != "" || o.inMore[n] != "" || o.inNull[n] {
		return fmt.Errorf("--in-null gives parameter $%d twice", n)
	}
	if o.inNull == nil {
		o.inNull = make(map[int]bool)
	}
	o.inNull[n] = true
	return nil
}

// inFiles returns the inputs in parameter order, using an empty path for NULL.
func (o Options) inFiles() ([]string, error) {
	last := 1
	for number := range o.inMore {
		last = max(last, number)
	}
	for number := range o.inNull {
		last = max(last, number)
	}
	files := make([]string, last)
	files[0] = o.in
	for number, file := range o.inMore {
		files[number-1] = file
	}
	for i, file := range files {
		if file == "" && !o.inNull[i+1] {
			return nil, fmt.Errorf("inputs give parameters up to $%d but not $%d", len(files), i+1)
		}
	}
	return files, nil
}
