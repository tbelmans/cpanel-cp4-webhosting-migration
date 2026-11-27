package aifix

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// DB is one database of the account on CP4. Host, Name and User are told to
// the model; Pass never is.
type DB struct {
	Source string // the database's name on the cPanel server
	Name   string
	User   string
	Host   string
	Pass   string
}

// masker keeps secrets out of what the model reads and puts them back into
// what it writes.
//
// Reading: a CP4 database password becomes {{DB_PASSWORD}} (with ":<source
// database>" for an account's other databases), and the value of anything
// that looks like a password, key or token becomes ‹secret:N›. Writing: both
// are replaced by the real value again, so a file the model edits keeps the
// secrets it never saw. The model may also write {{DB_HOST}}, {{DB_NAME}}
// and {{DB_USER}}.
type masker struct {
	dbs []DB

	mu      sync.Mutex
	secrets []string       // ‹secret:N› stands for secrets[N-1]
	index   map[string]int // value → N
}

func newMasker(dbs []DB) *masker {
	return &masker{dbs: dbs, index: map[string]int{}}
}

const secretWords = `pass(?:word|wd)?|pwd|secret|token|api[_-]?key|auth[_-]?key|private[_-]?key|salt|credential`

var (
	// 'db_password' => 'x'   $pass = "x";   "apiKey": "x"   password: 'x'
	reSecretSingle = regexp.MustCompile(`(?i)((?:['"$]|\b)[\w.\-\[\]'"]*(?:` + secretWords + `)[\w.\-\]'"]*\s*(?:=>|=|:)\s*')((?:[^'\\\n]|\\.)*)(')`)
	reSecretDouble = regexp.MustCompile(`(?i)((?:['"$]|\b)[\w.\-\[\]'"]*(?:` + secretWords + `)[\w.\-\]'"]*\s*(?:=>|=|:)\s*")((?:[^"\\\n]|\\.)*)(")`)
	// define('DB_PASSWORD', 'x');
	reDefineSingle = regexp.MustCompile(`(?i)(define\s*\(\s*['"]\w*(?:` + secretWords + `)\w*['"]\s*,\s*')((?:[^'\\\n]|\\.)*)(')`)
	reDefineDouble = regexp.MustCompile(`(?i)(define\s*\(\s*['"]\w*(?:` + secretWords + `)\w*['"]\s*,\s*")((?:[^"\\\n]|\\.)*)(")`)
	// DB_PASSWORD=x   smtp.password = x   (env and ini files, no quotes)
	reSecretBare = regexp.MustCompile(`(?im)^(\s*(?:export\s+)?[\w.\-]*(?:` + secretWords + `)[\w.\-]*\s*=\s*)([^\s'"#;][^\s#;]*)()$`)
	// mysql_connect('host', 'user', 'x')   new mysqli(...)   new PDO($dsn, 'user', 'x'): the third argument
	reConnectSingle = regexp.MustCompile(`(?i)((?:mysqli?_p?connect|new\s+mysqli|new\s+PDO)\s*\(\s*[^,()]+,\s*[^,()]+,\s*')((?:[^'\\\n]|\\.)*)(')`)
	reConnectDouble = regexp.MustCompile(`(?i)((?:mysqli?_p?connect|new\s+mysqli|new\s+PDO)\s*\(\s*[^,()]+,\s*[^,()]+,\s*")((?:[^"\\\n]|\\.)*)(")`)

	// secretPatterns find the places where a password, key or token is
	// set; group 2 is its value. Mask hides those values, and a real value
	// is only ever written back into such a place (see standIns).
	secretPatterns = []*regexp.Regexp{reDefineSingle, reDefineDouble, reSecretSingle, reSecretDouble, reSecretBare, reConnectSingle, reConnectDouble}
	// A stand-in for a real secret: the CP4 database password or a hidden value.
	reRealStandIn = regexp.MustCompile(`‹secret:\d+›|\{\{DB_PASSWORD(?::[^}]*)?\}\}`)

	reSecretToken = regexp.MustCompile(`‹secret:(\d+)›`)
	rePlaceholder = regexp.MustCompile(`\{\{DB_(HOST|NAME|USER|PASSWORD)(?::([^}]*))?\}\}`)

	reLogClient = regexp.MustCompile(`\[client [^\]]+\]`)
	reEmail     = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
)

