// Package dnscheck finds which nameservers serve a domain, to decide
// whether Xenius can move it or the customer has to.
package dnscheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
)

// Result of a nameserver lookup.
type Result struct {
	Nameservers []string // sorted, lower-case, no trailing dot
	IsXenius    bool     // enough of the nameservers are Xenius' (see Classify)
	Partial     bool     // some, not all, are Xenius'
}

// Lookup queries NS records for domain through the given resolvers
// ("ip:port"), using the first that answers. A subdomain without NS records
// of its own is looked up at its parent zone.
func Lookup(ctx context.Context, domain string, resolvers, xenius []string, minXenius int) (*Result, error) {
	domain = config.NormalizeHost(domain)
	var lastErr error
	for zone := domain; strings.Count(zone, ".") >= 1; zone = zone[strings.Index(zone, ".")+1:] {
		for _, addr := range resolvers {
			ns, err := lookupNS(ctx, zone, addr)
			if err != nil {
				lastErr = err
				if isNoSuchHost(err) {
					break // ask the parent zone
				}
				continue // try the next resolver
			}
			if len(ns) > 0 {
				return Classify(ns, xenius, minXenius), nil
			}
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no NS records for %s", domain)
	}
	return nil, lastErr
}

func lookupNS(ctx context.Context, zone, addr string) ([]string, error) {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, network, addr)
		},
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	recs, err := r.LookupNS(ctx, zone)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(recs))
	for _, n := range recs {
		out = append(out, config.NormalizeHost(n.Host))
	}
	return out, nil
}

func isNoSuchHost(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && (de.IsNotFound || strings.Contains(de.Err, "no such host"))
}

// NotFound reports whether a Lookup error means the domain does not exist
// in DNS at all (expired, deleted or never registered), as opposed to a
// resolver that could not be reached.
func NotFound(err error) bool { return isNoSuchHost(err) }

// Classify compares nameservers with the Xenius ones. The domain counts as
// Xenius' when at least minXenius of its nameservers are (all of them when
// it has fewer; minXenius <= 0 means all of them).
func Classify(ns, xenius []string, minXenius int) *Result {
	set := map[string]bool{}
	for _, x := range xenius {
		set[config.NormalizeHost(x)] = true
	}
	r := &Result{}
	ours := 0
	seen := map[string]bool{}
	for _, n := range ns {
		n = config.NormalizeHost(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		r.Nameservers = append(r.Nameservers, n)
		if set[n] {
			ours++
		}
	}
	sort.Strings(r.Nameservers)
	need := len(r.Nameservers)
	if minXenius > 0 && minXenius < need {
		need = minXenius
	}
	r.IsXenius = ours > 0 && ours >= need
	r.Partial = ours > 0 && ours < len(r.Nameservers)
	return r
}
