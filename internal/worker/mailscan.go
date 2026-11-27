package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The mailbox scan asks every cPanel server which mailboxes the accounts in
// the job list have: per mail domain the number of mailboxes, their quota
// and what they use. A domain counts only when its MX points at that
// server; mailboxes of a domain whose mail goes elsewhere are kept apart. It only reads on the servers (uapi Email
// list_pops_with_disk, one SSH session per server) and writes the result to
// the migrator's own table, so it also runs in dry run.

const mailScanTimeout = 15 * time.Minute

// MailServers are the configured cPanel servers, by name.
func (w *Worker) MailServers() []string {
	names := make([]string, 0, len(w.cfg.Migration.CPanelServers))
	for n := range w.cfg.Migration.CPanelServers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// MailScanning reports which servers are being scanned right now.
func (w *Worker) MailScanning() map[string]bool {
	w.mailMu.Lock()
	defer w.mailMu.Unlock()
	out := make(map[string]bool, len(w.mailScans))
	for k := range w.mailScans {
		out[k] = true
	}
	return out
}

// StartMailScan scans the given servers in the background, one session per
// server at the same time (all configured servers when none is given). It
// returns the servers a scan was started for; one that is being scanned
// already, or that is not configured, is left out.
func (w *Worker) StartMailScan(servers []string) []string {
	if len(servers) == 0 {
		servers = w.MailServers()
	}
	var started []string
	w.mailMu.Lock()
	if w.mailScans == nil {
		w.mailScans = map[string]bool{}
	}
	for _, name := range servers {
		if _, ok := w.cfg.Migration.CPanelServers[name]; !ok || w.mailScans[name] {
			continue
		}
		w.mailScans[name] = true
		started = append(started, name)
	}
	w.mailMu.Unlock()

	for _, name := range started {
		go func(name string) {
			defer func() {
				w.mailMu.Lock()
				delete(w.mailScans, name)
				w.mailMu.Unlock()
			}()
			// Not tied to the request that asked for it: the dashboard polls.
			ctx, cancel := context.WithTimeout(context.Background(), mailScanTimeout)
			defer cancel()
			scan := w.scanMail(ctx, name)
			if err := w.st.SetMailScan(name, scan); err != nil {
				log.Printf("mail scan %s: store the result: %v", name, err)
			}
			if scan.Error != "" {
				log.Printf("mail scan %s: %s", name, scan.Error)
			}
		}(name)
	}
	return started
}

// scanMail lists the mailboxes of one server's accounts and stores them.
// A scan that fails leaves the previous result in place.
func (w *Worker) scanMail(ctx context.Context, name string) store.MailScan {
	scan := store.MailScan{At: time.Now()}
	fail := func(format string, a ...any) store.MailScan {
		scan.Error = fmt.Sprintf(format, a...)
		return scan
	}
	s := w.cfg.Migration.CPanelServers[name]
	users, err := w.st.CPanelUsers(name)
	if err != nil {
		return fail("read the accounts: %v", err)
	}
	stdin, skipped := source.MailboxUsers(users)
	scan.Checked = len(users) - len(skipped)
	if scan.Checked == 0 {
		// No accounts on this server in the job list: an empty result.
		if err := w.st.ReplaceMailDomains(name, nil, scan.At); err != nil {
			return fail("store: %v", err)
		}
		return scan
	}
	h := remote.Host{Addr: s.Host, Port: s.Port, User: s.User, KeyFile: s.PrivateKey, KnownHosts: w.knownHosts(), Sudo: s.Sudo}
	started := time.Now()
	out, err := h.RunInput(ctx, source.MailboxesCommand, strings.NewReader(stdin))
	if err != nil {
		return fail("%v", err)
	}
	byUser, _ := source.ParseMailboxes(out)
	scan.Failed = scan.Checked - len(byUser) // unreadable answers, and users the server printed no line for
	if len(byUser) == 0 {
		return fail("the server answered for none of the %d accounts", scan.Checked)
	}
	var rows []store.MailDomainRow
	var names []string
	for user, domains := range byUser {
		for _, d := range domains {
			rows = append(rows, store.MailDomainRow{
				CPanelUser: user, Domain: d.Domain, Mailboxes: d.Mailboxes, Suspended: d.Suspended,
				Unlimited: d.Unlimited, QuotaBytes: d.QuotaBytes, UsedBytes: d.UsedBytes,
			})
			names = append(names, d.Domain)
		}
	}
	// A domain is only on the list when its mail is delivered to this
	// server: mailboxes of a domain whose MX points elsewhere are left over
	// from before the customer moved their mail.
	addrs := serverAddrs(append(source.ParseServerAddrs(out), resolve(ctx, s.Host, w.cfg.Migration.Resolvers)...), s.Host)
	mx := checkMX(ctx, names, addrs, w.cfg.Migration.Resolvers)
	mailboxes, elsewhere := 0, 0
	for i := range rows {
		r := mx[rows[i].Domain]
		rows[i].MXHere, rows[i].MX = r.here, r.text
		if r.here {
			mailboxes += rows[i].Mailboxes
		} else {
			elsewhere++
		}
	}
	if err := w.st.ReplaceMailDomains(name, rows, scan.At); err != nil {
		return fail("store: %v", err)
	}
	log.Printf("mail scan %s: %d account(s) asked in %s, %d mail domain(s) with %d mailbox(es) on this server, %d domain(s) with their MX elsewhere left out, %d account(s) without an answer",
		name, scan.Checked, time.Since(started).Round(time.Second), len(rows)-elsewhere, mailboxes, elsewhere, scan.Failed)
	return scan
}

// ---- is a domain's mail delivered to this server? ----------------------------

// serverAddrs parses a server's own addresses (what it reports itself, what
// its name in the config resolves to, and that name when it is an address).
func serverAddrs(texts []string, host string) []netip.Addr {
	var out []netip.Addr
	for _, t := range append(texts, host) {
		if a, err := netip.ParseAddr(strings.TrimSpace(t)); err == nil && !a.IsLoopback() && !slices.Contains(out, a.Unmap()) {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// bestMX returns the hosts a domain's mail is delivered to first: its MX
// records with the best (lowest) preference, or the domain itself when it
// has none (mail then goes to its address record).
func bestMX(records []*net.MX, domain string) []string {
	if len(records) == 0 {
		return []string{domain}
	}
	best := records[0].Pref
	for _, r := range records {
		best = min(best, r.Pref)
	}
	var hosts []string
	for _, r := range records {
		if h := strings.ToLower(strings.TrimSuffix(r.Host, ".")); r.Pref == best && h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// anyOf reports whether one of the addresses is one of the server's.
func anyOf(addrs []string, server []netip.Addr) bool {
	for _, t := range addrs {
		if a, err := netip.ParseAddr(t); err == nil && slices.Contains(server, a.Unmap()) {
			return true
		}
	}
	return false
}

// lookupMX asks the DNS servers for a domain's MX records, all at once, and
// takes the first answer. none is true when the domain has no MX records
// (or does not exist); err is set when no DNS server gave a usable answer.
func lookupMX(ctx context.Context, domain string, servers []string) (records []*net.MX, none bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	type answer struct {
		mx  []*net.MX
		err error
	}
	found := make(chan answer, len(servers))
	for _, srv := range servers {
		go func() {
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, srv)
			}}
			mx, err := r.LookupMX(ctx, domain)
			found <- answer{mx, err}
		}()
	}
	notFound := false
	for range servers {
		a := <-found
		if len(a.mx) > 0 {
			return a.mx, false, nil
		}
		var de *net.DNSError
		if a.err == nil || (errors.As(a.err, &de) && de.IsNotFound) {
			notFound = true
		} else {
			err = a.err
		}
	}
	if notFound {
		return nil, true, nil
	}
	if err == nil {
		err = errors.New("no DNS server is configured (migration.resolvers)")
	}
	return nil, false, err
}

type mxResult struct {
	here bool
	text string // where the mail goes, for a person
}

// checkMX finds out for every domain whether its mail is delivered to the
// server with these addresses. A domain whose MX could not be looked up
// stays on the list: only a domain that is known to point elsewhere is
// left out.
func checkMX(ctx context.Context, domains []string, server []netip.Addr, resolvers []string) map[string]mxResult {
	out := make(map[string]mxResult, len(domains))
	var mu sync.Mutex
	hostAddrs := map[string][]string{} // MX hosts are shared by many domains
	addrsOf := func(host string) []string {
		mu.Lock()
		a, ok := hostAddrs[host]
		mu.Unlock()
		if !ok {
			a = resolve(ctx, host, resolvers)
			mu.Lock()
			hostAddrs[host] = a
			mu.Unlock()
		}
		return a
	}
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, d := range domains {
		mu.Lock()
		_, done := out[d]
		if !done {
			out[d] = mxResult{here: true}
		}
		mu.Unlock()
		if done {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(domain string) {
			defer func() { <-sem; wg.Done() }()
			res := mxResult{}
			records, none, err := lookupMX(ctx, domain, resolvers)
			switch {
			case err != nil:
				res = mxResult{here: true, text: "MX not checked: " + err.Error()}
			case len(server) == 0:
				res = mxResult{here: true, text: "MX not checked: the server's addresses are not known"}
			default:
				var parts []string
				for _, h := range bestMX(records, domain) {
					a := addrsOf(h)
					if anyOf(a, server) {
						res.here = true
					}
					if len(a) == 0 {
						parts = append(parts, h+" (does not resolve)")
					} else {
						parts = append(parts, h+" ("+strings.Join(a, ", ")+")")
					}
				}
				res.text = strings.Join(parts, "; ")
				if none {
					res.text = "no MX record, so its own address: " + res.text
				}
			}
			mu.Lock()
			out[domain] = res
			mu.Unlock()
		}(d)
	}
	wg.Wait()
	return out
}
