package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Disk quota and use of the hosting accounts, as their cPanel server
// reports them (the whole account: website files, databases and mail). It
// is read from the servers now and then and kept here; what is "still to
// migrate" follows from the status of the account's job.

// AccountDisk is one account's quota and use.
type AccountDisk struct {
	CPanelUser string
	QuotaBytes int64
	Unlimited  bool
	UsedBytes  int64
	// Sites is the number of sites (document roots) the account would have
	// on CP4; nil when the server's domain list could not be read.
	Sites *int
}

// DiskSummary is the disk quota and use of the accounts in the job list on
// one server.
type DiskSummary struct {
	Server   string `json:"server"`
	Accounts int    `json:"accounts"` // accounts the server reported on
	// QuotaBytes is the sum of the quotas of the accounts that have one;
	// Unlimited counts the accounts without.
	QuotaBytes int64 `json:"quotaBytes"`
	Unlimited  int   `json:"unlimited"`
	UsedBytes  int64 `json:"usedBytes"`
	// The same for the accounts that are not migrated yet (not live on CP4
	// and not closed as failed).
	RemainingAccounts   int   `json:"remainingAccounts"`
	RemainingQuotaBytes int64 `json:"remainingQuotaBytes"`
	RemainingUnlimited  int   `json:"remainingUnlimited"`
	RemainingUsedBytes  int64 `json:"remainingUsedBytes"`
}

// DiskScan is how a server's last disk scan went.
type DiskScan struct {
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

// ReplaceAccountDisk stores a server's account list in place of the
// previous one.
func (s *Store) ReplaceAccountDisk(server string, rows []AccountDisk, at time.Time) error {
	return s.replaceRows(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM migration_account_disk WHERE source_server = ?`, server); err != nil {
			return err
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO migration_account_disk (source_server, cpanel_user, quota_bytes, unlimited, used_bytes, sites, scanned_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, server, r.CPanelUser, r.QuotaBytes, r.Unlimited, r.UsedBytes, nullInt(r.Sites), at); err != nil {
				return err
			}
		}
		return nil
	})
}

// DiskSummaries adds up quota and use per server, over the accounts in the
// job list (removed ones left out).
func (s *Store) DiskSummaries() (map[string]DiskSummary, error) {
	const left = `j.status NOT IN ('` + DNSUpdated + `', '` + CompletedNoDNS + `', '` + ClosedFailed + `')`
	rows, err := s.db.Query(`SELECT j.source_server, COUNT(*),
			COALESCE(SUM(d.quota_bytes), 0), COALESCE(SUM(d.unlimited), 0), COALESCE(SUM(d.used_bytes), 0),
			COALESCE(SUM(` + left + `), 0), COALESCE(SUM(IF(` + left + `, d.quota_bytes, 0)), 0),
			COALESCE(SUM(IF(` + left + `, d.unlimited, 0)), 0), COALESCE(SUM(IF(` + left + `, d.used_bytes, 0)), 0)
		FROM migration_jobs j
		JOIN migration_account_disk d ON d.source_server = j.source_server AND d.cpanel_user = j.cpanel_user
		WHERE j.removed_at IS NULL GROUP BY j.source_server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DiskSummary{}
	for rows.Next() {
		var v DiskSummary
		if err := rows.Scan(&v.Server, &v.Accounts, &v.QuotaBytes, &v.Unlimited, &v.UsedBytes,
			&v.RemainingAccounts, &v.RemainingQuotaBytes, &v.RemainingUnlimited, &v.RemainingUsedBytes); err != nil {
			return nil, err
		}
		out[v.Server] = v
	}
	return out, rows.Err()
}

func diskScanKey(server string) string { return "disk_scan:" + server }

// SetDiskScan records how a server's disk scan went.
func (s *Store) SetDiskScan(server string, d DiskScan) error {
	if r := []rune(d.Error); len(r) > 120 {
		d.Error = string(r[:120]) + "…"
	}
	d.At = d.At.UTC().Truncate(time.Second)
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return s.SetSetting(diskScanKey(server), string(b))
}

// DiskScanOf returns a server's last disk scan; ok is false when it never ran.
func (s *Store) DiskScanOf(server string) (d DiskScan, ok bool, err error) {
	v, ok, err := s.Setting(diskScanKey(server))
	if err != nil || !ok {
		return d, false, err
	}
	if json.Unmarshal([]byte(v), &d) != nil {
		return d, false, nil
	}
	return d, true, nil
}
