package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

// An account can be active on the cPanel server while its domain is served
// somewhere else: the customer moved the website and kept the hosting.
// There is no DNS to switch for such a domain, and switching it would take
// the customer's real website offline. The copy on CP4 is checked against
// the cPanel server itself, and the job ends as COMPLETED_NO_DNS.

// elsewhere reports where domain points when that is neither the cPanel
// server nor the CP4 server: the addresses, and true. It is false when the
// domain (or its www name) still reaches one of ours, when it does not
// resolve at all, when the cPanel address is not known, and when a proxy
// such as Cloudflare answers, which hides a site that may well be ours.
func (w *Worker) elsewhere(ctx context.Context, job *store.Job, domain string) ([]string, bool) {
	t := &job.Target
	if t.SourceIP == "" {
		return nil, false
	}
	names := []string{domain}
	if w.wantsWWW(job, domain) {
		names = append(names, "www."+domain)
	}
	var answers [][]string
	for _, n := range names {
		answers = append(answers, resolve(ctx, n, w.cfg.Migration.Resolvers))
	}
	ours := append([]string{t.SourceIP}, w.targetIPs(ctx, job)...)
	addrs, other := pointsAway(answers, ours)
	if !other || behindProxy(ctx, domain) {
		return addrs, false
	}
	return addrs, true
}

// pointsAway reports whether the first name (the domain itself) resolves
// and none of the names resolves to one of ours. answers holds the
// addresses per name; the addresses found are returned for the log.
func pointsAway(answers [][]string, ours []string) ([]string, bool) {
	if len(answers) == 0 || len(answers[0]) == 0 {
		return nil, false
	}
	var own []netip.Addr
	for _, ip := range ours {
		if a, err := netip.ParseAddr(ip); err == nil {
			own = append(own, a.Unmap())
		}
	}
	var all []string
	away := true
	for _, addrs := range answers {
		for _, s := range addrs {
			if !slices.Contains(all, s) {
				all = append(all, s)
			}
			if a, err := netip.ParseAddr(s); err == nil && slices.Contains(own, a.Unmap()) {
				away = false
			}
		}
	}
	return all, away
}

// behindProxy reports whether a reverse proxy answers for domain. Its
// address says nothing about the server behind it.
func behindProxy(ctx context.Context, domain string) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+domain+"/", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; XeniusMigrationVerifier/1.0)")
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return proxyHeaders(resp.Header)
}

// proxyHeaders recognises the proxies and CDNs customers put in front of
// a site: Cloudflare, Sucuri, Fastly, CloudFront, Akamai, Incapsula.
func proxyHeaders(h http.Header) bool {
	server := strings.ToLower(h.Get("Server"))
	for _, s := range []string{"cloudflare", "sucuri", "akamai", "cloudfront"} {
		if strings.Contains(server, s) {
			return true
		}
	}
	for _, k := range []string{"CF-RAY", "X-Sucuri-ID", "X-Served-By", "X-Amz-Cf-Id", "X-Iinfo", "X-Akamai-Transformed"} {
		if h.Get(k) != "" {
			return true
		}
	}
	return false
}

// allElsewhere reports whether none of the account's domains is still
// served from the cPanel server: the main domain points elsewhere and no
// other domain reaches the cPanel address. where is what the main domain
// resolves to.
func (w *Worker) allElsewhere(ctx context.Context, job *store.Job, lg *jobLog) (where []string, all bool) {
	where, away := w.elsewhere(ctx, job, job.Domain)
	if !away {
		return where, false
	}
	for _, d := range job.Target.Report.Domains() {
		if d == job.Domain {
			continue
		}
		if slices.Contains(resolve(ctx, d, w.cfg.Migration.Resolvers), job.Target.SourceIP) {
			lg.Info("%s points elsewhere (%s), but %s is still on the cPanel server: DNS is handled as usual", job.Domain, strings.Join(where, ", "), d)
			return where, false
		}
	}
	return where, true
}

// foreignAddresses returns the addresses name's A records hold (its AAAA
// records when it has no A record) that are not in ours: the cPanel
// server's address and the CP4 server's. The DNS switch only replaces
// records of ours; nil means name may be moved. ours entries that are not
// an address (an unknown cPanel address) count for nothing, so a name is
// then only movable when it points at CP4 already or has no address.
// An AAAA beside an A record of ours is not judged: the cPanel servers'
// IPv6 address is not known, and the switch replaces it as before.
func foreignAddresses(records []cp4.Record, name string, ours []string) []string {
	var own []netip.Addr
	for _, s := range ours {
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
			own = append(own, a.Unmap())
		}
	}
	collect := func(typ string) (have bool, away []string) {
		for _, r := range records {
			if r.Type != typ || !sameName(r.Name, name) {
				continue
			}
			have = true
			a, err := netip.ParseAddr(strings.TrimSpace(r.Content))
			if err != nil || !slices.Contains(own, a.Unmap()) {
				away = append(away, strings.TrimSpace(r.Content))
			}
		}
		return have, away
	}
	if have, away := collect("A"); have {
		return away
	}
	_, away := collect("AAAA")
	return away
}

// sameName compares two record names relative to their zone, "" and "@"
// both being the apex.
func sameName(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "@" {
			return ""
		}
		return s
	}
	return norm(a) == norm(b)
}

// pointsElsewhereError: cutoverDomain left a domain alone because one of
// its names points at an address that is neither the cPanel server's nor
// CP4's.
type pointsElsewhereError struct {
	domain, name string
	addrs        []string
}

func (e *pointsElsewhereError) Error() string {
	return fmt.Sprintf("%s points at %s, not at the cPanel server or CP4: the website of %s runs elsewhere, so its DNS is left alone", e.name, strings.Join(e.addrs, ", "), e.domain)
}
