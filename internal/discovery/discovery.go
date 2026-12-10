// Package discovery reads the hosting accounts to migrate from the Xenius
// database into migration_jobs.
package discovery

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/store"
)

// Result counts what a discovery run did.
type Result struct {
	Found    int `json:"found"`
	Inserted int `json:"inserted"`
	Updated  int `json:"updated"`
	// Accounts no longer active on the legacy platform.
	Removed      int `json:"removed"`      // never started: taken off the list
	InactiveKept int `json:"inactiveKept"` // migration started: left on the list
	Restored     int `json:"restored"`     // active again: back on the list
	// Accounts with an excluded hosting package, never started: taken off
	// the list.
	Excluded int `json:"excluded"`
}

var required = []string{"hosting_id", "domain", "client_id", "cpanel_user", "source_server", "cp4_organisation_id", "client_name", "client_email"}

// Run executes the discovery query, narrowed by the config's filter, and
// records every account. Safe to run any number of times.
func Run(ctx context.Context, db *sql.DB, cfg *config.Config, st *store.Store) (Result, error) {
	var res Result
	q := "SELECT * FROM (" + cfg.Migration.Discovery.Query + ") d WHERE 1=1"
	var args []any
	if cfg.Filter.EmailLike != "" {
		q += " AND d.client_email LIKE ?"
		args = append(args, cfg.Filter.EmailLike)
	}
	if len(cfg.Filter.EmailDomains) > 0 {
		q += " AND LOWER(SUBSTRING_INDEX(TRIM(d.client_email), '@', -1)) IN (?" + strings.Repeat(",?", len(cfg.Filter.EmailDomains)-1) + ")"
		for _, dom := range cfg.Filter.EmailDomains {
			args = append(args, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(dom), "@")))
		}
	}
	if in, pargs := packageIn(cfg); in != "" {
		q += " AND (d.package_id IS NULL OR d.package_id NOT " + in + ")"
		args = append(args, pargs...)
	}
	q += " ORDER BY d.hosting_id"

	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return res, fmt.Errorf("discovery query: %w", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return res, err
	}
	idx := map[string]int{}
	for i, c := range cols {
		idx[strings.ToLower(c)] = i
	}
	for _, r := range required {
		if _, ok := idx[r]; !ok {
			return res, fmt.Errorf("discovery query must return column %q (got %v)", r, cols)
		}
	}

	var batch []store.Discovered
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return res, err
		}
		get := func(name string) string { return strings.TrimSpace(vals[idx[name]].String) }
		optional := func(name string) string {
			if i, ok := idx[name]; ok {
				return strings.TrimSpace(vals[i].String)
			}
			return ""
		}
		atoi := func(name string) int {
			var n int
			fmt.Sscan(get(name), &n)
			return n
		}
		batch = append(batch, store.Discovered{
			HostingID:         atoi("hosting_id"),
			Domain:            jobDomain(get("domain")),
			ClientID:          atoi("client_id"),
			CPanelUser:        get("cpanel_user"),
			SourceServer:      get("source_server"),
			CP4OrganisationID: atoi("cp4_organisation_id"),
			ClientName:        get("client_name"),
			ClientEmail:       cfg.ClientEmail(atoi("client_id"), get("client_email")),
			ClientLanguage:    optional("client_language"),
		})
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	rows.Close()

	for _, d := range batch {
		if d.HostingID == 0 || d.Domain == "" {
			continue
		}
		res.Found++
		inserted, changed, err := st.Upsert(d)
		if err != nil {
			return res, fmt.Errorf("record hosting %d (%s): %w", d.HostingID, d.Domain, err)
		}
		switch {
		case inserted:
			res.Inserted++
		case changed:
			res.Updated++
		}
	}
	// Accounts that are no longer active. Asked without the filter: an
	// account outside the filter is not inactive.
	active, err := hostingIDs(ctx, db, "SELECT d.hosting_id FROM ("+cfg.Migration.Discovery.Query+") d")
	if err != nil {
		return res, err
	}
	// Accounts with an excluded package do leave the list, whatever the
	// email filter says.
	excluded := map[int]bool{}
	if in, pargs := packageIn(cfg); in != "" {
		excluded, err = hostingIDs(ctx, db, "SELECT d.hosting_id FROM ("+cfg.Migration.Discovery.Query+") d WHERE d.package_id "+in, pargs...)
		if err != nil {
			return res, err
		}
	}
	if len(active) == 0 {
		// A query that suddenly returns nothing is far more likely broken
		// than every account terminated: remove nothing.
		return res, nil
	}
	rec, err := st.ReconcileActive(active, excluded)
	if err != nil {
		return res, fmt.Errorf("remove inactive accounts: %w", err)
	}
	res.Removed, res.InactiveKept, res.Restored, res.Excluded = rec.Removed, rec.Kept, rec.Restored, rec.Excluded
	return res, nil
}

// packageIn is "IN (?,…)" with its arguments for the excluded hosting
// packages, or "" without any.
func packageIn(cfg *config.Config) (string, []any) {
	ids := cfg.Filter.ExcludePackageIDs
	if len(ids) == 0 {
		return "", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return "IN (?" + strings.Repeat(",?", len(ids)-1) + ")", args
}

// hostingIDs runs a query that lists hosting ids.
func hostingIDs(ctx context.Context, db *sql.DB, q string, args ...any) (map[int]bool, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("active accounts: %w", err)
	}
	defer rows.Close()
	ids := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// jobDomain is the legacy hosting's domain as a job's domain: lower case,
// without a trailing dot and without "www.". The legacy database has some
// hostings under their www name, and the cPanel account knows the domain
// without it ("no document root found for www.…").
func jobDomain(s string) string {
	d := config.NormalizeHost(s)
	if rest, ok := strings.CutPrefix(d, "www."); ok && strings.Contains(rest, ".") {
		return rest
	}
	return d
}
