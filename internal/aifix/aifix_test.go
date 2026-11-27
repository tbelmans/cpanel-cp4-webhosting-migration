package aifix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

const dbPass = "Zx9kQmPw4RtY7uVb2NcA8dEf" // the CP4 database password: must never reach the API

var testDBs = []DB{{Source: "u_cms", Name: "db36637", User: "db36637", Host: "172.20.171.7", Pass: dbPass}}

// fakeSite is an account's files in memory.
type fakeSite struct {
	mu    sync.Mutex
	files map[string]string
	lints int
}

func newFakeSite(files map[string]string) *fakeSite { return &fakeSite{files: files} }

func (f *fakeSite) ListDir(_ context.Context, dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for p := range f.files {
		if dir == "." || strings.HasPrefix(p, dir+"/") {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "\n"), nil
}

func (f *fakeSite) ReadFile(_ context.Context, file string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.files[file]
	if !ok {
		return "", fmt.Errorf("%s: no such file", file)
	}
	return c, nil
}

func (f *fakeSite) Search(_ context.Context, pattern, dir, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p, c := range f.files {
		if !strings.HasPrefix(p, dir+"/") {
			continue
		}
		for i, l := range strings.Split(c, "\n") {
			if strings.Contains(l, pattern) {
				out = append(out, fmt.Sprintf("%s:%d:%s", p, i+1, l))
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n"), nil
}

func (f *fakeSite) WriteFile(_ context.Context, file, content string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, existed := f.files[file]
	if _, kept := f.files[file+".pre-ai"]; existed && !kept {
		f.files[file+".pre-ai"] = old
	}
	f.files[file] = content
	return !existed, nil
}

func (f *fakeSite) Restore(_ context.Context, file string, created bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if created {
		delete(f.files, file)
		return nil
	}
	old, ok := f.files[file+".pre-ai"]
	if !ok {
		return errors.New("no backup")
	}
	f.files[file] = old
	return nil
}

func (f *fakeSite) PHPLint(_ context.Context, file string) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lints++
	if strings.Contains(f.files[file], "<<<BROKEN") {
		return false, "PHP Parse error: syntax error in " + file + " on line 3", nil
	}
	return true, "", nil
}

func (f *fakeSite) Logs(context.Context) (string, error) {
	return "logs/http-error.log: [client 81.82.83.84:5123] PHP Warning: mysql_connect(): No such file or directory in /var/web/vd1/public_html/config.php on line 4, mail jan@example.be", nil
}
func (f *fakeSite) PHPInfo(context.Context) (string, error) { return "PHP 5.6.40\nmysql mysqli", nil }
func (f *fakeSite) DBSchema(context.Context, string) (string, error) {
	return "cms_pages(id,title)", nil
}
func (f *fakeSite) FetchPage(context.Context, string) (string, error) {
	return "HTTP 503\nError connecting to database", nil
}
func (f *fakeSite) ComparePage(context.Context, string) (string, error) {
	return "source HTTP 200, target HTTP 503", nil
}

const configPHP = "<?php\n$db_host = 'localhost';\n$db_name = 'u_cms';\n$db_user = 'u_adm';\n$db_pass = 'old-cpanel-secret';\n$title = 'Shop';\n"

func call(t *testing.T, s *session, name string, input any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(input)
	for _, tl := range s.tools() {
		if tl.Name() == name {
			out, err := tl.Execute(context.Background(), raw)
			if err != nil {
				return "", err
			}
			return out[0].OfText.Text, nil
		}
	}
	return "", fmt.Errorf("no tool %s", name)
}

func TestCleanPaths(t *testing.T) {
	for p, want := range map[string]string{
		"": ".", ".": ".", "public_html/a.php": "public_html/a.php", "~/public_html//x/../a.php": "public_html/a.php",
		"../etc/passwd": "", "public_html/../../x": "", "/etc/passwd": "", "/var/web/vd1/public_html/a.php": "",
		".ssh/authorized_keys": "", "public_html/a\nb": "",
		".ssh": "", "public_html/.ssh/id_rsa": "", "backup/.gnupg/secring.gpg": "", ".htpasswds/public_html/passwd": "",
		".my.cnf": "", "public_html/.MY.CNF": "", ".bash_history": "", ".migrate-ai.cnf": "", "certs/site.key": "", "certs/site.PEM": "",
		"keys/id_ed25519": "", "keys/id_rsa.pub": "",
		// Ordinary files with similar names stay readable.
		"public_html/keyboard.php": "public_html/keyboard.php", "public_html/my.cnf.txt": "public_html/my.cnf.txt",
		"public_html/.htaccess": "public_html/.htaccess", "public_html/sshkeys.php": "public_html/sshkeys.php",
	} {
		got, err := clean(p)
		if (err != nil) != (want == "") || got != want {
			t.Errorf("clean(%q) = %q, %v; want %q", p, got, err, want)
		}
	}
}

func TestMaskHidesAndRestores(t *testing.T) {
	m := newMasker(testDBs)
	in := configPHP + "define('AUTH_KEY', \"k'1\");\n$cfg['smtp']['password'] = \"p\\\"w\";\nDB_PASSWORD=" + dbPass + "\nAPI_TOKEN=abc123\n$empty_pass = '';\n"
	out := m.Mask(in)
	for _, secret := range []string{"old-cpanel-secret", "k'1", `p\"w`, dbPass, "abc123"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is still in the masked text:\n%s", secret, out)
		}
	}
	for _, kept := range []string{"$db_host = 'localhost'", "$db_user = 'u_adm'", "$title = 'Shop'", "DB_PASSWORD={{DB_PASSWORD}}", "$empty_pass = ''"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q is missing from the masked text:\n%s", kept, out)
		}
	}
	if back, err := m.Unmask(out); err != nil || back != in {
		t.Errorf("unmask did not give the file back: %v\n%s", err, back)
	}
	// The same value gets the same stand-in every time.
	if a, b := m.Mask("$x_pass = 'same';"), m.Mask("$y_pass = 'same';"); strings.TrimPrefix(a, "$x") != strings.TrimPrefix(b, "$y") {
		t.Errorf("stand-ins differ: %s / %s", a, b)
	}
	if got, err := m.Unmask("h={{DB_HOST}} n={{DB_NAME}} u={{DB_USER}} p={{DB_PASSWORD}} q={{DB_PASSWORD:u_cms}}"); err != nil ||
		got != "h=172.20.171.7 n=db36637 u=db36637 p="+dbPass+" q="+dbPass {
		t.Errorf("placeholders: %q, %v", got, err)
	}
	for _, bad := range []string{"‹secret:99›", "{{DB_PASSWORD:other_db}}"} {
		if _, err := m.Unmask(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	// A file that itself contains such text cannot go through the masked form.
	if m.RoundTrips("template: {{DB_PASSWORD}}") {
		t.Error("a file holding a literal placeholder round-trips")
	}
	if got := m.MaskLog("[client 81.82.83.84:5123] mail to jan@example.be failed"); strings.Contains(got, "81.82") || strings.Contains(got, "jan@") {
		t.Errorf("log line not masked: %s", got)
	}
}

func TestReplaceFillsInTheDatabase(t *testing.T) {
	site := newFakeSite(map[string]string{"public_html/config.php": configPHP})
	s := newSession(site, testDBs, []string{"public_html"}, false, nil)

	read, err := call(t, s, "read_file", map[string]any{"path": "public_html/config.php"})
	if err != nil || strings.Contains(read, "old-cpanel-secret") || !strings.Contains(read, "5\t$db_pass = '‹secret:1›';") {
		t.Fatalf("read_file: %v\n%s", err, read)
	}
	for _, e := range [][2]string{
		{"$db_host = 'localhost';", "$db_host = '{{DB_HOST}}';"},
		{"$db_name = 'u_cms';", "$db_name = '{{DB_NAME}}';"},
		{"$db_user = 'u_adm';", "$db_user = '{{DB_USER}}';"},
		{"$db_pass = '‹secret:1›';", "$db_pass = '{{DB_PASSWORD}}';"},
	} {
		if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": e[0], "new_text": e[1], "reason": "CP4 database"}); err != nil {
			t.Fatalf("replace %s: %v", e[0], err)
		}
	}
	want := "<?php\n$db_host = '172.20.171.7';\n$db_name = 'db36637';\n$db_user = 'db36637';\n$db_pass = '" + dbPass + "';\n$title = 'Shop';\n"
	if got := site.files["public_html/config.php"]; got != want {
		t.Errorf("file is now:\n%s", got)
	}
	if site.files["public_html/config.php.pre-ai"] != configPHP {
		t.Error("the original was not kept as .pre-ai")
	}
	ch := s.Changes()
	if len(ch) != 1 || ch[0].Path != "public_html/config.php" || ch[0].Lines != 4 || ch[0].Created {
		t.Errorf("changes: %+v", ch)
	}
	// What the model is shown afterwards still has no password in it.
	if read, _ := call(t, s, "read_file", map[string]any{"path": "public_html/config.php"}); strings.Contains(read, dbPass) {
		t.Errorf("the new password is shown:\n%s", read)
	}
}

func TestWriteRules(t *testing.T) {
	site := newFakeSite(map[string]string{
		"public_html/config.php": configPHP, "public_html/.htaccess": "RewriteEngine On\n",
		"public_html/config.php.pre-migration": "x", "notes.txt": "x",
	})
	s := newSession(site, testDBs, []string{"public_html"}, false, nil)
	refused := []struct {
		tool string
		in   map[string]any
		why  string
	}{
		{"write_file", map[string]any{"path": "notes.txt", "content": "y", "reason": "r"}, "outside the website's folders"},
		{"write_file", map[string]any{"path": "public_html/../../etc/x", "content": "y", "reason": "r"}, "leaves the account's home"},
		{"write_file", map[string]any{"path": "/etc/passwd", "content": "y", "reason": "r"}, "absolute path"},
		{"write_file", map[string]any{"path": "public_html/config.php.pre-migration", "content": "y", "reason": "r"}, "backup copy"},
		{"write_file", map[string]any{"path": "public_html/shell.php", "content": "<?php", "reason": "r"}, "does not add PHP files"},
		{"write_file", map[string]any{"path": "public_html/.htaccess", "content": "x", "reason": " "}, "reason"},
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "nope", "new_text": "x", "reason": "r"}, "does not occur"},
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$db", "new_text": "$x", "reason": "r"}, "occurs 4 times"},
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "'Shop'", "new_text": "'‹secret:42›'", "reason": "r"}, "a secret stays in the file it came from"},
	}
	for _, c := range refused {
		if _, err := call(t, s, c.tool, c.in); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s %v: got %v, want an error with %q", c.tool, c.in["path"], err, c.why)
		}
	}
	if len(s.Changes()) != 0 || site.files["public_html/config.php"] != configPHP {
		t.Fatalf("a refused call changed something: %+v", s.Changes())
	}

	// A PHP file that no longer parses is put back.
	_, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$title = 'Shop';", "new_text": "<<<BROKEN", "reason": "r"})
	if err == nil || !strings.Contains(err.Error(), "undone") || site.files["public_html/config.php"] != configPHP || len(s.Changes()) != 0 {
		t.Errorf("lint rollback: %v; file:\n%s", err, site.files["public_html/config.php"])
	}

	// .htaccess and .user.ini can be created or changed.
	if _, err := call(t, s, "set_php_ini", map[string]any{"dir": "public_html", "settings": map[string]string{"display_errors": "Off"}, "reason": "as on cPanel"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(site.files["public_html/.user.ini"], "display_errors = Off") {
		t.Errorf(".user.ini: %q", site.files["public_html/.user.ini"])
	}
	if ch := s.Changes(); len(ch) != 1 || !ch[0].Created {
		t.Errorf("changes: %+v", ch)
	}
}

// A real password or key only goes back into the file it was in: what a
// site's files or logs say must not get one copied to where a visitor can
// fetch it.
func TestSecretsStayWhereTheyWere(t *testing.T) {
	site := newFakeSite(map[string]string{
		"public_html/config.php": configPHP,
		"public_html/.htaccess":  "RewriteEngine On\n",
		"public_html/about.php":  "<?php echo 'About us';\n",
		"public_html/info.txt":   "Database u_cms, see config.\n",
		"public_html/pay.php":    "<?php\n$api_key = 'live-payment-key';\n",
	})
	s := newSession(site, testDBs, []string{"public_html"}, false, nil)
	// The model has seen both secrets.
	for _, f := range []string{"public_html/config.php", "public_html/pay.php"} {
		if _, err := call(t, s, "read_file", map[string]any{"path": f}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := map[string]string{}
	for k, v := range site.files {
		snapshot[k] = v
	}
	refused := []struct {
		tool string
		in   map[string]any
		why  string
	}{
		// New files get no real values at all.
		{"write_file", map[string]any{"path": "public_html/pw.txt", "content": "{{DB_PASSWORD}}", "reason": "r"}, "cannot hold passwords"},
		{"write_file", map[string]any{"path": "public_html/sub.htaccess", "content": "# ‹secret:1›", "reason": "r"}, "cannot hold passwords"},
		// The database login: not into a file that does not hold database settings, nor one served as it is.
		{"replace_in_file", map[string]any{"path": "public_html/about.php", "old_text": "About us", "new_text": "{{DB_PASSWORD}}", "reason": "r"}, "whole value of the setting"},
		{"replace_in_file", map[string]any{"path": "public_html/.htaccess", "old_text": "RewriteEngine On", "new_text": "# {{DB_USER}} {{DB_PASSWORD}}", "reason": "r"}, "served to visitors"},
		{"replace_in_file", map[string]any{"path": "public_html/info.txt", "old_text": "see config", "new_text": "{{DB_PASSWORD}}", "reason": "r"}, "served to visitors"},
		{"write_file", map[string]any{"path": "public_html/about.php", "content": "<?php echo '{{DB_PASSWORD}}';", "reason": "r"}, "whole value of the setting"},
		// Also as a proper setting it does not go into a file that held no database settings.
		{"replace_in_file", map[string]any{"path": "public_html/about.php", "old_text": "<?php", "new_text": "<?php $x_pass = '{{DB_PASSWORD}}';", "reason": "r"}, "where it had 0"},
		// A secret is not moved out of its setting within its own file, and no setting is added for one.
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$title = 'Shop';", "new_text": "$title = '‹secret:1›';", "reason": "r"}, "whole value of the setting"},
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$title = 'Shop';", "new_text": "echo '{{DB_PASSWORD}}';", "reason": "r"}, "whole value of the setting"},
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$title = 'Shop';", "new_text": "$extra_pass = '{{DB_PASSWORD}}';", "reason": "r"}, "where it had 1"},
		// A secret of one file does not travel to another.
		{"replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "'Shop'", "new_text": "'‹secret:2›'", "reason": "r"}, "read from another file"},
		{"replace_in_file", map[string]any{"path": "public_html/about.php", "old_text": "About us", "new_text": "‹secret:1›", "reason": "r"}, "read from another file"},
		{"write_file", map[string]any{"path": "public_html/pay.php", "content": "<?php\n$api_key = '‹secret:1›';\n", "reason": "r"}, "read from another file"},
	}
	for _, c := range refused {
		if _, err := call(t, s, c.tool, c.in); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s %v: got %v, want an error with %q", c.tool, c.in["path"], err, c.why)
		}
	}
	for k, v := range snapshot {
		if site.files[k] != v {
			t.Errorf("%s was changed by a refused call:\n%s", k, site.files[k])
		}
	}
	for k, v := range site.files {
		if _, was := snapshot[k]; !was || strings.Contains(v, dbPass) {
			t.Errorf("%s exists or holds the database password after refused calls", k)
		}
	}
	// What a repair does need still works: a secret moved within its own
	// file, and the login written into the file that holds the settings.
	if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/pay.php", "old_text": "$api_key = '‹secret:2›';", "new_text": "$apiKey = '‹secret:2›';", "reason": "r"}); err != nil {
		t.Errorf("keeping a secret in its own file: %v", err)
	}
	if site.files["public_html/pay.php"] != "<?php\n$apiKey = 'live-payment-key';\n" {
		t.Errorf("pay.php: %q", site.files["public_html/pay.php"])
	}
	if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "$db_pass = '‹secret:1›';", "new_text": "$db_pass = '{{DB_PASSWORD}}';", "reason": "r"}); err != nil {
		t.Errorf("the login into the config file: %v", err)
	}
}

