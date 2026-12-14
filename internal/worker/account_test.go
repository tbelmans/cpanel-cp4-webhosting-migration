package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCpanelServiceName(t *testing.T) {
	for name, want := range map[string]bool{
		"cpanel.wbsrenault.be": true, "Webmail.wbsrenault.be": true, "whm.x.be": true,
		"wbsrenault.be": false, "shop.x.be": false, "webmailer.x.be": false, "cpanel": false,
	} {
		if got := cpanelServiceName(name); got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestMySQLLoad(t *testing.T) {
	for _, force := range []bool{false, true} {
		c := mysqlLoad("$HOME/.migrate-db1.cnf", "db1", force)
		if !strings.HasPrefix(c, "mysql --defaults-file=$HOME/.migrate-db1.cnf") || strings.Contains(c, "--force") != force || !strings.HasSuffix(c, " 'db1'") {
			t.Errorf("force %v: %s", force, c)
		}
	}
}

func TestHomeLinksCommand(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "production", "www"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"public_html": "/home/aapi/production/www",
		"current":     "releases/6",
		"bin":         "/home/aapi2/bin",
		"self":        "/home/aapi",
		"other":       "/usr/bin",
	}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(home, name)); err != nil {
			t.Fatal(err)
		}
	}
	run := func() string {
		out, err := exec.Command("sh", "-c", homeLinksCommand(home, "/home/aapi")).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	out := run()
	want := map[string]string{
		"public_html": home + "/production/www",
		"self":        home,
		"current":     "releases/6",
		"bin":         "/home/aapi2/bin",
		"other":       "/usr/bin",
	}
	for name, to := range want {
		if got, _ := os.Readlink(filepath.Join(home, name)); got != to {
			t.Errorf("%s -> %q, want %q", name, got, to)
		}
	}
	if fi, err := os.Lstat(filepath.Join(home, "public_html")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("public_html must stay a link")
	}
	if strings.Count(out, "\n") != 2 {
		t.Errorf("output %q", out)
	}
	if again := run(); again != "" {
		t.Errorf("second run changed %q", again)
	}
}
