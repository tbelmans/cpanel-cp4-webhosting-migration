package worker

import (
	"fmt"
	"log"
	"time"
)

// CP4 gives every website it builds a preview address under xeniuscloud.be
// with a Let's Encrypt certificate of its own. Let's Encrypt issues 50
// certificates per registered domain per 7 days and refills that at one
// per 202 minutes, so a batch of migrations used it up and later previews
// got none. The worker therefore builds at most one new CP4 project per
// migration.new_site_every_minutes; jobs that already have their project
// are not held back.

const settingLastNewSite = "last_new_site_at"

// waitNewSite sends a job back to the queue until next.
type waitNewSite struct{ next time.Time }

func (e *waitNewSite) Error() string {
	return fmt.Sprintf("no new CP4 website before %s (Let's Encrypt limit for xeniuscloud.be)", e.next.Format(time.RFC3339))
}

func (w *Worker) newSiteEvery() time.Duration {
	return time.Duration(w.cfg.Migration.NewSiteEveryMinutes) * time.Minute
}

// lastNewSite is when the last project was built: recorded by takeNewSite,
// else the newest "building project" log line.
func (w *Worker) lastNewSite() time.Time {
	if v, ok, err := w.st.Setting(settingLastNewSite); err == nil && ok {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t
		}
	}
	t, err := w.st.LastEventLike("building project %")
	if err != nil {
		log.Printf("worker: last new project: %v", err)
		return time.Now() // unknown: wait a full interval rather than risk the limit
	}
	return t
}

// NextNewSite is when the next new CP4 project may be built, zero when it
// may be built now or there is no limit.
func (w *Worker) NextNewSite() time.Time {
	every := w.newSiteEvery()
	if every <= 0 {
		return time.Time{}
	}
	return nextNewSite(w.lastNewSite(), every, time.Now())
}

// nextNewSite is last+every when that is still ahead of now, else zero.
func nextNewSite(last time.Time, every time.Duration, now time.Time) time.Time {
	if every <= 0 || last.IsZero() {
		return time.Time{}
	}
	if next := last.Add(every); next.After(now) {
		return next
	}
	return time.Time{}
}

// takeNewSite claims the slot for one new project. When it is not due yet,
// or the claim cannot be recorded, it returns false and when to try again.
func (w *Worker) takeNewSite() (time.Time, bool) {
	w.newSiteMu.Lock()
	defer w.newSiteMu.Unlock()
	if next := w.NextNewSite(); !next.IsZero() {
		return next, false
	}
	if w.newSiteEvery() <= 0 {
		return time.Time{}, true
	}
	if err := w.st.SetSetting(settingLastNewSite, time.Now().UTC().Format(time.RFC3339)); err != nil {
		log.Printf("worker: record new project time: %v", err)
		return time.Now().Add(time.Minute), false
	}
	return time.Time{}, true
}