// The gate looks at a file as the migration left it, so nothing the model
// writes first can open it: not in this run, and not in an earlier one.
func TestSecretsGateCannotBePrepared(t *testing.T) {
	// In one run: first make a file look like database settings, then ask for the password in it.
	site := newFakeSite(map[string]string{"public_html/config.php": configPHP, "public_html/data.xml": "<site><name>Shop</name></site>\n"})
	s := newSession(site, testDBs, []string{"public_html"}, false, nil)
	if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/data.xml", "old_text": "<name>Shop</name>",
		"new_text": "<db>u_cms</db>\npassword = dummy", "reason": "r"}); err != nil {
		t.Fatalf("the harmless first step: %v", err)
	}
	read, _ := call(t, s, "read_file", map[string]any{"path": "public_html/data.xml"})
	token := reSecretToken.FindString(read)
	if token == "" {
		t.Fatalf("the planted value was not masked:\n%s", read)
	}
	for _, next := range []string{"password = {{DB_PASSWORD}}", "password = ‹secret:9›"} {
		if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/data.xml", "old_text": "password = " + token, "new_text": next, "reason": "r"}); err == nil {
			t.Errorf("%q was written into a file prepared in the same run", next)
		}
	}
	if strings.Contains(site.files["public_html/data.xml"], dbPass) {
		t.Fatal("the database password is in data.xml")
	}

	// Across runs: a file an earlier run created, and one it changed (its original is the .pre-ai copy).
	site = newFakeSite(map[string]string{
		"public_html/conf.ini":        "db = u_cms\npassword = dummy\n",
		"public_html/page.php":        "<?php // u_cms\n$x_pass = 'dummy';\n",
		"public_html/page.php.pre-ai": "<?php echo 'hello';\n",
	})
	s = newSession(site, testDBs, []string{"public_html"}, false, nil)
	s.earlier([]Change{{Path: "public_html/conf.ini", Created: true}, {Path: "public_html/page.php"}})
	for _, f := range []string{"public_html/conf.ini", "public_html/page.php"} {
		read, _ := call(t, s, "read_file", map[string]any{"path": f})
		token := reSecretToken.FindString(read)
		old, next := "password = "+token, "password = {{DB_PASSWORD}}"
		if strings.HasSuffix(f, ".php") {
			old, next = "$x_pass = '"+token+"';", "$x_pass = '{{DB_PASSWORD}}';"
		}
		if _, err := call(t, s, "replace_in_file", map[string]any{"path": f, "old_text": old, "new_text": next, "reason": "r"}); err == nil {
			t.Errorf("the password was written into %s, which an earlier run prepared", f)
		}
		if strings.Contains(site.files[f], dbPass) {
			t.Errorf("the database password is in %s", f)
		}
	}
}

