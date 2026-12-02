package source

import (
	"net/netip"
	"strings"
)

// SPFMerge is what MergeSPF made of a domain's SPF record.
type SPFMerge struct {
	Record  string   // the new record
	Created bool     // the domain had none
	Changed bool     // Record differs from the old one
	Removed []string // terms taken out: the old server's
	// Lookups counts the terms that cost a DNS lookup (include, a, mx,
	// ptr, exists, redirect). More than 10 makes the record invalid.
	Lookups int
}

// MergeSPF moves a domain's SPF record from the cPanel server to the CP4
// mail platform: explicit addresses of the old server (ip4/ip6) and
// mechanisms naming its host (include:, a:, mx:) go out, include:<include>
// comes in, and everything else stays, including the customer's other
// senders and the all-qualifier. Plain "a" and "mx" stay: after the
// switch they name the new mail servers and wherever the website runs.
// A domain without a record gets one that changes nothing for other
// senders ("?all"), as CP4 itself publishes.
func MergeSPF(old string, oldIPs, oldHosts []string, include string) SPFMerge {
	include = strings.ToLower(strings.TrimSuffix(include, "."))
	old = strings.TrimSpace(old)
	if old == "" {
		rec := "v=spf1 a mx include:" + include + " ?all"
		return SPFMerge{Record: rec, Created: true, Changed: true, Lookups: spfLookups(strings.Fields(rec))}
	}
	ips := map[netip.Addr]bool{}
	for _, s := range oldIPs {
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
			ips[a.Unmap()] = true
		}
	}
	hosts := map[string]bool{}
	for _, h := range oldHosts {
		if h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ".")); h != "" {
			hosts[h] = true
		}
	}
	var keep, removed []string
	var all string
	hasInclude := false
	for _, term := range strings.Fields(old)[1:] {
		low := strings.ToLower(term)
		mech := strings.TrimLeft(low, "+-~?")
		switch {
		case mech == "all":
			all = term
			continue
		case strings.HasPrefix(mech, "ip4:") || strings.HasPrefix(mech, "ip6:"):
			if spfIPIsOld(mech[4:], ips) {
				removed = append(removed, term)
				continue
			}
		case strings.HasPrefix(mech, "include:") || strings.HasPrefix(mech, "a:") || strings.HasPrefix(mech, "mx:"):
			host := mech[strings.Index(mech, ":")+1:]
			if i := strings.Index(host, "/"); i >= 0 {
				host = host[:i]
			}
			host = strings.TrimSuffix(host, ".")
			if hosts[host] {
				removed = append(removed, term)
				continue
			}
			if strings.HasPrefix(mech, "include:") && host == include {
				hasInclude = true
			}
		}
		keep = append(keep, term)
	}
	if !hasInclude {
		keep = append(keep, "include:"+include)
	}
	if all != "" {
		keep = append(keep, all)
	}
	rec := "v=spf1 " + strings.Join(keep, " ")
	return SPFMerge{Record: rec, Changed: rec != old, Removed: removed, Lookups: spfLookups(keep)}
}

// spfIPIsOld reports whether an ip4:/ip6: value is exactly one of the old
// server's addresses (a single address or a /32, /128).
func spfIPIsOld(v string, ips map[netip.Addr]bool) bool {
	if p, err := netip.ParsePrefix(v); err == nil {
		return p.IsSingleIP() && ips[p.Addr().Unmap()]
	}
	a, err := netip.ParseAddr(v)
	return err == nil && ips[a.Unmap()]
}

func spfLookups(terms []string) int {
	n := 0
	for _, t := range terms {
		m := strings.TrimLeft(strings.ToLower(t), "+-~?")
		switch {
		case m == "a" || m == "mx" || m == "ptr",
			strings.HasPrefix(m, "a:"), strings.HasPrefix(m, "a/"), strings.HasPrefix(m, "mx:"), strings.HasPrefix(m, "mx/"),
			strings.HasPrefix(m, "include:"), strings.HasPrefix(m, "exists:"), strings.HasPrefix(m, "ptr:"), strings.HasPrefix(m, "redirect="):
			n++
		}
	}
	return n
}

// IsSPF reports whether a TXT record's content is an SPF record.
func IsSPF(txt string) bool {
	t := strings.ToLower(strings.TrimSpace(strings.Trim(txt, `"`)))
	return t == "v=spf1" || strings.HasPrefix(t, "v=spf1 ")
}
