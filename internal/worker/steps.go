package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/dnscheck"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/rewrite"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/verify"
)

// ---- shared helpers --------------------------------------------------------

func (w *Worker) knownHosts() string {
	_ = os.MkdirAll(w.cfg.Migration.StateDir, 0o700)
	return filepath.Join(w.cfg.Migration.StateDir, "known_hosts")
}

// sourceHost finds the cPanel server that has the job's account: the one
// the job names, or else the first configured server that has it.
func (w *Worker) sourceHost(ctx context.Context, job *store.Job, lg *jobLog) (remote.Host, error) {
	if !source.ValidAccount(job.CPanelUser) {
		return remote.Host{}, fail(store.CodeInvalidInput, "invalid cPanel user %q", job.CPanelUser)
	}
	try := func(name string) (remote.Host, bool, error) {
		s, ok := w.cfg.Migration.CPanelServers[name]
		if !ok {
			return remote.Host{}, false, fmt.Errorf("source server %q is not in migration.cpanel_servers", name)
		}
		h := remote.Host{Addr: s.Host, Port: s.Port, User: s.User, KeyFile: s.PrivateKey, KnownHosts: w.knownHosts(), Sudo: s.Sudo}
		has, err := source.HasAccount(ctx, h, job.CPanelUser)
		return h, has, err
	}
	if job.SourceServer != "" {
		h, has, err := try(job.SourceServer)
		if err != nil {
			return h, fail(store.CodeNoSource, "%v", err)
		}
		if !has {
			return h, fail(store.CodeNoSource, "account %s not found on %s", job.CPanelUser, job.SourceServer)
		}
		return h, nil
	}
	names := make([]string, 0, len(w.cfg.Migration.CPanelServers))
	for n := range w.cfg.Migration.CPanelServers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h, has, err := try(n)
		if err != nil {
			lg.Warn("probe %s: %v", n, err)
			continue
		}
		if has {
			job.SourceServer = n
			lg.Info("account %s found on %s", job.CPanelUser, n)
			return h, nil
		}
	}
	return remote.Host{}, fail(store.CodeNoSource, "account %s not found on any configured cPanel server", job.CPanelUser)
}

func (w *Worker) targetHost(job *store.Job) remote.Host {
	return remote.Host{
		Addr: job.TargetServerIP, Port: 22, User: job.Target.SSHUser,
		KeyFile: w.cfg.Migration.TargetSSH.PrivateKey, KnownHosts: w.knownHosts(),
	}
}

func (w *Worker) sharedPackageID(ctx context.Context) (int, error) {
	if w.cfg.Migration.PackageID != 0 {
		return w.cfg.Migration.PackageID, nil
	}
	w.packageMu.Lock()
	defer w.packageMu.Unlock()
	if w.packageID == 0 {
		id, err := w.cp4.SharedPackageID(ctx, w.cfg.Migration.PackageType)
		if err != nil {
			return 0, err
		}
		w.packageID = id
	}
	return w.packageID, nil
}

