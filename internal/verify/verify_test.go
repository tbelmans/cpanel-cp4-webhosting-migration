package verify

import (
	"math"
	"strings"
	"testing"
)

func TestRatioMatchesDifflib(t *testing.T) {
	// difflib.SequenceMatcher(None, "abcd", "bcde").ratio() == 0.75
	a := strings.Split("abcd", "")
	b := strings.Split("bcde", "")
	if r := Ratio(a, b); math.Abs(r-0.75) > 1e-9 {
		t.Fatalf("ratio %v, want 0.75", r)
	}
	if Ratio(nil, nil) != 1 {
		t.Fatal("empty sequences should be identical")
	}
	if Ratio([]string{"x"}, []string{"y"}) != 0 {
		t.Fatal("disjoint sequences should score 0")
	}
}

const pageTmpl = `<!doctype html><html><head><title>Shop</title>
<script nonce="%s">var t=%s;</script></head>
<body><form><input type="hidden" name="_token" value="%s"></form>
<h1>Welcome to the shop</h1><p>Visit <a href="https://%s/contact?ver=%s">contact</a> at 12:34:56</p>
<img src="https://%s/logo.png?v=%s"></body></html>`

func render(nonce, host string) string {
	return strings.NewReplacer("%s", nonce).Replace(strings.Replace(strings.Replace(pageTmpl, "https://%s", "https://"+host, 1), "https://%s", "https://"+host, 1))
}

func TestNormalizeIgnoresDynamicParts(t *testing.T) {
	src := Normalize(render("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "example.be"), "example.be", "")
	tgt := Normalize(render("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "demo123.cp4.xenius.be"), "example.be", "demo123.cp4.xenius.be")
	if r := Ratio(tokens(src), tokens(tgt)); r != 1 {
		t.Fatalf("ratio %v, want 1\nsrc=%q\ntgt=%q\n%s", r, src, tgt, UnifiedDiff(src, tgt, 2, 50))
	}
}

func TestDifferentContentScoresLow(t *testing.T) {
	src := Normalize(`<html><body><h1>Welcome</h1><p>Our products and services for you</p><ul><li>One</li><li>Two</li></ul></body></html>`, "x.be", "")
	tgt := Normalize(`<html><body><h1>Index of /</h1><table><tr><td>cgi-bin</td></tr></table></body></html>`, "x.be", "")
	if r := Ratio(tokens(src), tokens(tgt)); r >= 0.6 {
		t.Fatalf("ratio %v for different pages", r)
	}
	d := UnifiedDiff(src, tgt, 1, 50)
	if !strings.Contains(d, "- Welcome") || !strings.Contains(d, "+ Index of /") {
		t.Fatalf("diff missing changes:\n%s", d)
	}
}

func TestErrorPattern(t *testing.T) {
	if ErrorPattern("<h1>Error establishing a database connection</h1>") == "" {
		t.Fatal("database error not detected")
	}
	if ErrorPattern("<b>Fatal error</b>: Uncaught Error") == "" {
		t.Fatal("PHP fatal not detected")
	}
	if ErrorPattern("<p>all good</p>") != "" {
		t.Fatal("false positive")
	}
}

func TestEmptyListing(t *testing.T) {
	const listing = `<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 3.2 Final//EN"><html><head><title>Index of /</title></head>
<body><h1>Index of /</h1><table><tr><th><a href="?C=N;O=D">Name</a></th><th><a href="?C=M;O=A">Last modified</a></th></tr>
%s</table></body></html>`
	row := func(name string) string { return `<tr><td><a href="` + name + `">` + name + `</a></td></tr>` }
	for body, want := range map[string]bool{
		strings.Replace(listing, "%s", row("cgi-bin/"), 1):                                                        true,
		strings.Replace(listing, "%s", "", 1):                                                                     true,
		strings.Replace(listing, "%s", row("cgi-bin/")+row("backup.zip"), 1):                                      false,
		strings.Replace(strings.Replace(listing, "%s", row("cgi-bin/"), 1), "Index of /<", "Index of /files<", 1): false,
		"<html><head><title>Shop</title></head><body>hi</body></html>":                                            false,
	} {
		if got := EmptyListing(body); got != want {
			t.Errorf("EmptyListing = %v, want %v for %.80q…", got, want, body)
		}
	}
}
