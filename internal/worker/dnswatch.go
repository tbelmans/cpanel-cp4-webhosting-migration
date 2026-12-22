package worker

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/store"
)

// WatchDNS looks, every migration.dns_watch_interval, at the accounts that
// wait for the customer to change DNS (DNS_MANUAL_REQUIRED), until ctx is
// done. Customers are told they need not report back, so nobody else
// would notice the change — and without a certificate the site then shows
// a certificate warning on CP4. Each round also checks that the mail of the
// migrated accounts can still be delivered (maildeliver.go).
func (w *Worker) WatchDNS(ctx context.Context) {
	every := w.cfg.DNSWatchInterval()
	if every <= 0 {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		w.checkManualDNS(ctx)
		w.retryHTTPS(ctx)
		w.checkMailDelivery(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// checkManualDNS is one round of WatchDNS: the accounts whose customer
// changed DNS are completed, the others get the DNS instructions mail and
// its reminders (dnsmail.go). Dry run changes nothing, so it does not look
// either.
func (w *Worker) checkManualDNS(ctx context.Context) {
	if w.DryRun() {
		return
	}
	for offset := 0; ; offset += 200 {
		jobs, _, err := w.st.List(store.Filter{Statuses: []string{store.DNSManualRequired}, Limit: 200, Offset: offset})
		if err != nil {
			log.Printf("dns watch: %v", err)
			return
		}
		for _, job := range jobs {
			if ctx.Err() != nil {
				return
			}
			if !w.checkCustomerDNS(ctx, job) {
				w.remindCustomerDNS(ctx, job, time.Now())
			}
		}
		if len(jobs) < 200 {
			return
		}
	}
}

// checkCustomerDNS sees which of a job's domains the customer has pointed
// at the CP4 server since the last look. Those get their certificate, and
// once no domain is left the job is complete. A domain counts only when
// every address it has is the CP4 server's: one behind a proxy (Cloudflare)
// never does, and is for the operator's "DNS done".
//
// Only the target report is saved, and the status is changed with a
// guarded update: an operator may act on the job at the same moment.
// done reports whether the job no longer waits for the customer.
func (w *Worker) checkCustomerDNS(ctx context.Context, job *store.Job) (done bool) {
	if job.TargetServerIP == "" {
		return false
	}
	t := &job.Target
	domains := t.Report.Domains()
	if len(domains) == 0 {
		domains = []string{job.Domain}
	}
	var pending []string
	for _, d := range domains {
		if !slices.Contains(t.Report.DNSSwitched, d) && !slices.Contains(pending, d) {
			pending = append(pending, d)
		}
	}
	resolvers := w.cfg.Migration.Resolvers
	var ips []string
	lg := &jobLog{st: w.st, job: job, step: store.StepDNS}
	changed := false
	for _, d := range pending {
		// The cheap question first: no CP4 call for a job nothing happened to.
		if !slices.Contains(resolve(ctx, d, resolvers), job.TargetServerIP) {
			continue
		}
		if ips == nil {
			ips = w.targetIPs(ctx, job)
		}
		if !pointsAt(ctx, d, resolvers, ips) {
			before := len(t.Report.FollowUps)
			t.Report.AddFollowUp(fmt.Sprintf("%s points at %s but also at another address (an AAAA record left on the old server?): the customer has to remove it", d, job.TargetServerIP))
			if len(t.Report.FollowUps) > before {
				lg.Warn("%s points at %s but also at another address: not counted as switched", d, job.TargetServerIP)
				changed = true
			}
			continue
		}
		t.Report.MarkSwitched(d)
		lg.Info("%s now points at %s: the customer changed DNS", d, job.TargetServerIP)
		changed = true
	}
	if !changed {
		return false
	}
	w.enableHTTPS(ctx, job, func(string) []string { return resolvers }, 0, lg)
	if err := w.st.SaveTarget(job.ID, job.Target); err != nil {
		lg.Error("save: %v", err)
		return true // not mailed on a report that could not be saved
	}
	var left []string
	for _, d := range pending {
		if !slices.Contains(t.Report.DNSSwitched, d) {
			left = append(left, d)
		}
	}
	if len(left) > 0 {
		lg.Info("still waiting for the customer: %s", strings.Join(left, ", "))
		return false
	}
	marked, err := w.st.MarkDNSDone(job.ID)
	if err != nil {
		lg.Error("mark DNS as updated: %v", err)
		return true
	}
	if marked {
		lg.Info("DNS changed by the customer; migration complete")
		w.NotifyMigrated(job.ID)
	}
	return true
}

const (
	// httpsRetryEvery is how often a name without a certificate is tried
	// again, httpsRetryFor how long (Let's Encrypt allows a few failures
	// per name per hour).
	httpsRetryEvery = 30 * time.Minute
	httpsRetryFor   = 7 * 24 * time.Hour
)

// httpsDue says whether a job's names without a certificate are tried
// again now.
func httpsDue(r store.Report, now time.Time) bool {
	if len(r.NoHTTPS) == 0 {
		return false
	}
	if r.HTTPSSince != nil && now.Sub(*r.HTTPSSince) > httpsRetryFor {
		return false
	}
	return r.HTTPSTriedAt == nil || now.Sub(*r.HTTPSTriedAt) >= httpsRetryEvery
}

// adoptLegacyNoHTTPS turns the follow-ups of accounts migrated before
// NoHTTPS existed ("No certificate for a.be, www.a.be (why): …") into
// names to try again. The old follow-up goes; a try adds the new one.
func adoptLegacyNoHTTPS(r *store.Report, now time.Time) {
	if len(r.NoHTTPS) > 0 {
		return
	}
	var keep []string
	for _, f := range r.FollowUps {
		rest, ok := strings.CutPrefix(f, "No certificate for ")
		names, _, found := strings.Cut(rest, " (")
		if !ok || !found || strings.HasPrefix(rest, names+" yet") {
			keep = append(keep, f)
			continue
		}
		for _, h := range strings.Split(names, ", ") {
			if h = strings.ToLower(strings.TrimSpace(h)); h != "" && !strings.ContainsAny(h, " /") {
				r.SetNoHTTPS(h, true, now)
			}
		}
	}
	if len(r.NoHTTPS) > 0 {
		r.FollowUps = keep
	}
}

// retryHTTPS is the other half of a WatchDNS round: the migrated accounts
// whose certificate could not be issued get another try, and once every
// name has HTTPS the "migration finished" mail that waited goes out.
func (w *Worker) retryHTTPS(ctx context.Context) {
	if w.DryRun() {
		return
	}
	now := time.Now()
	for offset := 0; ; offset += 200 {
		jobs, _, err := w.st.List(store.Filter{Statuses: []string{store.DNSUpdated, store.DNSManualRequired}, Limit: 200, Offset: offset})
		if err != nil {
			log.Printf("https retry: %v", err)
			return
		}
		for _, job := range jobs {
			if ctx.Err() != nil {
				return
			}
			adoptLegacyNoHTTPS(&job.Target.Report, now)
			if !httpsDue(job.Target.Report, now) {
				continue
			}
			lg := &jobLog{st: w.st, job: job, step: store.StepDNS}
			before := slices.Clone(job.Target.Report.NoHTTPS)
			lg.Info("certificate tried again for %s", strings.Join(before, ", "))
			w.enableHTTPS(ctx, job, func(string) []string { return w.cfg.Migration.Resolvers }, 0, lg)
			if err := w.st.SaveTarget(job.ID, job.Target); err != nil {
				lg.Error("save: %v", err)
				continue
			}
			if left := job.Target.Report.NoHTTPS; len(left) == 0 {
				lg.Info("HTTPS is on for every name now")
				if job.Status == store.DNSUpdated {
					w.NotifyMigrated(job.ID)
				}
			} else if job.Target.Report.HTTPSSince != nil && now.Sub(*job.Target.Report.HTTPSSince) > httpsRetryFor-httpsRetryEvery {
				lg.Warn("still no certificate for %s after %s: no more tries; request one in CP4 and send the \"migration finished\" mail by hand", strings.Join(left, ", "), httpsRetryFor)
			}
		}
		if len(jobs) < 200 {
			return
		}
	}
}
