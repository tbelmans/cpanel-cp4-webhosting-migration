package worker

import (
	"testing"
	"time"
)

func TestOnlyTarget(t *testing.T) {
	ips := []string{"194.32.155.74", "2a02:5b41:0004:0440:0000:0000:0000:0074"}
	cases := []struct {
		name    string
		answers [][]string
		want    bool
	}{
		{"no nameserver answers", nil, false},
		{"all on the target", [][]string{{"194.32.155.74"}, {"194.32.155.74", "2a02:5b41:4:440::74"}}, true},
		{"one nameserver still gives the old address", [][]string{{"194.32.155.74"}, {"185.59.17.106"}}, false},
		{"an AAAA left on the old server", [][]string{{"194.32.155.74", "2a02:1::1"}}, false},
	}
	for _, c := range cases {
		if got := onlyTarget(c.answers, ips); got != c.want {
			t.Errorf("%s: onlyTarget = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBillingEnd(t *testing.T) {
	d, _ := time.Parse("2006-01-02", "2027-05-08")
	got := billingEnd(d)
	if got.Unix() != 1809777600 || got.UTC().Format(time.RFC3339) != "2027-05-08T12:00:00Z" {
		t.Fatalf("billingEnd = %d %s", got.Unix(), got.UTC().Format(time.RFC3339))
	}
}
