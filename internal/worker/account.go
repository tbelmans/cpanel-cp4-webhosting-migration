package worker

// The whole cPanel account, not just the main website: its other domains
// (parked, addon, sub) as names or virtual hosts on the CP4 website, the
// whole home folder (mail left out), PHP settings, cron jobs, and a report
// of what could not be migrated.

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/verify"
)

// inspectAccount reads the rest of the account and (re)builds the report,
// keeping what earlier attempts recorded (components, crons created).
func (w *Worker) inspectAccount(ctx context.Context, job *store.Job, src remote.Host, acct *source.Account, lg *jobLog) (*source.Inventory, error) {
	t := &job.Target
	inv, err := source.ReadInventory(ctx, src, job.CPanelUser)
	if err != nil {
		return nil, fail(store.CodeNoSource, "read account %s: %v", job.CPanelUser, err)
	}
	t.SourceHome = inv.Home
	t.PHPOptions = map[string]string{}
	for _, o := range inv.PHPOptions {
		t.PHPOptions[strings.ToLower(o.Name)] = o.Value
	}
	t.SourcePHPExtensions = inv.PHPExtensions
	t.DomainTypes = map[string]string{}
	for _, d := range inv.Domains {
		t.DomainTypes[d.Name] = d.Type
		if d.IP != "" && (t.SourceIP == "" || d.Name == job.Domain) {
			t.SourceIP = d.IP
		}
	}

	sites, skipped := source.PlanSites(inv.Domains, inv.Home, job.Domain, acct.Docroot)
	if len(sites) == 0 || !sites[0].Main {
		return nil, fail(store.CodeNoSource, "document root %s of %s is not in the home %s", acct.Docroot, job.Domain, inv.Home)
	}
	prev := t.Report
	r := store.Report{HomeSizeMB: inv.HomeSizeMB, MemoryLimit: prev.MemoryLimit, PHPSettings: prev.PHPSettings}
	prevSite := map[string]store.ReportSite{}
	for _, s := range prev.Sites {
		prevSite[s.Dir] = s
	}
	for _, s := range sites {
		rs := store.ReportSite{Dir: s.Dir, Domains: s.Domains, Main: s.Main}
		if p, ok := prevSite[s.Dir]; ok {
			rs.ComponentID = p.ComponentID
			if p.Removed {
				rs.Removed, rs.Note = true, p.Note
			}
		}
		r.Sites = append(r.Sites, rs)
	}
	for _, s := range skipped {
		r.AddFollowUp("Domain not migrated: " + s)
	}

	prevCron := map[string]store.ReportCron{}
	for _, c := range prev.Crons {
		prevCron[c.Schedule+" "+c.Original] = c
	}
	for _, c := range inv.Crons {
		rc := store.ReportCron{Schedule: c.Schedule, Original: c.Command, Status: "planned"}
		if p, ok := prevCron[c.Schedule+" "+c.Command]; ok {
			rc = p
		}
		r.Crons = append(r.Crons, rc)
	}
	for _, l := range inv.CronSkipped {
		r.AddFollowUp("Cron line not migrated (CP4 crons need a schedule): " + l)
	}
	for _, rd := range inv.Redirects {
		r.Redirects = append(r.Redirects, fmt.Sprintf("%s%s → %s (%s)", rd.Domain, rd.Source, rd.Destination, rd.Status))
	}
	if len(inv.FTPUsers) > 0 {
		r.AddFollowUp(fmt.Sprintf("FTP users not migrated (CP4 has one SFTP login per website): %s", strings.Join(inv.FTPUsers, ", ")))
	}
	// Keep follow-ups that later steps found (cron failures, DNS), unless
	// they are about what this inspection re-derives.
	for _, f := range prev.FollowUps {
		if !strings.HasPrefix(f, "Domain not migrated: ") && !strings.HasPrefix(f, "Cron line not migrated") && !strings.HasPrefix(f, "FTP users not migrated") {
			r.AddFollowUp(f)
		}
	}
	if len(r.PHPSettings) == 0 && len(inv.PHPOptions) > 0 {
		var kv []string
		for _, o := range inv.PHPOptions {
			kv = append(kv, o.Name+" = "+o.Value)
		}
		r.PHPSettings = []string{"account (to go into each site's .user.ini): " + strings.Join(kv, ", ")}
	}
	t.Report = r

	var extra []string
	for _, s := range r.Sites {
		for _, d := range s.Domains {
			if d != job.Domain {
				extra = append(extra, d)
			}
		}
	}
	lg.Info("account: home %s (%d MB), %d site folder(s), other domains: %s; %d cron job(s), %d FTP user(s), %d redirect(s), %d PHP setting(s)",
		inv.Home, inv.HomeSizeMB, len(r.Sites), orDash(strings.Join(extra, ", ")), len(inv.Crons), len(inv.FTPUsers), len(inv.Redirects), len(inv.PHPOptions))
	return inv, nil
}

