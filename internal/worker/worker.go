// Package worker runs migration jobs off the queue in migration_jobs: one
// goroutine per job, at most Concurrency at once. A job walks the steps
// PROVISION → DATA → VERIFY → DNS and records where it is after every step,
// so a stopped worker, a failure or an operator's retry continues from that
// step. Every step can be run again without creating anything twice.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

type Worker struct {
	cfg   *config.Config
	st    *store.Store
	cp4   *cp4.Client
	pause atomic.Bool
	// autoDNS starts as migration.auto_dns, or as last set from the
	// dashboard (stored in migration_settings), which wins.
	autoDNS atomic.Bool
	// dryRun starts as migration.dry_run, or as last set from the
	// dashboard, which wins.
	dryRun atomic.Bool
	// autoMigratedMail starts as migration.auto_migrated_mail, or as last
	// set from the dashboard, which wins.
	autoMigratedMail atomic.Bool
	// autoRepair starts as migration.ai.auto, or as last set from the
	// dashboard, which wins.
	autoRepair atomic.Bool
	repairMu   sync.Mutex // the count of today's repair runs

	// mailScans are the cPanel servers whose mailboxes are being listed
	// right now (see mailscan.go).
	mailMu    sync.Mutex
	mailScans map[string]bool

	// diskScans are the cPanel servers whose account disk use is being
	// read right now (see diskscan.go).
	diskMu    sync.Mutex
	diskScans map[string]bool

	mu      sync.Mutex
	running map[int]context.CancelFunc
	// first holds jobs an operator retried one by one: they start before
	// the rest of the queue, and also while the queue is paused. Kept in
	// memory only: after a restart they wait in the queue as usual.
	first map[int]bool

	packageMu sync.Mutex
	packageID int

	newSiteMu sync.Mutex // the pace of new CP4 projects (newsite.go)
}

func New(cfg *config.Config, st *store.Store, c *cp4.Client) *Worker {
	w := &Worker{cfg: cfg, st: st, cp4: c, running: map[int]context.CancelFunc{}, first: map[int]bool{}}
	w.autoDNS.Store(cfg.Migration.AutoDNS)
	w.dryRun.Store(cfg.IsDryRun())
	if v, ok, err := st.Setting(settingDryRun); err != nil {
		log.Printf("worker: read dry run setting: %v (using the config file's %v)", err, cfg.IsDryRun())
	} else if ok {
		w.dryRun.Store(v == "1")
	}
	w.autoMigratedMail.Store(cfg.Migration.AutoMigratedMail)
	if v, ok, err := st.Setting(settingAutoMigratedMail); err == nil && ok {
		w.autoMigratedMail.Store(v == "1")
	}
	w.autoRepair.Store(cfg.Migration.AI.Auto)
	if v, ok, err := st.Setting(settingAutoRepair); err == nil && ok {
		w.autoRepair.Store(v == "1")
	}
	if v, ok, err := st.Setting(settingAutoDNS); err != nil {
		log.Printf("worker: read auto DNS setting: %v (using the config file's %v)", err, cfg.Migration.AutoDNS)
	} else if ok {
		w.autoDNS.Store(v == "1")
	}
	return w
}

const (
	settingAutoDNS = "auto_dns"
	settingDryRun  = "dry_run"
)

// DryRun reports whether jobs only run the read-only audit.
func (w *Worker) DryRun() bool { return w.dryRun.Load() }

// SetDryRun changes DryRun and stores it, so a restart keeps it.
func (w *Worker) SetDryRun(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if err := w.st.SetSetting(settingDryRun, v); err != nil {
		return err
	}
	w.dryRun.Store(on)
	log.Printf("worker: dry run turned %s", map[bool]string{true: "on", false: "off"}[on])
	return nil
}

// ForceDryRun turns dry run on for this process only, without storing it
// (the audit command).
func (w *Worker) ForceDryRun() { w.dryRun.Store(true) }

// AutoDNS reports whether verified jobs on Xenius nameservers get their DNS
// switched automatically.
func (w *Worker) AutoDNS() bool { return w.autoDNS.Load() }