// waitComponent polls a component until CP4 reports it "ok".
func (w *Worker) waitComponent(ctx context.Context, appID, compID int, timeout time.Duration) (*cp4.Component, error) {
	deadline := time.Now().Add(timeout)
	for {
		c, err := w.cp4.Component(ctx, appID, compID)
		if err == nil && c.Status == "ok" {
			return c, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return c, fmt.Errorf("component %d still %q after %s", compID, c.Status, timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func password() string {
	const lower, upper, digits = "abcdefghijkmnpqrstuvwxyz", "ABCDEFGHJKLMNPQRSTUVWXYZ", "23456789"
	all := lower + upper + digits
	pick := func(set string) byte {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		return set[n.Int64()]
	}
	b := []byte{pick(lower), pick(upper), pick(digits)}
	for len(b) < 24 {
		b = append(b, pick(all))
	}
	// shuffle
	for i := len(b) - 1; i > 0; i-- {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		j := int(n.Int64())
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

// ---- PROVISION -------------------------------------------------------------

// ensureOrgRole gives the organisation the role the package needs (CP4
// refuses to build a KMO package for an organisation without the KMO
// role) and keeps the roles it has. With write off (the audit) it only
// says what it would do.
func (w *Worker) ensureOrgRole(ctx context.Context, org int, write bool, lg *jobLog) error {
	role := w.cfg.Migration.OrganisationRole
	if role == "" {
		return nil
	}
	roles, err := w.cp4.OrganisationRoles(ctx, org)
	if err != nil {
		return fail(store.CodeProvision, "roles of organisation %d: %v", org, err)
	}
	if slices.Contains(roles, role) {
		return nil
	}
	if !write {
		lg.Info("organisation %d lacks the role %s (has: %s): it would be added", org, role, strings.Join(roles, ", "))
		return nil
	}
	if err := w.cp4.SetOrganisationRoles(ctx, org, append(slices.Clone(roles), role)); err != nil {
		return fail(store.CodeProvision, "add role %s to organisation %d: %v", role, org, err)
	}
	lg.Info("role %s added to organisation %d (it had: %s)", role, org, strings.Join(roles, ", "))
	return nil
}

func (w *Worker) provision(ctx context.Context, job *store.Job, lg *jobLog) error {
	if job.CP4OrganisationID == nil {
		return fail(store.CodeMissingOrg, "client %d has no CP4 organisation", job.ClientID)
	}
	if !source.ValidDomain(job.Domain) {
		return fail(store.CodeInvalidInput, "invalid domain %q", job.Domain)
	}
	org := *job.CP4OrganisationID
	t := &job.Target

	// Source first: no project is built for an account that cannot be read.
	src, err := w.sourceHost(ctx, job, lg)
	if err != nil {
		return err
	}
	acct, err := source.Inspect(ctx, src, job.CPanelUser, job.Domain)
	if err != nil {
		return fail(store.CodeNoSource, "inspect %s on %s: %v", job.CPanelUser, job.SourceServer, err)
	}
	t.SourceDocroot, t.PHPVersion = acct.Docroot, acct.PHPVersion
	lg.Info("source: docroot %s, PHP %s, databases %v", acct.Docroot, orDash(acct.PHPVersion), acct.Databases)
	if _, err := w.inspectAccount(ctx, job, src, acct, lg); err != nil {
		return err
	}
	_ = w.st.Save(job)

	// The project. Looked up by name before building, so a retry after a
	// failure half-way does not build a second one.
	if t.AppID == 0 {
		app, err := w.cp4.FindApp(ctx, org, job.Domain)
		if err != nil {
			return err
		}
		if app != nil {
			lg.Info("project %q already exists (app %d), reusing it", job.Domain, app.ID)
			t.AppID = app.ID
		}
	}
	if t.AppID == 0 && len(t.Report.Sites) > store.MaxSites {
		// CP4 refuses the virtual hosts past its limit, so the account
		// would land half on CP4. An existing project goes on as before.
		return fail(store.CodeTooManySites, "%s has %d sites (folders with a website) and a CP4 project holds at most %d: nothing was created in CP4; split the account or raise the limit in CP4 first",
			job.CPanelUser, len(t.Report.Sites), store.MaxSites)
	}
	if t.AppID == 0 {
		pkg, err := w.sharedPackageID(ctx)
		if err != nil {
			return err
		}
		if err := w.ensureOrgRole(ctx, org, true, lg); err != nil {
			return err
		}
		if next, ok := w.takeNewSite(); !ok {
			return &waitNewSite{next: next}
		}
		lg.Info("building project %q from package %d for organisation %d", job.Domain, pkg, org)
		rtID, err := w.cp4.CreateRootTask(ctx, pkg, org, job.Domain)
		if err != nil {
			return err
		}
		lg.Info("CP4 root task %d started; waiting for the package to be built", rtID)
		rt, err := w.cp4.WaitRootTask(ctx, rtID, 20*time.Minute, func(rt *cp4.RootTask) {
			// Record the app as soon as it exists, so the dashboard links
			// it and a restart finds it, while CP4 is still building.
			if id := cp4.ProjectFromRootTask(rt).AppID; id != 0 && t.AppID == 0 {
				t.AppID = id
				job.CP4ProjectID = &t.AppID
				_ = w.st.Save(job)
				lg.Info("project created: app %d (CP4 is still building its components)", id)
			}
		})
		if rt != nil {
			p := cp4.ProjectFromRootTask(rt)
			t.AppID, t.PHPComponentID, t.PHPComponentName = p.AppID, p.PHPComponentID, p.PHPComponentName
			t.MySQLComponentID, t.MySQLName, t.SSHUser, t.SystemID = p.MySQLComponentID, p.MySQLName, p.SSHUser, p.SystemID
		}
		if t.AppID != 0 {
			job.CP4ProjectID = &t.AppID
			_ = w.st.Save(job)
		}
		if err != nil {
			return err
		}
		lg.Info("project built: app %d", t.AppID)
	}
	job.CP4ProjectID = &t.AppID
	w.setBillingEnd(ctx, job, lg)

	// Components, read back from CP4 rather than trusted from the root task.
	comps, err := w.cp4.Components(ctx, t.AppID)
	if err != nil {
		return err
	}
	for _, c := range comps {
		switch {
		case c.Type == "php" && (t.PHPComponentID == 0 || t.PHPComponentID == c.ID):
			t.PHPComponentID, t.PHPComponentName = c.ID, c.Name
		case c.Type == "mysql" && t.MySQLComponentID == 0:
			t.MySQLComponentID, t.MySQLName = c.ID, c.Name
		}
	}
	if t.PHPComponentID == 0 {
		return fail(store.CodeProvision, "project %d has no PHP component", t.AppID)
	}
	job.CP4WebsiteID = &t.PHPComponentID

	php, err := w.waitComponent(ctx, t.AppID, t.PHPComponentID, 10*time.Minute)
	if err != nil {
		return err
	}
	// The web server first: it says which PHP versions it offers.
	if php.System != nil {
		t.SystemID = php.System.ID
	} else if t.SystemID == 0 {
		// A package project sits in a system group: its website is on the
		// machine of the group that runs PHP.
		id, name, err := w.groupSystemRunning(ctx, t.AppID, "php", "")
		if err != nil {
			return fail(store.CodeProvision, "find the web server: %v", err)
		}
		t.SystemID = id
		lg.Info("web server: %s (system %d)", name, id)
	}

	// PHP: the version the site runs on the cPanel server, or the closest
	// one the web server offers.
	if t.PHPVersion == "" {
		lg.Warn("PHP version on the cPanel server unknown; keeping CP4's %s", php.Param("version"))
	} else {
		offered, err := w.cp4.SystemPHPVersions(ctx, t.SystemID)
		if err != nil {
			lg.Warn("PHP versions of system %d: %v", t.SystemID, err)
		}
		want, why := ChoosePHP(t.PHPVersion, offered)
		if why != "" {
			lg.Warn("%s", why)
		}
		if cur := php.Param("version"); cur != want {
			if err := w.cp4.PatchComponent(ctx, t.AppID, php, map[string]any{"version": want}); err != nil {
				return fail(store.CodeProvision, "set PHP %s (the cPanel server runs %s): %v", want, t.PHPVersion, err)
			}
			lg.Info("PHP version set to %s (was %s; the cPanel server runs %s)", want, cur, t.PHPVersion)
			if php, err = w.waitComponent(ctx, t.AppID, t.PHPComponentID, 10*time.Minute); err != nil {
				return err
			}
		} else {
			lg.Info("PHP %s, as on the cPanel server", cur)
		}
	}
	if u := php.Param("user"); u != "" {
		t.SSHUser = u
	}
	if !source.ValidUser(t.SSHUser) {
		return fail(store.CodeProvision, "PHP component has unusable SSH user %q", t.SSHUser)
	}
	t.TargetHome = "/var/web/" + t.SSHUser
	// The main site keeps its folder: the website serves public_html unless
	// cPanel served the domain from elsewhere in the home.
	mainDir := t.Report.Sites[0].Dir
	t.TargetDocroot = t.TargetHome + "/" + mainDir
	if want := "/" + mainDir; strings.TrimSuffix(php.Param("path"), "/") != want {
		if err := w.cp4.PatchComponent(ctx, t.AppID, php, map[string]any{"path": want}); err != nil {
			return fail(store.CodeProvision, "serve the website from %s: %v", want, err)
		}
		lg.Info("website document root set to %s (was %s)", want, php.Param("path"))
		if php, err = w.waitComponent(ctx, t.AppID, t.PHPComponentID, 10*time.Minute); err != nil {
			return err
		}
	}
	v4, _, err := w.cp4.SystemIPs(ctx, t.SystemID)
	if err != nil {
		return err
	}
	job.TargetServerIP = v4

	// Hostnames on the website. handleDns stays off: DNS moves at cutover.
	urls, err := w.cp4.ComponentURLs(ctx, t.AppID, t.PHPComponentID)
	if err != nil {
		return err
	}
	ours := map[string]bool{}
	for _, d := range t.Report.Domains() {
		ours[d], ours["www."+d] = true, true
	}
	for _, u := range urls {
		if job.CP4DemoURL == "" || u.Primary {
			if !ours[strings.ToLower(u.Content)] {
				job.CP4DemoURL = "https://" + u.Content
			}
		}
	}
	// The domain and its other names on the website; the account's other
	// folders as virtual hosts.
	if err := w.provisionSites(ctx, job, php, lg); err != nil {
		return err
	}
	_ = w.st.Save(job)

	// Databases: the one the site's config names goes to the package's
	// MySQL component, any others get a component of their own.
	if err := w.provisionDatabases(ctx, job, src, acct, lg); err != nil {
		return err
	}

	if id := w.cfg.Migration.TargetSSH.SSHKeyID; id != 0 {
		lg.Info("linking SSH key %d to the website", id)
		if err := w.cp4.LinkSSHKey(ctx, t.AppID, t.PHPComponentID, id, 5*time.Minute); err != nil {
			return err
		}
	}
	lg.Info("target: %s@%s:%s, demo %s", t.SSHUser, job.TargetServerIP, t.TargetDocroot, orDash(job.CP4DemoURL))
	return nil
}

func (w *Worker) provisionDatabases(ctx context.Context, job *store.Job, src remote.Host, acct *source.Account, lg *jobLog) error {
	t := &job.Target
	if len(acct.Databases) == 0 {
		lg.Info("no databases to migrate")
		return nil
	}
	// The database the site's own config file names comes first.
	primary := ""
	for _, f := range rewrite.Files {
		out, err := src.Run(ctx, "cat "+remote.Quote(acct.Docroot+"/"+f.Path)+" 2>/dev/null || true")
		if err == nil {
			if n := rewrite.ConfiguredDBName(f.Path, out); n != "" {
				primary = n
				lg.Info("%s uses database %s", f.Path, n)
				break
			}
		}
	}
	ordered := []string{}
	for _, d := range acct.Databases {
		if d == primary {
			ordered = append([]string{d}, ordered...)
		} else {
			ordered = append(ordered, d)
		}
	}
	if primary == "" && len(ordered) > 1 {
		lg.Warn("no config file names a database; %s goes to the package database", ordered[0])
	}

	legacy := legacyMySQL(t.PHPVersion)
	if legacy != "" {
		if err := w.retireNewMySQL(ctx, job, legacy, lg); err != nil {
			return err
		}
	}

	for i, srcDB := range ordered {
		idx := -1
		for j := range t.Databases {
			if t.Databases[j].Source == srcDB {
				idx = j
			}
		}
		if idx < 0 {
			t.Databases = append(t.Databases, store.Database{Source: srcDB})
			idx = len(t.Databases) - 1
		}
		d := &t.Databases[idx] // no append below, so the pointer stays valid
		if d.ComponentID != 0 && componentGone(ctx, w.cp4, t.AppID, d.ComponentID) {
			// Deleted in CP4 after an earlier run: its user is gone too, so
			// every import fails with "Access denied". It is made again and
			// DATA imports into the new one.
			lg.Warn("database component %d for %s no longer exists in CP4: creating it again", d.ComponentID, srcDB)
			if t.MySQLComponentID == d.ComponentID {
				t.MySQLComponentID = 0
			}
			*d = store.Database{Source: srcDB}
			_ = w.st.Save(job)
		}
		if d.ComponentID == 0 {
			if i == 0 && t.MySQLComponentID != 0 && legacy == "" {
				d.ComponentID = t.MySQLComponentID
			} else {
				pass := password()
				name := strings.ReplaceAll(strings.TrimPrefix(srcDB, job.CPanelUser+"_"), "_", "-")
				id, err := w.createMySQL(ctx, t.AppID, t.MySQLComponentID, legacy, name, pass)
				if err != nil {
					return fmt.Errorf("database for %s: %w", srcDB, err)
				}
				d.ComponentID, d.Pass = id, pass
				if legacy != "" {
					lg.Info("created database component %d for %s on MySQL %s (PHP %s cannot log in to MySQL 8)", id, srcDB, legacy, t.PHPVersion)
				} else {
					lg.Info("created database component %d for %s", id, srcDB)
				}
			}
			_ = w.st.Save(job)
		}
		comp, err := w.waitComponent(ctx, t.AppID, d.ComponentID, 10*time.Minute)
		if err != nil {
			return err
		}
		if d.Pass == "" {
			// A package database gets a password CP4 never shows: set one.
			pass := password()
			if err := w.cp4.PatchComponent(ctx, t.AppID, comp, map[string]any{"pass": pass}); err != nil {
				return fmt.Errorf("set password on database %d: %w", d.ComponentID, err)
			}
			d.Pass = pass
			_ = w.st.Save(job)
			if comp, err = w.waitComponent(ctx, t.AppID, d.ComponentID, 10*time.Minute); err != nil {
				return err
			}
		}
		d.User = comp.Param("user")
		d.Name = comp.Param("name")
		if d.Name == "" {
			d.Name = d.User
		}
		d.Host = ""
		dbSystem := 0
		if comp.System != nil {
			dbSystem = comp.System.ID
		} else if id, name, err := w.groupSystemRunning(ctx, t.AppID, "mysql", comp.Param("version")); err == nil {
			dbSystem = id
			lg.Info("database server for %s: %s (system %d)", srcDB, name, id)
		} else {
			lg.Warn("database server for %s: %v", srcDB, err)
		}
		if dbSystem != 0 {
			if h, err := w.cp4.SystemPrivateIP(ctx, dbSystem); err == nil {
				d.Host = h
			} else {
				lg.Warn("database server %d: %v", dbSystem, err)
			}
		}
		if d.Host == "" {
			if h := comp.Param("host"); h != "" && h != "%" {
				d.Host = h
			} else {
				d.Host = "localhost"
			}
		}
		if d.User == "" || d.Name == "" {
			return fail(store.CodeProvision, "database component %d has no user/name yet", d.ComponentID)
		}
		lg.Info("database %s → %s on %s", srcDB, d.Name, d.Host)
		_ = w.st.Save(job)
	}
	return nil
}

// createMySQL adds a database component. CP4 wants the MySQL version named:
// version when given, else that of the package database (packageDB, 0 when there is none), so every
// database of the account lands on the same server, else the version the
// app's system group runs.
func (w *Worker) createMySQL(ctx context.Context, appID, packageDB int, version, name, pass string) (int, error) {
	if version == "" && packageDB != 0 {
		if comp, err := w.cp4.Component(ctx, appID, packageDB); err == nil {
			version = comp.Param("version")
		}
	}
	if version == "" {
		version = w.groupMySQLVersion(ctx, appID)
	}
	if version == "" {
		return 0, fmt.Errorf("no MySQL version found for app %d (package database or system group)", appID)
	}
	return w.cp4.CreateComponent(ctx, appID, map[string]any{
		"name": name, "appcomponenttype": "mysql", "limitGroup": "database", "pass": pass, "version": version,
	})
}

// groupMySQLVersion is the MySQL version a machine in the app's system
// group runs, "" when none is found.
func (w *Worker) groupMySQLVersion(ctx context.Context, appID int) string {
	group, err := w.cp4.AppSystemgroup(ctx, appID)
	if err != nil || group == 0 {
		return ""
	}
	systems, err := w.cp4.SystemgroupSystems(ctx, group)
	if err != nil {
		return ""
	}
	for _, s := range systems {
		if cbs, err := w.cp4.SystemCookbooks(ctx, s.ID); err == nil && cbs["mysql"] != "" {
			return cbs["mysql"]
		}
	}
	return ""
}

// ---- DATA ------------------------------------------------------------------

func (w *Worker) migrateData(ctx context.Context, job *store.Job, lg *jobLog) error {
	t := &job.Target
	if t.AppID == 0 || job.TargetServerIP == "" || t.TargetDocroot == "" || t.SourceDocroot == "" || t.SourceHome == "" || t.TargetHome == "" {
		return fail(store.CodeData, "provisioning has not finished; retry from PROVISION")
	}
	src, err := w.sourceHost(ctx, job, lg)
	if err != nil {
		return err
	}
	dst := w.targetHost(job)
	if err := waitSSH(ctx, dst, 3*time.Minute, lg); err != nil {
		return fail(store.CodeData, "SSH to target: %v", err)
	}

	// Files: two hops through a local staging copy (rsync has one remote
	// side). A copy that fails keeps it, so a retry only transfers what is
	// missing; once the home is on CP4 it goes, or the queue fills the
	// migration host's disk. A later DATA run fetches the home again.
	stage := filepath.Join(w.cfg.Migration.StateDir, "stage", fmt.Sprintf("%d", job.ID)) + "/"
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	if err := w.copyHome(ctx, job, src, dst, stage, lg); err != nil {
		return err
	}
	if err := os.RemoveAll(stage); err != nil {
		lg.Warn("staging copy not removed: %v", err)
	}

	// Databases, streamed source → target without a local copy.
	for _, d := range t.Databases {
		lg.Info("importing database %s into %s", d.Source, d.Name)
		cnf := fmt.Sprintf("[client]\nuser=%q\npassword=%q\nhost=%q\ndefault-character-set=utf8mb4\n", d.User, d.Pass, d.Host)
		cnfPath := "$HOME/.migrate-" + reUnsafe.ReplaceAllString(d.Name, "_") + ".cnf"
		if _, err := dst.RunInput(ctx, "umask 077 && cat > "+cnfPath, strings.NewReader(cnf)); err != nil {
			return fail(store.CodeData, "write client config: %v", err)
		}
		// --defaults-file, not --defaults-extra-file: the client then reads
		// only this file. The home that was just copied may hold the
		// customer's ~/.my.cnf with the cPanel user and password, which is
		// read last and would win ("Access denied for user '<cpanel user>'").
		// MyISAM tables become InnoDB: CP4's MySQL refuses writes to MyISAM
		// in a transaction (GTID consistency, ERROR 1785) and MyISAM
		// indexes past 1000 bytes (ERROR 1071).
		load := mysqlLoad(cnfPath, d.Name, false)
		err := remote.Pipe(ctx, src, source.DumpCommandInnoDB(d.Source), dst, load)
		if err != nil && strings.Contains(err.Error(), "ERROR 1075") {
			// A MyISAM-only table definition (an AUTO_INCREMENT column that
			// does not lead an index): as it was, from the start again (the
			// dump drops each table before creating it).
			lg.Warn("database %s: a MyISAM table cannot be InnoDB: loading it again with the engines of the cPanel server", d.Source)
			err = remote.Pipe(ctx, src, source.DumpCommand(d.Source), dst, load)
		}
		if err == nil {
			// Triggers, routines and events on their own, each one tried:
			// CP4's MySQL refuses most of them (binary logging without SUPER,
			// ERROR 1419), which leaves the tables and data as they are.
			code := mysqlLoad(cnfPath, d.Name, true)
			if cerr := remote.Pipe(ctx, src, source.CodeDumpCommand(d.Source), dst, code); cerr != nil {
				lg.Warn("database %s: CP4 refused triggers, routines or events of it; tables and data are imported: %v", d.Source, cerr)
				t.Report.AddFollowUp(fmt.Sprintf("Database %s (%s): CP4 refused one or more of its triggers, routines or events (see the job log). Check whether the site needs them; a trigger that adds users when a comment arrives is a known WordPress backdoor.", d.Name, d.Source))
			}
		}
		_, _ = dst.Run(context.Background(), "rm -f "+cnfPath)
		if err != nil {
			return fail(store.CodeData, "database %s: %v", d.Source, err)
		}
	}

	// Database settings in every site's configuration files.
	if len(t.Databases) > 0 {
		byName := map[string]store.Database{}
		for _, d := range t.Databases {
			byName[d.Source] = d
		}
		configs, err := w.siteConfigs(ctx, job, dst)
		if err != nil {
			return fail(store.CodeData, "find configuration files: %v", err)
		}
		for _, p := range configs {
			f := rewrite.FileFor(p)
			if f == nil {
				continue
			}
			content, err := dst.Run(ctx, "cat "+remote.Quote(p))
			if err != nil || content == "" {
				continue
			}
			rel := strings.TrimPrefix(p, t.TargetHome+"/")
			d, ok := byName[rewrite.ConfiguredDBName(f.Path, content)]
			if !ok {
				// Only the main site's own config falls back to the package
				// database; another one names a database that is not the
				// account's (or none).
				if strings.TrimSuffix(p, "/"+f.Path) != t.TargetDocroot {
					lg.Warn("%s names no database of this account; left as it is", rel)
					continue
				}
				d = t.Databases[0]
			}
			out, n := f.Apply(content, rewrite.Creds{Name: d.Name, User: d.User, Pass: d.Pass, Host: d.Host})
			if n == 0 {
				continue
			}
			if err := writeKeepingOriginal(ctx, dst, p, out); err != nil {
				return fail(store.CodeData, "rewrite %s: %v", rel, err)
			}
			lg.Info("%s: %d database setting(s) rewritten (%s)", rel, n, d.Source)
		}
	}
	if err := w.fixOwnCloud(ctx, job, dst, lg); err != nil {
		return err
	}
	if err := w.fixCustomDBConfigs(ctx, job, dst, lg); err != nil {
		return err
	}

	// cPanel leftovers: php_value lines, PHP handlers, /home paths (files and
	// WordPress databases); the account's PHP settings; memory limit and
	// extensions; cron jobs.
	if err := w.fixSiteFiles(ctx, job, dst, lg); err != nil {
		return err
	}
	w.fixHomeLinks(ctx, job, dst, lg)
	w.fixDBHomePaths(ctx, job, dst, lg)
	if err := w.fixIndexOrder(ctx, job, dst, lg); err != nil {
		return err
	}
	w.applyPHPLimits(ctx, job, dst, lg)
	if err := w.fixTYPO3Paths(ctx, job, dst, lg); err != nil {
		return err
	}
	if err := w.fixSessionPaths(ctx, job, dst, lg); err != nil {
		return err
	}
	w.migrateCrons(ctx, job, lg)
	_ = w.st.Save(job)

	// Caches: whatever was cached on the old server names its paths.
	for _, dir := range siteDirs(t) {
		clear := fmt.Sprintf(`cd %s || exit 0
rm -rf wp-content/cache/* wp-content/litespeed/* cache/* storage/framework/cache/data/* storage/framework/views/* 2>/dev/null
if [ -f app/AppKernel.php ] || [ -f bin/console ]; then rm -rf var/cache/prod/* var/cache/dev/* 2>/dev/null; fi
if [ -f wp-config.php ] && command -v wp >/dev/null; then wp cache flush --quiet 2>/dev/null; wp rewrite flush --quiet 2>/dev/null; fi
true`, remote.Quote(dir))
		if _, err := dst.Run(ctx, clear); err != nil {
			lg.Warn("clearing caches in %s: %v", dir, err)
		}
	}
	return nil
}

var reUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

var reStats = regexp.MustCompile(`(?m)^(Number of regular files transferred|Total transferred file size): (.*)$`)

func rsyncSummary(out string) string {
	var parts []string
	for _, m := range reStats.FindAllStringSubmatch(out, -1) {
		parts = append(parts, strings.ToLower(m[1])+" "+m[2])
	}
	if len(parts) == 0 {
		return "done"
	}
	return strings.Join(parts, ", ")
}

// ---- VERIFY ----------------------------------------------------------------

func (w *Worker) verify(ctx context.Context, job *store.Job, lg *jobLog) error {
	if job.TargetServerIP == "" {
		return fail(store.CodeVerifyHTTP, "no target server IP; retry from PROVISION")
	}
	start := time.Now()
	demoHost := ""
	if u, err := url.Parse(job.CP4DemoURL); err == nil {
		demoHost = u.Hostname()
	}
	// A domain that is served somewhere else says nothing about the copy:
	// the cPanel server itself is then asked for the site.
	sourceIP := ""
	mainWhere, mainAway := w.elsewhere(ctx, job, job.Domain)
	if mainAway {
		sourceIP = job.Target.SourceIP
		lg.Info("%s points at %s, not at the cPanel server (%s): the copy is compared with the cPanel server itself", job.Domain, strings.Join(mainWhere, ", "), sourceIP)
	}
	if sourceIP == "" && job.Target.SourceIP != "" && behindProxy(ctx, job.Domain) {
		// A proxy such as Cloudflare may answer the checker with its bot
		// challenge instead of the site: the site comes from the cPanel
		// server itself, which is what the copy was made from.
		sourceIP = job.Target.SourceIP
		lg.Info("%s is behind a proxy: the copy is compared with the cPanel server itself (%s)", job.Domain, sourceIP)
	}
	if sourceIP == "" && job.Target.SourceIP != "" {
		if _, err := dnscheck.Lookup(ctx, job.Domain, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin); dnscheck.NotFound(err) {
			sourceIP = job.Target.SourceIP
			lg.Info("%s does not exist in DNS: the copy is compared with the cPanel server itself (%s)", job.Domain, sourceIP)
		}
	}
	if sourceIP == "" && job.Target.SourceIP != "" && len(resolve(ctx, job.Domain, w.cfg.Migration.Resolvers)) == 0 {
		// The zone exists but has no address for the domain itself (only
		// for www, or none at all): asked by name, the old server cannot
		// be reached either.
		sourceIP = job.Target.SourceIP
		lg.Info("%s has no address in DNS: the copy is compared with the cPanel server itself (%s)", job.Domain, sourceIP)
	}
	// With the live website on another system nobody sees this copy: what
	// the comparison finds is recorded, and does not hold the job up.
	liveAt, liveElsewhere := w.allElsewhere(ctx, job, lg)
	res, err := verify.Compare(ctx, verify.Options{
		Domain: job.Domain, TargetIP: job.TargetServerIP, SourceIP: sourceIP, DemoHost: demoHost,
		Threshold: w.cfg.Migration.VerifyThreshold, Timeout: w.cfg.VerifyTimeout(),
		Pages: max(w.cfg.Migration.VerifyPages, 0), Assets: max(w.cfg.Migration.VerifyAssets, 0),
	})
	if res != nil {
		job.DiffPreview = res.DiffPreview
	}
	if err != nil && liveElsewhere {
		return w.passElsewhere(job, liveAt, []string{err.Error()}, lg)
	}
	if err != nil && mainAway && strings.HasPrefix(err.Error(), "source") {
		// The main domain runs elsewhere and the cPanel server cannot show
		// its copy (a redirect loop to the live site, an error): nobody
		// sees that copy. The account's other domains, still on the cPanel
		// server, are what moves to CP4, so they decide.
		lg.Warn("%s runs elsewhere (%s) and the cPanel server cannot show its copy (%v): the other domains decide", job.Domain, strings.Join(mainWhere, ", "), err)
		if extra := w.verifyOtherSites(ctx, job, lg); len(extra) > 0 {
			job.Status = store.VerificationFailed
			job.FailedStep, job.ErrorCode = store.StepVerify, store.CodeVerifyDiff
			job.ErrorMessage = strings.Join(extra, "; ")
			job.VerificationNotes = job.ErrorMessage
			lg.Warn("verification failed, DNS left alone: %s", job.VerificationNotes)
			w.addDiagnosis(ctx, job, start, extra, lg)
			return w.afterFailedVerify(job)
		}
		job.VerificationNotes = fmt.Sprintf("%s runs elsewhere (%s); its copy was not compared (cPanel server: %v). The other domains match.", job.Domain, strings.Join(mainWhere, ", "), err)
		job.Target.Report.AddFollowUp(job.VerificationNotes)
		_ = os.RemoveAll(filepath.Join(w.cfg.Migration.StateDir, "stage", fmt.Sprintf("%d", job.ID)))
		return nil
	}
	if err != nil {
		job.Status = store.VerificationFailed
		job.FailedStep, job.ErrorCode, job.ErrorMessage = store.StepVerify, store.CodeVerifyHTTP, err.Error()
		job.VerificationNotes = err.Error()
		lg.Error("verification could not fetch the site: %v", err)
		if strings.HasPrefix(err.Error(), "target") {
			w.addDiagnosis(ctx, job, start, []string{err.Error()}, lg)
			return w.afterFailedVerify(job)
		}
		return errStop
	}
	score := res.Score
	job.DiffScore = &score
	job.VerificationNotes = strings.Join(res.Notes, "; ")
	for _, p := range res.Pages {
		switch {
		case p.Skipped:
			lg.Info("  %s: skipped (%s)", p.Path, p.Note)
		case p.Passed && p.SourceStatus != 200:
			lg.Info("  %s: %.1f%% (the old server and CP4 both answer HTTP %d with this page)", p.Path, p.Score*100, p.SourceStatus)
		case p.Passed && p.Note != "":
			lg.Info("  %s: %s", p.Path, p.Note)
		case p.Passed:
			lg.Info("  %s: %.1f%%", p.Path, p.Score*100)
		default:
			lg.Warn("  %s: %s", p.Path, p.Note)
		}
	}
	if res.Passed && !res.EmptySite && res.SourceStatus != 200 {
		job.VerificationNotes = fmt.Sprintf("the old server and CP4 both answer HTTP %d with the same page (a site in maintenance mode or behind a login)", res.SourceStatus)
	}
	for _, b := range res.BrokenAssets {
		lg.Warn("  asset %s", b)
	}
	lg.Info("source HTTP %d, target HTTP %d; %s", res.SourceStatus, res.TargetStatus, res.Summary())

	var vis *verify.VisualResult
	if res.EmptySite {
		job.VerificationNotes = res.EmptySiteNote()
	} else {
		vis = w.verifyVisual(ctx, job, res, sourceIP, lg)
	}
	extra := w.verifyOtherSites(ctx, job, lg)
	if (vis != nil && !vis.Passed) || len(extra) > 0 {
		notes := res.Notes
		if vis != nil {
			notes = append(notes, vis.Notes()...)
		}
		job.VerificationNotes = strings.Join(append(notes, extra...), "; ")
	}
	if liveElsewhere && (!res.Passed || (vis != nil && !vis.Passed) || len(extra) > 0) {
		return w.passElsewhere(job, liveAt, strings.Split(job.VerificationNotes, "; "), lg)
	}
	if !res.Passed || (vis != nil && !vis.Passed) || len(extra) > 0 {
		job.Status = store.VerificationFailed
		job.FailedStep = store.StepVerify
		job.ErrorCode = store.CodeVerifyDiff
		for _, p := range res.Pages {
			if !p.Skipped && !p.Passed && (p.TargetStatus != 200 || p.SourceStatus != 200) {
				job.ErrorCode = store.CodeVerifyHTTP
			}
		}
		if len(res.BrokenAssets) > 0 && job.ErrorCode == store.CodeVerifyDiff {
			job.ErrorCode = store.CodeVerifyAssets
		}
		if res.Passed && vis != nil && !vis.Passed {
			job.ErrorCode = store.CodeVerifyVisual
		}
		job.ErrorMessage = job.VerificationNotes
		lg.Warn("verification failed, DNS left alone: %s", job.VerificationNotes)
		w.addDiagnosis(ctx, job, start, strings.Split(job.VerificationNotes, "; "), lg)
		return w.afterFailedVerify(job)
	}
	// Verified: the staging copy is no longer needed.
	_ = os.RemoveAll(filepath.Join(w.cfg.Migration.StateDir, "stage", fmt.Sprintf("%d", job.ID)))
	return nil
}

// passElsewhere ends VERIFY for an account whose live website runs on
// another system. Its files and databases are on CP4, and no visitor sees
// that copy, so a difference with the cPanel server is written down for a
// person instead of stopping the migration; the DNS step then leaves DNS
// alone and finishes the job.
func (w *Worker) passElsewhere(job *store.Job, where, notes []string, lg *jobLog) error {
	diff := strings.Join(notes, "; ")
	job.VerificationNotes = fmt.Sprintf("not held up: the live website runs elsewhere (%s). The copy on CP4 differs from the cPanel server: %s", strings.Join(where, ", "), diff)
	job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
	job.Target.Report.AddFollowUp(fmt.Sprintf("The live website of %s runs elsewhere (%s); the copy on CP4 differs from the cPanel server: %s", job.Domain, strings.Join(where, ", "), diff))
	lg.Warn("the live website runs elsewhere (%s): the migration goes on although the copy on CP4 differs from the cPanel server: %s", strings.Join(where, ", "), diff)
	_ = os.RemoveAll(filepath.Join(w.cfg.Migration.StateDir, "stage", fmt.Sprintf("%d", job.ID)))
	return nil
}

// verifyVisual renders the homepage and the first compared pages on both
// servers in headless Chrome and compares the screenshots. nil when the
// check is off or cannot run (no Chrome): that is logged, not a failure.
func (w *Worker) verifyVisual(ctx context.Context, job *store.Job, res *verify.Result, sourceIP string, lg *jobLog) *verify.VisualResult {
	n := w.cfg.Migration.VerifyVisualPages
	if n < 0 {
		return nil
	}
	chrome := verify.FindChrome(w.cfg.Migration.ChromePath)
	if chrome == "" {
		lg.Warn("visual check skipped: no Chrome found (migration.chrome_path)")
		return nil
	}
	paths := []string{"/"}
	for _, p := range res.Pages {
		if len(paths) >= n {
			break
		}
		if p.Path != "/" && !p.Skipped && p.SourceStatus == 200 {
			paths = append(paths, p.Path)
		}
	}
	vis, err := verify.Visual(ctx, verify.VisualOptions{
		Chrome: chrome, Domain: job.Domain, TargetIP: job.TargetServerIP, SourceIP: sourceIP,
		Threshold: w.cfg.Migration.VerifyVisualThreshold, Dir: w.cfg.ScreensDir(job.ID),
	}, paths)
	if err != nil {
		lg.Warn("visual check could not run: %v", err)
		return nil
	}
	for _, p := range vis.Pages {
		switch {
		case p.Skipped:
			lg.Info("  screenshot %s: skipped (%s)", p.Path, p.Note)
		case p.Passed:
			lg.Info("  screenshot %s: %.1f%% the same", p.Path, p.Score*100)
		default:
			lg.Warn("  screenshot %s: %s", p.Path, p.Note)
		}
	}
	lg.Info("%s", vis.Summary())
	return vis
}

// billingEnd is the moment CP4 gets as the end of the paid period for a
// legacy expiration date: noon UTC, so the date is the same in Belgium.
func billingEnd(date time.Time) time.Time {
	return time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, time.UTC)
}

// setBillingEnd makes the project's package in CP4 paid until the date the
// account was paid until on the legacy platform. CP4 starts a new project
// with a period that ends the day it is created, and would renew and
// invoice it at once. Only the package line is changed (the components
// cost nothing). A problem is a warning and a follow-up, not a failed job.
// Safe to run again: a line that already ends on that day is left alone.
func (w *Worker) setBillingEnd(ctx context.Context, job *store.Job, lg *jobLog) {
	t := &job.Target
	todo := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		lg.Warn("billing: %s", msg)
		t.Report.AddFollowUp("Billing end date of the CP4 project not set (" + msg + "): set it in CP4 before it is invoiced.")
	}
	date, ok, err := w.st.LegacyExpiration(job.HostingID)
	if err != nil {
		todo("expiration date not read: %v", err)
		return
	}
	if !ok {
		todo("the account has no expiration date on the legacy platform")
		return
	}
	end := billingEnd(date)
	if end.Before(time.Now()) {
		todo("the expiration date on the legacy platform, %s, is in the past", date.Format("2006-01-02"))
		return
	}
	details, err := w.cp4.BillableDetails(ctx, t.AppID)
	if err != nil {
		todo("billable item not read: %v", err)
		return
	}
	found := false
	for _, d := range details {
		if !strings.HasPrefix(d.Product.ID, "custompackage_") {
			continue
		}
		found = true
		if time.Unix(d.DtExpires, 0).UTC().Format("2006-01-02") == end.Format("2006-01-02") {
			continue
		}
		period := d.ProductPrice.Period
		if period <= 0 {
			period = 12
		}
		if err := w.cp4.SetBillableDetailExpiry(ctx, t.AppID, d.ID, period, end.Unix()); err != nil {
			todo("%s: %v", d.Description, err)
			continue
		}
		lg.Info("billing: %s is paid until %s, the expiration date on the legacy platform (was %s)", d.Description, end.Format("2006-01-02"), time.Unix(d.DtExpires, 0).UTC().Format("2006-01-02"))
	}
	if !found {
		todo("the project has no package line in its billable item")
	}
}

// ---- DNS -------------------------------------------------------------------

func (w *Worker) checkNS(ctx context.Context, job *store.Job, lg *jobLog) (*dnscheck.Result, error) {
	r, err := dnscheck.Lookup(ctx, job.Domain, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin)
	if err != nil {
		return nil, fail(store.CodeDNS, "NS lookup: %w", err)
	}
	job.Nameservers = r.Nameservers
	isX := r.IsXenius
	job.IsXeniusNS = &isX
	lg.Info("nameservers: %s (Xenius: %v)", strings.Join(r.Nameservers, ", "), r.IsXenius)
	return r, nil
}

func (w *Worker) dns(ctx context.Context, job *store.Job, lg *jobLog) error {
	ns, err := w.checkNS(ctx, job, lg)
	if job.SkipDNS {
		// The nameservers are only informative here: a failed lookup does
		// not hold up a job that will not touch DNS.
		if err != nil {
			lg.Warn("%v", err)
		}
		now := time.Now()
		job.Status = store.CompletedNoDNS
		job.CompletedAt = &now
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		lg.Info("DNS left alone for this account (update DNS is off); migration complete")
		return nil
	}
	if dnscheck.NotFound(err) {
		// No such domain: nothing to switch and nobody to mail.
		now := time.Now()
		job.Status = store.CompletedNoDNS
		job.CompletedAt = &now
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		note := fmt.Sprintf("%s does not exist in DNS (expired or deleted), so there is no DNS to change", job.Domain)
		job.Target.Report.AddFollowUp(note)
		lg.Info("%s; migration complete", note)
		return nil
	}
	if err != nil {
		return err
	}
	if where, all := w.allElsewhere(ctx, job, lg); all {
		now := time.Now()
		job.Status = store.CompletedNoDNS
		job.CompletedAt = &now
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		note := fmt.Sprintf("%s points at %s, not at the cPanel server (%s): the website is hosted elsewhere, so DNS is left alone", job.Domain, strings.Join(where, ", "), job.Target.SourceIP)
		job.Target.Report.AddFollowUp(note)
		lg.Info("%s; migration complete", note)
		return nil
	}
	if ns.IsXenius && ns.Partial {
		lg.Info("not all nameservers are Xenius', but enough (%d needed): DNS is updated in CP4", w.cfg.Migration.XeniusNSMin)
	}
	if !ns.IsXenius {
		if ns.Partial {
			lg.Warn("too few of the nameservers are Xenius' (%d needed); treated as external", w.cfg.Migration.XeniusNSMin)
		}
		job.Status = store.DNSManualRequired
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		return errStop
	}
	if note, err := w.noCP4Zone(ctx, job); err != nil {
		return err
	} else if note != "" {
		// Xenius nameservers that serve a zone outside CP4 (the legacy
		// DNS): the step cannot change it, so it waits for an operator
		// like an external domain. The DNS watch notices the change.
		job.Target.Report.AddFollowUp(note)
		lg.Warn("%s", note)
		job.Status = store.DNSManualRequired
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		return errStop
	}
	if !w.AutoDNS() {
		job.Status = store.Verified
		lg.Info("automatic DNS cutover is off; waiting for an operator")
		return errStop
	}
	mainAway, err := w.cutover(ctx, job, lg)
	if err != nil {
		return err
	}
	now := time.Now()
	if mainAway && len(job.Target.Report.DNSSwitched) == 0 {
		// Every domain the step could change points elsewhere: nothing
		// moved, so there is no "DNS changed" to tell anyone about.
		job.Status = store.CompletedNoDNS
		job.CompletedAt = &now
		job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
		lg.Info("no domain of this account pointed at the cPanel server: DNS left alone; migration complete")
		return nil
	}
	job.Status = store.DNSUpdated
	job.CompletedAt = &now
	return nil
}

// DNSNotOnTarget lists the job's host names (the domain, and www when the
// site has it) that do not resolve to the CP4 server alone, as "name →
// addresses", asking the domain's own nameservers when they are known: an
// operator's "DNS updated" is checked against it.
func (w *Worker) DNSNotOnTarget(ctx context.Context, job *store.Job) []string {
	servers := w.cfg.Migration.Resolvers
	if len(job.Nameservers) > 0 {
		servers = nil
		for _, n := range job.Nameservers {
			servers = append(servers, net.JoinHostPort(strings.TrimSuffix(n, "."), "53"))
		}
	}
	ips := w.targetIPs(ctx, job)
	var bad []string
	for _, h := range w.hostnames(job, []string{job.Domain}) {
		if pointsAt(ctx, h, servers, ips) {
			continue
		}
		got := strings.Join(resolve(ctx, h, servers), ", ")
		if got == "" {
			got = "no address"
		}
		bad = append(bad, h+" → "+got)
	}
	return bad
}

// noCP4Zone says what an operator has to do when the job's domain is on
// Xenius nameservers but has no zone in CP4 ("" when it has one, or points
// elsewhere and is not switched anyway).
func (w *Worker) noCP4Zone(ctx context.Context, job *store.Job) (string, error) {
	if _, away := w.elsewhere(ctx, job, job.Domain); away {
		return "", nil
	}
	zone, _, err := w.findZone(ctx, job.Domain)
	switch {
	case errors.Is(err, errNoZone), err == nil && !zone.HandledDNS:
		return fmt.Sprintf("%s is on Xenius nameservers (%s) but its zone is not in CP4, so DNS cannot be updated from here: point %s at %s where the zone lives%s, then mark DNS updated (the DNS watch also notices the change)",
			job.Domain, strings.Join(job.Nameservers, ", "), strings.Join(w.hostnames(job, []string{job.Domain}), " and "), job.TargetServerIP, w.legacyKeepMail(ctx, job)), nil
	case err != nil:
		return "", err
	}
	return "", nil
}

// legacyKeepMail is the part of noCP4Zone's instruction that keeps the
// domain's mail on the cPanel server, as cutoverDomain does in CP4 zones:
// "; keep mail on the cPanel server: …", or "" when nothing needs to
// change. The records are read from the domain's own nameservers.
func (w *Worker) legacyKeepMail(ctx context.Context, job *store.Job) string {
	domain := strings.ToLower(job.Domain)
	if w.mailSwitched(job.ID, domain) {
		return ""
	}
	var servers []string
	for _, n := range job.Nameservers {
		servers = append(servers, net.JoinHostPort(strings.TrimSuffix(n, "."), "53"))
	}
	records := legacyMailRecords(ctx, domain, servers)
	if records == nil {
		return fmt.Sprintf("; also check that its MX and mail.%s stay on the cPanel server (its records could not be read)", domain)
	}
	oldIP := job.Target.SourceIP
	for _, r := range records {
		if r.Type == "A" && r.Name == "" && r.Content != job.TargetServerIP {
			oldIP = r.Content
			break
		}
	}
	if oldIP == "" {
		return fmt.Sprintf("; also check that its MX and mail.%s stay on the cPanel server (its address is not known)", domain)
	}
	changes := keepMail(records, domain, "", oldIP, w.hostnames(job, []string{domain}), w.cfg.Migration.DNSTTL)
	if len(changes) == 0 {
		return ""
	}
	if noteMailClientHosts(&job.Target.Report, changes) {
		_ = w.st.Save(job)
	}
	return "; keep mail on the cPanel server: " + changesText(changes, domain)
}

// cutover points the account's domains at the target server in CP4: the
// main domain (an error stops the job), then the other domains whose zone
// is in CP4 on Xenius nameservers (a problem there is a follow-up).
func (w *Worker) cutover(ctx context.Context, job *store.Job, lg *jobLog) (mainAway bool, err error) {
	t := &job.Target
	if where, away := w.elsewhere(ctx, job, job.Domain); away {
		// Only reached when another domain of the account is still on the
		// cPanel server; this one is not ours to switch.
		lg.Info("%s points at %s, not at the cPanel server: its DNS is left alone", job.Domain, strings.Join(where, ", "))
		t.Report.AddFollowUp(fmt.Sprintf("DNS of %s left alone: it points at %s, not at the cPanel server", job.Domain, strings.Join(where, ", ")))
		mainAway = true
	} else if err := w.cutoverDomain(ctx, job, job.Domain, true, lg); err != nil {
		var away *pointsElsewhereError
		if !errors.As(err, &away) {
			return false, err
		}
		lg.Info("%v", err)
		t.Report.AddFollowUp(fmt.Sprintf("DNS of %s left alone: %s points at %s, not at the cPanel server", job.Domain, away.name, strings.Join(away.addrs, ", ")))
		mainAway = true
	}
	// The nameservers each switched domain is delegated to: those are asked
	// whether the new records are out.
	nsOf := map[string][]string{}
	if !mainAway {
		nsOf[job.Domain] = job.Nameservers
	}
	for _, s := range t.Report.Sites {
		if s.ComponentID == 0 {
			continue
		}
		for _, d := range s.Domains {
			if d == job.Domain {
				continue
			}
			ns, err := dnscheck.Lookup(ctx, d, w.cfg.Migration.Resolvers, w.cfg.Migration.XeniusNameservers, w.cfg.Migration.XeniusNSMin)
			if err != nil {
				lg.Warn("%s: NS lookup: %v", d, err)
				t.Report.AddFollowUp(fmt.Sprintf("DNS of %s not switched (NS lookup failed): point it at %s", d, job.TargetServerIP))
				continue
			}
			if !ns.IsXenius {
				lg.Info("%s is on other nameservers (%s): the customer has to point it at %s", d, strings.Join(ns.Nameservers, ", "), job.TargetServerIP)
				t.Report.AddFollowUp(fmt.Sprintf("DNS of %s is not with Xenius (%s): point %s at %s", d, strings.Join(ns.Nameservers, ", "), strings.Join(w.hostnames(job, []string{d}), " and "), job.TargetServerIP))
				continue
			}
			if where, away := w.elsewhere(ctx, job, d); away {
				lg.Info("%s points at %s, not at the cPanel server: its DNS is left alone", d, strings.Join(where, ", "))
				t.Report.AddFollowUp(fmt.Sprintf("DNS of %s left alone: it points at %s, not at the cPanel server", d, strings.Join(where, ", ")))
				continue
			}
			nsOf[d] = ns.Nameservers
			if err := w.cutoverDomain(ctx, job, d, w.wantsWWW(job, d), lg); err != nil {
				var away *pointsElsewhereError
				if errors.As(err, &away) {
					lg.Info("%v", err)
					t.Report.AddFollowUp(fmt.Sprintf("DNS of %s left alone: %s points at %s, not at the cPanel server", d, away.name, strings.Join(away.addrs, ", ")))
					delete(nsOf, d)
					continue
				}
				lg.Warn("%s: %v", d, err)
				t.Report.AddFollowUp(fmt.Sprintf("DNS of %s not switched: %v", d, err))
			}
		}
	}
	_ = w.st.Save(job)
	w.enableHTTPS(ctx, job, func(host string) []string { return w.serversOf(host, nsOf) }, dnsSettleWait, lg)
	_ = w.st.Save(job)
	return mainAway, nil
}

// dnsSettleWait is how long a cutover waits for the Xenius nameservers to
// serve the records it just set in CP4. They follow within a minute or
// two; asked a second after the change they still give the old address.
var dnsSettleWait = 5 * time.Minute

// serversOf are the nameservers of host's domain as "host:53", from nsOf
// (domain → its nameservers). They are asked after a cutover rather than
// the public resolvers, which may still hold the record from before the
// switch. Not every Xenius nameserver will do: the legacy ones (hostedby)
// keep answering with the cPanel server for a zone that now lives in CP4.
func (w *Worker) serversOf(host string, nsOf map[string][]string) []string {
	ns := nsOf[host]
	if len(ns) == 0 {
		ns = nsOf[strings.TrimPrefix(host, "www.")]
	}
	if len(ns) == 0 {
		return w.xeniusServers()
	}
	var out []string
	for _, n := range ns {
		out = append(out, net.JoinHostPort(strings.TrimSuffix(n, "."), "53"))
	}
	return out
}

// xeniusServers are all Xenius nameservers as "host:53": the fallback for
// a name whose own nameservers are not known.
func (w *Worker) xeniusServers() []string {
	var out []string
	for _, ns := range w.cfg.Migration.XeniusNameservers {
		out = append(out, net.JoinHostPort(ns, "53"))
	}
	return out
}

// enableHTTPS gives the names whose DNS now points at CP4 a Let's Encrypt
// certificate. Without it the new server answers https with its own
// wildcard and every visitor gets a certificate warning. It can only run
// after the DNS switch (Let's Encrypt validates over http), so it follows
// it at once. A problem is a warning and a follow-up, not a failed job:
// DNS has moved either way. Safe to run again: names already on https are
// skipped and an existing certificate is used.
//
// serversFor gives the DNS servers ("host:port") asked whether a name
// already resolves to the CP4 server. With wait, a name that does not yet is asked
// again until it does on every server that answers, for at most wait (all
// names together); one that still does not is then a follow-up. Without
// wait the name is asked once and skipped: the DNS watch comes back to it.
func (w *Worker) enableHTTPS(ctx context.Context, job *store.Job, serversFor func(host string) []string, wait time.Duration, lg *jobLog) {
	t := &job.Target
	switched := map[string]bool{}
	for _, d := range t.Report.DNSSwitched {
		switched[d], switched["www."+d] = true, true
	}
	components := []int{}
	for _, s := range t.Report.Sites {
		if s.ComponentID != 0 && !slices.Contains(components, s.ComponentID) {
			components = append(components, s.ComponentID)
		}
	}
	if len(components) == 0 && t.PHPComponentID != 0 {
		components = []int{t.PHPComponentID}
	}
	ips := w.targetIPs(ctx, job)
	deadline := time.Now().Add(wait)
	waited := false
	// ready reports whether h resolves to the CP4 server and nothing else.
	ready := func(h string) bool {
		servers := serversFor(h)
		if wait <= 0 {
			return pointsAt(ctx, h, servers, ips)
		}
		for {
			if onlyTarget(resolveAll(ctx, h, servers), ips) {
				return true
			}
			if ctx.Err() != nil || !time.Now().Before(deadline) {
				return false
			}
			if !waited {
				waited = true
				lg.Info("waiting for the nameservers to serve the new records (up to %s)", wait)
			}
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
			}
		}
	}
	now := time.Now()
	defer func() { t.Report.HTTPSTriedAt = &now }()
	// A name without a certificate is tried again by the DNS watch
	// (retryHTTPS); the "migration finished" mail waits for it.
	problem := func(hosts []string, format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		lg.Warn("HTTPS for %s: %s (tried again every %s)", strings.Join(hosts, ", "), msg, httpsRetryEvery)
		for _, h := range hosts {
			t.Report.SetNoHTTPS(h, true, now)
			t.Report.AddFollowUp(fmt.Sprintf("No certificate for %s yet (%s): cpmigrate tries again every %s for %s, and the customer's \"migration finished\" mail waits for it. Visitors get a certificate warning until then.", h, msg, httpsRetryEvery, httpsRetryFor))
		}
	}
	for _, comp := range components {
		urls, err := w.cp4.ComponentURLs(ctx, t.AppID, comp)
		if err != nil {
			problem([]string{job.Domain}, "read the URLs of component %d: %v", comp, err)
			continue
		}
		var todo []cp4.ComponentURL
		var hosts []string
		for _, u := range urls {
			h := strings.ToLower(u.Content)
			if u.HTTPS {
				t.Report.SetNoHTTPS(h, false, now) // on already (an operator in CP4)
				continue
			}
			if !switched[h] {
				continue
			}
			if !ready(h) {
				if wait > 0 {
					problem([]string{h}, "the nameservers do not answer %s for it after %s", job.TargetServerIP, wait)
				} else {
					lg.Info("%s does not resolve to %s only: no certificate for it", h, job.TargetServerIP)
				}
				continue
			}
			todo, hosts = append(todo, u), append(hosts, h)
		}
		if len(hosts) == 0 {
			continue
		}
		certID := 0
		if certs, err := w.cp4.SSLCertificates(ctx, t.AppID); err == nil {
			for _, c := range certs {
				if c.Name == hosts[0] && !c.Failed() {
					certID = c.ID
				}
			}
		}
		if certID == 0 {
			if certID, err = w.cp4.RequestLetsEncrypt(ctx, t.AppID, hosts); err != nil {
				problem(hosts, "request: %v", err)
				continue
			}
			lg.Info("Let's Encrypt certificate requested for %s", strings.Join(hosts, ", "))
		}
		issued := false
		deadline := time.Now().Add(5 * time.Minute)
		for !issued {
			c, err := w.cp4.SSLCertificate(ctx, t.AppID, certID)
			if err == nil && c.SSLStatus == "ok" {
				issued = true
				break
			}
			if (err == nil && c.Failed()) || time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
		if !issued {
			problem(hosts, "certificate %d was not issued within 5 minutes", certID)
			continue
		}
		for _, u := range todo {
			if err := w.cp4.LinkURLCertificate(ctx, t.AppID, comp, u, certID); err != nil {
				problem([]string{u.Content}, "assign certificate %d: %v", certID, err)
				continue
			}
			lg.Info("HTTPS on for %s (certificate %d)", u.Content, certID)
			t.Report.SetNoHTTPS(strings.ToLower(u.Content), false, now)
		}
	}
}

// resolve asks the DNS servers ("host:port") for host's addresses, all at
// once (a nameserver that does not serve the zone may simply not answer),
// and returns the first answer that has any.
func resolve(ctx context.Context, host string, servers []string) []string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found := make(chan []string, len(servers))
	for _, srv := range servers {
		go func() {
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, srv)
			}}
			addrs, _ := r.LookupHost(ctx, host)
			found <- addrs
		}()
	}
	for range servers {
		if addrs := <-found; len(addrs) > 0 {
			return addrs
		}
	}
	return nil
}