// wantsWWW: main, parked and addon domains are also served as www.<name>
// on cPanel; subdomains are not (by default).
func (w *Worker) wantsWWW(job *store.Job, name string) bool {
	if name == job.Domain {
		return true
	}
	switch job.Target.DomainTypes[name] {
	case "parked", "addon", "main":
		return true
	}
	return false
}

// hostnames is every URL a site's domains need.
func (w *Worker) hostnames(job *store.Job, domains []string) []string {
	var hs []string
	for _, d := range domains {
		hs = append(hs, d)
		if w.wantsWWW(job, d) {
			hs = append(hs, "www."+d)
		}
	}
	return hs
}

// addURLs adds the hostnames a component lacks. A refused name is a
// follow-up, not a failure: the rest of the account still moves.
func (w *Worker) addURLs(ctx context.Context, job *store.Job, componentID int, hosts []string, lg *jobLog) error {
	t := &job.Target
	urls, err := w.cp4.ComponentURLs(ctx, t.AppID, componentID)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, u := range urls {
		have[strings.ToLower(u.Content)] = true
	}
	for _, h := range hosts {
		if have[h] {
			continue
		}
		if err := w.cp4.AddURL(ctx, t.AppID, componentID, h); err != nil {
			if h == job.Domain || h == "www."+job.Domain {
				return fmt.Errorf("add %s to the website: %w", h, err)
			}
			lg.Warn("could not add %s: %v", h, err)
			t.Report.AddFollowUp(fmt.Sprintf("%s could not be added in CP4: %v", h, err))
			continue
		}
		lg.Info("added %s", h)
	}
	return nil
}

// provisionSites gives every domain of the account its place in CP4: names
// served from the main folder are URLs on the website, every other folder
// is a virtual host (phplegacy: same hosting user, own document root, the
// website's PHP version) with its names.
func (w *Worker) provisionSites(ctx context.Context, job *store.Job, php *cp4.Component, lg *jobLog) error {
	t := &job.Target
	r := &t.Report
	comps, err := w.cp4.Components(ctx, t.AppID)
	if err != nil {
		return err
	}
	vhostByPath := map[string]int{}
	for _, c := range comps {
		if c.Type == "phplegacy" {
			vhostByPath[strings.TrimSuffix(c.Param("path"), "/")] = c.ID
		}
	}
	for i := range r.Sites {
		s := &r.Sites[i]
		if s.Main {
			s.ComponentID = t.PHPComponentID
			if err := w.addURLs(ctx, job, t.PHPComponentID, w.hostnames(job, s.Domains), lg); err != nil {
				return err
			}
			continue
		}
		if s.Removed {
			lg.Info("virtual host for %s (folder %s) was removed by an operator: not created again", strings.Join(s.Domains, ", "), s.Dir)
			continue
		}
		p := "/" + s.Dir
		if s.ComponentID == 0 {
			s.ComponentID = vhostByPath[p]
		}
		if s.ComponentID == 0 {
			params := map[string]any{"name": s.Domains[0], "appcomponenttype": "phplegacy", "user": t.SSHUser, "path": p}
			if php.System != nil {
				params["system"] = php.System.ID
			} else {
				params["limitGroup"] = "extension"
			}
			id, err := w.cp4.CreateComponent(ctx, t.AppID, params)
			if err != nil {
				s.Note = "not created: " + err.Error()
				lg.Warn("virtual host for %s (%s): %v", strings.Join(s.Domains, ", "), p, err)
				r.AddFollowUp(fmt.Sprintf("Virtual host for %s (folder %s) could not be created in CP4: %v", strings.Join(s.Domains, ", "), s.Dir, err))
				continue
			}
			s.ComponentID = id
			_ = w.st.Save(job)
			lg.Info("created virtual host %d for %s (folder %s)", id, strings.Join(s.Domains, ", "), s.Dir)
		}
		if _, err := w.waitComponent(ctx, t.AppID, s.ComponentID, 5*time.Minute); err != nil {
			s.Note = "not ready: " + err.Error()
			lg.Warn("virtual host %d: %v", s.ComponentID, err)
			r.AddFollowUp(fmt.Sprintf("Virtual host for %s did not become ready: %v", strings.Join(s.Domains, ", "), err))
			continue
		}
		s.Note = ""
		if err := w.addURLs(ctx, job, s.ComponentID, w.hostnames(job, s.Domains), lg); err != nil {
			return err
		}
	}
	return nil
}

// ---- DATA: the home folder -------------------------------------------------

