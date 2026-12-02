package source

import (
	"reflect"
	"testing"
)

func TestParseAccountsDisk(t *testing.T) {
	out := `{"metadata":{"result":1,"reason":"OK","command":"listaccts"},"data":{"acct":[
		{"user":"pellens","disklimit":"3000M","diskused":"1142M"},
		{"user":"wbs","disklimit":"unlimited","diskused":"291M"},
		{"user":"big","disklimit":"25G","diskused":"1.5G"},
		{"user":"empty","disklimit":"0M","diskused":"0M"},
		{"user":"numbers","disklimit":2048,"diskused":512},
		{"disklimit":"10M","diskused":"1M"}]}}`
	got, err := ParseAccountsDisk(out)
	if err != nil {
		t.Fatal(err)
	}
	const mb = 1 << 20
	want := map[string]DiskUsage{
		"pellens": {QuotaBytes: 3000 * mb, UsedBytes: 1142 * mb},
		"wbs":     {Unlimited: true, UsedBytes: 291 * mb},
		"big":     {QuotaBytes: 25 << 30, UsedBytes: 3 << 29},
		"empty":   {Unlimited: true}, // WHM writes "no quota" as 0 too
		"numbers": {QuotaBytes: 2048 * mb, UsedBytes: 512 * mb},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for _, bad := range []string{`not json`, `{"metadata":{"result":0,"reason":"Access denied"},"data":{}}`} {
		if _, err := ParseAccountsDisk(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
