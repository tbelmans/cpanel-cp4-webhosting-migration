// Package verify compares the live site on the old server with the migrated
// copy on CP4. Raw HTML differs between any two requests (nonces, CSRF
// tokens, cache-busting query strings, the demo hostname), so both pages are
// reduced to their element structure and visible text first, and compared
// with a SequenceMatcher-style ratio.
//
// The homepage and up to Options.Pages internal pages linked from it are
// compared; up to Options.Assets of the site's own images, stylesheets and
// scripts must load on the target as they do on the source.
package verify

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

// Result of comparing source and target.
type Result struct {
	SourceStatus  int // the homepage's
	TargetStatus  int
	Score         float64 // 0..1: the lowest of the compared pages
	Passed        bool
	Notes         []string
	DiffPreview   string // of the page that scored lowest
	Pages         []PageResult
	AssetsChecked int
	BrokenAssets  []string // "url: target HTTP 404 (source 200)"
	// EmptySite: there is no site to compare. CP4, which lists no
	// directories, answers 403 for the homepage, and the old server either
	// lists an empty document root, answers 404, or answers with Apache's
	// own 403 page too (no index file, no listing).
	EmptySite bool
}

// PageResult is one compared page.
type PageResult struct {
	Path         string
	SourceStatus int
	TargetStatus int
	Score        float64
	Passed       bool
	Note         string // why it failed, or why it was skipped
	Skipped      bool
}

// Options for Compare.
type Options struct {
	Domain    string  // production hostname
	TargetIP  string  // CP4 web server the domain is pinned to for the target fetch
	SourceIP  string  // when set, the source fetch is pinned to it too (the cPanel server)
	DemoHost  string  // CP4 demo hostname, replaced by Domain in the target page
	Threshold float64 // e.g. 0.95
	Timeout   time.Duration
	Pages     int // internal pages compared besides the homepage (0 = homepage only)
	Assets    int // own images/CSS/JS checked on the target (0 = none)
}

// Compare fetches the site once as the world sees it (the old server, DNS
// has not moved yet) and once from the CP4 server, page by page, then
// checks the assets. An error means the homepage could not be fetched at
// all.
func Compare(ctx context.Context, o Options) (*Result, error) {
	r := &Result{}
	src := newClient(o.Domain, o.SourceIP, o.Timeout)
	tgt := newClient(o.Domain, o.TargetIP, o.Timeout)

	home, err := src.get(ctx, "/")
	if err != nil {
		return r, fmt.Errorf("source: %w", err)
	}
	thome, err := tgt.get(ctx, "/")
	if err != nil {
		return r, fmt.Errorf("target: %w", err)
	}
	r.SourceStatus, r.TargetStatus = home.status, thome.status

	if thome.status == http.StatusForbidden && (home.status == http.StatusNotFound || home.status == http.StatusOK && EmptyListing(home.body) ||
		home.status == http.StatusForbidden && apacheForbidden(home.body) && apacheForbidden(thome.body)) {
		r.EmptySite, r.Passed, r.Score = true, true, 1
		r.Pages = []PageResult{{Path: "/", SourceStatus: home.status, TargetStatus: thome.status, Score: 1, Passed: true}}
		return r, nil
	}

	// Pages: the homepage, then internal links from the source homepage.
	paths := []string{"/"}
	if o.Pages > 0 {
		paths = append(paths, internalLinks(home.body, home.url, o.Domain, o.Pages)...)
	}
	worst := -1.0
	targetPages := map[string]page{"/": thome}
	for i, pth := range paths {
		sp, tp := home, thome
		if i > 0 {
			if sp, err = src.get(ctx, pth); err != nil {
				r.Pages = append(r.Pages, PageResult{Path: pth, Skipped: true, Note: "source: " + err.Error()})
				continue
			}
			if tp, err = tgt.get(ctx, pth); err != nil {
				pr := PageResult{Path: pth, SourceStatus: sp.status, Note: "target: " + err.Error()}
				r.Pages = append(r.Pages, pr)
				continue
			}
			targetPages[pth] = tp
		}
		pr := comparePage(pth, sp, tp, o)
		r.Pages = append(r.Pages, pr)
		if pr.Skipped {
			continue
		}
		if worst < 0 || pr.Score < worst {
			worst = pr.Score
			r.DiffPreview = diffFor(pth, sp, tp, o)
		}
	}
	if worst < 0 {
		worst = 0
	}
	r.Score = worst

	// Assets of the target pages, on the site's own host.
	if o.Assets > 0 {
		var bodies []page
		for _, pth := range paths {
			if tp, ok := targetPages[pth]; ok {
				bodies = append(bodies, tp)
			}
		}
		assets := ownAssets(bodies, o.Domain, o.DemoHost, o.Assets)
		r.AssetsChecked = len(assets)
		r.BrokenAssets = checkAssets(ctx, src, tgt, assets)
	}

	for _, pr := range r.Pages {
		switch {
		case pr.Skipped:
		case !pr.Passed:
			r.Notes = append(r.Notes, fmt.Sprintf("%s: %s", pr.Path, pr.Note))
		}
	}
	if n := len(r.BrokenAssets); n > 0 {
		list := r.BrokenAssets
		if len(list) > 5 {
			list = append(list[:5:5], fmt.Sprintf("… %d more", n-5))
		}
		r.Notes = append(r.Notes, fmt.Sprintf("%d of %d assets broken on the target: %s", n, r.AssetsChecked, strings.Join(list, "; ")))
	}
	r.Passed = len(r.Notes) == 0
	return r, nil
}

