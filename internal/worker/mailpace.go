package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/dnscheck"
)

// The switches are paced. CP4 publishes a changed zone to the Xenius
// nameservers through a queue, and a run of switches (each changes some
// fifteen records) can put it an hour behind. Mail for a domain whose
// switch is not published yet still arrives on cPanel, so:
//   - cPanel keeps delivering a switched domain's mail locally until every
//     Xenius nameserver serves its new MX (ensureRouted); the catch-ups copy
//     what arrives there meanwhile;
//   - the next account's switch waits until the switches before it are
//     served, and at least MailDNS.Gap() after the last one (switchGate).

// pendingSince is how far back switchGate looks for switches not served yet.
const pendingSince = 24 * time.Hour

// minRouteGrace is the least time between the nameservers serving a
// domain's new MX and cPanel delivering its mail remotely.
const minRouteGrace = 10 * time.Minute

// servedSince remembers when the new MX of a switched domain (job:domain)
// was first seen served. Lost on a restart, which only restarts the wait.
var servedSince sync.Map

// routeGrace is how long resolvers may still give out the domain's old
// MX: its longest TTL in the snapshot (the zone's 300 s in CP4, often
// 14400 s in a cPanel zone), at least minRouteGrace.
func routeGrace(sw *store.MailSwitch) time.Duration {
	g := minRouteGrace
	var snap []cp4.Record
	if json.Unmarshal(sw.Snapshot, &snap) == nil {
		for _, r := range snap {
			if r.Type == "MX" && time.Duration(r.TTL)*time.Second > g {
				g = time.Duration(r.TTL) * time.Second
			}
		}
	}
	return g
}

// mxServed asks each nameserver the domain is delegated to (looked up
// now; the ones stored at the switch when that fails) for its MX, with no
// resolver cache in between, and says whether each of them lists every MX
// host of the switch; why tells the first that does not. Only the
// delegated ones count: other nameservers (the old hostedby cluster) can
// hold a stale copy of the zone that nobody asks.
func (w *Worker) mxServed(ctx context.Context, domain string, stored []string) (ok bool, why string) {
	want := w.cfg.Migration.MailDNS.MX
	nss := stored
	if r, err := dnscheck.Lookup(ctx, domain, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin); err == nil && len(r.Nameservers) > 0 {
		nss = r.Nameservers
	}
	if len(nss) == 0 {
		return false, "its nameservers are not known"
	}
	answered, unreachable := 0, ""
	for _, ns := range nss {
		records, _, err := lookupMX(ctx, domain, []string{net.JoinHostPort(ns, "53")})
		if err != nil {
			if nsUnreachable(err) {
				// Not an answer: this host cannot reach that nameserver
				// (ns4.hostedby.eu from cloud1, 2026-12-21). The others decide.
				unreachable = ns
				continue
			}
			return false, fmt.Sprintf("%s gives no MX: %v", ns, err)
		}
		if missing := missingMX(records, want); missing != "" {
			return false, fmt.Sprintf("%s does not list %s yet", ns, missing)
		}
		answered++
	}
	if answered == 0 {
		return false, fmt.Sprintf("none of its nameservers could be reached (%s)", unreachable)
	}
	return true, ""
}

// nsUnreachable reports whether a lookup failed because the nameserver
// could not be reached (timeout, unreachable, refused connection), as
// opposed to an answer without the records.
func nsUnreachable(err error) bool {
	var de *net.DNSError
	if errors.As(err, &de) && (de.IsTimeout || de.IsNotFound) {
		return de.IsTimeout
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "i/o timeout") || strings.Contains(msg, "unreachable") || strings.Contains(msg, "connection refused")
}

// missingMX is the first of the wanted MX hosts that records lacks, or "".
func missingMX(records []*net.MX, want []config.MXHost) string {
	have := map[string]bool{}
	for _, r := range records {
		have[config.NormalizeHost(r.Host)] = true
	}
	for _, m := range want {
		if h := config.NormalizeHost(m.Host); !have[h] {
			return h
		}
	}
	return ""
}

// switchGate says why the next account cannot switch yet ("" when it can).
func (w *Worker) switchGate(ctx context.Context, now time.Time) string {
	if gap := w.cfg.Migration.MailDNS.Gap(); gap > 0 {
		if last, err := w.st.LastXeniusSwitch(); err != nil {
			return "read the last switch: " + err.Error()
		} else if last != nil && now.Sub(*last) < gap {
			return fmt.Sprintf("the switches are paced: at least %s between two accounts", gap)
		}
	}
	pending, err := w.st.SwitchesNotRouted(now.Add(-pendingSince))
	if err != nil {
		return "read the switches not served yet: " + err.Error()
	}
	for _, p := range pending {
		if ok, why := w.mxServed(ctx, p.Domain, p.Nameservers); !ok {
			return fmt.Sprintf("the Xenius nameservers do not serve the new MX of %s yet (switched %s; %s): the next switch waits until CP4 has published it",
				p.Domain, p.SwitchedAt.Local().Format("15:04"), why)
		}
	}
	return ""
}