// resolveAll asks every DNS server ("host:port") for host's addresses and
// returns the answers of those that have any. After a change in CP4 the
// nameservers do not all follow at the same moment, and Let's Encrypt may
// ask any of them.
func resolveAll(ctx context.Context, host string, servers []string) [][]string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found := make(chan []string, len(servers))
	for _, srv := range servers {
		go func() {
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, srv)
			}}
			addrs, _ := r.LookupHost(ctx, host)
			found <- addrs
		}()
	}
	var out [][]string
	for range servers {
		if addrs := <-found; len(addrs) > 0 {
			out = append(out, addrs)
		}
	}
	return out
}

// onlyTarget reports whether every answer holds nothing but ips, and there
// is at least one answer.
func onlyTarget(answers [][]string, ips []string) bool {
	var want []netip.Addr
	for _, ip := range ips {
		if a, err := netip.ParseAddr(ip); err == nil {
			want = append(want, a.Unmap())
		}
	}
	for _, addrs := range answers {
		for _, s := range addrs {
			a, err := netip.ParseAddr(s)
			if err != nil || !slices.Contains(want, a.Unmap()) {
				return false
			}
		}
	}
	return len(answers) > 0
}

// pointsAt reports whether host resolves to one of ips and to nothing
// else. An address left on another server (often a forgotten AAAA) keeps
// part of the visitors there, and Let's Encrypt, which prefers IPv6, would
// validate against the wrong machine.
func pointsAt(ctx context.Context, host string, servers []string, ips []string) bool {
	// Compared as addresses: CP4 writes IPv6 in full, DNS answers it short.
	var want []netip.Addr
	for _, ip := range ips {
		if a, err := netip.ParseAddr(ip); err == nil {
			want = append(want, a.Unmap())
		}
	}
	addrs := resolve(ctx, host, servers)
	for _, s := range addrs {
		a, err := netip.ParseAddr(s)
		if err != nil || !slices.Contains(want, a.Unmap()) {
			return false
		}
	}
	return len(addrs) > 0
}

