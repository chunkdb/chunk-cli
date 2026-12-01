package statement

import (
	"reflect"
	"strings"
	"testing"
)

func TestInFlagNumbersParameters(t *testing.T) {
	var opts Options
	for _, spec := range []string{"one.bin", "3=three.bin", "2=two.bin"} {
		if err := opts.AddIn(spec); err != nil {
			t.Fatal(spec, err)
		}
	}
	files, err := opts.inFiles()
	if err != nil || strings.Join(files, ",") != "one.bin,two.bin,three.bin" {
		t.Fatal(files, err)
	}
	for _, spec := range []string{"1=again.bin", "2=again.bin", "0=zero.bin", "2="} {
		copied := opts
		if err := copied.AddIn(spec); err == nil {
			t.Fatal("accepted", spec)
		}
	}
	gap := Options{}
	_ = gap.AddIn("1=a")
	_ = gap.AddIn("3=c")
	if _, err := gap.inFiles(); err == nil || !strings.Contains(err.Error(), "$2") {
		t.Fatal(err)
	}
	for _, spec := range []string{"65536=x.bin", "4000000000=x.bin", "99999999999=x.bin"} {
		if err := (&Options{}).AddIn(spec); err == nil {
			t.Fatal("accepted", spec)
		}
	}
	if err := (&Options{}).AddIn("65535=x.bin"); err != nil {
		t.Fatal(err)
	}
	if err := (&Options{}).AddIn("a=b.bin"); err != nil {
		t.Fatal("a file name containing = must stay a $1 file", err)
	}
}

func TestInLineOptionReplacesGlobalFiles(t *testing.T) {
	defaults := Options{in: "global.bin"}
	opts, statement, err := parseLineOptions("--in 2=b.bin --in a.bin ECHO $1 $2", defaults)
	if err != nil || statement != "ECHO $1 $2" || opts.in != "a.bin" || opts.inMore[2] != "b.bin" || defaults.in != "global.bin" || defaults.inMore != nil {
		t.Fatal(opts, statement, err)
	}
}

func TestInNullReplacesGlobalFiles(t *testing.T) {
	const statement = "SET BLOCK 0 0 IN world empty = $2, missing = $1"
	file := "parameter.bin"
	opts, _, err := parseLineOptions("--in-null 1 "+statement, Options{in: "global"})
	if err != nil || opts.in != "" || !opts.inNull[1] {
		t.Fatal(opts, err)
	}
	if err := opts.AddIn(file); err == nil {
		t.Fatal("accepted file for an existing NULL parameter")
	}
	var other Options
	if err := other.AddIn(file); err != nil {
		t.Fatal(err)
	}
	if err := other.AddInNull("1"); err == nil {
		t.Fatal("accepted NULL for an existing file parameter")
	}
}

func TestParseLineOptions(t *testing.T) {
	defaults := Options{JSON: true}
	opts, statement, err := parseLineOptions("--blocks --out a.bin  GET CHUNK 0 0 FROM w  ", defaults)
	if err != nil || statement != "GET CHUNK 0 0 FROM w" || !reflect.DeepEqual(opts, Options{JSON: true, Blocks: true, Out: "a.bin"}) {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("--in c.bin SET CHUNK 1 0 IN w $1", Options{})
	if err != nil || statement != "SET CHUNK 1 0 IN w $1" || opts.in != "c.bin" {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("SET BLOCK 0 0 IN w name = '--json  x'", defaults)
	if err != nil || statement != "SET BLOCK 0 0 IN w name = '--json  x'" || !reflect.DeepEqual(opts, defaults) {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	opts, statement, err = parseLineOptions("--new-password-file pw.txt ALTER USER bot PASSWORD", Options{})
	if err != nil || statement != "ALTER USER bot PASSWORD" || opts.NewPasswordFile != "pw.txt" {
		t.Fatalf("got %+v, %q, %v", opts, statement, err)
	}
	for _, line := range []string{"--json", "--in", "--out ", "--new-password-file", "--bogus PING"} {
		if _, _, err := parseLineOptions(line, defaults); err == nil {
			t.Errorf("%q: expected an error", line)
		}
	}
}
