// Package rewrite puts the new database credentials into the configuration
// files of common PHP applications.
package rewrite

import (
	"fmt"
	"regexp"
	"strings"
)

// Creds are the new database credentials.
type Creds struct {
	Name, User, Pass, Host string
}

// File is a configuration file this package knows, relative to the folder
// of the site it belongs to.
type File struct {
	Path  string
	Apply func(content string, c Creds) (string, int)
}

// Files are tried in every migrated docroot; the ones that exist are
// rewritten.
var Files = []File{
	{Path: "wp-config.php", Apply: WPConfig},
	{Path: ".env", Apply: DotEnv},
	{Path: "configuration.php", Apply: Joomla},
	{Path: "manager/includes/config.inc.php", Apply: MODX},   // MODX Evolution
	{Path: "core/config/config.inc.php", Apply: MODX},        // MODX Revolution
	{Path: "data/settings.dat.php", Apply: CMSBuilder},       // CMS Builder, inside its admin folder
	{Path: "app/etc/local.xml", Apply: Magento1},             // Magento 1
	{Path: "sites/default/settings.php", Apply: Drupal},      // Drupal 7 and 8+
	{Path: "typo3conf/localconf.php", Apply: TYPO3},          // TYPO3 4
	{Path: "app/config/parameters.php", Apply: PrestaShop17}, // PrestaShop 1.7 and 8
	{Path: "config/settings.inc.php", Apply: PrestaShop16},   // PrestaShop 1.6
}

// FileFor returns the known configuration file that the path p is (p is the
// file's Path or ends in "/"+Path), or nil.
func FileFor(p string) *File {
	for i := range Files {
		if p == Files[i].Path || strings.HasSuffix(p, "/"+Files[i].Path) {
			return &Files[i]
		}
	}
	return nil
}

// phpString renders s as a single-quoted PHP string literal.
func phpString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// define('DB_NAME', '...'); with either quote style and any spacing.
func wpDefine(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)(define\s*\(\s*['"]` + key + `['"]\s*,\s*)(?:'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")(\s*\)\s*;)`)
}

var wpKeys = []struct {
	key string
	val func(Creds) string
}{
	{"DB_NAME", func(c Creds) string { return c.Name }},
	{"DB_USER", func(c Creds) string { return c.User }},
	{"DB_PASSWORD", func(c Creds) string { return c.Pass }},
	{"DB_HOST", func(c Creds) string { return c.Host }},
}

// WPConfig rewrites the DB_* defines of a wp-config.php. It returns the new
// content and how many values were replaced.
func WPConfig(content string, c Creds) (string, int) {
	n := 0
	for _, k := range wpKeys {
		re := wpDefine(k.key)
		v := phpString(k.val(c))
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			sub := re.FindStringSubmatch(m)
			return sub[1] + v + sub[2]
		})
	}
	return content, n
}

var envKeys = []struct {
	keys []string
	val  func(Creds) string
}{
	{[]string{"DB_DATABASE", "DB_NAME"}, func(c Creds) string { return c.Name }},
	{[]string{"DB_USERNAME", "DB_USER"}, func(c Creds) string { return c.User }},
	{[]string{"DB_PASSWORD", "DB_PASS"}, func(c Creds) string { return c.Pass }},
	{[]string{"DB_HOST"}, func(c Creds) string { return c.Host }},
}

// envValue quotes a .env value when it needs it.
func envValue(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t#\"'$\\=") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(s) + `"`
}

// DotEnv rewrites DB_* lines of a Laravel/Symfony-style .env file. A
// DATABASE_URL is rewritten too when it is a mysql:// URL.
func DotEnv(content string, c Creds) (string, int) {
	n := 0
	for _, k := range envKeys {
		for _, key := range k.keys {
			re := regexp.MustCompile(`(?m)^(\s*(?:export\s+)?` + key + `\s*=\s*).*$`)
			v := envValue(k.val(c))
			content = re.ReplaceAllStringFunc(content, func(m string) string {
				n++
				return re.FindStringSubmatch(m)[1] + v
			})
		}
	}
	reURL := regexp.MustCompile(`(?m)^(\s*(?:export\s+)?DATABASE_URL\s*=\s*)["']?mysql://[^\s"']*["']?\s*$`)
	urls := 0
	content = reURL.ReplaceAllStringFunc(content, func(m string) string {
		n++
		urls++
		u := fmt.Sprintf("mysql://%s:%s@%s/%s", urlEsc(c.User), urlEsc(c.Pass), c.Host, urlEsc(c.Name))
		return reURL.FindStringSubmatch(m)[1] + `"` + u + `"`
	})
	// Without a DB_HOST line the application takes its default (Bedrock
	// "localhost", Laravel 127.0.0.1): on CP4 the database is elsewhere.
	if n > urls && !regexp.MustCompile(`(?m)^\s*(?:export\s+)?DB_HOST\s*=`).MatchString(content) {
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		content += "DB_HOST=" + envValue(c.Host) + "\n"
		n++
	}
	return content, n
}