// EmptyListing reports whether body is a web server's directory listing of
// a document root that holds nothing but cgi-bin (what cPanel creates): an
// account without a website.
func EmptyListing(body string) bool {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return false
	}
	title, empty := "", true
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "title" && n.FirstChild != nil {
			title = strings.TrimSpace(n.FirstChild.Data)
		}
		if n.Type == html.ElementNode && n.Data == "a" {
			// Column sort links ("?C=N;O=D") and the parent directory aside,
			// every link is an entry.
			switch h := attr(n, "href"); {
			case h == "", h == "/", h == "../", strings.HasPrefix(h, "?"):
			case strings.TrimPrefix(h, "/") == "cgi-bin/":
			default:
				empty = false
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return title == "Index of /" && empty
}

// apacheForbidden reports whether body is Apache's own 403 page, which it
// shows for a folder without an index file; the two servers word it a
// little differently ("Additionally, a 404 Not Found error…").
func apacheForbidden(body string) bool {
	return len(body) < 2048 && strings.Contains(body, "<title>403 Forbidden</title>") && strings.Contains(body, "<h1>Forbidden</h1>")
}

// EmptySiteNote says why an EmptySite result has no site to compare.
func (r *Result) EmptySiteNote() string {
	if r.SourceStatus == http.StatusNotFound {
		return "no website: the old server answers 404 for the homepage, CP4 answers 403 (it lists no directories)"
	}
	if r.SourceStatus == http.StatusForbidden {
		return "no website: the document root has no index file, and both servers answer with Apache's own 403 page"
	}
	return "no website: the old server lists an empty document root, CP4 answers 403 (it lists no directories)"
}

// Summary is one line on what was compared, for the job log.
func (r *Result) Summary() string {
	if r.EmptySite {
		return r.EmptySiteNote() + "; taken as a match"
	}
	compared, passed, skipped := 0, 0, 0
	for _, p := range r.Pages {
		if p.Skipped {
			skipped++
			continue
		}
		compared++
		if p.Passed {
			passed++
		}
	}
	s := fmt.Sprintf("%d/%d page(s) match, lowest %.1f%%", passed, compared, r.Score*100)
	if skipped > 0 {
		s += fmt.Sprintf(", %d skipped", skipped)
	}
	return s + fmt.Sprintf("; %d asset(s) checked, %d broken", r.AssetsChecked, len(r.BrokenAssets))
}

// comparePage applies the checks to one page fetched from both sides.
func comparePage(pth string, sp, tp page, o Options) PageResult {
	pr := PageResult{Path: pth, SourceStatus: sp.status, TargetStatus: tp.status}
	if sp.status != http.StatusOK {
		// Broken or redirecting away on the old server already: nothing to
		// hold the target to.
		if pth != "/" {
			pr.Skipped, pr.Note = true, fmt.Sprintf("source answers HTTP %d", sp.status)
			return pr
		}
		// The homepage is the exception, and a status other than 200 can be
		// the site working as intended: a CMS in maintenance mode answers
		// 503 with a login form, a protected site 401. It matches when CP4
		// answers the same status with the same page. A server fault (500,
		// 502, 504) or a PHP or database error on the page never does.
		if tp.status != sp.status {
			pr.Note = fmt.Sprintf("source answered HTTP %d, target HTTP %d", sp.status, tp.status)
			return pr
		}
		if sp.status >= 500 && sp.status != http.StatusServiceUnavailable {
			pr.Note = fmt.Sprintf("source and target both answer HTTP %d: the website is broken on the old server", sp.status)
			return pr
		}
		if p := ErrorPattern(tp.body); p != "" {
			pr.Note = fmt.Sprintf("source and target both answer HTTP %d, and the target page shows an error: %s", sp.status, p)
			return pr
		}
		if strings.TrimSpace(sp.body) == "" {
			pr.Note = fmt.Sprintf("source answered HTTP %d with an empty page", sp.status)
			return pr
		}
		scorePage(&pr, sp, tp, o)
		if !pr.Passed {
			pr.Note = fmt.Sprintf("source and target both answer HTTP %d, but the pages differ: similarity %.1f%% below threshold %.0f%%", sp.status, pr.Score*100, o.Threshold*100)
		}
		return pr
	}
	if tp.status != http.StatusOK {
		pr.Note = fmt.Sprintf("target answered HTTP %d (source 200)", tp.status)
		return pr
	}
	if p := ErrorPattern(tp.body); p != "" && ErrorPattern(sp.body) == "" {
		pr.Note = "target page shows an error: " + p
		return pr
	}
	scorePage(&pr, sp, tp, o)
	if !pr.Passed {
		pr.Note = fmt.Sprintf("similarity %.1f%% below threshold %.0f%%", pr.Score*100, o.Threshold*100)
	}
	return pr
}

// scorePage sets Score and Passed. A page below the threshold whose lines
// are the same in another order passes with a note: lists whose order the
// database chooses (rows that tie on the sort, such as WooCommerce's
// category widget) come back in another order from MySQL on CP4 than from
// the cPanel server's. Missing or changed content still counts.
func scorePage(pr *PageResult, sp, tp page, o Options) {
	a, b := Normalize(sp.body, o.Domain, ""), Normalize(tp.body, o.Domain, o.DemoHost)
	pr.Score = Ratio(tokens(a), tokens(b))
	pr.Passed = pr.Score >= o.Threshold
	if pr.Passed {
		return
	}
	if r := Ratio(tokens(sortedLines(a)), tokens(sortedLines(b))); r >= o.Threshold {
		pr.Passed = true
		pr.Note = fmt.Sprintf("same content in another order (%.1f%% in order, %.1f%% without): lists the database sorts differently on CP4", pr.Score*100, r*100)
	}
}

func sortedLines(lines []string) []string {
	out := slices.Clone(lines)
	slices.Sort(out)
	return out
}

func diffFor(pth string, sp, tp page, o Options) string {
	d := UnifiedDiff(Normalize(sp.body, o.Domain, ""), Normalize(tp.body, o.Domain, o.DemoHost), 3, 120)
	if d == "" {
		return ""
	}
	return "=== " + pth + "\n" + d
}

// Page is one page as a server answered it.
type Page struct {
	Status int
	URL    string // after redirects
	Body   string
}

// FetchPage requests one path (with query) of domain, from pinIP when that
// is set, the way Compare fetches its pages.
func FetchPage(ctx context.Context, domain, pinIP, pathQuery string, timeout time.Duration) (Page, error) {
	pg, err := newClient(domain, pinIP, timeout).get(ctx, pathQuery)
	if err != nil {
		return Page{}, err
	}
	return Page{Status: pg.status, URL: pg.url.String(), Body: pg.body}, nil
}

// ComparePage compares one path on the source and on the target with the
// rules Compare applies to every page, and returns the diff of the two.
func ComparePage(ctx context.Context, o Options, pathQuery string) (PageResult, string, error) {
	sp, err := newClient(o.Domain, o.SourceIP, o.Timeout).get(ctx, pathQuery)
	if err != nil {
		return PageResult{}, "", fmt.Errorf("source: %w", err)
	}
	tp, err := newClient(o.Domain, o.TargetIP, o.Timeout).get(ctx, pathQuery)
	if err != nil {
		return PageResult{}, "", fmt.Errorf("target: %w", err)
	}
	return comparePage(pathQuery, sp, tp, o), diffFor(pathQuery, sp, tp, o), nil
}

// ---- HTTP ------------------------------------------------------------------

type client struct {
	domain string
	http   *http.Client
	scheme string // "https", or "http" for a site without HTTPS
	mu     sync.Mutex
}

type page struct {
	url    *url.URL // after redirects
	status int
	body   string
}

// newClient makes a client for domain. With pinIP set, every connection to
// domain (and www.domain) goes to that IP instead (like curl --resolve),
// and the certificate is not checked: CP4 cannot issue one before DNS moves.
func newClient(domain, pinIP string, timeout time.Duration) *client {
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	tr := &http.Transport{
		Proxy:               nil,
		TLSHandshakeTimeout: 15 * time.Second,
		MaxIdleConnsPerHost: 8,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, _ := net.SplitHostPort(addr)
			if pinIP != "" && (strings.EqualFold(host, domain) || strings.EqualFold(host, "www."+domain)) {
				addr = net.JoinHostPort(pinIP, port)
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	if pinIP != "" {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // pinned to our own server, see above
	}
	jar, _ := cookiejar.New(nil)
	return &client{domain: domain, scheme: "https", http: &http.Client{Transport: tr, Timeout: timeout, Jar: jar}}
}

const userAgent = "Mozilla/5.0 (compatible; XeniusMigrationVerifier/1.0)"

// get fetches a path (with query) on the domain, following redirects.
func (c *client) get(ctx context.Context, pathQuery string) (page, error) {
	c.mu.Lock()
	scheme := c.scheme
	c.mu.Unlock()
	do := func(scheme string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+c.domain+pathQuery, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		return c.http.Do(req)
	}
	res, err := do(scheme)
	if err != nil && scheme == "https" && pathQuery == "/" {
		// A site without HTTPS on the old server.
		if res, err = do("http"); err == nil {
			c.mu.Lock()
			c.scheme = "http"
			c.mu.Unlock()
		}
	}
	if err != nil {
		return page{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return page{url: res.Request.URL, status: res.StatusCode, body: string(b)}, err
}

// status asks for one asset and returns its HTTP status (0 when the
// request failed). HEAD first; servers that refuse HEAD get a GET.
func (c *client) status(ctx context.Context, u string) int {
	st, _ := c.statusWait(ctx, u)
	return st
}

// statusWait is status, with the wait a 429 asks for (Retry-After in
// seconds, 0 when absent).
func (c *client) statusWait(ctx context.Context, u string) (int, time.Duration) {
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return 0, 0
		}
		req.Header.Set("User-Agent", userAgent)
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-0")
		}
		res, err := c.http.Do(req)
		if err != nil {
			continue
		}
		io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		if method == http.MethodHead && (res.StatusCode == http.StatusMethodNotAllowed || res.StatusCode == http.StatusNotImplemented) {
			continue
		}
		var wait time.Duration
		if n, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && n > 0 {
			wait = time.Duration(n) * time.Second
		}
		return res.StatusCode, wait
	}
	return 0, 0
}

// rateLimitWaits are the pauses before asking again for an asset the
// server answered 429 (Too Many Requests): the check fetches dozens of
// assets in quick succession, and a rate limit in front of the site may
// refuse a few. A Retry-After header longer than the pause is honoured up
// to maxRateLimitWait.
var rateLimitWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

const maxRateLimitWait = 15 * time.Second

// assetStatus is status for an asset, asked again after a 429.
func (c *client) assetStatus(ctx context.Context, u string) int {
	st, retryAfter := c.statusWait(ctx, u)
	for _, wait := range rateLimitWaits {
		if st != http.StatusTooManyRequests {
			break
		}
		if retryAfter > wait {
			wait = min(retryAfter, maxRateLimitWait)
		}
		select {
		case <-ctx.Done():
			return st
		case <-time.After(wait):
		}
		st, retryAfter = c.statusWait(ctx, u)
	}
	return st
}

// ---- links and assets -------------------------------------------------------

// skipPath leaves out links that change state, need a login or are not
// pages: comparing them proves nothing, or does harm (logout, add to cart).
var skipPath = regexp.MustCompile(`(?i)(^|/)(wp-admin|wp-login\.php|administrator|admin|login|logout|log-out|account|my-account|mijn-account|cart|winkelwagen|winkelmand|checkout|afrekenen|kassa|feed|xmlrpc\.php|wp-json|cgi-bin)(/|$|\?)|add-to-cart=|[?&](action|task)=|\.(pdf|zip|rar|7z|gz|docx?|xlsx?|pptx?|jpe?g|png|gif|webp|svg|ico|mp[34]|mov|avi|css|js|xml|txt|json)(\?|$)`)

// internalLinks returns up to n distinct internal page paths (with query)
// linked from a page, in the order they appear.
func internalLinks(body string, base *url.URL, domain string, n int) []string {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil
	}
	seen := map[string]bool{"/": true, "": true}
	var out []string
	var walk func(*html.Node)
	walk = func(nd *html.Node) {
		if len(out) >= n {
			return
		}
		if nd.Type == html.ElementNode && nd.Data == "a" {
			if pth := internalPath(attr(nd, "href"), base, domain, ""); pth != "" && !seen[pth] && !skipPath.MatchString(pth) && attr(nd, "rel") != "nofollow" {
				seen[pth] = true
				out = append(out, pth)
			}
		}
		for c := nd.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// internalPath resolves href against base and returns its path and query
// when it is on domain (or www.domain, or the demo host), else "".
func internalPath(href string, base *url.URL, domain, demoHost string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if h != domain && h != "www."+domain && (demoHost == "" || h != demoHost) {
		return ""
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	p = path.Clean(p)
	if strings.HasSuffix(u.Path, "/") && p != "/" {
		p += "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// ownAssets collects up to n distinct images, stylesheets, scripts and
// icons the pages load from the site itself. Assets on other hosts (CDNs,
// fonts, analytics) are not the migration's business.
func ownAssets(pages []page, domain, demoHost string, n int) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string, base *url.URL) {
		if len(out) >= n {
			return
		}
		if pth := internalPath(raw, base, domain, demoHost); pth != "" && pth != "/" && !seen[pth] {
			seen[pth] = true
			out = append(out, pth)
		}
	}
	for _, pg := range pages {
		doc, err := html.Parse(strings.NewReader(pg.body))
		if err != nil {
			continue
		}
		var walk func(*html.Node)
		walk = func(nd *html.Node) {
			if nd.Type == html.ElementNode {
				switch nd.Data {
				case "img", "script", "source", "video", "audio":
					add(attr(nd, "src"), pg.url)
					for _, c := range strings.Split(attr(nd, "srcset"), ",") {
						if f := strings.Fields(c); len(f) > 0 {
							add(f[0], pg.url)
						}
					}
				case "link":
					rel := strings.ToLower(attr(nd, "rel"))
					if strings.Contains(rel, "stylesheet") || strings.Contains(rel, "icon") || strings.Contains(rel, "preload") {
						add(attr(nd, "href"), pg.url)
					}
				}
			}
			for c := nd.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
	}
	return out
}

// checkAssets requests every asset on the target; one that fails there
// while it loads on the source is broken. Returns "path: …" per broken one.
func checkAssets(ctx context.Context, src, tgt *client, paths []string) []string {
	var (
		mu     sync.Mutex
		broken []string
		wg     sync.WaitGroup
		sem    = make(chan struct{}, 6)
	)
	for _, p := range paths {
		wg.Add(1)
		sem <- struct{}{}
		go func(p string) {
			defer wg.Done()
			defer func() { <-sem }()
			ts := tgt.assetStatus(ctx, tgt.scheme+"://"+tgt.domain+p)
			if ts >= 200 && ts < 400 {
				return
			}
			ss := src.assetStatus(ctx, src.scheme+"://"+src.domain+p)
			if ss < 200 || ss >= 400 {
				return // broken on the old server too
			}
			mu.Lock()
			note := fmt.Sprintf("%s: target HTTP %d (source %d)", p, ts, ss)
			if ts == http.StatusTooManyRequests {
				note += ", still rate-limited after waiting"
			}
			broken = append(broken, note)
			mu.Unlock()
		}(p)
	}
	wg.Wait()
	sort.Strings(broken)
	return broken
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

var errorPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)<b>(?:Fatal|Parse) error</b>:`),
	regexp.MustCompile(`(?i)PHP (?:Fatal|Parse) error`),
	regexp.MustCompile(`(?i)Error establishing a database connection`),
	regexp.MustCompile(`(?i)There has been a critical error on this website`),
	regexp.MustCompile(`(?i)SQLSTATE\[HY000\]`),
	regexp.MustCompile(`(?i)Access denied for user '`),
	regexp.MustCompile(`(?i)Database connection error`),
}

// ErrorPattern returns the first PHP/database error found in a page, or "".
func ErrorPattern(body string) string {
	for _, re := range errorPatterns {
		if m := re.FindString(body); m != "" {
			return m
		}
	}
	return ""
}

// Elements whose content is not compared: scripts carry nonces and
// analytics ids, styles and SVGs are presentation.
var skipElements = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true,
	"iframe": true, "canvas": true, "head": true,
}

var (
	reSpace     = regexp.MustCompile(`\s+`)
	reTokenish  = regexp.MustCompile(`\b[A-Za-z0-9_\-]{24,}\b`)                                       // nonces, hashes, session ids
	reTimestamp = regexp.MustCompile(`\b\d{1,2}:\d{2}(:\d{2})?\b|\b\d{4}-\d{2}-\d{2}(T[\d:.]+Z?)?\b`) // clocks and dates
	reQuery     = regexp.MustCompile(`\?(ver|v|t|ts|_|cb|rev)=[^"'\s&]*`)
)

// Normalize reduces a page to lines: "<tag>" for every element entered and
// one line per text node, with dynamic values masked and the demo host
// written as the domain.
func Normalize(body, domain, demoHost string) []string {
	if demoHost != "" && demoHost != domain {
		body = strings.ReplaceAll(body, demoHost, domain)
	}
	body = reQuery.ReplaceAllString(body, "")
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return strings.Split(body, "\n")
	}
	var lines []string
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.ElementNode:
			if skipElements[n.Data] {
				return
			}
			lines = append(lines, "<"+n.Data+">")
		case html.TextNode:
			t := strings.TrimSpace(reSpace.ReplaceAllString(n.Data, " "))
			if t != "" {
				t = reTokenish.ReplaceAllString(t, "#")
				t = reTimestamp.ReplaceAllString(t, "#")
				lines = append(lines, t)
			}
		case html.CommentNode:
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return lines
}

// tokens splits normalized lines into words, the unit the score is
// computed on: a changed word in a long paragraph then costs one word, not
// the whole line.
func tokens(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "<") {
			out = append(out, l)
			continue
		}
		out = append(out, strings.Fields(l)...)
	}
	return out
}