// copyHome copies the cPanel home to the CP4 home through the local staging
// copy, leaving out mail and cPanel's own files, and keeping CP4's.
func (w *Worker) copyHome(ctx context.Context, job *store.Job, src, dst remote.Host, stage string, lg *jobLog) error {
	t := &job.Target
	var excl []string
	for _, p := range w.cfg.Migration.HomeExcludes {
		excl = append(excl, "--exclude="+p)
	}
	for _, p := range config.CP4HomeKeep {
		excl = append(excl, "--exclude="+p) // an excluded path is also never deleted on the receiver
	}
	lg.Info("copying home %s from %s (mail, logs and cPanel files left out)", t.SourceHome, job.SourceServer)
	out, err := remote.Rsync(ctx, src, src.Remote(t.SourceHome+"/"), stage, excl...)
	if err != nil {
		return fail(store.CodeData, "%v", err)
	}
	lg.Info("source → staging: %s", rsyncSummary(out))

	// The home's own mode stays CP4's: rsync would give it the cPanel one.
	mode, _ := dst.Run(ctx, "stat -c %a "+remote.Quote(t.TargetHome))
	lg.Info("copying to %s:%s", job.TargetServerIP, t.TargetHome)
	out, err = remote.Rsync(ctx, dst, stage, dst.Remote(t.TargetHome+"/"), append(excl, "--chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r")...)
	if m := strings.TrimSpace(mode); regexp.MustCompile(`^[0-7]{3,4}$`).MatchString(m) {
		_, _ = dst.Run(ctx, "chmod "+m+" "+remote.Quote(t.TargetHome))
	}
	if err != nil {
		return fail(store.CodeData, "%v", err)
	}
	lg.Info("staging → target: %s", rsyncSummary(out))
	return nil
}

// fixSiteFiles adapts what cPanel left in the copied files to CP4:
// php_value lines and PHP handlers in .htaccess (a 500 on CP4) become
// .user.ini values, https redirects in .htaccess also test
// X-Forwarded-Proto (they loop behind CP4's proxy otherwise), /home/<user> paths become the CP4 home, and the
// account's PHP selector values go into each site's .user.ini.
func (w *Worker) fixSiteFiles(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	r := &t.Report
	r.PHPSettings = nil
	home := remote.Quote(t.TargetHome)
	// Only files that mention something to change; logs and caches skipped.
	// bootstrap.php and wordfence-waf.php: the firewalls of Jetpack and
	// Wordfence load their code by absolute path.
	find := fmt.Sprintf(`cd %s && grep -rlIE --include=.htaccess --include=.user.ini --include=php.ini --include=wp-config.php --include=configuration.php --include=.env --include=config.inc.php --include=settings.dat.php --include=bootstrap.php --include=wordfence-waf.php `+
		`--exclude-dir=logs --exclude-dir=sessions --exclude-dir=varnish --exclude-dir=node_modules --exclude-dir=.git `+
		`-e 'php_(admin_)?(value|flag)' -e 'x-httpd-' -e 'lsphp' -e '%%\{(HTTPS|SERVER_PORT)\}' -e %s . 2>/dev/null | head -2000 || true`, home, remote.Quote(t.SourceHome))
	out, err := dst.Run(ctx, find)
	if err != nil {
		return fail(store.CodeData, "find files to adapt: %v", err)
	}
	files := strings.Fields(out)
	sort.Strings(files)

	iniByDir := map[string]map[string]string{}
	for _, f := range files {
		f = strings.TrimPrefix(f, "./")
		if strings.ContainsAny(f, "'\"`$\\") {
			continue
		}
		p := t.TargetHome + "/" + f
		content, err := dst.Run(ctx, "cat "+remote.Quote(p))
		if err != nil {
			lg.Warn("read %s: %v", f, err)
			continue
		}
		next, nPaths := rewrite.HomePaths(content, t.SourceHome, t.TargetHome)
		nPHP, nTLS := 0, 0
		if path.Base(f) == ".htaccess" {
			var ini map[string]string
			next, ini, nPHP = rewrite.HTAccess(next)
			next, nTLS = rewrite.HTTPSBehindProxy(next)
			if len(ini) > 0 {
				dir := path.Dir(f)
				if iniByDir[dir] == nil {
					iniByDir[dir] = map[string]string{}
				}
				for k, v := range ini {
					iniByDir[dir][k] = v
				}
			}
		}
		if next == content {
			continue
		}
		if err := writeKeepingOriginal(ctx, dst, p, next); err != nil {
			return fail(store.CodeData, "rewrite %s: %v", f, err)
		}
		var what []string
		if nPHP > 0 {
			what = append(what, fmt.Sprintf("%d PHP line(s) disabled", nPHP))
		}
		if nPaths > 0 {
			what = append(what, fmt.Sprintf("%d home path(s)", nPaths))
		}
		if nTLS > 0 {
			what = append(what, fmt.Sprintf("%d https redirect(s) made to stop behind CP4's proxy", nTLS))
		}
		lg.Info("%s: %s", f, strings.Join(what, ", "))
	}

	// PHP files that load code by the old home's absolute path: only their
	// require/include lines change.
	done := map[string]bool{}
	for _, f := range files {
		done[strings.TrimPrefix(f, "./")] = true
	}
	incl := fmt.Sprintf(`cd %s && grep -rlIF --include='*.php' --exclude-dir=logs --exclude-dir=sessions --exclude-dir=varnish --exclude-dir=node_modules --exclude-dir=.git --exclude-dir=cache -e %s . 2>/dev/null | head -2000 || true`,
		home, remote.Quote(t.SourceHome+"/"))
	if out, err := dst.Run(ctx, incl); err != nil {
		lg.Warn("find PHP files with the old home: %v", err)
	} else {
		var fixed []string
		for _, f := range strings.Fields(out) {
			f = strings.TrimPrefix(f, "./")
			if done[f] || strings.ContainsAny(f, "'\"`$\\") {
				continue
			}
			p := t.TargetHome + "/" + f
			content, err := dst.Run(ctx, "cat "+remote.Quote(p))
			if err != nil {
				continue
			}
			next, n := rewrite.IncludePaths(content, t.SourceHome, t.TargetHome)
			if n == 0 {
				continue
			}
			// No .pre-migration copy: in a web folder the server would hand
			// out that copy of a PHP file as text.
			if _, err := dst.RunInput(ctx, "cat > "+remote.Quote(p+".tmp")+" && mv "+remote.Quote(p+".tmp")+" "+remote.Quote(p), strings.NewReader(next)); err != nil {
				return fail(store.CodeData, "rewrite %s: %v", f, err)
			}
			fixed = append(fixed, f)
		}
		if len(fixed) > 0 {
			lg.Info("old home path in the require/include lines of %d PHP file(s): %s", len(fixed), strings.Join(fixed, ", "))
		}
	}

	// The account-wide selector values go to every site folder; values from
	// an .htaccess win for their own folder.
	if len(t.PHPOptions) > 0 {
		for _, s := range r.Sites {
			if iniByDir[s.Dir] == nil {
				iniByDir[s.Dir] = map[string]string{}
			}
			for k, v := range t.PHPOptions {
				if _, set := iniByDir[s.Dir][k]; !set {
					iniByDir[s.Dir][k] = v
				}
			}
		}
	}
	dirs := make([]string, 0, len(iniByDir))
	for d := range iniByDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		p := t.TargetHome + "/" + d + "/.user.ini"
		existing, _ := dst.Run(ctx, "cat "+remote.Quote(p)+" 2>/dev/null || true")
		next, keys := rewrite.UserINI(existing, iniByDir[d])
		if len(keys) == 0 {
			continue
		}
		if _, err := dst.RunInput(ctx, "cat > "+remote.Quote(p+".tmp")+" && mv "+remote.Quote(p+".tmp")+" "+remote.Quote(p), strings.NewReader(next)); err != nil {
			return fail(store.CodeData, "write %s/.user.ini: %v", d, err)
		}
		line := fmt.Sprintf("%s/.user.ini: %s", d, strings.Join(keys, ", "))
		r.PHPSettings = append(r.PHPSettings, line)
		lg.Info("PHP settings → %s", line)
	}
	return nil
}

