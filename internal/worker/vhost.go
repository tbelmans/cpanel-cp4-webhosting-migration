package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

// RemoveVirtualHost takes one of a job's virtual hosts (a phplegacy
// component PROVISION made for a folder with its own domains) out of CP4,
// for a domain that is not served there. The site is marked removed in the
// job, so PROVISION does not create it again and DNS and VERIFY leave its
// names alone. Its folder and files stay in the account. A write to CP4:
// refused in dry run and while the job runs.
func (w *Worker) RemoveVirtualHost(ctx context.Context, job *store.Job, componentID int, reason string) (*store.ReportSite, error) {
	if w.DryRun() {
		return nil, errors.New("dry run is on: nothing is removed from CP4")
	}
	switch job.Status {
	case store.Queued, store.Provisioning, store.MigratingData, store.Verifying, store.Repairing:
		return nil, fmt.Errorf("job %d is %s: wait until it stops", job.ID, job.Status)
	}
	t := &job.Target
	s, err := vhostSite(&t.Report, componentID)
	if err != nil {
		return nil, err
	}
	if t.AppID == 0 {
		return nil, fmt.Errorf("job %d has no CP4 project", job.ID)
	}
	comp, err := w.cp4.Component(ctx, t.AppID, componentID)
	switch {
	case cp4.IsNotFound(err):
		// Already gone in CP4: only the mark is missing.
	case err != nil:
		return nil, err
	default:
		if err := vhostMatches(comp, s); err != nil {
			return nil, err
		}
		if err := w.cp4.DeleteComponent(ctx, t.AppID, componentID); err != nil {
			return nil, fmt.Errorf("delete component %d: %w", componentID, err)
		}
	}
	note := "removed from CP4 on " + time.Now().Format("2006-01-02")
	if reason = strings.TrimSpace(reason); reason != "" {
		note += ": " + reason
	}
	s.Removed, s.ComponentID, s.Note = true, 0, note
	if err := w.st.Save(job); err != nil {
		return s, fmt.Errorf("component %d deleted, but the job could not be saved: %w", componentID, err)
	}
	_ = w.st.AddEvent(job.ID, "info", "OPERATOR", fmt.Sprintf("virtual host %d for %s (folder %s) %s; its folder stays",
		componentID, strings.Join(s.Domains, ", "), s.Dir, note))
	return s, nil
}

// vhostSite finds the job's virtual host with this component.
func vhostSite(r *store.Report, componentID int) (*store.ReportSite, error) {
	for i := range r.Sites {
		s := &r.Sites[i]
		if s.ComponentID != componentID || componentID == 0 {
			continue
		}
		if s.Main {
			return nil, fmt.Errorf("component %d is the website itself, not a virtual host", componentID)
		}
		return s, nil
	}
	return nil, fmt.Errorf("component %d is not one of this job's virtual hosts", componentID)
}

// vhostMatches checks that the CP4 component is the virtual host the job
// made for the site: a phplegacy component on the site's folder.
func vhostMatches(comp *cp4.Component, s *store.ReportSite) error {
	if comp.Type != "phplegacy" {
		return fmt.Errorf("component %d is a %s, not a phplegacy virtual host", comp.ID, comp.Type)
	}
	if got, want := strings.TrimSuffix(comp.Param("path"), "/"), "/"+s.Dir; got != want {
		return fmt.Errorf("component %d serves %s, not the site's folder %s", comp.ID, got, want)
	}
	return nil
}

// UnlinkedVirtualHosts lists the phplegacy components of the job's CP4
// project that have no URL: they serve nothing.
func (w *Worker) UnlinkedVirtualHosts(ctx context.Context, job *store.Job) ([]cp4.Component, error) {
	if job.Target.AppID == 0 {
		return nil, nil
	}
	comps, err := w.cp4.Components(ctx, job.Target.AppID)
	if err != nil {
		return nil, err
	}
	var out []cp4.Component
	for _, c := range comps {
		if c.Type != "phplegacy" {
			continue
		}
		urls, err := w.cp4.ComponentURLs(ctx, job.Target.AppID, c.ID)
		if err != nil {
			return out, fmt.Errorf("component %d: %w", c.ID, err)
		}
		if len(urls) == 0 {
			out = append(out, c)
		}
	}
	return out, nil
}

// RemoveUnlinkedVirtualHost deletes a phplegacy component of the job's
// project after checking, again, that it has no URL. One the job made is
// marked removed (RemoveVirtualHost); another is only deleted and logged.
func (w *Worker) RemoveUnlinkedVirtualHost(ctx context.Context, job *store.Job, comp cp4.Component) error {
	if w.DryRun() {
		return errors.New("dry run is on: nothing is removed from CP4")
	}
	t := &job.Target
	urls, err := w.cp4.ComponentURLs(ctx, t.AppID, comp.ID)
	if err != nil {
		return err
	}
	if len(urls) > 0 || comp.Type != "phplegacy" {
		return fmt.Errorf("component %d has %d URL(s) now: left alone", comp.ID, len(urls))
	}
	if _, err := vhostSite(&t.Report, comp.ID); err == nil {
		_, err = w.RemoveVirtualHost(ctx, job, comp.ID, "no URL linked")
		return err
	}
	switch job.Status {
	case store.Queued, store.Provisioning, store.MigratingData, store.Verifying, store.Repairing:
		return fmt.Errorf("job %d is %s: wait until it stops", job.ID, job.Status)
	}
	if err := w.cp4.DeleteComponent(ctx, t.AppID, comp.ID); err != nil {
		return fmt.Errorf("delete component %d: %w", comp.ID, err)
	}
	_ = w.st.AddEvent(job.ID, "info", "OPERATOR", fmt.Sprintf("virtual host %d %q (path %s) removed from CP4: no URL linked; its folder stays",
		comp.ID, comp.Name, comp.Param("path")))
	return nil
}
