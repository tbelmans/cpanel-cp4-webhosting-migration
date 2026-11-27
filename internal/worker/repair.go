package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/aifix"
	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/verify"
)

// The REPAIR step: after a verification that failed, Claude examines the
// copy on CP4 and repairs what the move broke (internal/aifix). VERIFY runs
// again afterwards and stays the only judge: a repair that does not make
// the copy match the original changes nothing about the job's outcome.

const (
	settingAutoRepair = "auto_ai_repair"
	repairTimeout     = 10 * time.Minute
)

// AIReady reports whether the repair step is configured.
func (w *Worker) AIReady() bool { return w.cfg.Migration.AI.Ready() }

// AutoRepair reports whether a failed verification is followed by the AI
// repair on its own.
func (w *Worker) AutoRepair() bool { return w.autoRepair.Load() }

// SetAutoRepair changes AutoRepair and stores it, so a restart keeps it.
func (w *Worker) SetAutoRepair(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if err := w.st.SetSetting(settingAutoRepair, v); err != nil {
		return err
	}
	w.autoRepair.Store(on)
	log.Printf("worker: automatic AI repair turned %s", map[bool]string{true: "on", false: "off"}[on])
	return nil
}

// repairsKey is the setting that counts today's repair runs.
func repairsKey() string { return "ai_repairs_" + time.Now().Format("2006-01-02") }

func (w *Worker) repairsToday() int {
	v, _, _ := w.st.Setting(repairsKey())
	n, _ := strconv.Atoi(v)
	return n
}

func (w *Worker) countRepair() {
	w.repairMu.Lock()
	defer w.repairMu.Unlock()
	_ = w.st.SetSetting(repairsKey(), strconv.Itoa(w.repairsToday()+1))
}

// afterFailedVerify decides what a failed verification leads to: the AI
// repair (errRepair), or waiting for an operator (errStop).
func (w *Worker) afterFailedVerify(job *store.Job) error {
	cfg := w.cfg.Migration.AI
	if !w.AutoRepair() || !cfg.Ready() || w.DryRun() {
		return errStop
	}
	if ai := job.Target.Report.AI; ai != nil {
		switch {
		case ai.Runs >= cfg.MaxRunsPerJob, ai.Undone:
			return errStop
		case len(ai.Changes) == 0 && (ai.Category == aifix.CategoryPlatform || ai.Category == aifix.CategorySource):
			// It already said the files are not the problem.
			return errStop
		}
	}
	if w.repairsToday() >= cfg.MaxRunsPerDay {
		return errStop
	}
	return errRepair
}

// relSiteDirs are the website folders relative to the account's home.
func relSiteDirs(t *store.Target) []string {
	var ds []string
	for _, s := range t.Report.Sites {
		if s.Dir != "" {
			ds = append(ds, s.Dir)
		}
	}
	if len(ds) == 0 && t.TargetDocroot != "" {
		if rel := strings.TrimPrefix(strings.TrimPrefix(t.TargetDocroot, t.TargetHome), "/"); rel != "" {
			ds = []string{rel}
		}
	}
	return ds
}

