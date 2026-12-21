package rewrite

import (
	"regexp"
	"strings"
)

// ---- ownCloud and Nextcloud ------------------------------------------------

var reOCConfig = regexp.MustCompile(`\$CONFIG\s*=\s*(?:array\s*\(|\[)`)

// IsOwnCloud tells an ownCloud or Nextcloud config/config.php from another
// application's config/config.php: it sets $CONFIG and names the
// instanceid and the datadirectory.
func IsOwnCloud(content string) bool {
	return reOCConfig.MatchString(content) && arrayKey("instanceid").MatchString(content) && arrayKey("datadirectory").MatchString(content)
}

// OwnCloudDBName reads dbname from an ownCloud or Nextcloud config.php, or "".
func OwnCloudDBName(content string) string {
	if !IsOwnCloud(content) {
		return ""
	}
	ms := arrayKey("dbname").FindAllStringSubmatch(content, -1)
	if len(ms) != 1 {
		return ""
	}
	return unquotePHP(ms[0][2])
}

// OwnCloud rewrites an ownCloud or Nextcloud config.php: dbhost, dbname,
// dbuser and dbpassword when c is given, and a datadirectory inside
// oldHome to the same folder inside newHome. It returns the new content
// and how many values were replaced; another application's config.php, or
// one that names a key more than once, is left as it is.
func OwnCloud(content string, c *Creds, oldHome, newHome string) (string, int) {
	if !IsOwnCloud(content) {
		return content, 0
	}
	n := 0
	if c != nil {
		for _, kv := range [][2]string{{"dbhost", c.Host}, {"dbname", c.Name}, {"dbuser", c.User}, {"dbpassword", c.Pass}} {
			re := arrayKey(kv[0])
			if len(re.FindAllStringIndex(content, -1)) != 1 {
				continue
			}
			v := phpString(kv[1])
			content = re.ReplaceAllStringFunc(content, func(m string) string {
				n++
				return re.FindStringSubmatch(m)[1] + v
			})
		}
	}
	oldHome, newHome = strings.TrimSuffix(oldHome, "/"), strings.TrimSuffix(newHome, "/")
	re := arrayKey("datadirectory")
	if oldHome != "" && newHome != "" && oldHome != newHome && len(re.FindAllStringIndex(content, -1)) == 1 {
		content = re.ReplaceAllStringFunc(content, func(m string) string {
			sub := re.FindStringSubmatch(m)
			dir := unquotePHP(sub[2])
			if dir != oldHome && !strings.HasPrefix(dir, oldHome+"/") {
				return m
			}
			n++
			return sub[1] + phpString(newHome+strings.TrimPrefix(dir, oldHome))
		})
	}
	return content, n
}
