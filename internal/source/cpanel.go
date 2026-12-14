// Package source reads a hosting account on a legacy cPanel server: its
// document root, databases and PHP version, through the cPanel/WHM APIs run
// as root over SSH.
package source

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
)

var validUser = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var validDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// ValidUser reports whether s is usable as a cPanel username in commands.
func ValidUser(s string) bool { return validUser.MatchString(s) }

var validAccount = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)

// ValidAccount reports whether s is usable as the name of the cPanel
// account a website is migrated from. Older accounts may have a dot in it
// ("dietiste.be", "www.flanger.org"); it is safe in a shell word, and ".."
// is refused so it never reads as a path upwards. The mail commands keep
// to ValidUser.
func ValidAccount(s string) bool {
	return validAccount.MatchString(s) && !strings.Contains(s, "..") && !strings.HasSuffix(s, ".")
}

// ValidDomain reports whether s is a plain hostname.
func ValidDomain(s string) bool { return validDomain.MatchString(s) }

// Account is what is migrated from one cPanel account for one domain.
type Account struct {
	User       string
	Domain     string
	Docroot    string   // absolute path on the source server
	Databases  []string // MySQL databases the account owns
	PHPVersion string   // "8.1"; empty when unknown
}

// HasAccount reports whether the server has this cPanel account.
func HasAccount(ctx context.Context, h remote.Host, user string) (bool, error) {
	if !ValidAccount(user) {
		return false, fmt.Errorf("invalid cPanel user %q", user)
	}
	out, err := h.Run(ctx, "test -f /var/cpanel/users/"+user+" && echo yes || echo no")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "yes", nil
}