// writeKeepingOriginal replaces a file on the target, keeping the original
// next to it once as <file>.pre-migration.
func writeKeepingOriginal(ctx context.Context, h remote.Host, p, content string) error {
	cmd := fmt.Sprintf("test -f %[1]s.pre-migration || cp -p %[1]s %[1]s.pre-migration; cat > %[1]s.tmp && mv %[1]s.tmp %[1]s", remote.Quote(p))
	_, err := h.RunInput(ctx, cmd, strings.NewReader(content))
	return err
}

// fixDBHomePaths replaces the cPanel home with the CP4 one in every
// WordPress database of the account. WordPress and its plugins keep
// absolute paths in options (upload_path, a PDF invoice template folder,
// cache configs); left at /home/<user> the theme cannot write its CSS and
// uploads fail. wp-cli keeps serialized values intact. It runs once the
// databases are imported and wp-config.php names them; again it finds
// nothing, so a retry changes nothing. A failure is only a warning.
func (w *Worker) fixDBHomePaths(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) {
	t := &job.Target
	if len(t.Databases) == 0 {
		return
	}
	configs, err := w.siteConfigs(ctx, job, dst)
	if err != nil {
		lg.Warn("home paths in the database: find wp-config.php: %v", err)
		return
	}
	for _, p := range configs {
		if path.Base(p) != "wp-config.php" {
			continue
		}
		cmd := wpHomePathsCommand(path.Dir(p), t.SourceHome, t.TargetHome)
		if cmd == "" {
			return
		}
		rel := strings.TrimPrefix(p, t.TargetHome+"/")
		out, err := dst.Run(ctx, cmd)
		if err != nil {
			lg.Warn("%s: home paths in the database not replaced: %v", rel, err)
			continue
		}
		if n := wpCount(out); n > 0 {
			lg.Info("%s: %d home path(s) in the database", rel, n)
		}
		// An upload_path from a move before cPanel (/home/cust1234/…,
		// /var/www/vhosts/…) is no home of this account.
		out, err = dst.Run(ctx, wpUploadPathCommand(path.Dir(p)))
		if err != nil {
			lg.Warn("%s: upload_path not checked: %v", rel, err)
			continue
		}
		switch out = strings.TrimSpace(out); {
		case strings.HasPrefix(out, "set "):
			lg.Info("%s: upload_path %s does not exist here; set to the site's wp-content/uploads", rel, strings.TrimPrefix(out, "set "))
		case strings.HasPrefix(out, "missing "):
			lg.Warn("%s: upload_path %s does not exist here and the site has no wp-content/uploads; uploads and generated CSS will fail", rel, strings.TrimPrefix(out, "missing "))
		}
	}
}

