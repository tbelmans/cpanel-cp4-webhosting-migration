package source

import (
	"strconv"
	"testing"
)

func TestParseSelectorCurrent(t *testing.T) {
	for in, want := range map[string]string{
		"8.4\t8.4.27\t/opt/alt/php84/usr/bin/php-cgi\n": "8.4",
		"7.4  7.4.33  /opt/alt/php74/usr/bin/php-cgi":   "7.4",
		"native\tnative\t/usr/bin/php-cgi\n":            "",
		"":                                              "",
		"selectorctl: user not found":                   "",
	} {
		if got := ParseSelectorCurrent(in); got != want {
			t.Errorf("ParseSelectorCurrent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizePHP(t *testing.T) {
	for in, want := range map[string]string{"ea-php82": "8.2", "alt-php74": "7.4", "inherit": ""} {
		if got := NormalizePHP(in); got != want {
			t.Errorf("NormalizePHP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseDatabases(t *testing.T) {
	ok := `{"result":{"status":1,"data":[{"database":"homefiel_wp"},{"database":"homefiel_DB-new"}]}}`
	dbs, err := parseDatabases(ok)
	if err != nil || len(dbs) != 2 || dbs[1] != "homefiel_DB-new" {
		t.Fatalf("got %v, %v", dbs, err)
	}
	for _, bad := range []string{"-homefiel", "homefiel db", "homefiel;rm", "home`fiel", "homefiel$x", ""} {
		out := `{"result":{"status":1,"data":[{"database":` + strconv.Quote(bad) + `}]}}`
		if _, err := parseDatabases(out); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