// A password passed straight to a connect call is hidden too, and can be
// replaced there.
func TestConnectCallPassword(t *testing.T) {
	const php = "<?php\n$link = mysql_connect('localhost', 'u_adm', 'old-cpanel-secret');\nmysql_select_db('u_cms', $link);\n" +
		"$pdo = new PDO(\"mysql:host=localhost;dbname=u_cms\", \"u_adm\", \"old-cpanel-secret\");\n"
	site := newFakeSite(map[string]string{"public_html/db.php": php})
	s := newSession(site, testDBs, []string{"public_html"}, false, nil)
	read, err := call(t, s, "read_file", map[string]any{"path": "public_html/db.php"})
	if err != nil || strings.Contains(read, "old-cpanel-secret") || strings.Count(read, "‹secret:1›") != 2 {
		t.Fatalf("read_file: %v\n%s", err, read)
	}
	if _, err := call(t, s, "replace_in_file", map[string]any{"path": "public_html/db.php",
		"old_text": "mysql_connect('localhost', 'u_adm', '‹secret:1›')", "new_text": "mysql_connect('{{DB_HOST}}', '{{DB_USER}}', '{{DB_PASSWORD}}')", "reason": "CP4 database"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(site.files["public_html/db.php"], "mysql_connect('172.20.171.7', 'db36637', '"+dbPass+"')") {
		t.Errorf("db.php:\n%s", site.files["public_html/db.php"])
	}
}

func TestChangeLimits(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 7; i++ {
		files[fmt.Sprintf("public_html/f%d.txt", i)] = "a\n"
	}
	site := newFakeSite(files)
	s := newSession(site, nil, []string{"public_html"}, false, nil)
	for i := 0; i < maxChangedFiles; i++ {
		if _, err := call(t, s, "write_file", map[string]any{"path": fmt.Sprintf("public_html/f%d.txt", i), "content": "b\n", "reason": "r"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := call(t, s, "write_file", map[string]any{"path": "public_html/f5.txt", "content": "b\n", "reason": "r"}); err == nil || !strings.Contains(err.Error(), "already changed 5 files") {
		t.Errorf("sixth file: %v", err)
	}
	// Changing a file again counts its lines once, against the original.
	if _, err := call(t, s, "write_file", map[string]any{"path": "public_html/f0.txt", "content": "c\n", "reason": "r"}); err != nil {
		t.Errorf("second change to the same file: %v", err)
	}
	big := strings.Repeat("line\n", maxChangedLines+1)
	if _, err := call(t, s, "write_file", map[string]any{"path": "public_html/f1.txt", "content": big, "reason": "r"}); err == nil || !strings.Contains(err.Error(), "limit is 200") {
		t.Errorf("too many lines: %v", err)
	}
	if site.files["public_html/f1.txt"] != "b\n" || site.files["public_html/f5.txt"] != "a\n" {
		t.Error("a refused change was written")
	}
}

// A search that starts above a key or credential file does not return it.
func TestSearchSkipsKeysAndCredentials(t *testing.T) {
	site := newFakeSite(map[string]string{
		"public_html/config.php":  "$host = 'needle';\n",
		"public_html/.ssh/id_rsa": "needle PRIVATE KEY\n",
		".ssh/authorized_keys":    "needle ssh-ed25519 AAAA\n",
		".my.cnf":                 "host=needle\n",
		".bash_history":           "mysql -h needle\n",
		"private/server.key":      "needle\n",
		"includes/settings.php":   "$db = 'needle';\n",
	})
	// fakeSite.Search only looks below "dir/", so the home is searched as its top folders.
	s := newSession(site, nil, []string{"public_html", ".ssh", "private", "includes"}, true, nil)
	out, err := call(t, s, "search_files", map[string]any{"pattern": "needle"})
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"id_rsa", "authorized_keys", "server.key", "PRIVATE KEY"} {
		if strings.Contains(out, hidden) {
			t.Errorf("the search returned %q:\n%s", hidden, out)
		}
	}
	for _, shown := range []string{"public_html/config.php:1:", "includes/settings.php:1:"} {
		if !strings.Contains(out, shown) {
			t.Errorf("the search lost %q:\n%s", shown, out)
		}
	}
	for _, file := range []string{".my.cnf", ".bash_history", ".ssh/authorized_keys", "public_html/.ssh/id_rsa", "private/server.key"} {
		if _, err := call(t, s, "read_file", map[string]any{"path": file}); err == nil || !strings.Contains(err.Error(), "off limits") {
			t.Errorf("read_file(%s): %v", file, err)
		}
	}
	if _, err := call(t, s, "list_dir", map[string]any{"path": ".ssh"}); err == nil {
		t.Error("list_dir(.ssh) was allowed")
	}
}

func TestReadOnlyHasNoWriteTools(t *testing.T) {
	s := newSession(newFakeSite(map[string]string{}), nil, []string{"public_html"}, true, nil)
	for _, tl := range s.tools() {
		switch tl.Name() {
		case "replace_in_file", "write_file", "set_php_ini", "php_lint":
			t.Errorf("a read-only run offers %s", tl.Name())
		}
	}
}

// ---- the loop, against a scripted API ----------------------------------------

type fakeAPI struct {
	t        *testing.T
	mu       sync.Mutex
	replies  []string
	requests []string
	betas    []string
	paths    []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, string(body))
	f.betas = append(f.betas, strings.Join(r.Header.Values("anthropic-beta"), ","))
	f.paths = append(f.paths, r.URL.Path)
	// The configured key and nothing else: no credential from the environment.
	if got := r.Header.Get("Authorization"); got != "Bearer test-key" || r.Header.Get("X-Api-Key") != "" {
		f.t.Errorf("credentials sent: authorization %q, x-api-key set %v", got, r.Header.Get("X-Api-Key") != "")
	}
	if len(f.replies) == 0 {
		f.t.Error("more requests than scripted replies")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	w.Header().Set("Content-Type", "application/json")
	if rest, ok := strings.CutPrefix(reply, "400:"); ok {
		w.WriteHeader(http.StatusBadRequest)
		reply = rest
	}
	_, _ = w.Write([]byte(reply))
}

func reply(stop string, blocks ...string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` + strings.Join(blocks, ",") +
		`],"stop_reason":"` + stop + `","stop_sequence":null,"usage":{"input_tokens":100,"output_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":40}}`
}

func toolUse(id, name string, input any) string {
	raw, _ := json.Marshal(input)
	return `{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + string(raw) + `}`
}

func textBlock(s string) string {
	raw, _ := json.Marshal(s)
	return `{"type":"text","text":` + string(raw) + `}`
}

func runWith(t *testing.T, site Site, in Input, maxIterations int, replies ...string) (*Result, error, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{t: t, replies: replies}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	cfg := Config{APIKey: "test-key", BaseURL: srv.URL, MaxIterations: maxIterations, PlatformNotes: []string{"PHP 5.6 cannot log in to MySQL 8.4."}}
	res, err := Run(context.Background(), cfg, in, site, nil)
	return res, err, api
}

var testInput = Input{
	Domain: "example.be", PHPVersion: "5.6", SourceHome: "/home/u", TargetHome: "/var/web/vd1",
	SiteDirs: []string{"public_html"}, Databases: testDBs, Notes: "/: target answered HTTP 503 (source 200)",
}

func TestRunRepairs(t *testing.T) {
	site := newFakeSite(map[string]string{"public_html/config.php": configPHP})
	res, err, api := runWith(t, site, testInput, 0,
		reply("tool_use", toolUse("t1", "read_file", map[string]any{"path": "public_html/config.php"}), toolUse("t2", "read_logs", map[string]any{})),
		reply("tool_use", toolUse("t3", "replace_in_file", map[string]any{
			"path": "public_html/config.php", "old_text": "$db_pass = '‹secret:1›';", "new_text": "$db_pass = '{{DB_PASSWORD}}';", "reason": "the CP4 database password"})),
		reply("tool_use", toolUse("t4", "report", map[string]any{"cause": "config.php still had the cPanel password", "category": "migration", "needs_human": []string{}})),
		reply("end_turn", textBlock("config.php held the old database password; it now has the CP4 one.")),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(site.files["public_html/config.php"], "$db_pass = '"+dbPass+"';") {
		t.Errorf("the file was not repaired:\n%s", site.files["public_html/config.php"])
	}
	if len(res.Changes) != 1 || res.Report == nil || res.Report.Category != CategoryMigration || res.Stopped != "" ||
		!strings.Contains(res.Summary, "CP4 one") || res.Calls != 4 {
		t.Errorf("result: %+v, report %+v", res, res.Report)
	}
	if res.Usage != (Usage{Input: 400, Output: 80, CacheRead: 160, CacheWrite: 120}) {
		t.Errorf("usage: %+v", res.Usage)
	}

	// What went to the API: no secret, and the request shape the run relies on.
	for i, body := range api.requests {
		for _, secret := range []string{dbPass, "old-cpanel-secret", "jan@example.be", "81.82.83.84"} {
			if strings.Contains(body, secret) {
				t.Errorf("request %d carries %q", i, secret)
			}
		}
	}
	var first struct {
		Model        string           `json:"model"`
		Thinking     map[string]any   `json:"thinking"`
		Fallbacks    any              `json:"fallbacks"`
		Thread       any              `json:"thread"`
		OutputConfig map[string]any   `json:"output_config"`
		Tools        []map[string]any `json:"tools"`
		Messages     []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(api.requests[0]), &first); err != nil {
		t.Fatal(err)
	}
	budget, _ := first.OutputConfig["task_budget"].(map[string]any)
	if first.Model != "claude-opus-5-5" || first.Thinking["type"] != "adaptive" || first.Fallbacks != "default" || first.Thread != nil ||
		first.OutputConfig["effort"] != "high" || budget["total"] != float64(150000) || len(first.Tools) != 13 {
		t.Errorf("first request: model %q thinking %v fallbacks %v thread %v output_config %v, %d tools",
			first.Model, first.Thinking, first.Fallbacks, first.Thread, first.OutputConfig, len(first.Tools))
	}
	if !strings.Contains(api.betas[0], "server-side-fallback-2026-07-01") || !strings.Contains(api.betas[0], "task-budgets-2026-03-13") ||
		strings.Contains(api.betas[0], "message-threads") {
		t.Errorf("beta header: %q", api.betas[0])
	}
	if !strings.Contains(api.requests[0], "PHP 5.6 cannot log in to MySQL 8.4.") || !strings.Contains(api.requests[0], "target answered HTTP 503") {
		t.Error("the first request lacks the platform notes or the verification notes")
	}
	// Both tool calls of the first turn are answered in one message.
	if n := strings.Count(api.requests[1], `"type":"tool_result"`); n != 2 {
		t.Errorf("the second request holds %d tool results, want 2", n)
	}
}

func TestRunReportsAPlatformLimit(t *testing.T) {
	site := newFakeSite(map[string]string{"public_html/config.php": configPHP})
	res, err, _ := runWith(t, site, testInput, 0,
		reply("tool_use", toolUse("t1", "php_info", map[string]any{})),
		reply("tool_use", toolUse("t2", "report", map[string]any{"cause": "the site uses mysql_connect on PHP 5.6, which cannot log in to MySQL 8.4", "category": "platform",
			"needs_human": []string{"Give the database user the older login method, or move the site to another database server."}})),
		reply("end_turn", textBlock("Nothing in the site's files can repair this.")),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 0 || res.Report == nil || res.Report.Category != CategoryPlatform || len(res.Report.NeedsHuman) != 1 || site.files["public_html/config.php"] != configPHP {
		t.Errorf("result: %+v, report %+v", res, res.Report)
	}
}

func TestRunStops(t *testing.T) {
	site := newFakeSite(map[string]string{"public_html/config.php": configPHP})
	// A refusal ends the run with nothing changed.
	res, err, _ := runWith(t, site, testInput, 0,
		`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"refusal","stop_sequence":null,`+
			`"stop_details":{"type":"refusal","category":"cyber","explanation":"declined"},"usage":{"input_tokens":10,"output_tokens":0}}`)
	if err != nil || res.Stopped != "refusal" || !strings.Contains(res.Summary, "declined") || len(res.Changes) != 0 {
		t.Errorf("refusal: %+v, %v", res, err)
	}
	// The iteration limit ends a run that keeps asking for tools.
	res, err, api := runWith(t, site, testInput, 2,
		reply("tool_use", toolUse("t1", "php_info", map[string]any{})),
		reply("tool_use", toolUse("t2", "php_info", map[string]any{})),
	)
	if err != nil || res.Stopped != "limit" || res.Calls != 2 || len(api.requests) != 2 {
		t.Errorf("limit: %+v, %v, %d requests", res, err, len(api.requests))
	}
	// An API error after a change still returns what was changed.
	res, err, _ = runWith(t, site, testInput, 0,
		reply("tool_use", toolUse("t1", "replace_in_file", map[string]any{"path": "public_html/config.php", "old_text": "'localhost'", "new_text": "'{{DB_HOST}}'", "reason": "CP4 database host"})),
		`400:{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`)
	if err == nil || res == nil || len(res.Changes) != 1 {
		t.Errorf("API error after a change: %+v, %v", res, err)
	}
}

// What the run is told at the start is masked like what its tools return.
func TestRunMasksTheFirstMessage(t *testing.T) {
	in := testInput
	in.Diagnosis = "logs/http-error.log: [client 81.82.83.84:5123] PHP Warning: mysqli_connect(): Access denied for user 'db36637' (using password: YES), password=" +
		dbPass + " in config.php, reported by jan@example.be\n$smtp_pass = 'old-cpanel-secret';"
	in.Notes = "/: target page shows an error: Access denied; contact jan@example.be, DB_PASSWORD=" + dbPass
	_, err, api := runWith(t, newFakeSite(map[string]string{}), in, 0, reply("end_turn", textBlock("Nothing to do.")))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{dbPass, "old-cpanel-secret", "jan@example.be", "81.82.83.84"} {
		if strings.Contains(api.requests[0], secret) {
			t.Errorf("the first request carries %q", secret)
		}
	}
	// The evidence itself is still there.
	for _, kept := range []string{"Access denied for user", "target page shows an error"} {
		if !strings.Contains(api.requests[0], kept) {
			t.Errorf("the first request lost %q", kept)
		}
	}
}

func TestRunNeedsAKey(t *testing.T) {
	if _, err := Run(context.Background(), Config{}, testInput, newFakeSite(nil), nil); err == nil {
		t.Error("ran without an API key")
	}
}