// Inspect reads the account's document root for domain, its databases and
// the domain's PHP version.
func Inspect(ctx context.Context, h remote.Host, user, domain string) (*Account, error) {
	if !ValidAccount(user) {
		return nil, fmt.Errorf("invalid cPanel user %q", user)
	}
	if !ValidDomain(domain) {
		return nil, fmt.Errorf("invalid domain %q", domain)
	}
	a := &Account{User: user, Domain: domain}

	// Document root and PHP version of every vhost (WHM API 1).
	out, err := h.Run(ctx, "whmapi1 --output=json php_get_vhost_versions")
	if err != nil {
		return nil, fmt.Errorf("php_get_vhost_versions: %w", err)
	}
	a.Docroot, a.PHPVersion = parseVhostVersions(out, user, domain)

	// On CloudLinux (LiteSpeed + PHP Selector) the selector decides which PHP
	// runs, not cPanel: flex-repair.be showed ea-php82 ("system_default") in
	// WHM while it ran PHP 8.4 from the selector, and its Joomla needs 8.3+.
	// "native" means the account uses cPanel's version after all.
	if out, err := h.Run(ctx, "command -v selectorctl >/dev/null && selectorctl --user-current --user="+user+" 2>/dev/null || true"); err == nil {
		if v := ParseSelectorCurrent(out); v != "" {
			a.PHPVersion = v
		}
	}

	if a.Docroot == "" {
		out, err := h.Run(ctx, fmt.Sprintf("uapi --user=%s --output=json DomainInfo single_domain_data domain=%s", user, domain))
		if err == nil {
			a.Docroot = parseSingleDomainData(out)
		}
	}
	if a.Docroot == "" {
		return nil, fmt.Errorf("no document root found for %s in account %s", domain, user)
	}
	// The docroot goes into rsync and shell commands: it must be inside the
	// account's home.
	clean := path.Clean(a.Docroot)
	if !strings.HasPrefix(clean, "/home") || strings.ContainsAny(clean, "'\"`$\\\n") {
		return nil, fmt.Errorf("unexpected document root %q", a.Docroot)
	}
	a.Docroot = clean

	out, err = h.Run(ctx, fmt.Sprintf("uapi --user=%s --output=json Mysql list_databases", user))
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	a.Databases, err = parseDatabases(out)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// parseVhostVersions finds domain's vhost in php_get_vhost_versions.
func parseVhostVersions(out, user, domain string) (docroot, php string) {
	var resp struct {
		Data struct {
			Versions []struct {
				Vhost        string `json:"vhost"`
				Account      string `json:"account"`
				Version      string `json:"version"`
				DocumentRoot string `json:"documentroot"`
			} `json:"versions"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return "", ""
	}
	for _, v := range resp.Data.Versions {
		if strings.EqualFold(v.Vhost, domain) && v.Account == user {
			return v.DocumentRoot, NormalizePHP(v.Version)
		}
	}
	return "", ""
}

func parseSingleDomainData(out string) string {
	var resp struct {
		Result struct {
			Data struct {
				DocumentRoot string `json:"documentroot"`
			} `json:"data"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return ""
	}
	return resp.Result.Data.DocumentRoot
}

// validDB: the names cPanel gives databases, plus "-" and ".", which MySQL
// and cPanel allow ("homefiel_DB-new", "cust8209_ocean_d9.1"). The name
// reaches mysqldump as one quoted argument (remote.Quote) and the dump's
// sed script (dumpFilter), where neither character means anything but "."
// (escaped there); it may not start with "-", where mysqldump would read it
// as an option.
var validDB = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

func parseDatabases(out string) ([]string, error) {
	var resp struct {
		Result struct {
			Status int      `json:"status"`
			Errors []string `json:"errors"`
			Data   []struct {
				Database string `json:"database"`
			} `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("list databases: decode: %w", err)
	}
	if resp.Result.Status != 1 {
		return nil, fmt.Errorf("list databases: %s", strings.Join(resp.Result.Errors, "; "))
	}
	dbs := []string{}
	for _, d := range resp.Result.Data {
		if !validDB.MatchString(d.Database) {
			return nil, fmt.Errorf("unexpected database name %q", d.Database)
		}
		dbs = append(dbs, d.Database)
	}
	return dbs, nil
}

var phpDigits = regexp.MustCompile(`(\d)(\d+)$`)

// NormalizePHP turns cPanel's "ea-php81" / "alt-php74" into "8.1".
func NormalizePHP(v string) string {
	v = strings.TrimSpace(v)
	if m := phpDigits.FindStringSubmatch(v); m != nil {
		return m[1] + "." + m[2]
	}
	return ""
}

// DumpCommand is the mysqldump run as root on the source server: tables,
// views and data. Triggers, routines and events come separately
// (CodeDumpCommand): CP4's MySQL logs binary and gives no SUPER, so it
// refuses most of them (ERROR 1419), and one of them must not stop the
// site's data.
func DumpCommand(db string) string {
	return "mysqldump --single-transaction --quick --skip-triggers --hex-blob " +
		"--default-character-set=utf8mb4 --no-tablespaces " + remote.Quote(db) + dumpFilter(db)
}

// CodeDumpCommand dumps only the triggers, routines and events of db, each
// dropped first, so the import can run again.
func CodeDumpCommand(db string) string {
	return "mysqldump --single-transaction --no-data --no-create-info --no-create-db --skip-add-drop-table " +
		"--triggers --add-drop-trigger --routines --events " +
		"--default-character-set=utf8mb4 --no-tablespaces " + remote.Quote(db) + dumpFilter(db)
}

// dumpFilter is the sed run on a dump before CP4 sees it, only on the lines
// that are not table rows (INSERT INTO), so data is left alone:
//   - a DEFINER naming the source user fails on import without SUPER; the
//     views and routines then run as the CP4 database user;
//   - MySQL 8 dropped the sql_mode NO_AUTO_CREATE_USER that MySQL 5.7 dumps
//     set before each trigger and routine (ERROR 1231);
//   - views and triggers that name their own database ("`db`.`table`")
//     point at a database CP4 does not have after the rename (ERROR 1054).
func dumpFilter(db string) string {
	q := "`" + strings.ReplaceAll(db, ".", `\.`) + "`\\."
	var b strings.Builder
	b.WriteString(" | sed -E '")
	for i, e := range []string{"DEFINER=`[^`]+`@`[^`]+`", ",NO_AUTO_CREATE_USER", "NO_AUTO_CREATE_USER,?", q} {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString("/^INSERT INTO /!s/" + e + "//g")
	}
	b.WriteString("'")
	return b.String()
}

// DumpCommandInnoDB is DumpCommand with the MyISAM tables created as
// InnoDB: MySQL on CP4 enforces GTID consistency, which refuses writes to
// MyISAM inside a transaction (ERROR 1785: a CMS cannot save), and refuses
// a MyISAM index past 1000 bytes (ERROR 1071) that the cPanel server took. Only the end of a CREATE TABLE starts a
// line with ") ENGINE=", so data is left alone.
func DumpCommandInnoDB(db string) string {
	return DumpCommand(db) + " | sed -E 's/^\\) ENGINE=MyISAM/) ENGINE=InnoDB/'"
}

var selectorVersion = regexp.MustCompile(`^\d+\.\d+$`)

// ParseSelectorCurrent reads `selectorctl --user-current` ("8.4\t8.4.27\t
// /opt/alt/php84/usr/bin/php-cgi"): the version the account runs, or ""
// for "native" or anything unexpected.
func ParseSelectorCurrent(out string) string {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) == 0 || !selectorVersion.MatchString(fields[0]) {
		return ""
	}
	return fields[0]
}