// targetIPs are the addresses of the job's CP4 server: IPv4, and IPv6 when
// it has one.
func (w *Worker) targetIPs(ctx context.Context, job *store.Job) []string {
	ips := []string{job.TargetServerIP}
	if job.Target.SystemID != 0 {
		if _, v6, err := w.cp4.SystemIPs(ctx, job.Target.SystemID); err == nil && v6 != "" {
			ips = append(ips, v6)
		}
	}
	return ips
}

// cutoverDomain points domain (and www.domain) at the target server in its
// CP4 zone: A records set, AAAA set or removed. Mail records that reached
// the cPanel server through those names are first made to point there
// directly (keepMail). A www name that does not exist is only created with
// withWWW.
func (w *Worker) cutoverDomain(ctx context.Context, job *store.Job, domain string, withWWW bool, lg *jobLog) error {
	zone, sub, err := w.findZone(ctx, domain)
	if err != nil {
		return err
	}
	v4, v6, err := w.cp4.SystemIPs(ctx, job.Target.SystemID)
	if err != nil {
		return err
	}
	// aaaa is the address the AAAA records get: the target's IPv6 only when
	// it answers. CP4 can list an IPv6 for a server that refuses every
	// connection on it, and visitors whose IPv6 works then reach nothing.
	// v6 itself stays in ours below, so an AAAA on it from an earlier run
	// counts as ours and is removed rather than seen as another platform.
	aaaa, noV6 := v6, "target has no IPv6"
	if v6 != "" {
		if err := probeV6(ctx, v6); err != nil {
			aaaa, noV6 = "", fmt.Sprintf("the target's IPv6 %s does not answer", v6)
			lg.Warn("target IPv6 %s does not answer from the migration host (%v): no AAAA record for %s", v6, err, domain)
		}
	}
	records, err := w.cp4.Records(ctx, zone.ID)
	if err != nil {
		return err
	}
	ttl := w.cfg.Migration.DNSTTL
	www := joinName("www", sub)
	names := []string{sub}
	hasName := func(n string) bool {
		for _, r := range records {
			if strings.EqualFold(r.Name, n) {
				return true
			}
		}
		return false
	}
	if withWWW || hasName(www) {
		names = append(names, www)
	}
	// Only a name that points at the cPanel server (or at CP4 already, on a
	// retry) is ours to move. One that points anywhere else is a website on
	// another platform (Shopify, Wix, …), whatever answers in front of it:
	// the whole domain, mail included, is left alone.
	ours := []string{job.Target.SourceIP, v4, v6}
	for _, n := range names {
		if away := foreignAddresses(records, n, ours); len(away) > 0 {
			return &pointsElsewhereError{domain: domain, name: fqdn(n, strings.ToLower(zone.Fullname), false), addrs: away}
		}
	}
	full := strings.ToLower(zone.Fullname)
	snapPrefix := full + ": "
	recorded := false
	for _, p := range job.Target.PreviousRecords {
		if strings.HasPrefix(p, snapPrefix) {
			recorded = true
		}
	}
	if !recorded {
		for _, r := range records {
			switch r.Type {
			case "A", "AAAA", "CNAME", "MX":
				prio := ""
				if r.Type == "MX" {
					prio = fmt.Sprintf(" prio=%d", r.Priority)
				}
				job.Target.PreviousRecords = append(job.Target.PreviousRecords, fmt.Sprintf("%s%s %s %s ttl=%d%s", snapPrefix, orAt(r.Name), r.Type, r.Content, r.TTL, prio))
			}
		}
		_ = w.st.Save(job)
	}

	// Mail stays on the cPanel server.
	oldIP := job.Target.SourceIP
	for _, r := range records {
		if r.Type == "A" && strings.EqualFold(r.Name, sub) && r.Content != v4 {
			oldIP = r.Content
			break
		}
	}
	var moving []string
	for _, n := range names {
		moving = append(moving, fqdn(n, full, false))
	}
	switch {
	case sub == "" && w.mailSwitched(job.ID, full):
		// Its mail moved to CP4 already: the mail move owns those records.
		lg.Info("mail of %s already moved to CP4: its mail records are left as they are", full)
	case oldIP != "":
		changes := keepMail(records, full, sub, oldIP, moving, ttl)
		if err := w.applyRecordChanges(ctx, zone.ID, changes, lg); err != nil {
			return err
		}
		if noteMailClientHosts(&job.Target.Report, changes) {
			_ = w.st.Save(job)
		}
		if records, err = w.cp4.Records(ctx, zone.ID); err != nil {
			return err
		}
	}

	for _, name := range names {
		hasCNAME := false
		for _, r := range records {
			if r.Type == "CNAME" && strings.EqualFold(r.Name, name) {
				hasCNAME = true
			}
		}
		if hasCNAME {
			lg.Info("%s is a CNAME (%s), left as it is", orAt(name), zone.Fullname)
			continue
		}
		if err := w.setRecords(ctx, zone.ID, records, name, "A", v4, ttl, lg); err != nil {
			return err
		}
		if aaaa != "" {
			if err := w.setRecords(ctx, zone.ID, records, name, "AAAA", aaaa, ttl, lg); err != nil {
				return err
			}
		} else {
			// An AAAA left on the old server would keep IPv6 visitors there,
			// and one on an IPv6 that does not answer sends them nowhere.
			for _, r := range records {
				if r.Type == "AAAA" && strings.EqualFold(r.Name, name) {
					if err := w.cp4.DeleteRecord(ctx, zone.ID, r.ID); err != nil {
						return fmt.Errorf("delete AAAA %s: %w", orAt(name), err)
					}
					lg.Info("deleted AAAA %s %s (%s)", orAt(name), r.Content, noV6)
				}
			}
		}
	}
	job.Target.Report.MarkSwitched(domain)
	lg.Info("%s now points at %s", domain, v4)
	return nil
}