func passwordPlaceholder(dbs []DB, i int) string {
	if i == 0 {
		return "{{DB_PASSWORD}}"
	}
	return "{{DB_PASSWORD:" + dbs[i].Source + "}}"
}

// token returns the stand-in for a secret value, the same one every time.
func (m *masker) token(v string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.index[v]
	if !ok {
		m.secrets = append(m.secrets, v)
		n = len(m.secrets)
		m.index[v] = n
	}
	return "‹secret:" + strconv.Itoa(n) + "›"
}

// Mask hides the secrets in text read from the server.
func (m *masker) Mask(text string) string {
	for i, d := range m.dbs {
		if d.Pass != "" {
			text = strings.ReplaceAll(text, d.Pass, passwordPlaceholder(m.dbs, i))
		}
	}
	for _, re := range secretPatterns {
		text = re.ReplaceAllStringFunc(text, func(s string) string {
			sub := re.FindStringSubmatch(s)
			v := sub[2]
			if v == "" || strings.HasPrefix(v, "{{DB_") || reSecretToken.MatchString(v) {
				return s
			}
			return sub[1] + m.token(v) + sub[3]
		})
	}
	return text
}

// secretSlots are the [start, end) ranges in text of the values that sit
// where a password, key or token is set.
func secretSlots(text string) map[[2]int]bool {
	slots := map[[2]int]bool{}
	for _, re := range secretPatterns {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			slots[[2]int{m[4], m[5]}] = true
		}
	}
	return slots
}

// standInSlots counts the stand-ins for real secrets in masked text, and
// how many of them are not exactly the value of a place where a secret is
// set.
func standInSlots(masked string) (inSlot, stray int) {
	slots := secretSlots(masked)
	for _, m := range reRealStandIn.FindAllStringIndex(masked, -1) {
		if slots[[2]int{m[0], m[1]}] {
			inSlot++
		} else {
			stray++
		}
	}
	return inSlot, stray
}

// MaskLog also hides who visited: client addresses and e-mail addresses.
func (m *masker) MaskLog(text string) string {
	text = reLogClient.ReplaceAllString(text, "[client ‹address›]")
	text = reEmail.ReplaceAllString(text, "‹email›")
	return m.Mask(text)
}

// Unmask puts the real values back into text the model wrote. It fails on
// a stand-in it does not know, instead of writing it into a file.
func (m *masker) Unmask(text string) (string, error) {
	var bad error
	text = rePlaceholder.ReplaceAllStringFunc(text, func(s string) string {
		sub := rePlaceholder.FindStringSubmatch(s)
		d, ok := m.db(sub[2])
		if !ok {
			bad = fmt.Errorf("%s names no database of this account", s)
			return s
		}
		switch sub[1] {
		case "HOST":
			return d.Host
		case "NAME":
			return d.Name
		case "USER":
			return d.User
		}
		return d.Pass
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	text = reSecretToken.ReplaceAllStringFunc(text, func(s string) string {
		n, _ := strconv.Atoi(reSecretToken.FindStringSubmatch(s)[1])
		if n < 1 || n > len(m.secrets) {
			bad = fmt.Errorf("%s is not a value that was read from this site", s)
			return s
		}
		return m.secrets[n-1]
	})
	return text, bad
}

// db finds a database by its name on the cPanel server; "" is the first.
func (m *masker) db(source string) (DB, bool) {
	if source == "" {
		if len(m.dbs) == 0 {
			return DB{}, false
		}
		return m.dbs[0], true
	}
	for _, d := range m.dbs {
		if d.Source == source || d.Name == source {
			return d, true
		}
	}
	return DB{}, false
}

// RoundTrips reports whether a file can be edited through its masked form:
// hiding its secrets and putting them back must give the same bytes. It
// does not when the file itself contains text that looks like a stand-in.
func (m *masker) RoundTrips(content string) bool {
	back, err := m.Unmask(m.Mask(content))
	return err == nil && back == content
}
