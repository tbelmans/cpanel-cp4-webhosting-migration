package rewrite

// What cPanel left in a site that CP4 does not run: php_value lines in
// .htaccess (Apache with PHP-FPM answers them with a 500), cPanel's PHP
// handler lines, hard-coded /home/<user> paths, and PHP binaries in cron
// commands.

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var (
	rePHPDirective = regexp.MustCompile(`(?i)^\s*(php_value|php_admin_value|php_flag|php_admin_flag)\s+(\S+)\s+(.*?)\s*$`)
	reHandler      = regexp.MustCompile(`(?i)^\s*(AddHandler|AddType|SetHandler)\s+.*(x-httpd-(ea-|alt-)?php|application/x-httpd-php|lsphp)`)
	reIfModule     = regexp.MustCompile(`(?i)^\s*<IfModule\s+([^>]+)>`)
	reIfModuleEnd  = regexp.MustCompile(`(?i)^\s*</IfModule>`)
)

const disabledMark = "# [cpmigrate] "

// HTAccess comments out the PHP directives and cPanel PHP handler lines of
// an .htaccess, which break a site on CP4, and returns the ini values they
// set ("memory_limit" → "512M"; a flag becomes On/Off) for a .user.ini.
// IfModule blocks for mod_php/lsapi stay as they are: Apache skips them on
// CP4, and their values are still collected. changed counts the lines
// commented out.
func HTAccess(content string) (out string, ini map[string]string, changed int) {
	ini = map[string]string{}
	lines := strings.Split(content, "\n")
	depth := 0 // inside an <IfModule mod_php…/lsapi…> block
	for i, line := range lines {
		if m := reIfModule.FindStringSubmatch(line); m != nil {
			if depth > 0 || isPHPModule(m[1]) {
				depth++
			}
		} else if reIfModuleEnd.MatchString(line) && depth > 0 {
			depth--
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := rePHPDirective.FindStringSubmatch(line); m != nil {
			v := strings.Trim(m[3], `"'`)
			if strings.HasSuffix(strings.ToLower(m[1]), "flag") {
				v = flag(v)
			}
			ini[strings.ToLower(m[2])] = v
			if depth > 0 {
				continue // Apache ignores it on CP4 anyway
			}
			lines[i] = disabledMark + line
			changed++
			continue
		}
		if depth == 0 && reHandler.MatchString(line) {
			lines[i] = disabledMark + line
			changed++
		}
	}
	return strings.Join(lines, "\n"), ini, changed
}

func isPHPModule(m string) bool {
	m = strings.ToLower(m)
	return strings.Contains(m, "php") || strings.Contains(m, "lsapi") || strings.Contains(m, "suphp")
}

func flag(v string) string {
	switch strings.ToLower(v) {
	case "on", "1", "true", "yes":
		return "On"
	case "off", "0", "false", "no", "":
		return "Off"
	}
	return v
}

// UserINI merges values into an existing .user.ini: a key already set
// there keeps its value (the customer set it on purpose). Returns the new
// content and the keys added.
func UserINI(existing string, values map[string]string) (string, []string) {
	have := map[string]bool{}
	for _, line := range strings.Split(existing, "\n") {
		if k, _, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(strings.TrimSpace(line), ";") {
			have[strings.ToLower(strings.TrimSpace(k))] = true
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		if !have[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return existing, nil
	}
	var b strings.Builder
	b.WriteString(existing)
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("; moved here from the cPanel server's PHP settings by cpmigrate\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s = %s\n", k, iniValue(values[k]))
	}
	return b.String(), keys
}

var bareINI = regexp.MustCompile(`^[A-Za-z0-9_./:,\-]*$`)

func iniValue(v string) string {
	if bareINI.MatchString(v) {
		return v
	}
	return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
}

// HomePaths replaces the cPanel home (/home/<user>, also /home2…) with the
// CP4 one in text. Only whole path prefixes are replaced: /home/bob does
// not touch /home/bobby.
func HomePaths(content, oldHome, newHome string) (string, int) {
	if oldHome == "" || oldHome == newHome {
		return content, 0
	}
	// The home must end there: a "/" or anything that cannot be part of a
	// user name (quote, space, end of text).
	re := regexp.MustCompile(regexp.QuoteMeta(oldHome) + `([^A-Za-z0-9_.\-]|$)`)
	n := 0
	out := re.ReplaceAllStringFunc(content, func(m string) string {
		n++
		return newHome + strings.TrimPrefix(m, oldHome)
	})
	return out, n
}

var reInclude = regexp.MustCompile(`(?i)\b(require|include)(_once)?\b`)

// IncludePaths is HomePaths for a PHP file, limited to its require and
// include lines: an old site loading its library by absolute path
// (require_once "/home/<user>/public_html/lib/…") fails on CP4, while the
// rest of the file (data, serialized caches) is left as it is.
func IncludePaths(content, oldHome, newHome string) (string, int) {
	lines := strings.Split(content, "\n")
	n := 0
	for i, l := range lines {
		if !reInclude.MatchString(l) {
			continue
		}
		next, k := HomePaths(l, oldHome, newHome)
		lines[i], n = next, n+k
	}
	return strings.Join(lines, "\n"), n
}

var rePHPBinary = regexp.MustCompile(`(^|[\s;&|(])(/usr/local/bin/php|/usr/bin/php|/opt/cpanel/ea-php\d+/root/usr/bin/php(-cgi)?|/opt/alt/php\d+/usr/bin/php(-cgi)?|/usr/local/bin/ea-php\d+|ea-php\d+)(\s|$)`)

var reDirectoryIndex = regexp.MustCompile(`(?mi)^\s*DirectoryIndex\s`)

// IndexOrderLine is what IndexOrder adds.
const IndexOrderLine = "DirectoryIndex index.php index.html index.htm"

// IndexOrder makes a folder that holds both index.php and index.html open
// index.php, as it does on cPanel (CP4's web server tries index.html
// first). It puts a DirectoryIndex line at the top of the .htaccess, unless
// the file already sets one.
func IndexOrder(htaccess string) (string, bool) {
	if reDirectoryIndex.MatchString(htaccess) {
		return htaccess, false
	}
	return "# [cpmigrate] cPanel opens index.php before index.html\n" + IndexOrderLine + "\n" + htaccess, true
}

// CronCommand adapts a cron command to CP4: the home path and cPanel's PHP
// binaries ("php" on CP4 is the site's version).
func CronCommand(cmd, oldHome, newHome string) string {
	cmd, _ = HomePaths(cmd, oldHome, newHome)
	for {
		next := rePHPBinary.ReplaceAllString(cmd, "${1}php${5}")
		if next == cmd {
			return cmd
		}
		cmd = next
	}
}

var (
	// A condition that sends plain http to https: %{HTTPS} off / !on /
	// !=on, or %{SERVER_PORT} 80 / !443 / !=443 (optionally ^…$, flags).
	reHTTPSCond = regexp.MustCompile(`(?i)^(\s*)RewriteCond\s+%\{(HTTPS\}\s+("?)(off|!on|!=on|\^off\$)|SERVER_PORT\}\s+("?)(80|\^80\$|!443|!=443|!\^443\$))"?(\s+\[[^\]]*\])?\s*$`)
	reORFlag    = regexp.MustCompile(`(?i)\[[^\]]*\bOR\b[^\]]*\]\s*$`)
	reXFPCond   = regexp.MustCompile(`(?i)^\s*RewriteCond\s+%\{HTTP:X-Forwarded-Proto\}`)
)

// HTTPSBehindProxy adds "RewriteCond %{HTTP:X-Forwarded-Proto} !https"
// after each rewrite condition that sends plain http to https. On CP4 TLS
// ends at the proxy: Apache always sees http, so such a redirect loops for
// ever ("stopped after 10 redirects"). A condition joined with [OR], on its
// own line or the one before, is left alone: adding one there would change
// what the rule means. changed counts the conditions added.
func HTTPSBehindProxy(content string) (out string, changed int) {
	lines := strings.Split(content, "\n")
	var res []string
	for i, line := range lines {
		res = append(res, line)
		m := reHTTPSCond.FindStringSubmatch(line)
		if m == nil || reORFlag.MatchString(line) {
			continue
		}
		if i > 0 && reORFlag.MatchString(lines[i-1]) && strings.Contains(strings.ToLower(lines[i-1]), "rewritecond") {
			continue
		}
		if (i > 0 && reXFPCond.MatchString(lines[i-1])) || (i+1 < len(lines) && reXFPCond.MatchString(lines[i+1])) {
			continue
		}
		res = append(res, m[1]+"RewriteCond %{HTTP:X-Forwarded-Proto} !https")
		changed++
	}
	return strings.Join(res, "\n"), changed
}