// wpUploadPathCommand points WordPress's upload_path at the site's own
// wp-content/uploads when it names an absolute folder that does not exist
// on this server. When it ends in wp-content/uploads, the folder before
// that is the site's old one, which other options name too (a PDF
// template, a cache config): that folder is replaced by this one in the
// whole database first, if it is at least two levels deep. It prints
// "set <old>" or "missing <old>", or nothing when upload_path is empty,
// relative or an existing folder.
func wpUploadPathCommand(dir string) string {
	wp := "wp --skip-plugins --skip-themes "
	return fmt.Sprintf("cd %s && command -v wp >/dev/null || exit 0; "+
		"u=$(%soption get upload_path 2>/dev/null) || exit 0; "+
		`case "$u" in /*) ;; *) exit 0;; esac; `+
		`[ -d "$u" ] && exit 0; `+
		`[ -d wp-content/uploads ] || { echo "missing $u"; exit 0; }; `+
		`case "$u" in */wp-content/uploads) o="${u%%wp-content/uploads}"; case "$o" in /*/*/) `+
		`%ssearch-replace "$o" "$PWD/" --all-tables-with-prefix --precise --skip-columns=guid --format=count >/dev/null;; esac;; esac; `+
		`%soption update upload_path "$PWD/wp-content/uploads" >/dev/null && echo "set $u"`,
		remote.Quote(dir), wp, wp, wp)
}

// wpHomePathsCommand is the wp-cli search-replace of oldHome/ by newHome/
// in the tables of the WordPress install in dir. Only whole folders ("/"
// after the home), never guid (post identifiers), plugins and themes not
// loaded. Empty when there is nothing to replace.
func wpHomePathsCommand(dir, oldHome, newHome string) string {
	oldHome, newHome = strings.TrimSuffix(oldHome, "/"), strings.TrimSuffix(newHome, "/")
	if oldHome == "" || newHome == "" || oldHome == newHome {
		return ""
	}
	return fmt.Sprintf("cd %s && command -v wp >/dev/null || exit 0; "+
		"wp search-replace %s %s --all-tables-with-prefix --precise --skip-columns=guid --skip-plugins --skip-themes --report-changed-only --format=count",
		remote.Quote(dir), remote.Quote(oldHome+"/"), remote.Quote(newHome+"/"))
}

// wpCount reads the number wp search-replace --format=count prints last.
func wpCount(out string) int {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	n, err := strconv.Atoi(strings.TrimSpace(lines[len(lines)-1]))
	if err != nil {
		return 0
	}
	return n
}

// fixIndexOrder gives a site folder that holds both index.php and
// index.html the order it had on cPanel, where index.php comes first; on
// CP4 the same folder would open index.html.
func (w *Worker) fixIndexOrder(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) error {
	t := &job.Target
	for _, dir := range siteDirs(t) {
		if strings.ContainsAny(dir, "'\"`$\\") {
			continue
		}
		q := remote.Quote(dir)
		both, err := dst.Run(ctx, fmt.Sprintf("cd %s 2>/dev/null && test -f index.php && { test -f index.html || test -f index.htm; } && echo both || true", q))
		if err != nil || strings.TrimSpace(both) != "both" {
			continue
		}
		p := dir + "/.htaccess"
		rel := strings.TrimPrefix(p, t.TargetHome+"/")
		content, _ := dst.Run(ctx, "cat "+remote.Quote(p)+" 2>/dev/null || true")
		next, changed := rewrite.IndexOrder(content)
		if !changed {
			continue
		}
		if content == "" {
			_, err = dst.RunInput(ctx, "cat > "+remote.Quote(p+".tmp")+" && mv "+remote.Quote(p+".tmp")+" "+remote.Quote(p), strings.NewReader(next))
		} else {
			err = writeKeepingOriginal(ctx, dst, p, next)
		}
		if err != nil {
			return fail(store.CodeData, "write %s: %v", rel, err)
		}
		lg.Info("%s: index.php now opens before index.html, as on cPanel", rel)
	}
	return nil
}

// siteDirs are the absolute target folders of every site.
func siteDirs(t *store.Target) []string {
	var ds []string
	for _, s := range t.Report.Sites {
		ds = append(ds, t.TargetHome+"/"+s.Dir)
	}
	if len(ds) == 0 {
		ds = []string{t.TargetDocroot}
	}
	return ds
}

