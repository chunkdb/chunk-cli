package output_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
	watchcmd "github.com/chunkdb/chunk-cli/v2/internal/watch"
)

func TestFoundationJSONIntegerRange(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"-9007199254740992", `"-9007199254740992"`}, {"-9007199254740991", "-9007199254740991"}, {"0", "0"}, {"9007199254740991", "9007199254740991"}, {"9007199254740992", `"9007199254740992"`}, {"18446744073709551615", `"18446744073709551615"`}, {"170141183460469231731687303715884105727", `"170141183460469231731687303715884105727"`},
	} {
		v := chunkclient.Value{Kind: chunkclient.KindBigNumber, Text: tc.text}
		var out bytes.Buffer
		if err := cliout.PrintReply(&out, v, true); err != nil || out.String() != tc.want+"\n" {
			t.Fatal(tc, out.String(), err)
		}
	}
	var out bytes.Buffer
	if err := cliout.WriteJSON(&out, cliout.OrderedMap{{Key: "position", Value: watchcmd.Position{Epoch: testwire.Epoch, Revision: ^uint64(0)}}, {Key: "coords", Value: []any{int64(-9007199254740992), uint64(9007199254740991)}}, {Key: "floating", Value: json.Number("9007199254740992.0")}}); err != nil {
		t.Fatal(err)
	}
	want := `{"position":{"epoch":"` + testwire.Epoch + `","revision":"18446744073709551615"},"coords":["-9007199254740992",9007199254740991],"floating":9007199254740992.0}` + "\n"
	if out.String() != want {
		t.Fatal(out.String())
	}
}
