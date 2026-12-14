package rewrite

import (
	"net/url"
	"regexp"
	"strings"
)

// ---- Magento 1: app/etc/local.xml ------------------------------------------

// The <default_setup><connection> … </connection> block of a Magento 1
// local.xml: the shop's own database connection.
var reMagentoConn = regexp.MustCompile(`(?s)(<default_setup>\s*<connection>)(.*?)(</connection>)`)

func magentoTag(tag string) *regexp.Regexp {
	return regexp.MustCompile(`(?s)(<` + tag + `>)(\s*(?:<!\[CDATA\[.*?\]\]>|[^<]*)\s*)(</` + tag + `>)`)
}

// cdata renders s as XML character data. A value holding "]]>" is split
// over two sections, the documented way to carry it.
func cdata(s string) string {
	return "<![CDATA[" + strings.ReplaceAll(s, "]]>", "]]]]><![CDATA[>") + "]]>"
}

// Magento1 rewrites host, username, password and dbname of the
// default_setup connection in a Magento 1 app/etc/local.xml. Only done when
// the file has that block.
func Magento1(content string, c Creds) (string, int) {
	loc := reMagentoConn.FindStringSubmatchIndex(content)
	if loc == nil || !strings.Contains(content, "<config>") {
		return content, 0
	}
	block := content[loc[4]:loc[5]]
	n := 0
	for _, kv := range [][2]string{{"host", c.Host}, {"username", c.User}, {"password", c.Pass}, {"dbname", c.Name}} {
		re := magentoTag(kv[0])
		if m := re.FindStringSubmatchIndex(block); m != nil {
			block = block[:m[3]] + cdata(kv[1]) + block[m[6]:]
			n++
		}
	}
	return content[:loc[4]] + block + content[loc[5]:], n
}

func magentoDBName(content string) string {
	b := reMagentoConn.FindStringSubmatch(content)
	if b == nil {
		return ""
	}
	m := magentoTag("dbname").FindStringSubmatch(b[2])
	if m == nil {
		return ""
	}
	v := strings.TrimSpace(m[2])
	v = strings.TrimSuffix(strings.TrimPrefix(v, "<![CDATA["), "]]>")
	return strings.TrimSpace(v)
}

// ---- Drupal 7 and 8+: sites/default/settings.php ---------------------------

// A "'key' => 'value'," line of a PHP array, not inside a comment (the
// default settings.php documents the same keys in comment lines starting
// with " *" or "#").
func arrayKey(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^([ \t]*['"]` + key + `['"][ \t]*=>[ \t]*)(` + phpLiteral + `)`)
}

// Drupal rewrites database, username, password and host of the database in
// a Drupal 7 or 8+ settings.php. Only done when the file sets $databases
// and names each key once outside comments: a site with several
// connections is left for a person.
func Drupal(content string, c Creds) (string, int) {
	if !regexp.MustCompile(`(?m)^\s*\$databases\b`).MatchString(content) {
		return drupal6(content, c)
	}
	keys := [][2]string{{"database", c.Name}, {"username", c.User}, {"password", c.Pass}, {"host", c.Host}}
	for _, kv := range keys {
		if len(arrayKey(kv[0]).FindAllStringIndex(content, -1)) != 1 {
			return content, 0
		}
	}
	n := 0
	for _, kv := range keys {
		re := arrayKey(kv[0])
		v := phpString(kv[1])
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			return re.FindStringSubmatch(m)[1] + v
		})
	}
	return content, n
}

func drupalDBName(content string) string {
	if !regexp.MustCompile(`(?m)^\s*\$databases\b`).MatchString(content) {
		return drupal6DBName(content)
	}
	ms := arrayKey("database").FindAllStringSubmatch(content, -1)
	if len(ms) != 1 {
		return ""
	}
	return unquotePHP(ms[0][2])
}

// ---- Drupal 6: $db_url in sites/default/settings.php -----------------------

// The one connection of a Drupal 6 settings.php, not inside a comment:
// $db_url = 'mysql://user:pass@host/name'; (or mysqli://). Drupal runs
// urldecode() on user, password, host and name. The array form
// ($db_url['default'] = …) means several connections: left for a person.
var reDrupal6URL = regexp.MustCompile(`(?m)^([ \t]*\$db_url[ \t]*=[ \t]*)(['"])(mysqli?)://([^'"]*)(['"])[ \t]*;`)

func drupal6(content string, c Creds) (string, int) {
	ms := reDrupal6URL.FindAllStringSubmatchIndex(content, -1)
	if len(ms) != 1 || regexp.MustCompile(`(?m)^[ \t]*\$db_url[ \t]*\[`).MatchString(content) {
		return content, 0
	}
	m := ms[0]
	scheme := content[m[6]:m[7]]
	u := "'" + scheme + "://" + urlEsc(c.User) + ":" + urlEsc(c.Pass) + "@" + c.Host + "/" + urlEsc(c.Name) + "';"
	return content[:m[3]] + u + content[m[1]:], 1
}

func drupal6DBName(content string) string {
	ms := reDrupal6URL.FindAllStringSubmatch(content, -1)
	if len(ms) != 1 {
		return ""
	}
	rest := ms[0][4]
	i := strings.LastIndex(rest, "@")
	j := strings.Index(rest[i+1:], "/")
	if j < 0 {
		return ""
	}
	name, err := url.QueryUnescape(rest[i+1+j+1:])
	if err != nil {
		return ""
	}
	return name
}

// unquotePHP reads a simple PHP string literal.
func unquotePHP(lit string) string {
	if len(lit) < 2 {
		return ""
	}
	inner := lit[1 : len(lit)-1]
	if lit[0] == '\'' {
		return strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(inner)
	}
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(inner)
}

// ---- TYPO3 4: typo3conf/localconf.php --------------------------------------

func typo3Var(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^([ \t]*\$` + name + `[ \t]*=[ \t]*)(` + phpLiteral + `)([ \t]*;)`)
}

// TYPO3 rewrites $typo_db, $typo_db_username, $typo_db_password and
// $typo_db_host of a TYPO3 4 localconf.php. The install tool appends a new
// line on every change and the last one wins, so every line is set.
func TYPO3(content string, c Creds) (string, int) {
	if !typo3Var("typo_db").MatchString(content) {
		return content, 0
	}
	n := 0
	for _, kv := range [][2]string{{"typo_db", c.Name}, {"typo_db_username", c.User}, {"typo_db_password", c.Pass}, {"typo_db_host", c.Host}} {
		re := typo3Var(kv[0])
		v := phpString(kv[1])
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			sub := re.FindStringSubmatch(m)
			return sub[1] + v + sub[3]
		})
	}
	return content, n
}

func typo3DBName(content string) string {
	ms := typo3Var("typo_db").FindAllStringSubmatch(content, -1)
	if len(ms) == 0 {
		return ""
	}
	return unquotePHP(ms[len(ms)-1][2]) // the last line wins
}