// siteConfigs finds the application config files of every site folder
// (top level and one or two folders down: a shop in public_html/shop).
func (w *Worker) siteConfigs(ctx context.Context, job *store.Job, dst remote.Host) ([]string, error) {
	t := &job.Target
	var dirs []string
	for _, s := range t.Report.Sites {
		dirs = append(dirs, remote.Quote(t.TargetHome+"/"+s.Dir))
	}
	if len(dirs) == 0 {
		dirs = []string{remote.Quote(t.TargetDocroot)}
	}
	// MODX and CMS Builder keep their config two folders inside the site,
	// so that search goes two levels deeper.
	skip := `-not -path '*/node_modules/*' -not -path '*/vendor/*' -not -path '*/wp-content/*' 2>/dev/null`
	out, err := dst.Run(ctx, "{ find "+strings.Join(dirs, " ")+` -maxdepth 3 -type f \( -name wp-config.php -o -name configuration.php -o -name .env \) `+skip+
		"; find "+strings.Join(dirs, " ")+` -maxdepth 5 -type f \( -path '*/manager/includes/config.inc.php' -o -path '*/core/config/config.inc.php' -o -path '*/data/settings.dat.php' -o -path '*/app/etc/local.xml' -o -path '*/sites/default/settings.php' -o -path '*/typo3conf/localconf.php' -o -path '*/app/config/parameters.php' -o -path '*/config/settings.inc.php' \) `+skip+
		// Bedrock (WordPress) keeps its .env next to config/application.php,
		// outside the docroot: the home or a folder in it.
		"; find "+remote.Quote(t.TargetHome)+` -maxdepth 3 -type f -path '*/config/application.php' -not -path '*/vendor/*' -not -path '*/node_modules/*' 2>/dev/null | while IFS= read -r a; do r="${a%/config/application.php}"; [ -f "$r/.env" ] && grep -qi dotenv "$a" && printf '%s\n' "$r/.env"; done`+
		"; } | sort -u || true")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Fields(out) {
		if !strings.ContainsAny(f, "'\"`$\\") {
			files = append(files, f)
		}
	}
	return files, nil
}

// ---- PHP limits and extensions ---------------------------------------------

var memChoices = []int{128, 256, 512, 1024}

// memoryMB reads a php.ini size ("512M", "1G", "-1").
func memoryMB(v string) int {
	v = strings.ToUpper(strings.TrimSpace(v))
	if v == "-1" {
		return 1024
	}
	mult := 1.0 / (1024 * 1024)
	switch {
	case strings.HasSuffix(v, "G"):
		mult, v = 1024, strings.TrimSuffix(v, "G")
	case strings.HasSuffix(v, "M"):
		mult, v = 1, strings.TrimSuffix(v, "M")
	case strings.HasSuffix(v, "K"):
		mult, v = 1.0/1024, strings.TrimSuffix(v, "K")
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0
	}
	return int(n * mult)
}

// applyPHPLimits sets the website's memory limit in CP4 from the largest
// memory_limit the account used, and reports PHP extensions the cPanel
// server had that CP4 lacks.
func (w *Worker) applyPHPLimits(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) {
	t := &job.Target
	r := &t.Report
	want := memoryMB(t.PHPOptions["memory_limit"])
	out, _ := dst.Run(ctx, "cd "+remote.Quote(t.TargetHome)+" && cat "+siteINIs(t)+" 2>/dev/null | grep -i '^ *memory_limit' || true")
	for _, line := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(line, "="); ok {
			if mb := memoryMB(strings.Trim(strings.TrimSpace(v), `"`)); mb > want {
				want = mb
			}
		}
	}
	if want > 0 {
		choice := memChoices[len(memChoices)-1]
		for _, c := range memChoices {
			if c >= want {
				choice = c
				break
			}
		}
		if comp, err := w.cp4.Component(ctx, t.AppID, t.PHPComponentID); err != nil {
			lg.Warn("memory limit: %v", err)
		} else if cur, _ := strconv.Atoi(comp.Param("app_memory_limit")); cur < choice {
			if err := w.cp4.PatchComponent(ctx, t.AppID, comp, map[string]any{"app_memory_limit": strconv.Itoa(choice)}); err != nil {
				lg.Warn("set memory limit %d MB: %v", choice, err)
				r.AddFollowUp(fmt.Sprintf("Set the website's PHP memory limit to %d MB in CP4 (the site used %d MB): %v", choice, want, err))
			} else {
				r.MemoryLimit = fmt.Sprintf("%d MB", choice)
				lg.Info("PHP memory limit set to %d MB (the site used %d MB on cPanel)", choice, want)
				_, _ = w.waitComponent(ctx, t.AppID, t.PHPComponentID, 5*time.Minute)
			}
		} else {
			r.MemoryLimit = fmt.Sprintf("%d MB", cur)
		}
	}

	if len(t.SourcePHPExtensions) > 0 {
		mods, err := dst.Run(ctx, "php -m 2>/dev/null")
		if err != nil {
			lg.Warn("PHP extensions on CP4: %v", err)
			return
		}
		if missing := missingExtensions(t.SourcePHPExtensions, mods); len(missing) > 0 {
			lg.Warn("PHP extensions enabled on cPanel but not on CP4: %s", strings.Join(missing, ", "))
			r.AddFollowUp("PHP extensions enabled on the cPanel server but missing on CP4: " + strings.Join(missing, ", "))
		}
	}
}

