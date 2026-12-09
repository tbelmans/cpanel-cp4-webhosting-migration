package worker

import (
	"errors"
	"strings"
	"testing"

	"github.com/xenius/cpanel-migration/internal/cp4"
)

func TestForeignAddresses(t *testing.T) {
	const cpanel, cp4v4, cp4v6 = "185.59.17.10", "185.3.217.53", "2a02:5b40:4:228::33"
	ours := []string{cpanel, cp4v4, cp4v6}
	cases := []struct {
		name    string
		records []cp4.Record
		host    string
		ours    []string
		want    string
	}{
		{
			// ateliermeer.be: an addon domain whose shop runs on Shopify,
			// which answers through Cloudflare.
			name: "shopify apex",
			records: []cp4.Record{
				{Type: "A", Name: "", Content: "23.227.38.65"},
				{Type: "AAAA", Name: "", Content: "2620:127:f00f:5::"},
				{Type: "CNAME", Name: "www", Content: "shops.myshopify.com."},
			},
			want: "23.227.38.65",
		},
		{
			name:    "on the cPanel server",
			records: []cp4.Record{{Type: "A", Name: "", Content: cpanel}, {Type: "AAAA", Name: "", Content: "2a00:1:2::3"}},
			want:    "",
		},
		{
			name:    "already on CP4 (a retry)",
			records: []cp4.Record{{Type: "A", Name: "@", Content: cp4v4}, {Type: "AAAA", Name: "@", Content: "2a02:5b40:0004:0228:0000:0000:0000:0033"}},
			want:    "",
		},
		{
			name:    "one address of ours, one not",
			records: []cp4.Record{{Type: "A", Name: "", Content: cpanel}, {Type: "A", Name: "", Content: "83.217.75.99"}},
			want:    "83.217.75.99",
		},
		{
			name:    "no address at all: www gets created",
			records: []cp4.Record{{Type: "A", Name: "", Content: cpanel}},
			host:    "www",
			want:    "",
		},
		{
			name:    "a CNAME is left as it is anyway",
			records: []cp4.Record{{Type: "CNAME", Name: "www", Content: "shops.myshopify.com."}},
			host:    "www",
			want:    "",
		},
		{
			name:    "only an AAAA, elsewhere",
			records: []cp4.Record{{Type: "AAAA", Name: "shop", Content: "2620:127:f00f:5::"}},
			host:    "shop",
			want:    "2620:127:f00f:5::",
		},
		{
			name:    "other names do not count",
			records: []cp4.Record{{Type: "A", Name: "", Content: cpanel}, {Type: "A", Name: "shop", Content: "23.227.38.65"}},
			want:    "",
		},
		{
			name:    "cPanel address unknown: only CP4 counts as ours",
			records: []cp4.Record{{Type: "A", Name: "", Content: cpanel}},
			ours:    []string{"", cp4v4, cp4v6},
			want:    cpanel,
		},
	}
	for _, c := range cases {
		o := ours
		if c.ours != nil {
			o = c.ours
		}
		got := strings.Join(foreignAddresses(c.records, c.host, o), ", ")
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPointsElsewhereError(t *testing.T) {
	var err error = &pointsElsewhereError{domain: "ateliermeer.be", name: "ateliermeer.be", addrs: []string{"23.227.38.65"}}
	var away *pointsElsewhereError
	if !errors.As(err, &away) || away.domain != "ateliermeer.be" {
		t.Fatalf("errors.As does not find the error")
	}
	if !strings.Contains(err.Error(), "23.227.38.65") || !strings.Contains(err.Error(), "left alone") {
		t.Errorf("message: %s", err)
	}
}