// repair runs the AI repair for a job whose verification failed. It returns
// nil when files were changed (VERIFY follows), and otherwise leaves the
// job in VERIFICATION_FAILED with what the repair found.
func (w *Worker) repair(ctx context.Context, job *store.Job, lg *jobLog) error {
	t := &job.Target
	cfg := w.cfg.Migration.AI
	giveUp := func(format string, a ...any) error {
		msg := fmt.Sprintf(format, a...)
		job.Status = store.VerificationFailed
		job.FailedStep = store.StepVerify
		if job.ErrorCode == "" {
			job.ErrorCode = store.CodeVerifyDiff
		}
		job.ErrorMessage = strings.TrimSpace(job.VerificationNotes + "\n\nAI repair: " + msg)
		lg.Warn("AI repair: %s", msg)
		return errStop
	}
	if job.TargetServerIP == "" || t.SSHUser == "" || t.TargetHome == "" {
		return fail(store.CodeVerifyDiff, "nothing on CP4 to repair yet; retry from PROVISION")
	}
	if !cfg.Ready() {
		return giveUp("not configured (migration.ai.api_key)")
	}
	if n := w.repairsToday(); n >= cfg.MaxRunsPerDay {
		return giveUp("today's limit of %d runs is reached (migration.ai.max_runs_per_day)", cfg.MaxRunsPerDay)
	}
	dirs := relSiteDirs(t)
	if len(dirs) == 0 {
		return giveUp("the account's website folders are not known; retry from DATA")
	}

	site := &repairSite{w: w, job: job, host: w.targetHost(job), home: t.TargetHome, dirs: dirs}
	in := aifix.Input{
		Domain: job.Domain, PHPVersion: t.PHPVersion, SourceHome: t.SourceHome, TargetHome: t.TargetHome,
		SiteDirs: dirs, Notes: strings.ReplaceAll(job.VerificationNotes, "; ", "\n"),
	}
	if logs, err := site.Logs(ctx); err == nil {
		in.Diagnosis = logs
	}
	for _, d := range t.Databases {
		in.Databases = append(in.Databases, aifix.DB{Source: d.Source, Name: d.Name, User: d.User, Host: d.Host, Pass: d.Pass})
	}
	ai := t.Report.AI
	if ai == nil {
		ai = &store.AIRepair{}
		t.Report.AI = ai
	}
	if !ai.Undone {
		for _, c := range ai.Changes {
			in.Earlier = append(in.Earlier, aifix.Change{Path: c.Path, Created: c.Created, Lines: c.Lines, Reason: c.Reason})
		}
	}

	// Counted before it runs, so a run that is interrupted counts too.
	w.countRepair()
	now := time.Now()
	ai.Runs++
	ai.RanAt = &now
	_ = w.st.Save(job)
	lg.Info("AI repair run %d of %d for this account (%s)", ai.Runs, cfg.MaxRunsPerJob, cfg.Model)

	rctx, cancel := context.WithTimeout(ctx, repairTimeout)
	defer cancel()
	res, err := aifix.Run(rctx, cfg, in, site, lg.add)
	if ctx.Err() != nil {
		return ctx.Err() // shutting down: the job is requeued at this step
	}
	ai.Stopped, ai.Cause, ai.Category, ai.NeedsHuman, ai.Summary = "", "", aifix.CategoryUnknown, nil, ""
	if res != nil {
		ai.InputTokens += res.Usage.Input + res.Usage.CacheRead + res.Usage.CacheWrite
		ai.OutputTokens += res.Usage.Output
		ai.Model, ai.Stopped, ai.Summary = res.Model, res.Stopped, res.Summary
		if res.Report != nil {
			ai.Cause, ai.Category, ai.NeedsHuman = res.Report.Cause, res.Report.Category, res.Report.NeedsHuman
		}
		lg.Info("AI repair: %d API call(s), %d input and %d output tokens", res.Calls,
			res.Usage.Input+res.Usage.CacheRead+res.Usage.CacheWrite, res.Usage.Output)
	}
	if err != nil {
		ai.Stopped = "error"
		lg.Warn("AI repair broke off: %v", err)
	}
	changed := res != nil && len(res.Changes) > 0
	if changed {
		if ai.Undone {
			ai.Changes, ai.Undone = nil, false
		}
		for _, c := range res.Changes {
			mergeAIChange(ai, store.AIChange{Path: c.Path, Created: c.Created, Lines: c.Lines, Reason: c.Reason})
			note := fmt.Sprintf("Changed by the AI repair: %s (%s).", c.Path, c.Reason)
			if !c.Created {
				note += fmt.Sprintf(" The original is kept as %s.pre-ai.", c.Path)
			}
			t.Report.AddFollowUp(note)
		}
	}
	for _, n := range ai.NeedsHuman {
		t.Report.AddFollowUp("AI repair, for a person: " + n)
	}
	if !changed {
		return giveUp("%s", aiText(ai, err))
	}
	lg.Info("AI repair changed %d file(s): %s. Verification runs again", len(res.Changes), orDash(ai.Cause))
	job.FailedStep, job.ErrorCode, job.ErrorMessage = "", "", ""
	return nil
}

func mergeAIChange(ai *store.AIRepair, c store.AIChange) {
	for i := range ai.Changes {
		if ai.Changes[i].Path == c.Path {
			c.Created = ai.Changes[i].Created // what it was before the first run counts
			ai.Changes[i] = c
			return
		}
	}
	ai.Changes = append(ai.Changes, c)
}