// siteINIs is the .user.ini of every site folder, relative to the home.
func siteINIs(t *store.Target) string {
	var fs []string
	for _, s := range t.Report.Sites {
		fs = append(fs, remote.Quote(s.Dir+"/.user.ini"))
	}
	if len(fs) == 0 {
		return "public_html/.user.ini"
	}
	return strings.Join(fs, " ")
}

// extensionAlias maps CloudLinux selector names to `php -m` names; "" for
// ones that are built in or gone in current PHP.
var extensionAlias = map[string]string{
	"nd_mysqli": "mysqli", "nd_pdo_mysql": "pdo_mysql", "nd_mysql": "", "mysqlnd": "mysqlnd", "pdo": "pdo",
	"json": "", "timezonedb": "", "wddx": "", "mysql": "", "ereg": "", "mcrypt": "", "recode": "",
	"opcache": "zend opcache", "ioncube_loader": "ioncube loader", "zend_guard_loader": "",
}

func missingExtensions(source []string, phpM string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(phpM, "\n") {
		have[strings.ToLower(strings.TrimSpace(l))] = true
	}
	var missing []string
	for _, e := range source {
		n := strings.ToLower(e)
		if a, ok := extensionAlias[n]; ok {
			n = a
		}
		if n == "" || have[n] {
			continue
		}
		missing = append(missing, e)
	}
	return missing
}

// ---- crons -----------------------------------------------------------------

// migrateCrons creates the account's cron jobs on the website, with paths
// and PHP binaries adapted. CP4 builds a cron asynchronously; one that ends
// in a failed state is removed again and reported.
func (w *Worker) migrateCrons(ctx context.Context, job *store.Job, lg *jobLog) {
	t := &job.Target
	r := &t.Report
	if len(r.Crons) == 0 {
		return
	}
	existing, err := w.cp4.Crons(ctx, t.AppID, t.PHPComponentID)
	if err != nil {
		lg.Warn("cron jobs on CP4: %v", err)
	}
	for i := range r.Crons {
		c := &r.Crons[i]
		c.Command = rewrite.CronCommand(c.Original, t.SourceHome, t.TargetHome)
		if c.Status == "created" {
			continue
		}
		for _, e := range existing {
			if e.Command == c.Command && e.Schedule == c.Schedule && e.Status != "creating_failed" {
				c.CronID, c.Status, c.Note = e.ID, "created", ""
			}
		}
		if c.Status == "created" {
			continue
		}
		name := fmt.Sprintf("cpanel cron %d", i+1)
		cr, err := w.cp4.CreateCron(ctx, t.AppID, t.PHPComponentID, t.SystemID, name, c.Command, c.Schedule)
		if err != nil {
			c.Status, c.Note = "failed", err.Error()
			lg.Warn("cron %q: %v", c.Schedule+" "+c.Command, err)
			r.AddFollowUp(fmt.Sprintf("Cron job not created in CP4: %s %s (%v)", c.Schedule, c.Command, err))
			continue
		}
		c.CronID = cr.ID
		status := cr.Status
		// CP4 can take minutes before it runs the task, and only then says
		// whether the server accepted the cron.
		for deadline := time.Now().Add(6 * time.Minute); status == "creating" && time.Now().Before(deadline); {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			if g, err := w.cp4.GetCron(ctx, t.AppID, t.PHPComponentID, cr.ID); err == nil {
				status = g.Status
			}
		}
		switch {
		case status == "ok":
			c.Status, c.Note = "created", ""
			lg.Info("cron created: %s %s", c.Schedule, c.Command)
		case status == "creating":
			c.Status, c.Note = "created", "CP4 is still setting it up"
			lg.Info("cron submitted (CP4 still busy): %s %s", c.Schedule, c.Command)
		default:
			// The status says only that it failed; the reason is in CP4's
			// job history (read before the cron is removed again).
			reason, herr := w.cp4.CronFailure(ctx, t.PHPComponentID, cr.ID)
			switch {
			case herr != nil:
				reason = "CP4 job history not readable: " + herr.Error()
			case reason == "":
				reason = "CP4's job history holds no error for it"
			}
			_ = w.cp4.DeleteCron(ctx, t.AppID, t.PHPComponentID, cr.ID)
			c.CronID, c.Status, c.Note = 0, "failed", "CP4: "+status+": "+reason
			lg.Warn("cron %s %s: CP4 reported %s (cron %d on component %d): %s", c.Schedule, c.Command, status, cr.ID, t.PHPComponentID, reason)
			r.AddFollowUp(fmt.Sprintf("Cron job not created in CP4 (%s): %s %s — %s", status, c.Schedule, c.Command, reason))
		}
		_ = w.st.Save(job)
	}
}

