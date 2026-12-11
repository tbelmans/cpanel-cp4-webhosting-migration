package worker

import (
	"context"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/store"
)

// customDBSkip are folders whose PHP files are libraries, caches or
// backups, never a site's own database settings.
var customDBSkip = []string{"vendor", "node_modules", "wp-includes", "wp-admin", "wp-content", "cache", "logs", "tmp", ".git", ".cpmigrate", "restored_data"}

// fixCustomDBConfigs looks for the site's own database settings (a
// DBConfig class, a db.php) in small PHP files anywhere in the home that
// name one of the account's cPanel databases, and rewrites the ones that
// are plain (rewrite.CustomDB). Known configuration files were done
// before; a file that names a database but is not plain is reported for a
// person. Run again, it finds nothing: a rewritten file no longer names
// the cPanel database.
func (w *Worker) fixCustomDBConfigs(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	if len(t.Databases) == 0 {
		return nil
	}
	var pats []string
	for _, d := range t.Databases {
		pats = append(pats, "-e "+remote.Quote(d.Source))
	}
	var prune []string
	for _, d := range customDBSkip {
		prune = append(prune, "-name "+remote.Quote(d))
	}
	cmd := "find " + remote.Quote(t.TargetHome) + " -maxdepth 6 \\( -type d \\( " + strings.Join(prune, " -o ") + " \\) -prune \\) -o \\( -type f -name '*.php' -size -64k -print0 \\) 2>/dev/null" +
		" | xargs -0 -r grep -lF " + strings.Join(pats, " ") + " 2>/dev/null | sort || true"
	out, err := dst.Run(ctx, cmd)
	if err != nil {
		lg.Warn("looking for the site's own database settings: %v", err)
		return nil
	}
	for _, p := range strings.Fields(out) {
		if strings.ContainsAny(p, "'\"`$\\") || rewrite.FileFor(p) != nil {
			continue
		}
		content, err := dst.Run(ctx, "cat "+remote.Quote(p))
		if err != nil || content == "" {
			continue
		}
		rel := strings.TrimPrefix(p, t.TargetHome+"/")
		done := false
		for _, d := range t.Databases {
			if !strings.Contains(content, d.Source) {
				continue
			}
			next, n := rewrite.CustomDB(content, d.Source, rewrite.Creds{Name: d.Name, User: d.User, Pass: d.Pass, Host: d.Host})
			if n == 0 {
				continue
			}
			if err := writeKeepingOriginal(ctx, dst, p, next); err != nil {
				return fail(store.CodeData, "rewrite %s: %v", rel, err)
			}
			lg.Info("%s: the site's own database settings rewritten (%s)", rel, d.Source)
			done = true
			break
		}
		if !done && looksLikeDBSettings(content) {
			lg.Warn("%s names a cPanel database but its settings are not plain enough to rewrite: check it by hand", rel)
		}
	}
	return nil
}

// looksLikeDBSettings tells a file that connects to a database from one
// that only mentions its name (a backup script, a comment).
func looksLikeDBSettings(content string) bool {
	l := strings.ToLower(content)
	return strings.Contains(l, "localhost") && (strings.Contains(l, "pass") || strings.Contains(l, "pwd"))
}
