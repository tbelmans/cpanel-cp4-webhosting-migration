package verify

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestComparePageSameErrorStatus(t *testing.T) {
	o := Options{Domain: "example.be", Threshold: 0.95}
	login := func(token string) string {
		return `<html><head><title>Home</title></head><body><h1>Mijn Joomla</h1>
<p>Deze site is niet beschikbaar wegens onderhoud. Probeer het later nog eens.</p>
<form><label>Gebruikersnaam</label><input name="username"><label>Wachtwoord</label><input type="password" name="password">
<input type="hidden" name="` + token + `" value="1"><button>Inloggen</button></form></body></html>`
	}
	generic := `<html><body><h1>Service Unavailable</h1><p>The server is temporarily unable to service your request.</p></body></html>`
	dbError := `<html><body><h1>Error establishing a database connection</h1></body></html>`
	cases := []struct {
		name            string
		path            string
		sp, tp          page
		passed, skipped bool
		note            string
	}{
		{"maintenance page on both", "/", page{status: 503, body: login("a1b2c3d4e5f60718293a4b5c6d7e8f90")}, page{status: 503, body: login("0f9e8d7c6b5a49382716f5e4d3c2b1a0")}, true, false, ""},
		{"password on both", "/", page{status: 401, body: login("x")}, page{status: 401, body: login("x")}, true, false, ""},
		{"same status, other page", "/", page{status: 503, body: login("x")}, page{status: 503, body: generic}, false, false, "both answer HTTP 503, but the pages differ"},
		{"target works, source does not", "/", page{status: 503, body: login("x")}, page{status: 200, body: login("x")}, false, false, "source answered HTTP 503, target HTTP 200"},
		{"server fault on both", "/", page{status: 500, body: generic}, page{status: 500, body: generic}, false, false, "broken on the old server"},
		{"database error on both", "/", page{status: 503, body: dbError}, page{status: 503, body: dbError}, false, false, "shows an error"},
		{"empty page on both", "/", page{status: 403}, page{status: 403}, false, false, "empty page"},
		{"other pages are skipped", "/contact", page{status: 503, body: login("x")}, page{status: 503, body: login("x")}, false, true, "source answers HTTP 503"},
	}
	for _, c := range cases {
		pr := comparePage(c.path, c.sp, c.tp, o)
		if pr.Passed != c.passed || pr.Skipped != c.skipped || !strings.Contains(pr.Note, c.note) {
			t.Errorf("%s: passed %v skipped %v score %.2f note %q", c.name, pr.Passed, pr.Skipped, pr.Score, pr.Note)
		}
	}
}

func TestScorePageReordered(t *testing.T) {
	li := func(names ...string) string {
		s := "<html><body><h1>Shop</h1><ul>"
		for _, n := range names {
			s += "<li><a>" + n + "</a> <span>(3)</span></li>"
		}
		return s + "</ul><p>Footer text here</p></body></html>"
	}
	o := Options{Domain: "example.be", Threshold: 0.95}
	a := []string{"Roman", "Psychologie", "Mens en maatschappij", "Rouwverwerking", "Management", "Thriller", "Fauna", "Filosofie", "Geluid", "Geschiedenis"}
	b := []string{"Thriller", "Fauna", "Filosofie", "Geluid", "Geschiedenis", "Roman", "Psychologie", "Mens en maatschappij", "Rouwverwerking", "Management"}
	var pr PageResult
	scorePage(&pr, page{status: 200, body: li(a...)}, page{status: 200, body: li(b...)}, o)
	if !pr.Passed || !strings.Contains(pr.Note, "another order") {
		t.Errorf("reordered list: passed %v, score %.3f, note %q", pr.Passed, pr.Score, pr.Note)
	}
	var miss PageResult
	scorePage(&miss, page{status: 200, body: li(a...)}, page{status: 200, body: li(b[:4]...)}, o)
	if miss.Passed {
		t.Errorf("a list missing six entries passed (score %.3f)", miss.Score)
	}
}

func TestAssetStatusRateLimited(t *testing.T) {
	saved := rateLimitWaits
	rateLimitWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { rateLimitWaits = saved }()

	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/always" || n.Add(1) <= 2 { // one request per try: two tries refused
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := &client{http: srv.Client()}
	if got := c.assetStatus(context.Background(), srv.URL+"/img.png"); got != http.StatusOK {
		t.Errorf("after two 429s: got %d, want 200", got)
	}
	if got := c.assetStatus(context.Background(), srv.URL+"/always"); got != http.StatusTooManyRequests {
		t.Errorf("always 429: got %d", got)
	}
}

func TestApacheForbidden(t *testing.T) {
	cpanel := `<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 4.01//EN" "http://www.w3.org/TR/html4/strict.dtd">
<html><head>
<title>403 Forbidden</title>
</head><body>
<h1>Forbidden</h1>
<p>You don't have permission to access this resource.</p>
<p>Additionally, a 404 Not Found
error was encountered while trying to use an ErrorDocument to handle the request.</p>
</body></html>`
	cp4 := `<!DOCTYPE HTML PUBLIC "-//IETF//DTD HTML 2.0//EN">
<html><head>
<title>403 Forbidden</title>
</head><body>
<h1>Forbidden</h1>
<p>You don't have permission to access this resource.</p>
</body></html>`
	if !apacheForbidden(cpanel) || !apacheForbidden(cp4) {
		t.Error("Apache's 403 page not recognised")
	}
	if apacheForbidden("<html><title>Members only</title><h1>Log in</h1></html>") {
		t.Error("a site's own page taken for Apache's")
	}
	if apacheForbidden(cp4 + strings.Repeat("x", 3000)) {
		t.Error("a long page taken for Apache's")
	}
}
