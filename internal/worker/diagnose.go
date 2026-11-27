package worker

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/store"
)

// A failed verification says what the visitor sees, not why. diagnose logs
// in on the CP4 server as the account, reads what the web server and PHP
// logged while the check ran, and turns the known causes into suggestions.
// It only reads.

const (
	diagMaxMessages = 12  // distinct log messages reported
	diagMaxLen      = 400 // of one message
	diagTailLines   = 300 // read from the end of each log
)

// diagnosis is what was found for a failed verification.
type diagnosis struct {
	Messages    []string // "file: (3×) message", most frequent first
	Suggestions []string
}

// Text is the diagnosis for the job's error message; "" when empty.
func (d diagnosis) Text() string {
	var b strings.Builder
	if len(d.Messages) > 0 {
		b.WriteString("Web server and PHP logs on CP4 during the check:\n")
		for _, m := range d.Messages {
			b.WriteString("  " + m + "\n")
		}
	}
	if len(d.Suggestions) > 0 {
		b.WriteString("Suggestions:\n")
		for _, s := range d.Suggestions {
			b.WriteString("  - " + s + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// diagContext is what the suggestions refer to.
type diagContext struct {
	PHPVersion string // the website's, as on the cPanel server
	SourceHome string
	TargetHome string
	User       string
}

// diagRule turns a log message into a suggestion. In the text {php} is the
// website's PHP version, {src} the home on cPanel and {dst} the one on CP4.
type diagRule struct {
	re      *regexp.Regexp
	suggest string
}

var diagRules = []diagRule{
	{regexp.MustCompile(`(?i)undefined function mysql_(connect|query|pconnect|select_db)`),
		"The site uses the old mysql_* functions, removed in PHP 7. Keep the website on PHP 5.6 in CP4 (it is on {php} now), or have the code moved to mysqli."},
	{regexp.MustCompile(`(?i)undefined function (each|create_function|get_magic_quotes_gpc|money_format|mcrypt_\w+|ereg\w*|split)\(`),
		"The code calls a function that newer PHP versions dropped. Set the website in CP4 to the PHP version the cPanel account used ({php}) or older."},
	{regexp.MustCompile(`(?i)undefined function (mb_\w+|curl_\w+|image\w+|gd_\w+|simplexml_\w+|xml_\w+|dom_\w+|json_\w+|iconv\w*|intl\w*|numfmt_\w+|zip_\w+|soap\w*|imap_\w+|bcadd|bcmul|gmp_\w+|ldap_\w+|exif_\w+|finfo_\w+|mysqli_\w+)`),
		"A PHP extension the site needs is missing on CP4 (see the function name in the log line). The job's report lists the extensions the cPanel account had that CP4 lacks; ask for the extension on the web server or pick a PHP version that has it."},
	{regexp.MustCompile(`(?i)class ['"]?(mysqli|PDO|SoapClient|ZipArchive|Imagick|IntlDateFormatter|DOMDocument|Memcached?|Redis)['"]? not found`),
		"A PHP extension the site needs is missing on CP4 (see the class name in the log line): ask for it on the web server or pick a PHP version that has it."},
	{regexp.MustCompile(`(?i)ioncube|zend guard|zend optimizer|sourceguardian`),
		"The site has encoded PHP files (ionCube, Zend Guard or SourceGuardian). They need that loader for the exact PHP version: check that it is installed for PHP {php} on the CP4 web server."},
	{regexp.MustCompile(`(?i)PHP Parse error|syntax error, unexpected`),
		"PHP cannot parse a file. Usually the code is written for another PHP version: compare the website's PHP version in CP4 ({php}) with the one on cPanel. If the file was changed by the migration, compare it with its .pre-migration copy."},
	{regexp.MustCompile(`(?i)Access denied for user|SQLSTATE\[HY000\] \[1045\]`),
		"The site logs in to MySQL with the wrong user or password. Its config file was not rewritten (an unusual config file or location): put the CP4 database name, user, password and host in it by hand. The job log lists the files that were rewritten."},
	{regexp.MustCompile(`(?i)Unknown database|SQLSTATE\[HY000\] \[1049\]`),
		"The site asks for a database name that does not exist on CP4. Put the CP4 database name in the site's config file, or check whether the account had a database that was not migrated (job report)."},
	{regexp.MustCompile(`(?i)Can't connect to (local )?MySQL server|SQLSTATE\[HY000\] \[2002\]|php_network_getaddresses|Connection refused|No such file or directory.*(mysql|sock)|Error establishing a database connection`),
		"The site cannot reach MySQL: its config still names the old host (localhost or the cPanel server). Set the database host to the CP4 MySQL host from the project's MySQL component."},
	{regexp.MustCompile(`(?i)Table '.*' doesn't exist|SQLSTATE\[42S02\]`),
		"A table is missing in the CP4 database: the dump did not load completely, or the site uses another table prefix or database. Retry from DATA and check the mysqldump lines in the log."},
	{regexp.MustCompile(`(?i)Allowed memory size of \d+ bytes exhausted`),
		"PHP ran out of memory. Raise the memory limit of the website in CP4, or memory_limit in the site's .user.ini."},
	{regexp.MustCompile(`(?i)Maximum execution time of \d+ seconds? exceeded|Timeout waiting for output|AH01075.*timed? ?out`),
		"A request ran too long. Raise max_execution_time in the site's .user.ini; a first request after the copy can also be slow while caches are rebuilt, so retry VERIFY once."},
	{regexp.MustCompile(`(?i)open_basedir restriction in effect`),
		"PHP may not read a path outside the account (open_basedir). The code probably has a hard-coded path on the cPanel server: search the site for {src} and replace it by {dst}."},
	{regexp.MustCompile(`(?i)(failed to open stream|Failed opening required|No such file or directory|include\(|require(_once)?\().*/home\d*/`),
		"The code has a hard-coded path on the cPanel server. Search the site's PHP and config files for {src} and replace it by {dst}."},
	{regexp.MustCompile(`(?i)failed to open stream: No such file or directory|Failed opening required`),
		"PHP includes a file that is not on CP4. Check whether it exists on the cPanel server outside the copied folders (an excluded folder, or a path above the home), and whether upper and lower case in the file name match."},
	{regexp.MustCompile(`(?i)Permission denied`),
		"A file or folder is not readable or writable for the account on CP4. Check owner and mode of the path in the log line (folders 755, files 644, upload and cache folders writable by the account)."},
	{regexp.MustCompile(`(?i)session_start\(\)|session\.save_path|Failed to (read|write) session data`),
		"PHP cannot store sessions: the site sets its own session.save_path (in .user.ini, .htaccess or code) to a folder on the cPanel server. Remove that setting or point it at {dst}/sessions."},
	{regexp.MustCompile(`(?i)\.htaccess: Invalid command '([^']+)'`),
		"An .htaccess line uses a directive Apache on CP4 does not know (named in the log line). Comment that line out in the .htaccess the log line points at; a module-specific block can be wrapped in <IfModule>."},
	{regexp.MustCompile(`(?i)\.htaccess: .*not allowed here|Options? .* (is )?not allowed|Option FollowSymLinks not allowed`),
		"An .htaccess line sets something CP4 does not allow there. Replace \"Options +FollowSymLinks\" by \"Options +SymLinksIfOwnerMatch\", or comment the line out."},
	{regexp.MustCompile(`(?i)php_(value|flag|admin_value|admin_flag)`),
		"A php_value or php_flag line is left in an .htaccess (PHP runs as FPM on CP4, so Apache refuses it). Comment it out and put the setting in that folder's .user.ini."},
	{regexp.MustCompile(`(?i)Request exceeded the limit of \d+ internal redirects|AH00124`),
		"The rewrite rules in .htaccess loop. Check RewriteBase and rules that send every request to index.php, and https or www redirects that test %{HTTPS} or %{SERVER_PORT}: behind CP4's proxy use %{HTTP:X-Forwarded-Proto} instead."},
	{regexp.MustCompile(`(?i)End of script output before headers|Premature end of script headers|AH01215`),
		"A CGI or PHP script died before sending output. Check the script's mode (755), its first line (#! path to perl or python on CP4) and line endings."},
	{regexp.MustCompile(`(?i)AH01276|No matching DirectoryIndex`),
		"A folder has no index file and CP4 does not list directories, so it answers 403. If the cPanel site showed a directory listing or used another index name, add a DirectoryIndex line to .htaccess or an index file."},
	{regexp.MustCompile(`(?i)AH01630|client denied by server configuration`),
		"Apache denies the request by configuration: look for \"Require\", \"Deny from\" or \"Allow from\" lines in the .htaccess of the path in the log line (an allow list with the old server's address, for instance)."},
	{regexp.MustCompile(`(?i)AH01797|AH01618|AH01617|user .* not found|password mismatch|AuthUserFile`),
		"The folder is password protected and its AuthUserFile points at a path on the cPanel server. Change it in .htaccess to the copied file under {dst}/.htpasswds."},
	{regexp.MustCompile(`(?i)Unable to load dynamic library|PHP Startup`),
		"PHP is told to load an extension that is not there (a .user.ini or php.ini copied from cPanel). Remove the extension= line from the site's .user.ini or php.ini."},
	{regexp.MustCompile(`(?i)PHP (Deprecated|Notice|Warning|Strict Standards)`),
		"PHP notices and warnings may be printed into the page, which changes it. If the cPanel site hid them, add display_errors = Off to the site's .user.ini."},
	{regexp.MustCompile(`(?i)PHP Fatal error|Uncaught (Error|Exception|\w+Exception)`),
		"PHP stops with a fatal error: the file and line are in the log line above. Compare the website's PHP version in CP4 ({php}) with cPanel's, and the file with its .pre-migration copy if the migration rewrote it."},
}

// Suggestions for what the comparison itself saw, when the logs say nothing.
var noteRules = []diagRule{
	{regexp.MustCompile(`target answered HTTP 500`),
		"CP4 answers 500 and the logs name no cause: look at the site's .htaccess for directives CP4 refuses, and open the page on the demo URL with display_errors on."},
	{regexp.MustCompile(`target answered HTTP 404`),
		"CP4 answers 404 for a page the cPanel server has. Check that the file or the .htaccess with the rewrite rules was copied (rsync excludes, case of file names) and that the folder the domain serves in CP4 is the same one as on cPanel."},
	{regexp.MustCompile(`target answered HTTP 403`),
		"CP4 answers 403: no index file in the folder the domain serves, a deny rule in .htaccess, or files the account cannot read."},
	{regexp.MustCompile(`target answered HTTP 30[1278]`),
		"CP4 redirects where the cPanel server does not: usually an https or www redirect in .htaccess or the application (WordPress siteurl/home) that reacts to CP4's proxy. Test %{HTTP:X-Forwarded-Proto} instead of %{HTTPS} in .htaccess."},
	{regexp.MustCompile(`target answered HTTP 50[234]`),
		"The web server on CP4 got no answer from PHP (502, 503 or 504): PHP-FPM for this website is down, still starting, or the request timed out. Retry VERIFY in a minute; if it stays, check the website's PHP component in CP4."},
	{regexp.MustCompile(`target page shows an error`),
		"The page prints an error on CP4. Open it on the demo URL to read the full message; the log lines above usually name the file and line."},
	{regexp.MustCompile(`similarity [\d.]+% below`),
		"The page loads on CP4 but differs: look at the HTML diff and the screenshots. Common causes are a missing database row or table, a plugin that is off because of a missing PHP extension, printed PHP warnings, or content that changes on every request (then force-approve)."},
	{regexp.MustCompile(`asset|broken`),
		"Images, CSS or JS fail on CP4: check upper and lower case in file names, rewrite rules for static files, and hotlink protection in .htaccess that only allows the old address."},
}

var (
	// Apache: [Fri Nov 27 10:12:59.371698 2026] [module:level] [pid ..] [client ..] message
	reApacheLine = regexp.MustCompile(`^\[(\w{3} \w{3} +\d+ \d\d:\d\d:\d\d)(?:\.\d+)? (\d{4})\] (?:\[[^\]]*\] )*(.*)$`)
	// PHP's own log: [27-Nov-2026 10:12:59 Europe/Brussels] message
	rePHPLine   = regexp.MustCompile(`^\[(\d\d-\w{3}-\d{4} \d\d:\d\d:\d\d)[^\]]*\] (.*)$`)
	reDiagNoise = regexp.MustCompile(`server-status|/\.well-known/|/\.ht\w+|favicon\.ico|robots\.txt|wp-login\.php|xmlrpc\.php`)
	reDiagVary  = regexp.MustCompile(`, referer: \S+|\b(pid|tid|client) ?[\w.:\[\]/-]+|\b0x[0-9a-f]+\b`)
)

const (
	apacheStamp = "Mon Jan 2 15:04:05 2006"
	phpStamp    = "02-Jan-2006 15:04:05"
)

// diagnose reads the account's logs on the CP4 server and returns what
// they say about a verification that failed since start.
func (w *Worker) diagnose(ctx context.Context, job *store.Job, start time.Time, notes []string, lg *jobLog) diagnosis {
	dc := diagContext{
		PHPVersion: orDash(job.Target.PHPVersion), SourceHome: job.Target.SourceHome,
		TargetHome: job.Target.TargetHome, User: job.Target.SSHUser,
	}
	if dc.SourceHome == "" {
		dc.SourceHome = "/home/" + job.CPanelUser
	}
	if dc.TargetHome == "" {
		dc.TargetHome = "/var/web/" + job.Target.SSHUser
	}
	var out string
	if job.Target.SSHUser != "" && job.TargetServerIP != "" {
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		var err error
		if out, err = w.targetHost(job).Run(cctx, diagCommand(dc.TargetHome)); err != nil {
			lg.Warn("diagnosis: could not read the logs on %s: %v", job.TargetServerIP, err)
			out = ""
		}
	}
	d := buildDiagnosis(out, time.Since(start)+time.Minute, notes, dc)
	if len(d.Messages) == 0 && out != "" {
		lg.Info("diagnosis: the web server and PHP logs on CP4 hold nothing from this check")
	}
	for _, m := range d.Messages {
		lg.Warn("diagnosis: %s", m)
	}
	for _, s := range d.Suggestions {
		lg.Warn("suggestion: %s", s)
	}
	return d
}

// addDiagnosis diagnoses a failed verification and appends what it found
// to the job's error message, under the notes.
func (w *Worker) addDiagnosis(ctx context.Context, job *store.Job, start time.Time, notes []string, lg *jobLog) {
	if t := w.diagnose(ctx, job, start, notes, lg).Text(); t != "" {
		job.ErrorMessage = strings.TrimSpace(job.ErrorMessage) + "\n\n" + t
	}
}

// diagCommand prints the server's time, then the end of every error log of
// the account: the web server's (one per website and virtual host), PHP's
// under logs/app, and error_log files PHP wrote next to the code.
func diagCommand(home string) string {
	h := remote.Quote(home)
	return "date '+%a %b %e %H:%M:%S %Y'; cd " + h + " || exit 0; " +
		"for f in logs/http-*error.log; do [ -s \"$f\" ] && { echo \"==FILE $f\"; tail -n " + fmt.Sprint(diagTailLines) + " \"$f\"; }; done; " +
		"find logs/app public_html -maxdepth 4 -type f \\( -name '*.log' -o -name error_log \\) -mmin -30 2>/dev/null | head -n 20 | " +
		"while IFS= read -r f; do echo \"==FILE $f\"; tail -n 80 \"$f\"; done; true"
}

// buildDiagnosis picks the log lines of the last window out of the
// command's output, groups them, and adds the suggestions that fit them
// and the comparison's own notes.
func buildDiagnosis(out string, window time.Duration, notes []string, dc diagContext) diagnosis {
	var d diagnosis
	lines := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
	var now time.Time
	if len(lines) > 0 {
		now, _ = time.Parse(apacheStamp, strings.Join(strings.Fields(lines[0]), " "))
		lines = lines[1:]
	}
	type entry struct {
		file, msg string
		n         int
	}
	var entries []*entry
	seen := map[string]*entry{}
	file := ""
	for _, ln := range lines {
		if f, ok := strings.CutPrefix(ln, "==FILE "); ok {
			file = f
			continue
		}
		msg, at, ok := parseLogLine(ln)
		if !ok || reDiagNoise.MatchString(msg) {
			continue
		}
		// Both times are the server's wall clock, so they compare as is.
		if !now.IsZero() && !at.IsZero() && at.Before(now.Add(-window)) {
			continue
		}
		if now.IsZero() || at.IsZero() {
			continue // cannot tell whether it belongs to this check
		}
		key := file + "\x00" + reDiagVary.ReplaceAllString(msg, "")
		if e := seen[key]; e != nil {
			e.n++
			continue
		}
		e := &entry{file: file, msg: msg, n: 1}
		seen[key] = e
		entries = append(entries, e)
	}
	var matched []string
	for _, e := range entries {
		matched = append(matched, e.msg)
		if len(d.Messages) >= diagMaxMessages {
			continue
		}
		msg := e.msg
		if len(msg) > diagMaxLen {
			msg = msg[:diagMaxLen] + "…"
		}
		if e.n > 1 {
			msg = fmt.Sprintf("(%d×) %s", e.n, msg)
		}
		d.Messages = append(d.Messages, e.file+": "+msg)
	}
	if extra := len(entries) - len(d.Messages); extra > 0 {
		d.Messages = append(d.Messages, fmt.Sprintf("… and %d more different message(s)", extra))
	}
	add := func(rules []diagRule, texts []string) {
		for _, r := range rules {
			for _, t := range texts {
				if r.re.MatchString(t) {
					s := strings.NewReplacer("{php}", dc.PHPVersion, "{src}", dc.SourceHome, "{dst}", dc.TargetHome).Replace(r.suggest)
					if !containsString(d.Suggestions, s) {
						d.Suggestions = append(d.Suggestions, s)
					}
					break
				}
			}
		}
	}
	add(diagRules, matched)
	// What the page itself printed is in the notes ("target page shows an
	// error: Fatal error…"): the same causes apply.
	add(diagRules, notes)
	if len(d.Suggestions) == 0 {
		add(noteRules, notes)
	}
	return d
}

// parseLogLine splits an Apache or PHP log line into its message and time.
// A line without a time (a stack trace line) is not reported on its own.
func parseLogLine(ln string) (msg string, at time.Time, ok bool) {
	ln = strings.TrimSpace(ln)
	if m := reApacheLine.FindStringSubmatch(ln); m != nil {
		at, _ = time.Parse(apacheStamp, strings.Join(strings.Fields(m[1]+" "+m[2]), " "))
		return strings.TrimSpace(m[3]), at, m[3] != ""
	}
	if m := rePHPLine.FindStringSubmatch(ln); m != nil {
		at, _ = time.Parse(phpStamp, m[1])
		return strings.TrimSpace(m[2]), at, m[2] != ""
	}
	return "", time.Time{}, false
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
