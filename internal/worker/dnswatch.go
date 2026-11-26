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
// a certificate warning on CP4.
func (w *Worker) WatchDNS(ctx context.Context) {
	every := w.cfg.DNSWatchInterval()
	if every <= 0 {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		w.checkManualDNS(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// checkManualDNS is one round of WatchDNS. Dry run changes nothing, so it
// does not look either.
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
			w.checkCustomerDNS(ctx, job)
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
func (w *Worker) checkCustomerDNS(ctx context.Context, job *store.Job) {
	if job.TargetServerIP == "" {
		return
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
		return
	}
	w.enableHTTPS(ctx, job, func(string) []string { return resolvers }, 0, lg)
	if err := w.st.SaveTarget(job.ID, job.Target); err != nil {
		lg.Error("save: %v", err)
		return
	}
	var left []string
	for _, d := range pending {
		if !slices.Contains(t.Report.DNSSwitched, d) {
			left = append(left, d)
		}
	}
	if len(left) > 0 {
		lg.Info("still waiting for the customer: %s", strings.Join(left, ", "))
		return
	}
	done, err := w.st.MarkDNSDone(job.ID)
	if err != nil {
		lg.Error("mark DNS as updated: %v", err)
		return
	}
	if done {
		lg.Info("DNS changed by the customer; migration complete")
		w.NotifyMigrated(job.ID)
	}
}
