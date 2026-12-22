package worker

// The mail delivery watch: every DNS watch round, the domains of every
// account whose website went to CP4 (DNS_UPDATED, or waiting for the
// customer's DNS) are looked up in public DNS, to see that their
// mail can still be delivered. A website change can take mail along: cPanel
// zones often have "MX example.be." and "mail CNAME example.be.", and once
// the apex points at a CP4 web server, mail goes to a server that takes
// none. Whoever changed the record (the DNS step, an operator, the
// customer), it shows up here: as an error in the job's log and a
// follow-up, which goes away by itself once the records are right again.

import (
	"context"
	"fmt"
	"log"
	"net"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/xenius/cpanel-migration/internal/store"
)

// deliveryPrefix starts the follow-ups of the mail delivery watch:
// "Mail delivery: example.be: …".
const deliveryPrefix = "Mail delivery: "

// deliveryLookups is how many domains are looked up at once.
const deliveryLookups = 8

// deliveryProblems says what keeps a domain's mail from being delivered:
// records are its MX records (none: it has none), addrsOf resolves a host
// (nil when it has no address), web are the addresses of the CP4 web
// servers. A domain without MX is only looked at when it takes mail
// (takesMail: it has mail on cPanel or a mail move): a site's subdomain
// has no MX and never took mail. A null MX ("MX 0 .") says the domain
// takes none.
func deliveryProblems(domain string, records []*net.MX, none, takesMail bool, addrsOf func(string) []string, web map[string]bool) []string {
	onWeb := func(addrs []string) string {
		for _, a := range addrs {
			if web[a] {
				return a
			}
		}
		return ""
	}
	var out []string
	switch {
	case none:
		if !takesMail {
			break
		}
		if a := onWeb(addrsOf(domain)); a != "" {
			out = append(out, fmt.Sprintf("it has no MX record, so its mail goes to its own address %s: a CP4 web server, which takes no mail", a))
		}
	case len(records) == 1 && strings.TrimSuffix(records[0].Host, ".") == "":
		// Null MX: the domain says it takes no mail.
	default:
		sorted := slices.Clone(records)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Pref < sorted[j].Pref })
		var hosts, unresolved []string
		for _, r := range sorted {
			h := strings.ToLower(strings.TrimSuffix(r.Host, "."))
			if h == "" || slices.Contains(hosts, h) {
				continue
			}
			hosts = append(hosts, h)
			addrs := addrsOf(h)
			if len(addrs) == 0 {
				unresolved = append(unresolved, h)
				continue
			}
			if a := onWeb(addrs); a != "" {
				out = append(out, fmt.Sprintf("MX %s (preference %d) leads to %s, a CP4 web server, which takes no mail", h, r.Pref, a))
			}
		}
		if len(hosts) > 0 && len(unresolved) == len(hosts) {
			out = append(out, fmt.Sprintf("none of its MX hosts (%s) has an address: its mail cannot be delivered", strings.Join(unresolved, ", ")))
		}
	}
	if a := onWeb(addrsOf("mail." + domain)); a != "" {
		out = append(out, fmt.Sprintf("mail.%s leads to %s, a CP4 web server: mail apps set up with it cannot connect", domain, a))
	}
	return out
}

// deliveryDomains are the domains of a job whose mail is looked at: the
// names its sites serve (without www.) and its mail domains, which are
// also returned on their own.
func (w *Worker) deliveryDomains(job *store.Job) (all []string, mailDomains map[string]bool) {
	mailDomains = map[string]bool{}
	norm := func(d string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), ".")) }
	add := func(d string) {
		if d = norm(d); d != "" && !strings.HasPrefix(d, "www.") && !strings.HasPrefix(d, "*.") && !slices.Contains(all, d) {
			all = append(all, d)
		}
	}
	add(job.Domain)
	for _, d := range job.Target.Report.Domains() {
		add(d)
	}
	if ds, err := w.st.AccountMailDomains(job.SourceServer, job.CPanelUser); err == nil {
		for _, d := range ds {
			add(d)
			mailDomains[norm(d)] = true
		}
	}
	if sws, err := w.st.MailSwitches(job.ID); err == nil {
		for _, s := range sws {
			add(s.Domain)
			mailDomains[norm(s.Domain)] = true
		}
	}
	return all, mailDomains
}

// checkMailDelivery is the mail delivery part of a DNS watch round. Dry run
// changes nothing, so it does not look either.
func (w *Worker) checkMailDelivery(ctx context.Context) {
	if w.DryRun() {
		return
	}
	var jobs []*store.Job
	for offset := 0; ; offset += 200 {
		page, _, err := w.st.List(store.Filter{Limit: 200, Offset: offset})
		if err != nil {
			log.Printf("mail delivery watch: %v", err)
			return
		}
		jobs = append(jobs, page...)
		if len(page) < 200 {
			break
		}
	}
	// The CP4 web servers are the servers the accounts went to; the new mail
	// servers are never one of them.
	web := map[string]bool{}
	for _, j := range jobs {
		if j.TargetServerIP != "" {
			web[j.TargetServerIP] = true
		}
	}
	for _, a := range w.newMXAddrs(ctx) {
		delete(web, a)
	}
	if len(web) == 0 {
		return
	}
	sem := make(chan struct{}, deliveryLookups)
	var wg sync.WaitGroup
	for _, job := range jobs {
		// Only accounts the worker is done with: their target report is
		// saved here, and a running step saves its own.
		if job.TargetServerIP == "" || (job.Status != store.DNSUpdated && job.Status != store.DNSManualRequired) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			w.checkJobDelivery(ctx, job, web)
		}()
	}
	wg.Wait()
}

// checkJobDelivery looks at the mail delivery of one job's domains and
// keeps its follow-ups in step: a new problem is logged as an error, one
// that is gone as fixed. A domain DNS gave no answer for keeps what it had.
func (w *Worker) checkJobDelivery(ctx context.Context, job *store.Job, web map[string]bool) {
	resolvers := w.cfg.Migration.Resolvers
	addrsOf := func(h string) []string {
		addrs := resolve(ctx, h, resolvers)
		if len(addrs) == 0 {
			addrs = resolve(ctx, h, resolvers) // once more: a lost answer is no missing host
		}
		return addrs
	}
	r := &job.Target.Report
	lg := &jobLog{st: w.st, job: job, step: store.StepDNS}
	changed := false
	domains, mailDomains := w.deliveryDomains(job)
	for _, d := range domains {
		if ctx.Err() != nil {
			return
		}
		records, none, err := lookupMX(ctx, d, resolvers)
		if err != nil {
			continue
		}
		var now []string
		for _, p := range deliveryProblems(d, records, none, mailDomains[d], addrsOf, web) {
			now = append(now, deliveryPrefix+d+": "+p)
		}
		prefix := deliveryPrefix + d + ": "
		for _, f := range now {
			if !slices.Contains(r.FollowUps, f) {
				r.AddFollowUp(f)
				lg.Error("mail of %s cannot be delivered: %s", d, strings.TrimPrefix(f, prefix))
				changed = true
			}
		}
		before := len(r.FollowUps)
		r.FollowUps = slices.DeleteFunc(r.FollowUps, func(f string) bool {
			return strings.HasPrefix(f, prefix) && !slices.Contains(now, f)
		})
		if len(r.FollowUps) < before {
			if len(now) == 0 {
				lg.Info("mail of %s can be delivered again", d)
			}
			changed = true
		}
	}
	if changed {
		if err := w.st.SaveTarget(job.ID, job.Target); err != nil {
			lg.Error("save: %v", err)
		}
	}
}