func urlEsc(s string) string {
	var b strings.Builder
	for _, r := range []byte(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.IndexByte("-._~", r) >= 0 {
			b.WriteByte(r)
		} else {
			fmt.Fprintf(&b, "%%%02X", r)
		}
	}
	return b.String()
}

var joomlaKeys = []struct {
	key string
	val func(Creds) string
}{
	{"db", func(c Creds) string { return c.Name }},
	{"user", func(c Creds) string { return c.User }},
	{"password", func(c Creds) string { return c.Pass }},
	{"host", func(c Creds) string { return c.Host }},
}

// Joomla rewrites the public $db/$user/$password/$host of a Joomla
// configuration.php. Only done when the file declares class JConfig.
func Joomla(content string, c Creds) (string, int) {
	if !strings.Contains(content, "class JConfig") {
		return content, 0
	}
	n := 0
	for _, k := range joomlaKeys {
		re := regexp.MustCompile(`(?m)(public\s+\$` + k.key + `\s*=\s*)(?:'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")(\s*;)`)
		v := phpString(k.val(c))
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			sub := re.FindStringSubmatch(m)
			return sub[1] + v + sub[2]
		})
	}
	return content, n
}

// A quoted PHP string literal.
const phpLiteral = `(?:'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`

var (
	reMODXVar = func(name string) *regexp.Regexp {
		return regexp.MustCompile(`(?m)^(\s*\$` + name + `\s*=\s*)(` + phpLiteral + `)(\s*;)`)
	}
	reMODXServer = reMODXVar("database_server")
	reMODXUser   = reMODXVar("database_user")
	reMODXPass   = reMODXVar("database_password")
	reMODXBase   = reMODXVar("dbase")
	reMODXDSN    = reMODXVar("database_dsn")
	reDSNHost    = regexp.MustCompile(`host=[^;'"]*`)
	reDSNName    = regexp.MustCompile(`dbname=[^;'"]*`)
)

// MODX rewrites the database settings of a MODX configuration file
// (Evolution: manager/includes/config.inc.php, Revolution:
// core/config/config.inc.php): $database_server, $database_user,
// $database_password, $dbase (Evolution writes the name in backticks, which
// are kept) and the host and dbname of Revolution's $database_dsn. Only
// done when the file sets both $dbase and $database_server.
func MODX(content string, c Creds) (string, int) {
	if !reMODXBase.MatchString(content) || !reMODXServer.MatchString(content) {
		return content, 0
	}
	n := 0
	set := func(re *regexp.Regexp, val func(old string) string) {
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			sub := re.FindStringSubmatch(m)
			return sub[1] + val(sub[2]) + sub[3]
		})
	}
	set(reMODXServer, func(string) string { return phpString(c.Host) })
	set(reMODXUser, func(string) string { return phpString(c.User) })
	set(reMODXPass, func(string) string { return phpString(c.Pass) })
	set(reMODXBase, func(old string) string {
		if strings.Contains(old, "`") {
			return phpString("`" + c.Name + "`")
		}
		return phpString(c.Name)
	})
	set(reMODXDSN, func(old string) string {
		old = reDSNHost.ReplaceAllLiteralString(old, "host="+c.Host)
		return reDSNName.ReplaceAllLiteralString(old, "dbname="+c.Name)
	})
	return content, n
}

// The 'mysql' => array( … ), block of a CMS Builder settings file.
var reCMSBuilderMySQL = regexp.MustCompile(`(?s)('mysql'\s*=>\s*array\s*\()(.*?)(\n\s*\),)`)

func cmsBuilderKey(key string) *regexp.Regexp {
	return regexp.MustCompile(`('` + key + `'\s*=>\s*)(` + phpLiteral + `)`)
}

