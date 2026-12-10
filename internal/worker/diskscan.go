package worker

import (
	"context"
	"log"
	"time"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The disk scan asks every cPanel server for the disk quota and use of its
// accounts (one `whmapi1 listaccts` per server, which only reads) and
// keeps the answer in the migrator's own table. The dashboard adds it up
// for the accounts in the job list: the total, and what is still to
// migrate. It refreshes by itself, so it also runs in dry run.

const (
	diskScanTimeout = 2 * time.Minute
	diskRefresh     = 6 * time.Hour // a server's numbers are read again after this long
)

// DiskScanning reports which servers are being read right now.
func (w *Worker) DiskScanning() map[string]bool {
	w.diskMu.Lock()
	defer w.diskMu.Unlock()
	out := make(map[string]bool, len(w.diskScans))
	for k := range w.diskScans {
		out[k] = true
	}
	return out
}

// StartDiskScan reads the given servers in the background (all configured
// servers when none is given) and returns the ones a scan was started for;
// a server that is being read already, or is not configured, is left out.
func (w *Worker) StartDiskScan(servers []string) []string {
	if len(servers) == 0 {
		servers = w.MailServers()
	}
	var started []string
	w.diskMu.Lock()
	if w.diskScans == nil {
		w.diskScans = map[string]bool{}
	}
	for _, name := range servers {
		if _, ok := w.cfg.Migration.CPanelServers[name]; !ok || w.diskScans[name] {
			continue
		}
		w.diskScans[name] = true
		started = append(started, name)
	}
	w.diskMu.Unlock()

	for _, name := range started {
		go func(name string) {
			defer func() {
				w.diskMu.Lock()
				delete(w.diskScans, name)
				w.diskMu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(context.Background(), diskScanTimeout)
			defer cancel()
			scan := w.scanDisk(ctx, name)
			if err := w.st.SetDiskScan(name, scan); err != nil {
				log.Printf("disk scan %s: store the result: %v", name, err)
			}
			if scan.Error != "" {
				log.Printf("disk scan %s: %s", name, scan.Error)
			}
		}(name)
	}
	return started
}

// scanDisk reads one server's account list and stores it. A scan that
// fails leaves the previous numbers in place.
func (w *Worker) scanDisk(ctx context.Context, name string) store.DiskScan {
	scan := store.DiskScan{At: time.Now()}
	s := w.cfg.Migration.CPanelServers[name]
	h := remote.Host{Addr: s.Host, Port: s.Port, User: s.User, KeyFile: s.PrivateKey, KnownHosts: w.knownHosts(), Sudo: s.Sudo}
	out, err := h.Run(ctx, source.AccountsDiskCommand)
	if err != nil {
		scan.Error = err.Error()
		return scan
	}
	byUser, err := source.ParseAccountsDisk(out)
	if err != nil {
		scan.Error = err.Error()
		return scan
	}
	// The sites per account: a failure here leaves the counts unknown and
	// the disk numbers stored.
	var sites map[string]int
	if out, err := h.Run(ctx, source.AccountsSitesCommand); err != nil {
		log.Printf("disk scan %s: domain list: %v", name, err)
	} else if sites, err = source.ParseAccountSites(out); err != nil {
		log.Printf("disk scan %s: domain list: %v", name, err)
	}
	rows := make([]store.AccountDisk, 0, len(byUser))
	for user, u := range byUser {
		r := store.AccountDisk{CPanelUser: user, QuotaBytes: u.QuotaBytes, Unlimited: u.Unlimited, UsedBytes: u.UsedBytes}
		if sites != nil {
			n := sites[user]
			r.Sites = &n
		}
		rows = append(rows, r)
	}
	if err := w.st.ReplaceAccountDisk(name, rows, scan.At); err != nil {
		scan.Error = "store: " + err.Error()
		return scan
	}
	log.Printf("disk scan %s: quota and use of %d account(s) read", name, len(rows))
	return scan
}

// WatchDisk keeps the disk numbers fresh until ctx is done: shortly after
// the start and then every half hour it reads the servers whose numbers
// are older than diskRefresh, or were never read.
func (w *Worker) WatchDisk(ctx context.Context) {
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		var stale []string
		for _, name := range w.MailServers() {
			// Also after a reading that failed: its numbers are old or missing.
			if scan, ok, err := w.st.DiskScanOf(name); err != nil || !ok || scan.Error != "" || time.Since(scan.At) > diskRefresh {
				stale = append(stale, name)
			}
		}
		if len(stale) > 0 {
			w.StartDiskScan(stale)
		}
		timer.Reset(30 * time.Minute)
	}
}