// ---- VERIFY: the other domains ---------------------------------------------

// maxOtherSites bounds how many other domains are checked per account.
const maxOtherSites = 25

// verifyOtherSites compares the homepage of the account's other domains on
// the cPanel server and on CP4, both pinned. A domain the cPanel server
// itself no longer serves properly (not 200) is skipped. Returns a note per
// domain that fails.
func (w *Worker) verifyOtherSites(ctx context.Context, job *store.Job, lg *jobLog) []string {
	t := &job.Target
	if t.SourceIP == "" {
		return nil
	}
	var fails []string
	checked := 0
	for _, s := range t.Report.Sites {
		if s.ComponentID == 0 {
			continue // not set up in CP4: already a follow-up
		}
		for _, d := range s.Domains {
			if d == job.Domain {
				continue
			}
			if cpanelServiceName(d) {
				// cpanel.<domain> and webmail.<domain> open cPanel's own
				// login on the old server (or a cPanel proxy script in
				// the account): not a website, and CP4 has no such page.
				lg.Info("  %s: skipped (a cPanel service name, not a website)", d)
				continue
			}
			if checked >= maxOtherSites {
				lg.Info("other domains: only the first %d checked", maxOtherSites)
				return fails
			}
			checked++
			res, err := verify.Compare(ctx, verify.Options{
				Domain: d, SourceIP: t.SourceIP, TargetIP: job.TargetServerIP,
				Threshold: w.cfg.Migration.VerifyThreshold, Timeout: w.cfg.VerifyTimeout(),
			})
			switch {
			case err != nil && strings.HasPrefix(err.Error(), "source"):
				lg.Info("  %s: skipped (cPanel server: %v)", d, err)
			case err != nil:
				lg.Warn("  %s: %v", d, err)
				fails = append(fails, d+": "+err.Error())
			case res.SourceStatus != 200:
				lg.Info("  %s: skipped (cPanel server answers HTTP %d)", d, res.SourceStatus)
			case res.Passed:
				lg.Info("  %s: %.1f%%", d, res.Score*100)
			default:
				lg.Warn("  %s: %s", d, strings.Join(res.Notes, "; "))
				fails = append(fails, d+": "+strings.Join(res.Notes, "; "))
			}
		}
	}
	return fails
}

// cpanelServiceName reports whether name is one of the host names cPanel
// answers itself for every domain (cpanel.<domain>, webmail.<domain>, …).
func cpanelServiceName(name string) bool {
	label, _, ok := strings.Cut(strings.ToLower(name), ".")
	if !ok {
		return false
	}
	switch label {
	case "cpanel", "webmail", "whm", "webdisk", "cpcalendars", "cpcontacts":
		return true
	}
	return false
}

// homeLinksCommand points the symbolic links in home that name a path in
// the cPanel home (srcHome, absolute) at the same path in home: a
// public_html that links to /home/<user>/production/www, a "current"
// release. On CP4 the old path does not exist, and the web server answers
// 403 ("Symbolic link not allowed or link target not accessible"). Other
// links are left alone. It prints one line per link it changed; run again,
// it finds none.
func homeLinksCommand(home, srcHome string) string {
	return fmt.Sprintf(`cd %[1]s || exit 0
find . -xdev \( -lname %[2]s -o -lname %[3]s \) -print 2>/dev/null | while IFS= read -r l; do
  t=$(readlink -- "$l") || continue
  n=%[1]s"${t#%[4]s}"
  ln -sfn -- "$n" "$l" && printf '%%s -> %%s\n' "$l" "$n"
done
true`, remote.Quote(home), remote.Quote(srcHome), remote.Quote(srcHome+"/*"), globEsc(srcHome))
}

// globEsc makes s match only itself in a shell pattern (inside ${t#…}).
func globEsc(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`*?[]\"$'`+"`", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// fixHomeLinks runs homeLinksCommand for the job's account.
func (w *Worker) fixHomeLinks(ctx context.Context, job *store.Job, dst remote.Host, lg *jobLog) {
	t := &job.Target
	src := strings.TrimSuffix(t.SourceHome, "/")
	if src == "" || t.TargetHome == "" || src == strings.TrimSuffix(t.TargetHome, "/") {
		return
	}
	out, err := dst.Run(ctx, homeLinksCommand(t.TargetHome, src))
	if err != nil {
		lg.Warn("symbolic links into %s: %v", src, err)
		return
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" {
			lg.Info("symbolic link %s (pointed into %s)", l, src)
		}
	}
}
