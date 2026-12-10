package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/worker"
)

// myisam lists, for every job whose databases were imported into CP4, the
// MyISAM tables still there (a CMS cannot save in them on CP4); with
// convert it makes them InnoDB and notes that in the job's log.
func myisam(ctx context.Context, cfg *config.Config, st *store.Store, client *cp4.Client, convert bool) error {
	wk := worker.New(cfg, st, client)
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
	var withTables, tables, failed int
	for _, job := range jobs {
		if len(job.Target.Databases) == 0 || job.TargetServerIP == "" {
			continue
		}
		var found map[string][]string
		var err error
		if convert {
			found, err = wk.ConvertMyISAM(ctx, job)
		} else {
			found, err = wk.MyISAMTables(ctx, job)
		}
		n := 0
		var parts []string
		for db, ts := range found {
			if len(ts) > 0 {
				n += len(ts)
				parts = append(parts, fmt.Sprintf("%s: %d", db, len(ts)))
			}
		}
		if err != nil {
			failed++
			fmt.Printf("%d\t%s\t%s\terror: %v\n", job.ID, job.Domain, job.Status, err)
		}
		if n == 0 {
			continue
		}
		withTables++
		tables += n
		fmt.Printf("%d\t%s\t%s\t%s\n", job.ID, job.Domain, job.Status, strings.Join(parts, ", "))
		if convert {
			_ = st.AddEvent(job.ID, "info", "OPERATOR", fmt.Sprintf("MyISAM tables made InnoDB (CP4's MySQL refuses writes to MyISAM in a transaction): %s", strings.Join(parts, ", ")))
		}
	}
	verb := "with MyISAM tables"
	if convert {
		verb = "converted to InnoDB"
	}
	fmt.Printf("%d account(s) %s, %d table(s); %d error(s)\n", withTables, verb, tables, failed)
	return nil
}