// probeV6 reports whether a web server answers on its IPv6 address: a TCP
// connection to ports 443 and 80. A migration host without IPv6 gets an
// error too, and then no AAAA is set: IPv4 still reaches every visitor,
// while an AAAA that does not answer leaves some of them with nothing.
// A variable so tests can stand in for the network.
var probeV6 = func(ctx context.Context, v6 string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	for _, port := range probeV6Ports {
		c, err := d.DialContext(ctx, "tcp6", net.JoinHostPort(v6, port))
		if err != nil {
			return err
		}
		c.Close()
	}
	return nil
}

var probeV6Ports = []string{"443", "80"}

// sameContent reports whether a record already holds content. Addresses are
// compared as addresses: CP4 gives a server's IPv6 in full and may store
// the record short, and a record CP4 made for a URL ("handle DNS") cannot
// be updated at all, so one that is right must not be written again.
func sameContent(typ, have, want string) bool {
	if typ == "A" || typ == "AAAA" {
		a, errA := netip.ParseAddr(strings.TrimSpace(have))
		b, errB := netip.ParseAddr(strings.TrimSpace(want))
		if errA == nil && errB == nil {
			return a.Unmap() == b.Unmap()
		}
	}
	return have == want
}

// setRecords makes name have exactly one record of type typ, with content.
func (w *Worker) setRecords(ctx context.Context, zoneID int, records []cp4.Record, name, typ, content string, ttl int, lg *jobLog) error {
	var existing []cp4.Record
	for _, r := range records {
		if r.Type == typ && strings.EqualFold(r.Name, name) {
			existing = append(existing, r)
		}
	}
	if len(existing) == 0 {
		if err := w.cp4.CreateRecord(ctx, zoneID, cp4.Record{Type: typ, Name: name, Content: content, TTL: ttl}); err != nil {
			return fmt.Errorf("create %s %s: %w", typ, orAt(name), err)
		}
		lg.Info("created %s %s → %s", typ, orAt(name), content)
		return nil
	}
	first := existing[0]
	if !sameContent(typ, first.Content, content) {
		first.Content = content
		if err := w.cp4.UpdateRecord(ctx, zoneID, first); err != nil {
			return fmt.Errorf("update %s %s: %w", typ, orAt(name), err)
		}
		lg.Info("updated %s %s → %s (was %s)", typ, orAt(name), content, existing[0].Content)
	}
	for _, r := range existing[1:] {
		if err := w.cp4.DeleteRecord(ctx, zoneID, r.ID); err != nil {
			return fmt.Errorf("delete extra %s %s: %w", typ, orAt(name), err)
		}
		lg.Info("deleted extra %s %s %s", typ, orAt(name), r.Content)
	}
	return nil
}