// aiText is the repair's conclusion for the job's error text.
func aiText(ai *store.AIRepair, runErr error) string {
	var parts []string
	switch ai.Category {
	case aifix.CategoryPlatform:
		parts = append(parts, "nothing changed: CP4 cannot run this site as it is.")
	case aifix.CategorySource:
		parts = append(parts, "nothing changed: the site is broken on the cPanel server as well.")
	default:
		parts = append(parts, "nothing changed.")
	}
	if ai.Cause != "" {
		parts = append(parts, "Cause: "+ai.Cause)
	} else if ai.Summary != "" {
		parts = append(parts, ai.Summary)
	}
	for _, n := range ai.NeedsHuman {
		parts = append(parts, "For a person: "+n)
	}
	switch ai.Stopped {
	case "limit":
		parts = append(parts, "The run reached its limit of steps before it was done.")
	case "refusal":
		parts = append(parts, "The model declined to continue.")
	case "length", "context":
		parts = append(parts, "The run ran out of room before it was done.")
	}
	if runErr != nil {
		parts = append(parts, "The run broke off: "+runErr.Error())
	}
	return strings.Join(parts, "\n")
}

// UndoRepair puts back the original of every file the AI repair changed
// for a job and removes the files it created. It returns how many files
// were restored.
func (w *Worker) UndoRepair(ctx context.Context, id int) (int, error) {
	job, err := w.st.Get(id)
	if err != nil {
		return 0, err
	}
	switch job.Status {
	case store.Queued, store.Provisioning, store.MigratingData, store.Verifying, store.Repairing:
		return 0, errors.New("the job is running: wait until it stops")
	}
	ai := job.Target.Report.AI
	if ai == nil || len(ai.Changes) == 0 || ai.Undone {
		return 0, errors.New("the AI repair changed no files for this account")
	}
	if job.TargetServerIP == "" || job.Target.SSHUser == "" || job.Target.TargetHome == "" {
		return 0, errors.New("this job has no copy on CP4")
	}
	site := &repairSite{w: w, job: job, host: w.targetHost(job), home: job.Target.TargetHome, dirs: relSiteDirs(&job.Target)}
	var done, failed []string
	for _, c := range ai.Changes {
		if err := site.Restore(ctx, c.Path, c.Created); err != nil {
			failed = append(failed, c.Path+": "+err.Error())
			continue
		}
		done = append(done, c.Path)
	}
	if len(done) > 0 {
		_ = w.st.AddEvent(id, "warn", store.StepRepair, "AI repair undone by an operator: "+strings.Join(done, ", ")+" put back as before")
	}
	if len(failed) > 0 {
		return len(done), fmt.Errorf("not restored: %s", strings.Join(failed, "; "))
	}
	ai.Undone = true
	job.Target.Report.AddFollowUp("The AI repair's changes were undone by an operator: the copy on CP4 is as the migration left it.")
	return len(done), w.st.SaveTarget(id, job.Target)
}

// ---- the tools' side on the CP4 server ---------------------------------------

// repairSite gives the repair's tools the account's copy on the CP4 web
// server. Every command runs over SSH as the account itself, so the
// server's own permissions apply, and every path is resolved on the server
// and refused when it leaves the home through a symbolic link.
type repairSite struct {
	w    *Worker
	job  *store.Job
	host shell
	home string
	dirs []string
}

// shell runs commands as the account on the CP4 server: a remote.Host.
type shell interface {
	Run(ctx context.Context, cmd string) (string, error)
	RunInput(ctx context.Context, cmd string, r io.Reader) (string, error)
}

const maxReadBytes = 1 << 20

var reSSHPrefix = regexp.MustCompile(`^ssh \S+: (?:exit status \d+|signal: \w+)?:? ?`)

// siteErr is a remote command's error as the model should read it: what
// the command said, without the SSH wrapping.
func siteErr(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(reSSHPrefix.ReplaceAllString(err.Error(), ""))
	if msg == "" {
		msg = strings.TrimSpace(err.Error())
	}
	return errors.New(msg)
}

// at starts a remote command with $p set to the real path of rel, or exits
// when that is outside the home.
func (s *repairSite) at(rel string) string {
	return `h=$(realpath -- ` + remote.Quote(s.home) + `) && p=$(realpath -m -- "$h"/` + remote.Quote(rel) + `) && ` +
		`case "$p" in "$h"|"$h"/*) ;; *) echo "that path leaves the account's home through a link" >&2; exit 3;; esac && `
}

func (s *repairSite) ListDir(ctx context.Context, dir string) (string, error) {
	out, err := s.host.Run(ctx, s.at(dir)+`{ [ -d "$p" ] || { echo "no such folder" >&2; exit 4; }; } && ls -la --time-style=long-iso -- "$p" | head -n 300`)
	return out, siteErr(err)
}