// SetAutoDNS changes AutoDNS and stores it, so a restart keeps it.
func (w *Worker) SetAutoDNS(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if err := w.st.SetSetting(settingAutoDNS, v); err != nil {
		return err
	}
	w.autoDNS.Store(on)
	log.Printf("worker: auto DNS turned %s", map[bool]string{true: "on", false: "off"}[on])
	return nil
}

// Pause stops new jobs from starting; running ones finish their step chain.
// A job an operator retries on its own (RunFirst) still starts.
func (w *Worker) Pause()       { w.pause.Store(true) }
func (w *Worker) Resume()      { w.pause.Store(false) }
func (w *Worker) Paused() bool { return w.pause.Load() }
func (w *Worker) Running() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.running)
}

// Run takes jobs off the queue until ctx is done, then waits for the
// running ones to stop.
func (w *Worker) Run(ctx context.Context) {
	if n, err := w.st.RequeueInterrupted(); err != nil {
		log.Printf("worker: requeue interrupted jobs: %v", err)
	} else if n > 0 {
		log.Printf("worker: %d interrupted job(s) put back in the queue", n)
	}
	var wg sync.WaitGroup
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-tick.C:
		}
		for w.Running() < w.cfg.Migration.Concurrency {
			w.mu.Lock()
			exclude := map[int]bool{}
			for id := range w.running {
				exclude[id] = true
			}
			w.mu.Unlock()
			job, err := w.claimFirst(exclude)
			if err == nil && job == nil && !w.Paused() {
				job, err = w.st.Claim(exclude, !w.NextNewSite().IsZero())
			}
			if err != nil {
				log.Printf("worker: claim: %v", err)
				break
			}
			if job == nil {
				break
			}
			jctx, cancel := context.WithCancel(ctx)
			w.mu.Lock()
			w.running[job.ID] = cancel
			w.mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					w.mu.Lock()
					delete(w.running, job.ID)
					w.mu.Unlock()
					cancel()
				}()
				w.Process(jctx, job)
			}()
		}
	}
}

// RunFirst puts a job an operator retried at the front of the queue: it
// starts before the other queued jobs, and also while the queue is paused.
func (w *Worker) RunFirst(id int) {
	w.mu.Lock()
	w.first[id] = true
	w.mu.Unlock()
}

// claimFirst claims the lowest-numbered RunFirst job that is still queued.
// A job no longer queued (removed, finished, claimed) is forgotten; one the
// new-site pace holds back stays for the next round.
func (w *Worker) claimFirst(exclude map[int]bool) (*store.Job, error) {
	w.mu.Lock()
	ids := make([]int, 0, len(w.first))
	for id := range w.first {
		if !exclude[id] {
			ids = append(ids, id)
		}
	}
	w.mu.Unlock()
	sort.Ints(ids)
	noNewSite := !w.NextNewSite().IsZero()
	for _, id := range ids {
		job, queued, err := w.st.ClaimID(id, noNewSite)
		if err != nil {
			return nil, err
		}
		if job != nil || !queued {
			w.mu.Lock()
			delete(w.first, id)
			w.mu.Unlock()
		}
		if job != nil {
			return job, nil
		}
	}
	return nil, nil
}