// findZone returns the CP4 zone the domain is in and the domain's name
// relative to it ("" for the apex).
func (w *Worker) findZone(ctx context.Context, domain string) (*cp4.Domain, string, error) {
	labels := strings.Split(domain, ".")
	for i := 0; i < len(labels)-1; i++ {
		zone := strings.Join(labels[i:], ".")
		d, err := w.cp4.FindDomain(ctx, zone)
		if err != nil {
			return nil, "", err
		}
		if d != nil {
			return d, strings.Join(labels[:i], "."), nil
		}
	}
	return nil, "", fail(store.CodeDNS, "no CP4 DNS zone found for %s: %w", domain, errNoZone)
}

// errNoZone: a domain has no zone in CP4 (findZone).
var errNoZone = errors.New("its zone is not in CP4")

func joinName(a, b string) string {
	if b == "" {
		return a
	}
	return a + "." + b
}

func orAt(name string) string {
	if name == "" {
		return "@"
	}
	return name
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- dry run ---------------------------------------------------------------

// audit is what a job does in dry-run mode: everything that only reads.
// The source account is located and inspected, the package and an existing
// project are looked up, and the nameservers are recorded. The job then
// goes back to PENDING.
func (w *Worker) audit(ctx context.Context, job *store.Job) {
	lg := &jobLog{st: w.st, job: job, step: "AUDIT"}
	lg.Info("dry run: read-only audit")
	job.Status, job.NextStep = store.Pending, store.StepProvision
	var problems []string

	if job.CP4OrganisationID == nil {
		problems = append(problems, "no CP4 organisation")
	} else if app, err := w.cp4.FindApp(ctx, *job.CP4OrganisationID, job.Domain); err != nil {
		problems = append(problems, "CP4: "+err.Error())
	} else if app != nil {
		lg.Info("would reuse existing project %d", app.ID)
	} else if pkg, err := w.sharedPackageID(ctx); err != nil {
		problems = append(problems, "package: "+err.Error())
	} else {
		lg.Info("would build project %q from package %d in organisation %d", job.Domain, pkg, *job.CP4OrganisationID)
		if err := w.ensureOrgRole(ctx, *job.CP4OrganisationID, false, lg); err != nil {
			problems = append(problems, err.Error())
		}
	}

	if len(w.cfg.Migration.CPanelServers) > 0 {
		if src, err := w.sourceHost(ctx, job, lg); err != nil {
			problems = append(problems, err.Error())
		} else if acct, err := source.Inspect(ctx, src, job.CPanelUser, job.Domain); err != nil {
			problems = append(problems, "inspect: "+err.Error())
		} else {
			lg.Info("source: docroot %s, PHP %s, databases %v", acct.Docroot, orDash(acct.PHPVersion), acct.Databases)
			if _, err := w.inspectAccount(ctx, job, src, acct, lg); err != nil {
				problems = append(problems, err.Error())
			}
		}
	} else {
		lg.Warn("no cPanel servers configured; source not inspected")
		problems = append(problems, "source not inspected (migration.cpanel_servers is empty)")
	}

	if ns, err := w.checkNS(ctx, job, lg); err != nil {
		problems = append(problems, err.Error())
	} else if !ns.IsXenius {
		lg.Info("external nameservers: DNS would need the customer")
	}

	if len(problems) > 0 {
		job.VerificationNotes = "audit: " + strings.Join(problems, "; ")
		lg.Warn("%s", job.VerificationNotes)
	} else {
		job.VerificationNotes = "audit: ok"
	}
	if err := w.st.Save(job); err != nil {
		lg.Error("save: %v", err)
	}
}

// PendingHosts are the hostnames the customer still has to point at CP4:
// every name of the account's sites whose DNS the DNS step did not switch.
func PendingHosts(job *store.Job) []string {
	r := &job.Target.Report
	done := map[string]bool{}
	for _, d := range r.DNSSwitched {
		done[d] = true
	}
	domains := r.Domains()
	if len(domains) == 0 {
		domains = []string{job.Domain}
	}
	var hosts []string
	for _, d := range domains {
		if done[d] {
			continue
		}
		hosts = append(hosts, d)
		if d == job.Domain || job.Target.DomainTypes[d] != "sub" {
			hosts = append(hosts, "www."+d)
		}
	}
	return hosts
}

// DNSInstructions is the text sent to a customer whose domain is on other
// nameservers.
func DNSInstructions(job *store.Job, ttl int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Domain: %s\n", job.Domain)
	if len(job.Nameservers) > 0 {
		fmt.Fprintf(&b, "Current nameservers: %s\n", strings.Join(job.Nameservers, ", "))
	}
	fmt.Fprintf(&b, "\nPlease change these DNS records at your DNS provider:\n\n")
	fmt.Fprintf(&b, "  Type  Name                          Value\n")
	for _, h := range PendingHosts(job) {
		fmt.Fprintf(&b, "  A     %-29s %s\n", h+".", job.TargetServerIP)
	}
	fmt.Fprintf(&b, "\nIf there is an AAAA record for one of these names, remove it.\n")
	fmt.Fprintf(&b, "If a www name is a CNAME to its domain, leave it as it is.\n")
	fmt.Fprintf(&b, "Leave MX and other mail records unchanged: mail stays where it is. Suggested TTL: %d seconds.\n", ttl)
	return b.String()
}

// groupSystemRunning finds the machine in the app's system group that runs a
// cookbook ("php", "mysql"). With version set, a machine running exactly
// that version wins; another one running the cookbook is the fallback.
func (w *Worker) groupSystemRunning(ctx context.Context, appID int, cookbook, version string) (int, string, error) {
	group, err := w.cp4.AppSystemgroup(ctx, appID)
	if err != nil {
		return 0, "", err
	}
	if group == 0 {
		return 0, "", fmt.Errorf("app %d is in no system group", appID)
	}
	systems, err := w.cp4.SystemgroupSystems(ctx, group)
	if err != nil {
		return 0, "", err
	}
	fallbackID, fallbackName := 0, ""
	for _, s := range systems {
		cbs, err := w.cp4.SystemCookbooks(ctx, s.ID)
		if err != nil {
			continue
		}
		v, ok := cbs[cookbook]
		if !ok {
			continue
		}
		if version == "" || v == version {
			return s.ID, s.Name, nil
		}
		if fallbackID == 0 {
			fallbackID, fallbackName = s.ID, s.Name
		}
	}
	if fallbackID != 0 {
		return fallbackID, fallbackName, nil
	}
	return 0, "", fmt.Errorf("no machine in system group %d runs %s (looked at %d)", group, cookbook, len(systems))
}

// waitSSH logs in on the target until it works. CP4 reports an SSH key as
// active on a component before the server has it in authorized_keys: the
// first login a second later is refused (flex-repair.be), the same one
// half a minute later works.
func waitSSH(ctx context.Context, h remote.Host, timeout time.Duration, lg *jobLog) error {
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		_, err := h.Run(ctx, "true")
		if err == nil {
			if attempt > 1 {
				lg.Info("SSH to %s works (attempt %d)", h, attempt)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		if attempt == 1 {
			lg.Info("SSH key not active on %s yet; retrying for up to %s", h.Addr, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// ChoosePHP picks the PHP version for a site that runs want on the cPanel
// server: want itself when offered, else the closest newer version (old code
// survives a small upgrade better than a downgrade), else the newest older
// one. why explains a version other than want; with nothing offered (the
// list could not be read) want is tried as it is.
func ChoosePHP(want string, offered []string) (version, why string) {
	if len(offered) == 0 {
		return want, ""
	}
	wv, ok := phpNum(want)
	if !ok {
		return want, ""
	}
	bestUp, bestDown := "", ""
	upN, downN := 0, 0
	for _, o := range offered {
		n, ok := phpNum(o)
		if !ok {
			continue
		}
		switch {
		case n == wv:
			return o, ""
		case n > wv && (bestUp == "" || n < upN):
			bestUp, upN = o, n
		case n < wv && (bestDown == "" || n > downN):
			bestDown, downN = o, n
		}
	}
	if bestUp != "" {
		return bestUp, fmt.Sprintf("PHP %s is not offered on CP4 (offered: %s); using %s, the closest newer version", want, strings.Join(offered, ", "), bestUp)
	}
	if bestDown != "" {
		return bestDown, fmt.Sprintf("PHP %s is not offered on CP4 (offered: %s); using %s, the newest available, which is OLDER: check the site", want, strings.Join(offered, ", "), bestDown)
	}
	return want, ""
}

// phpNum turns "8.4" into 804 for comparing.
func phpNum(v string) (int, bool) {
	maj, min, ok := strings.Cut(strings.TrimSpace(v), ".")
	if !ok {
		return 0, false
	}
	a, err1 := strconv.Atoi(maj)
	b, err2 := strconv.Atoi(min)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return a*100 + b, true
}

// UpdateDNSNow is the operator's "Update DNS in CP4": it checks the
// nameservers again and, when Xenius serves the domain, points the records
// in the CP4 zone at the target server, whatever Auto DNS and the
// account's Update DNS say — the operator asked for it. Only for migrated
// jobs that wait on DNS.
func (w *Worker) UpdateDNSNow(ctx context.Context, job *store.Job) error {
	switch job.Status {
	case store.Verified, store.CompletedNoDNS, store.DNSManualRequired:
	default:
		return fmt.Errorf("job is %s; DNS can be updated once it is migrated and verified", job.Status)
	}
	if w.DryRun() {
		return fmt.Errorf("dry run is on: nothing is changed in CP4")
	}
	if job.TargetServerIP == "" {
		return fmt.Errorf("no target server known; retry from PROVISION")
	}
	lg := &jobLog{st: w.st, job: job, step: "OPERATOR"}
	lg.Info("update DNS in CP4 requested")
	ns, err := w.checkNS(ctx, job, lg)
	if err != nil {
		_ = w.st.Save(job)
		return err
	}
	if !ns.IsXenius {
		_ = w.st.Save(job)
		return fmt.Errorf("%s is not on Xenius nameservers (%s): the customer has to change DNS", job.Domain, strings.Join(ns.Nameservers, ", "))
	}
	mainAway, err := w.cutover(ctx, job, lg)
	if err != nil {
		lg.Error("DNS update failed: %v", err)
		_ = w.st.Save(job)
		return err
	}
	if mainAway && len(job.Target.Report.DNSSwitched) == 0 {
		_ = w.st.Save(job)
		return fmt.Errorf("nothing changed: no domain of this account points at the cPanel server (see the follow-ups)")
	}
	now := time.Now()
	job.Status = store.DNSUpdated
	job.CompletedAt = &now
	job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
	lg.Info("DNS updated in CP4; migration complete")
	if err := w.st.Save(job); err != nil {
		return err
	}
	w.NotifyMigrated(job.ID)
	return nil
}

// mysqlLoad is the mysql client that imports a dump into database name on
// the target. --defaults-file must be its first option: anywhere else the
// client stops with "unknown variable 'defaults-file=…'". force goes on
// past a statement the server refuses.
func mysqlLoad(cnfPath, name string, force bool) string {
	cmd := "mysql --defaults-file=" + cnfPath
	if force {
		cmd += " --force"
	}
	return cmd + " " + remote.Quote(name)
}
