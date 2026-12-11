package rewrite

import (
	"regexp"
	"sort"
	"strings"
)

// ---- PrestaShop ------------------------------------------------------------

// PrestaShop17 rewrites database_host, database_name, database_user and
// database_password of a PrestaShop 1.7/8 app/config/parameters.php. Only
// done when the file holds its 'parameters' array.
func PrestaShop17(content string, c Creds) (string, int) {
	if !strings.Contains(content, "'parameters'") || len(arrayKey("database_name").FindAllStringIndex(content, -1)) != 1 {
		return content, 0
	}
	n := 0
	for _, kv := range [][2]string{{"database_host", c.Host}, {"database_name", c.Name}, {"database_user", c.User}, {"database_password", c.Pass}} {
		re := arrayKey(kv[0])
		v := phpString(kv[1])
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			return re.FindStringSubmatch(m)[1] + v
		})
	}
	return content, n
}

// PrestaShop16 rewrites _DB_SERVER_, _DB_NAME_, _DB_USER_ and _DB_PASSWD_
// of a PrestaShop 1.6 config/settings.inc.php. Only done when the file
// defines _DB_PREFIX_ as well (another application's settings.inc.php is
// left alone).
func PrestaShop16(content string, c Creds) (string, int) {
	if !wpDefine("_DB_PREFIX_").MatchString(content) || !wpDefine("_DB_NAME_").MatchString(content) {
		return content, 0
	}
	n := 0
	for _, kv := range [][2]string{{"_DB_SERVER_", c.Host}, {"_DB_NAME_", c.Name}, {"_DB_USER_", c.User}, {"_DB_PASSWD_", c.Pass}} {
		re := wpDefine(kv[0])
		v := phpString(kv[1])
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			n++
			sub := re.FindStringSubmatch(m)
			return sub[1] + v + sub[2]
		})
	}
	return content, n
}

func prestaShopDBName(path, content string) string {
	if path == "config/settings.inc.php" {
		if m := regexp.MustCompile(`define\s*\(\s*['"]_DB_NAME_['"]\s*,\s*['"]([^'"]+)['"]`).FindStringSubmatch(content); m != nil {
			return m[1]
		}
		return ""
	}
	ms := arrayKey("database_name").FindAllStringSubmatch(content, -1)
	if len(ms) != 1 {
		return ""
	}
	return unquotePHP(ms[0][2])
}

// ---- Custom code -----------------------------------------------------------

// A PHP setting with a string literal value: const NAME = '…', define('NAME',
// '…'), $name = '…' or 'name' => '…'. Group 1 is the key; the value is the
// literal in group 2.
var reSetting = regexp.MustCompile(`(?m)(?:\bconst\s+(\w+)\s*=\s*|\bdefine\s*\(\s*['"](\w+)['"]\s*,\s*|\$(\w+)\s*=\s*|['"](\w+)['"]\s*=>\s*)(` + phpLiteral + `)`)

var (
	reKeyHost = regexp.MustCompile(`(?i)host|server`)
	reKeyUser = regexp.MustCompile(`(?i)user`)
	reKeyPass = regexp.MustCompile(`(?i)pass|pwd`)
)

// CustomDB rewrites the database settings of a site's own PHP code (a
// DBConfig class, a db.php with $host/$user/…) that names the cPanel
// database source. It changes a file only when it is plain: exactly one
// setting holds source, exactly one host-like key holds localhost or
// 127.0.0.1, and exactly one user-like and one password-like key are set.
// Anything else returns 0 and the file is left for a person.
func CustomDB(content, source string, c Creds) (string, int) {
	type hit struct{ start, end int }
	var name, host, user, pass []hit
	for _, m := range reSetting.FindAllStringSubmatchIndex(content, -1) {
		key := ""
		for g := 1; g <= 4; g++ {
			if m[2*g] >= 0 {
				key = content[m[2*g]:m[2*g+1]]
			}
		}
		lit := hit{m[10], m[11]}
		val := unquotePHP(content[lit.start:lit.end])
		switch {
		case val == source:
			name = append(name, lit)
		case reKeyHost.MatchString(key) && (val == "localhost" || val == "127.0.0.1"):
			host = append(host, lit)
		case reKeyPass.MatchString(key):
			pass = append(pass, lit)
		case reKeyUser.MatchString(key) && val != "":
			user = append(user, lit)
		}
	}
	if len(name) != 1 || len(host) != 1 || len(user) != 1 || len(pass) != 1 {
		return content, 0
	}
	repl := map[int]hit{}
	vals := map[int]string{}
	for _, x := range []struct {
		h hit
		v string
	}{{name[0], c.Name}, {host[0], c.Host}, {user[0], c.User}, {pass[0], c.Pass}} {
		repl[x.h.start] = x.h
		vals[x.h.start] = x.v
	}
	// Replace from the end so earlier offsets stay valid.
	starts := make([]int, 0, len(repl))
	for s := range repl {
		starts = append(starts, s)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(starts)))
	for _, s := range starts {
		h := repl[s]
		content = content[:h.start] + phpString(vals[s]) + content[h.end:]
	}
	return content, 4
}