// maxTokens bounds the quadratic matcher on very large pages.
const maxTokens = 30000

// Ratio is difflib.SequenceMatcher(None, a, b).ratio() without the junk
// heuristic: 2*M / (len(a)+len(b)), M the number of matched elements.
func Ratio(a, b []string) float64 {
	if len(a)+len(b) == 0 {
		return 1
	}
	if len(a) > maxTokens {
		a = a[:maxTokens]
	}
	if len(b) > maxTokens {
		b = b[:maxTokens]
	}
	m := 0
	for _, blk := range matchingBlocks(a, b) {
		m += blk.size
	}
	return 2 * float64(m) / float64(len(a)+len(b))
}

type block struct{ a, b, size int }

// matchingBlocks is Ratcliff/Obershelp: the longest common run, then the
// same on each side of it, recursively.
func matchingBlocks(a, b []string) []block {
	b2j := map[string][]int{}
	for j, s := range b {
		b2j[s] = append(b2j[s], j)
	}
	var out []block
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(a), 0, len(b)}}
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		i, j, k := longestMatch(a, b2j, s.alo, s.ahi, s.blo, s.bhi)
		if k == 0 {
			continue
		}
		out = append(out, block{i, j, k})
		if s.alo < i && s.blo < j {
			queue = append(queue, span{s.alo, i, s.blo, j})
		}
		if i+k < s.ahi && j+k < s.bhi {
			queue = append(queue, span{i + k, s.ahi, j + k, s.bhi})
		}
	}
	sortBlocks(out)
	return out
}

