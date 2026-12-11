package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/worker"
)

// removeVhost deletes one of a job's virtual hosts in CP4 and marks the
// site removed in the job (worker.RemoveVirtualHost).
func removeVhost(ctx context.Context, cfg *config.Config, st *store.Store, client *cp4.Client, jobID, componentID int, reason string) error {
	if jobID <= 0 || componentID <= 0 {
		return fmt.Errorf("remove-vhost needs -job and -component")
	}
	job, err := st.Get(jobID)
	if err != nil {
		return err
	}
	s, err := worker.New(cfg, st, client).RemoveVirtualHost(ctx, job, componentID, reason)
	if err != nil {
		return fmt.Errorf("job %d %s, component %d: %w", job.ID, job.Domain, componentID, err)
	}
	fmt.Printf("%d\t%s\tcomponent %d\t%s\t%v\t%s\n", job.ID, job.Domain, componentID, s.Dir, s.Domains, s.Note)
	return nil
}

// unlinkedVhosts lists, over every job with a CP4 project, the phplegacy
// components without a URL; with remove it deletes them.
func unlinkedVhosts(ctx context.Context, cfg *config.Config, st *store.Store, client *cp4.Client, remove bool, onlyJob int, skip map[int]bool) error {
	wk := worker.New(cfg, st, client)
	if remove && wk.DryRun() {
		return fmt.Errorf("dry run is on: nothing is removed from CP4")
	}
	var jobs []*store.Job
	for off := 0; ; off += 1000 {
		page, _, err := st.List(store.Filter{Limit: 1000, Offset: off})
		if err != nil {
			return err
		}
		jobs = append(jobs, page...)
		if len(page) < 1000 {
			break
		}
	}
	seen := map[int]bool{} // one project can belong to several jobs
	var projects, found, removed, failed int
	for _, job := range jobs {
		if job.Target.AppID == 0 || seen[job.Target.AppID] || (onlyJob > 0 && job.ID != onlyJob) || skip[job.ID] {
			continue
		}
		seen[job.Target.AppID] = true
		projects++
		comps, err := wk.UnlinkedVirtualHosts(ctx, job)
		if err != nil {
			failed++
			fmt.Printf("%d\t%s\tproject %d\terror: %v\n", job.ID, job.Domain, job.Target.AppID, err)
		}
		for _, c := range comps {
			found++
			state := "no URL"
			if remove {
				if err := wk.RemoveUnlinkedVirtualHost(ctx, job, c); err != nil {
					failed++
					state = "error: " + err.Error()
				} else {
					removed++
					state = "removed"
				}
			}
			fmt.Printf("%d\t%s\tproject %d\tcomponent %d\t%s\t%s\t%s\n", job.ID, job.Domain, job.Target.AppID, c.ID, c.Name, c.Param("path"), strings.ReplaceAll(state, "\n", " "))
		}
	}
	fmt.Printf("%d project(s) checked: %d virtual host(s) without a URL, %d removed, %d error(s)\n", projects, found, removed, failed)
	return nil
}

// skipJobs reads -skip: job ids, comma-separated.
func skipJobs(list string) map[int]bool {
	m := map[int]bool{}
	for _, f := range strings.Split(list, ",") {
		if id, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
			m[id] = true
		}
	}
	return m
}