// stepError is a failure with the code the dashboard groups it by.
type stepError struct {
	code string
	err  error
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func fail(code string, format string, a ...any) error {
	return &stepError{code: code, err: fmt.Errorf(format, a...)}
}

func codeOf(err error, fallback string) string {
	var se *stepError
	if errors.As(err, &se) {
		return se.code
	}
	return fallback
}

// stop ends a job's run without an error: it waits for someone (the
// operator, the customer moving DNS) in the status the step set.
var errStop = errors.New("stop")

// errRepair is what VERIFY returns instead of errStop when the AI repair is
// to look at the failed copy first: the job goes on with the REPAIR step.
var errRepair = errors.New("repair")

// jobLog writes to the job's event log and the process log.
type jobLog struct {
	st   *store.Store
	job  *store.Job
	step string
}

func (l *jobLog) add(level, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	log.Printf("job %d %s [%s] %s: %s", l.job.ID, l.job.Domain, l.step, level, msg)
	if err := l.st.AddEvent(l.job.ID, level, l.step, msg); err != nil {
		log.Printf("job %d: write event: %v", l.job.ID, err)
	}
}
func (l *jobLog) Info(f string, a ...any)  { l.add("info", f, a...) }
func (l *jobLog) Warn(f string, a ...any)  { l.add("warn", f, a...) }
func (l *jobLog) Error(f string, a ...any) { l.add("error", f, a...) }

var stepStatus = map[string]string{
	store.StepProvision: store.Provisioning,
	store.StepData:      store.MigratingData,
	store.StepVerify:    store.Verifying,
	store.StepDNS:       store.Verifying,
	store.StepRepair:    store.Repairing,
}

var nextStep = map[string]string{
	store.StepProvision: store.StepData,
	store.StepData:      store.StepVerify,
	store.StepVerify:    store.StepDNS,
	store.StepDNS:       store.StepDone,
	store.StepRepair:    store.StepVerify, // a repair is checked like any copy
}

// Process runs a claimed job from its next step until it finishes, fails or
// has to wait.
func (w *Worker) Process(ctx context.Context, job *store.Job) {
	if w.DryRun() {
		w.audit(ctx, job)
		return
	}
	job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
	if job.NextStep == "" || job.NextStep == store.StepDone || job.NextStep == store.StepDiscover {
		job.NextStep = store.StepProvision
	}
	for job.NextStep != store.StepDone {
		step := job.NextStep
		lg := &jobLog{st: w.st, job: job, step: step}
		job.Status = stepStatus[step]
		if err := w.st.Save(job); err != nil {
			lg.Error("save: %v", err)
			return
		}
		lg.Info("step started (attempt %d)", job.Attempts)
		started := time.Now()

		var err error
		switch step {
		case store.StepProvision:
			err = w.provision(ctx, job, lg)
		case store.StepData:
			err = w.migrateData(ctx, job, lg)
		case store.StepVerify:
			err = w.verify(ctx, job, lg)
		case store.StepDNS:
			err = w.dns(ctx, job, lg)
		case store.StepRepair:
			err = w.repair(ctx, job, lg)
		default:
			err = fail(store.CodeInvalidInput, "unknown step %q", step)
		}

		if errors.Is(err, errRepair) {
			lg.Info("verification failed: the AI repair looks at the copy before an operator has to")
			job.NextStep = store.StepRepair
			if serr := w.st.Save(job); serr != nil {
				lg.Error("save: %v", serr)
				return
			}
			continue
		}
		var wait *waitNewSite
		if errors.As(err, &wait) {
			lg.Info("no new CP4 website before %s: one every %s keeps xeniuscloud.be under Let's Encrypt's limit; back in the queue",
				wait.next.Local().Format("15:04"), w.newSiteEvery())
			job.Status = store.Queued
			job.Attempts-- // waiting is not an attempt
			if serr := w.st.Save(job); serr != nil {
				lg.Error("save: %v", serr)
			}
			return
		}
		if errors.Is(err, errStop) {
			lg.Info("waiting in %s", job.Status)
			if serr := w.st.Save(job); serr != nil {
				lg.Error("save: %v", serr)
			}
			return
		}
		if err != nil {
			if ctx.Err() != nil {
				// Shutting down: leave it for RequeueInterrupted.
				lg.Warn("interrupted: %v", err)
				return
			}
			job.Status = store.Failed
			job.FailedStep = step
			job.ErrorCode = codeOf(err, map[string]string{
				store.StepProvision: store.CodeProvision, store.StepData: store.CodeData,
				store.StepVerify: store.CodeVerifyHTTP, store.StepDNS: store.CodeDNS,
				store.StepRepair: store.CodeVerifyDiff,
			}[step])
			job.ErrorMessage = err.Error()
			lg.Error("%s", err)
			if serr := w.st.Save(job); serr != nil {
				lg.Error("save: %v", serr)
			}
			return
		}
		lg.Info("step done in %s", time.Since(started).Round(time.Second))
		job.NextStep = nextStep[step]
		if err := w.st.Save(job); err != nil {
			lg.Error("save: %v", err)
			return
		}
		if job.Status == store.DNSUpdated {
			w.NotifyMigrated(job.ID)
		}
	}
}