func longestMatch(a []string, b2j map[string][]int, alo, ahi, blo, bhi int) (int, int, int) {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		next := map[int]int{}
		for _, j := range b2j[a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			next[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = next
	}
	return besti, bestj, bestsize
}

func sortBlocks(bs []block) {
	for i := 1; i < len(bs); i++ {
		for j := i; j > 0 && bs[j].a < bs[j-1].a; j-- {
			bs[j], bs[j-1] = bs[j-1], bs[j]
		}
	}
}

// UnifiedDiff renders the differing lines of a and b with context lines
// around them, at most maxLines lines.
func UnifiedDiff(a, b []string, context, maxLines int) string {
	if len(a) > maxTokens {
		a = a[:maxTokens]
	}
	if len(b) > maxTokens {
		b = b[:maxTokens]
	}
	blocks := append(matchingBlocks(a, b), block{len(a), len(b), 0})
	var out []string
	emit := func(s string) bool {
		if len(out) >= maxLines {
			return false
		}
		out = append(out, s)
		return true
	}
	ai, bi := 0, 0
	for _, blk := range blocks {
		if ai < blk.a || bi < blk.b {
			from := max(ai-context, 0)
			if !emit(fmt.Sprintf("@@ -%d,%d +%d,%d @@", ai+1, blk.a-ai, bi+1, blk.b-bi)) {
				break
			}
			for _, l := range a[from:ai] {
				emit("  " + clip(l))
			}
			for _, l := range a[ai:blk.a] {
				emit("- " + clip(l))
			}
			for _, l := range b[bi:blk.b] {
				emit("+ " + clip(l))
			}
			for _, l := range a[blk.a:min(blk.a+context, blk.a+blk.size)] {
				emit("  " + clip(l))
			}
		}
		ai, bi = blk.a+blk.size, blk.b+blk.size
	}
	if len(out) >= maxLines {
		out = append(out, "… (diff truncated)")
	}
	return strings.Join(out, "\n")
}

func clip(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