func (s *repairSite) ReadFile(ctx context.Context, file string) (string, error) {
	out, err := s.host.Run(ctx, s.at(file)+
		`{ [ -f "$p" ] || { echo "no such file" >&2; exit 4; }; } && sz=$(stat -c %s -- "$p") && `+
		`{ [ "$sz" -le `+strconv.Itoa(maxReadBytes)+` ] || { echo "the file is $sz bytes, too large to read whole: search it instead" >&2; exit 4; }; } && `+
		`{ [ "$sz" -eq 0 ] || grep -qI . -- "$p" || { echo "not a text file" >&2; exit 4; }; } && cat -- "$p"`)
	if err != nil {
		return "", siteErr(err)
	}
	return out, nil
}

func (s *repairSite) Search(ctx context.Context, pattern, dir, name string) (string, error) {
	include := ""
	if name != "" {
		include = " --include=" + remote.Quote(name)
	}
	// Key and credential files are never searched (aifix refuses to read
	// them too, and drops them from the result once more).
	out, err := s.host.Run(ctx, s.at(dir)+`cd "$p" && { grep -rnIE --max-count=20 --exclude-dir=node_modules --exclude-dir=.git --exclude-dir=cache `+
		`--exclude-dir=.ssh --exclude-dir=.gnupg --exclude-dir=.htpasswds --exclude-dir=.aws --exclude-dir=.docker `+
		`--exclude='.my.cnf' --exclude='.mylogin.cnf' --exclude='.netrc' --exclude='.pgpass' --exclude='.npmrc' --exclude='.git-credentials' `+
		`--exclude='.*_history' --exclude='.htpasswd' --exclude='.migrate-*.cnf' --exclude='id_rsa*' --exclude='id_dsa*' --exclude='id_ecdsa*' --exclude='id_ed25519*' `+
		`--exclude='*.pem' --exclude='*.key' --exclude='*.p12' --exclude='*.pfx' --exclude='*.ppk' `+
		`--exclude='*.pre-ai' --exclude='*.pre-migration' --exclude='*.min.js' --exclude='*.map'`+include+` -e `+remote.Quote(pattern)+
		` . 2>/dev/null | cut -c1-300 | head -n 200; true; }`)
	if err != nil {
		return "", siteErr(err)
	}
	if dir == "." {
		return strings.ReplaceAll("\n"+out, "\n./", "\n")[1:], nil
	}
	return strings.ReplaceAll("\n"+out, "\n./", "\n"+dir+"/")[1:], nil
}

func (s *repairSite) WriteFile(ctx context.Context, file, content string) (bool, error) {
	out, err := s.host.RunInput(ctx, s.at(file)+
		`{ [ ! -L "$p" ] || { echo "that is a symbolic link" >&2; exit 4; }; } && `+
		`{ [ -d "$(dirname -- "$p")" ] || { echo "its folder does not exist" >&2; exit 4; }; } && `+
		`if [ -e "$p" ]; then { [ -e "$p.pre-ai" ] || cp -p -- "$p" "$p.pre-ai"; } && echo existed; else echo created; fi && `+
		`cat > "$p.ai-tmp" && { [ ! -e "$p" ] || chmod --reference="$p" "$p.ai-tmp"; } && mv -f -- "$p.ai-tmp" "$p"`,
		strings.NewReader(content))
	if err != nil {
		return false, siteErr(err)
	}
	return strings.Contains(out, "created"), nil
}

func (s *repairSite) Restore(ctx context.Context, file string, created bool) error {
	cmd := `{ [ -e "$p.pre-ai" ] || { echo "its .pre-ai copy is gone" >&2; exit 4; }; } && mv -f -- "$p.pre-ai" "$p"`
	if created {
		cmd = `rm -f -- "$p"`
	}
	_, err := s.host.Run(ctx, s.at(file)+cmd)
	return siteErr(err)
}

func (s *repairSite) PHPLint(ctx context.Context, file string) (bool, string, error) {
	// php -l exits 255 on a parse error, as ssh does when it cannot connect:
	// the exit status is printed instead.
	out, err := s.host.Run(ctx, s.at(file)+`{ php -l -- "$p" 2>&1; echo "LINT_EXIT=$?"; }`)
	if err != nil {
		return false, "", siteErr(err)
	}
	i := strings.LastIndex(out, "LINT_EXIT=")
	if i < 0 {
		return false, "", errors.New("php -l gave no result")
	}
	return strings.TrimSpace(out[i+len("LINT_EXIT="):]) == "0", strings.TrimSpace(out[:i]), nil
}

func (s *repairSite) Logs(ctx context.Context) (string, error) {
	out, err := s.host.Run(ctx, diagCommand(s.home))
	if err != nil {
		return "", siteErr(err)
	}
	t := &s.job.Target
	return buildDiagnosis(out, 20*time.Minute, nil, diagContext{
		PHPVersion: orDash(t.PHPVersion), SourceHome: t.SourceHome, TargetHome: t.TargetHome, User: t.SSHUser,
	}).Text(), nil
}

