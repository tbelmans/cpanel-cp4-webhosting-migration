package rewrite

import (
	"regexp"
	"strings"
)

var reSessionPath = regexp.MustCompile(`(?m)^([ \t]*session\.save_path[ \t]*=[ \t]*)(.*?)[ \t]*$`)

// SessionSavePaths lists the folders the session.save_path lines of a
// php.ini-style file name ("N;MODE;/path" gives /path).
func SessionSavePaths(content string) []string {
	var out []string
	for _, m := range reSessionPath.FindAllStringSubmatch(content, -1) {
		if p := sessionDir(m[2]); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func sessionDir(v string) string {
	v = strings.Trim(strings.TrimSpace(v), `"'`)
	if i := strings.LastIndex(v, ";"); i >= 0 {
		v = v[i+1:]
	}
	return strings.TrimSpace(v)
}

// CommentSessionPaths comments out the session.save_path lines whose folder
// missing reports as absent (a cPanel folder such as
// /var/cpanel/php/sessions/ea-php74): PHP then cannot keep a session and
// every login is lost at the next request. The old value stays in the
// comment.
func CommentSessionPaths(content string, missing func(dir string) bool) (string, int) {
	n := 0
	out := reSessionPath.ReplaceAllStringFunc(content, func(line string) string {
		m := reSessionPath.FindStringSubmatch(line)
		if d := sessionDir(m[2]); d == "" || !missing(d) {
			return line
		}
		n++
		return "; " + strings.TrimLeft(line, " \t") + " ; folder not on CP4 (cpmigrate)"
	})
	return out, n
}
