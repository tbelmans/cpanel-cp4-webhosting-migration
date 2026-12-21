package worker

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/store"
)

// fixOwnCloud handles the ownCloud and Nextcloud installs of the account:
// their config/config.php gets the CP4 database and the data folder in the
// CP4 home (rewrite.OwnCloud), and their database the CP4 home in the
// paths it stores (ownCloudDBPathsScript): each user's home and the local
// storages. Without the latter a login fails with a 500 ("… must be
// relative to files"). Run again, it finds nothing to change. It runs
// before fixCustomDBConfigs, which would otherwise report the config.php
// for a person.
func (w *Worker) fixOwnCloud(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	var dirs []string
	for _, s := range t.Report.Sites {
		dirs = append(dirs, remote.Quote(t.TargetHome+"/"+s.Dir))
	}
	if len(dirs) == 0 {
		dirs = []string{remote.Quote(t.TargetDocroot)}
	}
	out, err := dst.Run(ctx, "find "+strings.Join(dirs, " ")+` -maxdepth 3 -type f -path '*/config/config.php' -not -path '*/vendor/*' -not -path '*/node_modules/*' -not -path '*/apps/*' 2>/dev/null | sort -u || true`)
	if err != nil {
		lg.Warn("looking for ownCloud or Nextcloud: %v", err)
		return nil
	}
	byName := map[string]store.Database{}
	for _, d := range t.Databases {
		byName[d.Source] = d
	}
	for _, p := range strings.Fields(out) {
		if strings.ContainsAny(p, "'\"`$\\") {
			continue
		}
		content, err := dst.Run(ctx, "cat "+remote.Quote(p))
		if err != nil || !rewrite.IsOwnCloud(content) {
			continue
		}
		dir := strings.TrimSuffix(p, "/config/config.php")
		rel := strings.TrimPrefix(p, t.TargetHome+"/")
		var creds *rewrite.Creds
		if d, ok := byName[rewrite.OwnCloudDBName(content)]; ok {
			creds = &rewrite.Creds{Name: d.Name, User: d.User, Pass: d.Pass, Host: d.Host}
		}
		next, n := rewrite.OwnCloud(content, creds, t.SourceHome, t.TargetHome)
		if n > 0 {
			if err := writeKeepingOriginal(ctx, dst, p, next); err != nil {
				return fail(store.CodeData, "rewrite %s: %v", rel, err)
			}
			lg.Info("%s: %d ownCloud setting(s) rewritten (database, data folder)", rel, n)
		}
		cmd := ownCloudDBPathsCommand(dir, t.SourceHome, t.TargetHome)
		if cmd == "" {
			continue
		}
		res, err := dst.RunInput(ctx, cmd, strings.NewReader(ownCloudDBPathsScript))
		if err != nil {
			lg.Warn("%s: home paths in the ownCloud database not replaced: %v", rel, err)
			t.Report.AddFollowUp(fmt.Sprintf("%s: the ownCloud/Nextcloud database still names the cPanel home %s (users' homes, storages); logins fail until it names %s.", rel, t.SourceHome, t.TargetHome))
			continue
		}
		if a, s := ownCloudCounts(res); a+s > 0 {
			lg.Info("%s: home paths in the ownCloud database: %d user home(s), %d storage(s)", rel, a, s)
		}
	}
	return nil
}

// ownCloudDBPathsCommand runs ownCloudDBPathsScript (given on stdin) in the
// install in dir, with the old and new home as its arguments. Empty when
// there is nothing to replace.
func ownCloudDBPathsCommand(dir, oldHome, newHome string) string {
	oldHome, newHome = strings.TrimSuffix(oldHome, "/"), strings.TrimSuffix(newHome, "/")
	if oldHome == "" || newHome == "" || oldHome == newHome {
		return ""
	}
	return fmt.Sprintf("cd %s && php -- %s %s", remote.Quote(dir), remote.Quote(oldHome+"/"), remote.Quote(newHome+"/"))
}

var reOCCounts = regexp.MustCompile(`(?m)^accounts (\d+) storages (\d+)$`)

// ownCloudCounts reads what ownCloudDBPathsScript prints.
func ownCloudCounts(out string) (accounts, storages int) {
	if m := reOCCounts.FindStringSubmatch(out); m != nil {
		fmt.Sscan(m[1], &accounts)
		fmt.Sscan(m[2], &storages)
	}
	return accounts, storages
}

// ownCloudDBPathsScript replaces the old home ($argv[1]) by the new one
// ($argv[2]) at the start of the paths an ownCloud or Nextcloud database
// stores: accounts.home (ownCloud 10; Nextcloud has no such column) and
// the local storages ("local::<folder>/"). Only a whole leading folder is
// replaced, so a second run changes nothing. A storage whose new name is
// taken already is left (UPDATE IGNORE). Databases other than MySQL are
// left alone. It prints "accounts N storages M".
//
// It includes the site's config.php, which is the customer's code: that
// runs as the CP4 account itself (dst is its own SSH login), with no more
// rights than the site has, as wp-cli does in fixDBHomePaths. Only the
// counts in its output are read.
const ownCloudDBPathsScript = `<?php
$old = $argv[1]; $new = $argv[2];
$CONFIG = [];
include 'config/config.php';
if (($CONFIG['dbtype'] ?? '') !== 'mysql') { echo "accounts 0 storages 0\n"; exit(0); }
$host = $CONFIG['dbhost'] ?? 'localhost';
$dsn = 'mysql:dbname=' . $CONFIG['dbname'];
if (strpos($host, ':/') !== false) {
    $dsn .= ';unix_socket=' . substr($host, strpos($host, ':') + 1);
} elseif (preg_match('/^(.*):(\d+)$/', $host, $m)) {
    $dsn .= ';host=' . $m[1] . ';port=' . $m[2];
} else {
    $dsn .= ';host=' . $host;
}
$db = new PDO($dsn, $CONFIG['dbuser'], $CONFIG['dbpassword'] ?? '', [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION]);
$p = preg_replace('/[^A-Za-z0-9_]/', '', $CONFIG['dbtableprefix'] ?? 'oc_');
$has = $db->prepare('SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?');
$a = 0; $s = 0;
$has->execute([$p . 'accounts', 'home']);
if ($has->fetchColumn() > 0) {
    $q = $db->prepare("UPDATE {$p}accounts SET home = CONCAT(?, SUBSTRING(home, ?)) WHERE LEFT(home, ?) = ?");
    $q->execute([$new, strlen($old) + 1, strlen($old), $old]);
    $a = $q->rowCount();
}
$has->execute([$p . 'storages', 'id']);
if ($has->fetchColumn() > 0) {
    $o = 'local::' . $old;
    $q = $db->prepare("UPDATE IGNORE {$p}storages SET id = CONCAT(?, SUBSTRING(id, ?)) WHERE LEFT(id, ?) = ?");
    $q->execute(['local::' . $new, strlen($o) + 1, strlen($o), $o]);
    $s = $q->rowCount();
}
echo "accounts $a storages $s\n";
`
