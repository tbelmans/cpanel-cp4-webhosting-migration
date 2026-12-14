package worker

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

// legacyMySQL is the MySQL version the databases of a site on this PHP
// version (the cPanel server's) need, "" for the package's. PHP before 7.2
// cannot log in to MySQL 8: users there get caching_sha2_password, which
// its mysqlnd does not speak, and the server's default character set
// utf8mb4_0900 is unknown to it (PHP 7.0 sites failed like PHP 5 ones;
// 7.2 and later pass). MySQL 5.7, which every CP4 KMO group runs next to 8.4,
// gives mysql_native_password.
func legacyMySQL(phpVersion string) string {
	parts := strings.SplitN(strings.TrimSpace(phpVersion), ".", 3)
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return ""
	}
	minor := 0
	if len(parts) > 1 {
		if minor, err = strconv.Atoi(parts[1]); err != nil {
			return ""
		}
	}
	if major > 7 || (major == 7 && minor >= 2) {
		return ""
	}
	return "5.7"
}

// retireNewMySQL makes room for databases on MySQL version: the MySQL
// components the migration uses on another version (the package database,
// or databases an earlier run made on 8.4) are deleted, and the job's databases
// on it start over, so this run creates them on version and DATA imports
// them again from cPanel. Run again, it finds them on version and changes
// nothing. Deleting first keeps the project under CP4's component limit.
func (w *Worker) retireNewMySQL(ctx context.Context, job *store.Job, version string, lg *jobLog) error {
	t := &job.Target
	comps, err := w.cp4.Components(ctx, t.AppID)
	if err != nil {
		return err
	}
	for _, c := range comps {
		if c.Type != "mysql" || c.Param("version") == version {
			continue
		}
		ours := c.ID == t.MySQLComponentID
		for _, d := range t.Databases {
			ours = ours || d.ComponentID == c.ID
		}
		if !ours {
			lg.Warn("MySQL %s database component %d (%s) is not one the migration made: left alone", c.Param("version"), c.ID, c.Name)
			continue
		}
		for i := range t.Databases {
			if t.Databases[i].ComponentID == c.ID {
				lg.Info("database %s is on MySQL %s (component %d): moved to MySQL %s, imported again from cPanel in DATA", t.Databases[i].Source, c.Param("version"), c.ID, version)
				t.Databases[i] = store.Database{Source: t.Databases[i].Source}
			}
		}
		if err := w.cp4.DeleteComponent(ctx, t.AppID, c.ID); err != nil {
			return fmt.Errorf("delete MySQL %s database %d (%s): %w", c.Param("version"), c.ID, c.Name, err)
		}
		lg.Info("deleted MySQL %s database component %d (%s): PHP %s needs MySQL %s", c.Param("version"), c.ID, c.Name, t.PHPVersion, version)
		if t.MySQLComponentID == c.ID {
			t.MySQLComponentID, t.MySQLName = 0, ""
		}
	}
	return w.st.Save(job)
}

// componentGone reports whether CP4 says the component no longer exists
// (HTTP 404). Any other answer, an error included, counts as present: only
// a sure absence may lead to a new component.
func componentGone(ctx context.Context, c *cp4.Client, appID, compID int) bool {
	_, err := c.Component(ctx, appID, compID)
	return cp4.IsNotFound(err)
}