func (s *repairSite) PHPInfo(ctx context.Context) (string, error) {
	cmd := `php -v 2>&1 | head -n 1; echo "Extensions: $(php -m 2>/dev/null | grep -v '^\[' | tr '\n' ' ')"; cd ` + remote.Quote(s.home) + ` || exit 0; `
	for _, d := range s.dirs {
		q := remote.Quote(d + "/.user.ini")
		cmd += `[ -f ` + q + ` ] && { echo "== ` + strings.ReplaceAll(d, `"`, ``) + `/.user.ini"; cat -- ` + q + `; }; `
	}
	out, err := s.host.Run(ctx, cmd+"true")
	return out, siteErr(err)
}

func (s *repairSite) DBSchema(ctx context.Context, database string) (string, error) {
	var d *store.Database
	for i := range s.job.Target.Databases {
		if x := &s.job.Target.Databases[i]; database == "" || x.Source == database || x.Name == database {
			d = x
			break
		}
	}
	if d == nil {
		return "", fmt.Errorf("%q is not a database of this account", database)
	}
	cnf := fmt.Sprintf("[client]\nuser=%q\npassword=%q\nhost=%q\n", d.User, d.Pass, d.Host)
	cnfPath := "$HOME/.migrate-ai.cnf"
	if _, err := s.host.RunInput(ctx, "umask 077 && cat > "+cnfPath, strings.NewReader(cnf)); err != nil {
		return "", siteErr(err)
	}
	defer func() { _, _ = s.host.Run(context.Background(), "rm -f "+cnfPath) }()
	out, err := s.host.Run(ctx, "mysql --defaults-file="+cnfPath+" -N -B -e "+remote.Quote(
		"SET SESSION group_concat_max_len = 4096; SELECT CONCAT(table_name, ': ', GROUP_CONCAT(column_name ORDER BY ordinal_position SEPARATOR ', ')) "+
			"FROM information_schema.columns WHERE table_schema = DATABASE() GROUP BY table_name ORDER BY table_name")+" "+remote.Quote(d.Name))
	if err != nil {
		return "", siteErr(err)
	}
	if strings.TrimSpace(out) == "" {
		return "the database has no tables", nil
	}
	return out, nil
}

// demoHost is the host of the job's CP4 demo URL.
func demoHost(job *store.Job) string {
	if u, err := url.Parse(job.CP4DemoURL); err == nil {
		return u.Hostname()
	}
	return ""
}

func (s *repairSite) FetchPage(ctx context.Context, urlPath string) (string, error) {
	pg, err := verify.FetchPage(ctx, s.job.Domain, s.job.TargetServerIP, urlPath, s.w.cfg.VerifyTimeout())
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP %d from the CP4 server for %s (%d bytes)\n", pg.Status, pg.URL, len(pg.Body))
	if p := verify.ErrorPattern(pg.Body); p != "" {
		fmt.Fprintf(&b, "The page shows an error: %s\n", p)
	}
	b.WriteString("Structure and text of the page:\n")
	b.WriteString(strings.Join(verify.Normalize(pg.Body, s.job.Domain, demoHost(s.job)), "\n"))
	return b.String(), nil
}

func (s *repairSite) ComparePage(ctx context.Context, urlPath string) (string, error) {
	o := verify.Options{
		Domain: s.job.Domain, TargetIP: s.job.TargetServerIP, DemoHost: demoHost(s.job),
		Threshold: s.w.cfg.Migration.VerifyThreshold, Timeout: s.w.cfg.VerifyTimeout(),
	}
	if _, away := s.w.elsewhere(ctx, s.job, s.job.Domain); away {
		o.SourceIP = s.job.Target.SourceIP
	}
	pr, diff, err := verify.ComparePage(ctx, o, urlPath)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "source (old server) HTTP %d, target (CP4) HTTP %d\n", pr.SourceStatus, pr.TargetStatus)
	switch {
	case pr.Skipped:
		fmt.Fprintf(&b, "not compared: %s\n", pr.Note)
	case pr.Passed:
		fmt.Fprintf(&b, "MATCH: %.1f%% the same (needs %.0f%%)\n", pr.Score*100, o.Threshold*100)
	default:
		fmt.Fprintf(&b, "DIFFERENT: %s\n", pr.Note)
	}
	if diff != "" && !pr.Passed {
		b.WriteString("Lines starting with - are only on the old server, with + only on CP4:\n" + diff)
	}
	return b.String(), nil
}