// CMSBuilder rewrites the database settings of a CMS Builder
// (interactivetools.com) site: hostname, database, username and password in
// the 'mysql' block of <admin folder>/data/settings.dat.php. Keys of the
// same name elsewhere in the file are left alone. Only done when the file
// is such a PHP data file.
func CMSBuilder(content string, c Creds) (string, int) {
	if loc := reCMSBuilderINI.FindStringSubmatchIndex(content); loc != nil && strings.Contains(content, "This is not a program file") {
		return cmsBuilderINI(content, loc, c)
	}
	if !strings.Contains(content, "This is a PHP data file") {
		return content, 0
	}
	loc := reCMSBuilderMySQL.FindStringSubmatchIndex(content)
	if loc == nil {
		return content, 0
	}
	block, n := content[loc[4]:loc[5]], 0
	for _, k := range []struct{ key, val string }{
		{"hostname", c.Host}, {"database", c.Name}, {"username", c.User}, {"password", c.Pass},
	} {
		re := cmsBuilderKey(k.key)
		block = re.ReplaceAllStringFunc(block, func(m string) string {
			n++
			return re.FindStringSubmatch(m)[1] + phpString(k.val)
		})
	}
	return content[:loc[4]] + block + content[loc[5]:], n
}

// Older CMS Builder versions (2.0x) keep settings.dat.php as an INI file
// behind a "die('This is not a program file.')" line: a [mysql] section
// with key = "value" lines.
var (
	reCMSBuilderINI = regexp.MustCompile(`(?s)(\n\[mysql\][ \t]*\r?\n)(.*?)(\n\[|\z)`)
	reINIDatabase   = regexp.MustCompile(`(?m)^\s*database\s*=\s*"?([^"\r\n]*?)"?\s*$`)
)

func iniKey(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(\s*` + key + `\s*=\s*)("[^"\r\n]*"|[^\r\n]*?)(\s*)$`)
}

// cmsBuilderINI sets hostname, database, username and password in the
// [mysql] section of an INI settings.dat.php (loc: reCMSBuilderINI's
// match). A value with a double quote or a line break cannot be written in
// such a file: then nothing changes.
func cmsBuilderINI(content string, loc []int, c Creds) (string, int) {
	vals := []struct{ key, val string }{{"hostname", c.Host}, {"database", c.Name}, {"username", c.User}, {"password", c.Pass}}
	for _, k := range vals {
		if strings.ContainsAny(k.val, "\"\r\n") {
			return content, 0
		}
	}
	block, n := content[loc[4]:loc[5]], 0
	for _, k := range vals {
		re := iniKey(k.key)
		block = re.ReplaceAllStringFunc(block, func(m string) string {
			n++
			s := re.FindStringSubmatch(m)
			return s[1] + `"` + k.val + `"` + s[3]
		})
	}
	return content[:loc[4]] + block + content[loc[5]:], n
}

// WPDBName reads DB_NAME from a wp-config.php, or "".
func WPDBName(content string) string {
	m := regexp.MustCompile(`define\s*\(\s*['"]DB_NAME['"]\s*,\s*['"]([^'"]+)['"]`).FindStringSubmatch(content)
	if m == nil {
		return ""
	}
	return m[1]
}

// ConfiguredDBName reads the database name from whichever known config file
// content is given (by path), or "".
func ConfiguredDBName(path, content string) string {
	switch path {
	case "wp-config.php":
		return WPDBName(content)
	case ".env":
		if m := regexp.MustCompile(`(?m)^\s*(?:export\s+)?DB_(?:DATABASE|NAME)\s*=\s*["']?([^"'\s]+)`).FindStringSubmatch(content); m != nil {
			return m[1]
		}
	case "configuration.php":
		if m := regexp.MustCompile(`public\s+\$db\s*=\s*['"]([^'"]+)['"]`).FindStringSubmatch(content); m != nil {
			return m[1]
		}
	case "data/settings.dat.php":
		if b := reCMSBuilderINI.FindStringSubmatch(content); b != nil && strings.Contains(content, "This is not a program file") {
			if m := reINIDatabase.FindStringSubmatch(b[2]); m != nil {
				return m[1]
			}
			return ""
		}
		if b := reCMSBuilderMySQL.FindStringSubmatch(content); b != nil {
			if m := regexp.MustCompile(`'database'\s*=>\s*['"]([^'"]+)['"]`).FindStringSubmatch(b[2]); m != nil {
				return m[1]
			}
		}
	case "app/etc/local.xml":
		return magentoDBName(content)
	case "sites/default/settings.php":
		return drupalDBName(content)
	case "typo3conf/localconf.php":
		return typo3DBName(content)
	case "app/config/parameters.php", "config/settings.inc.php":
		return prestaShopDBName(path, content)
	case "manager/includes/config.inc.php", "core/config/config.inc.php":
		if m := regexp.MustCompile("(?m)^\\s*\\$dbase\\s*=\\s*['\"]`?([^`'\"]+)`?['\"]").FindStringSubmatch(content); m != nil {
			return m[1]
		}
	}
	return ""
}
