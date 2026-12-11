package worker

import (
	"context"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/store"
)

// typo3Prepend puts the requested script back where TYPO3 4 looks for it.
// CP4 hands PHP to PHP-FPM through an Action handler, which leaves the
// FastCGI socket (/tmp/fpmuser-<user>) in ORIG_SCRIPT_FILENAME and
// ORIG_PATH_TRANSLATED; TYPO3 4 takes its own folder from those and stops
// with "Cannot find tslib/".
const typo3Prepend = `<?php
// Added by the migration to CP4: PHP-FPM behind CP4's FastCGI handler gets
// the socket (/tmp/fpmuser-...) as ORIG_SCRIPT_FILENAME and
// ORIG_PATH_TRANSLATED, where TYPO3 4 looks for its own location.
foreach (array('ORIG_SCRIPT_FILENAME', 'ORIG_PATH_TRANSLATED') as $cpmigrateKey) {
	if (isset($_SERVER[$cpmigrateKey]) && strpos($_SERVER[$cpmigrateKey], '/tmp/fpmuser-') === 0 && isset($_SERVER['SCRIPT_FILENAME'])) {
		$_SERVER[$cpmigrateKey] = $_SERVER['SCRIPT_FILENAME'];
	}
}
unset($cpmigrateKey);
`

// typo3PrependName is the prepend file, in the site's typo3conf folder.
const typo3PrependName = "typo3conf/cpmigrate-fpm-paths.php"

// fixTYPO3Paths gives every TYPO3 4 site (typo3conf/localconf.php) the
// prepend file and loads it from the site folder's .user.ini. A site whose
// .user.ini already sets auto_prepend_file is left alone with a warning.
// Run again, it changes nothing.
func (w *Worker) fixTYPO3Paths(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	configs, err := w.siteConfigs(ctx, job, dst)
	if err != nil {
		return nil // already reported by the database rewrite
	}
	for _, p := range configs {
		if !strings.HasSuffix(p, "/typo3conf/localconf.php") {
			continue
		}
		dir := strings.TrimSuffix(p, "/typo3conf/localconf.php")
		rel := strings.TrimPrefix(dir, t.TargetHome+"/")
		prepend := dir + "/" + typo3PrependName
		ini := dir + "/.user.ini"
		existing, _ := dst.Run(ctx, "cat "+remote.Quote(ini)+" 2>/dev/null || true")
		if cur := iniSetting(existing, "auto_prepend_file"); cur != "" && cur != prepend {
			lg.Warn("%s: TYPO3 needs its path fixed under PHP-FPM, but .user.ini already loads %s first: left as it is", rel, cur)
			continue
		}
		if _, err := dst.RunInput(ctx, "cat > "+remote.Quote(prepend+".tmp")+" && mv "+remote.Quote(prepend+".tmp")+" "+remote.Quote(prepend), strings.NewReader(typo3Prepend)); err != nil {
			return fail(store.CodeData, "write %s/%s: %v", rel, typo3PrependName, err)
		}
		next, keys := rewrite.UserINI(existing, map[string]string{"auto_prepend_file": prepend})
		if len(keys) > 0 {
			if _, err := dst.RunInput(ctx, "cat > "+remote.Quote(ini+".tmp")+" && mv "+remote.Quote(ini+".tmp")+" "+remote.Quote(ini), strings.NewReader(next)); err != nil {
				return fail(store.CodeData, "write %s/.user.ini: %v", rel, err)
			}
		}
		lg.Info("%s: TYPO3 4 site: %s puts the script path back under PHP-FPM (auto_prepend_file in .user.ini)", rel, typo3PrependName)
	}
	return nil
}

// iniSetting reads key from php.ini-style content (the last line wins), or "".
func iniSetting(content, key string) string {
	v := ""
	for _, line := range strings.Split(content, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, ";") {
			continue
		}
		k, val, ok := strings.Cut(l, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), key) {
			v = strings.Trim(strings.TrimSpace(val), `"'`)
		}
	}
	return v
}
