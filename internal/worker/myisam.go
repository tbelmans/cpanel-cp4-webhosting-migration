package worker

import (
	"context"
	"fmt"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/store"
)

// MySQL on CP4 enforces GTID consistency: a statement that writes to a
// MyISAM table inside a transaction fails (ERROR 1785), so a CMS that saves
// in a transaction (Drupal, Joomla, some WordPress plugins) cannot save,
// while its pages still load. The import creates MyISAM tables as InnoDB
// (source.DumpCommandInnoDB); databases imported before that are found and
// converted here.

// MyISAMTables lists, per CP4 database of the job, its MyISAM tables. It
// only reads; the database logins stay on the target server (a client
// file only the account can read, removed after).
func (w *Worker) MyISAMTables(ctx context.Context, job *store.Job) (map[string][]string, error) {
	return w.eachDatabase(ctx, job, "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND engine = 'MyISAM' ORDER BY table_name")
}

// ConvertMyISAM turns the MyISAM tables of the job's CP4 databases into
// InnoDB tables, and returns what it converted per database.
func (w *Worker) ConvertMyISAM(ctx context.Context, job *store.Job) (map[string][]string, error) {
	found, err := w.MyISAMTables(ctx, job)
	if err != nil {
		return nil, err
	}
	done := map[string][]string{}
	dst := w.targetHost(job)
	for _, d := range job.Target.Databases {
		if len(found[d.Name]) == 0 {
			continue
		}
		// A copy first, in the account's own backup folder (only the
		// account can read it): no database is changed without one.
		if err := w.backupDatabase(ctx, dst, d); err != nil {
			return done, fmt.Errorf("%s: backup before converting: %v", d.Name, err)
		}
		for _, t := range found[d.Name] {
			if strings.ContainsAny(t, "`'\"\\\n") {
				continue
			}
			if _, err := w.mysql(ctx, dst, d, "ALTER TABLE `"+t+"` ENGINE=InnoDB"); err != nil {
				return done, fmt.Errorf("%s.%s: %v", d.Name, t, err)
			}
			done[d.Name] = append(done[d.Name], t)
		}
	}
	return done, nil
}

func (w *Worker) eachDatabase(ctx context.Context, job *store.Job, query string) (map[string][]string, error) {
	if job.TargetServerIP == "" || job.Target.SSHUser == "" {
		return nil, nil
	}
	dst := w.targetHost(job)
	out := map[string][]string{}
	for _, d := range job.Target.Databases {
		res, err := w.mysql(ctx, dst, d, query)
		if err != nil {
			return out, fmt.Errorf("%s: %v", d.Name, err)
		}
		out[d.Name] = strings.Fields(res)
	}
	return out, nil
}

// mysql runs one statement in a CP4 database as its own user, on the
// target server.
func (w *Worker) mysql(ctx context.Context, dst remote.Host, d store.Database, stmt string) (string, error) {
	cnf := fmt.Sprintf("[client]\nuser=%q\npassword=%q\nhost=%q\ndefault-character-set=utf8mb4\n", d.User, d.Pass, d.Host)
	cnfPath := "$HOME/.migrate-check-" + reUnsafe.ReplaceAllString(d.Name, "_") + ".cnf"
	if _, err := dst.RunInput(ctx, "umask 077 && cat > "+cnfPath, strings.NewReader(cnf)); err != nil {
		return "", fmt.Errorf("write client config: %v", err)
	}
	defer func() { _, _ = dst.Run(context.Background(), "rm -f "+cnfPath) }()
	return dst.Run(ctx, "mysql --defaults-file="+cnfPath+" -N -B -e "+remote.Quote(stmt)+" "+remote.Quote(d.Name))
}

// backupDatabase dumps a CP4 database into
// ~/restored_data/cpmigrate-backup/<db>-before-innodb-<time>.sql on the
// target server, readable only by the account, and checks the dump ended.
func (w *Worker) backupDatabase(ctx context.Context, dst remote.Host, d store.Database) error {
	cnf := fmt.Sprintf("[client]\nuser=%q\npassword=%q\nhost=%q\ndefault-character-set=utf8mb4\n", d.User, d.Pass, d.Host)
	name := reUnsafe.ReplaceAllString(d.Name, "_")
	cnfPath := "$HOME/.migrate-check-" + name + ".cnf"
	if _, err := dst.RunInput(ctx, "umask 077 && cat > "+cnfPath, strings.NewReader(cnf)); err != nil {
		return fmt.Errorf("write client config: %v", err)
	}
	defer func() { _, _ = dst.Run(context.Background(), "rm -f "+cnfPath) }()
	dir := "$HOME/restored_data/cpmigrate-backup"
	file := dir + "/" + name + "-before-innodb-$(date +%Y%m%d%H%M%S).sql"
	_, err := dst.Run(ctx, "umask 077 && mkdir -p "+dir+" && f="+file+" && mysqldump --defaults-file="+cnfPath+
		" --single-transaction --routines --triggers --no-tablespaces "+remote.Quote(d.Name)+` > "$f" && tail -1 "$f" | grep -q "Dump completed"`)
	return err
}
