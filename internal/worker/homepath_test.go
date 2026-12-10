package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

func TestWPHomePathsCommand(t *testing.T) {
	cmd := wpHomePathsCommand("/var/web/vd1/public_html/blog", "/home/intter", "/var/web/vd1/")
	for _, want := range []string{
		"cd '/var/web/vd1/public_html/blog' && ",
		"wp search-replace '/home/intter/' '/var/web/vd1/' ",
		"--all-tables-with-prefix", "--precise", "--skip-columns=guid", "--skip-plugins", "--skip-themes", "--format=count",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	for _, c := range [][2]string{{"", "/var/web/vd1"}, {"/home/a", ""}, {"/home/a", "/home/a/"}} {
		if got := wpHomePathsCommand("/x", c[0], c[1]); got != "" {
			t.Errorf("%q → %q: want no command, got %s", c[0], c[1], got)
		}
	}
	// A quote in the folder stays quoted.
	if cmd := wpHomePathsCommand("/var/web/a'b", "/home/a", "/var/web/a"); !strings.Contains(cmd, `'/var/web/a'\''b'`) {
		t.Errorf("folder not quoted: %s", cmd)
	}
}

func TestWPCount(t *testing.T) {
	for in, want := range map[string]int{"6\n": 6, "Warning: x\n12": 12, "": 0, "Success: done": 0, "0\n": 0} {
		if got := wpCount(in); got != want {
			t.Errorf("wpCount(%q) = %d, want %d", in, got, want)
		}
	}
}

// The upload_path command, run with a stand-in wp on a scratch folder.
func TestWPUploadPathCommand(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, c := range []struct {
		name, have string
		uploads    bool
		want       string
		changed    bool
		replaced   string // the old folder given to search-replace
	}{
		{"foreign path", "/home/cust1234/public_html/wp-content/uploads", true, "set /home/cust1234/public_html/wp-content/uploads", true, "/home/cust1234/public_html/"},
		{"foreign, not uploads", "/home/cust1234/public_html/media", true, "set /home/cust1234/public_html/media", true, ""},
		{"too shallow to replace", "/x/wp-content/uploads", true, "set /x/wp-content/uploads", true, ""},
		{"no uploads folder", "/var/www/vhosts/x/httpdocs/wp-content/uploads", false, "missing /var/www/vhosts/x/httpdocs/wp-content/uploads", false, ""},
		{"relative", "wp-content/uploads", true, "", false, ""},
		{"empty", "", true, "", false, ""},
		{"existing", "@site/wp-content/uploads", true, "", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := t.TempDir()
			bin := t.TempDir()
			if c.uploads {
				if err := os.MkdirAll(filepath.Join(site, "wp-content/uploads"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			have := strings.ReplaceAll(c.have, "@site", site)
			store := filepath.Join(bin, "upload_path")
			if err := os.WriteFile(store, []byte(have), 0o644); err != nil {
				t.Fatal(err)
			}
			// wp --skip-plugins --skip-themes option get|update upload_path [value]
			// wp --skip-plugins --skip-themes search-replace <old> <new> ...
			replaced := filepath.Join(bin, "replaced")
			fake := "#!/bin/sh\ncase \"$3 $4\" in 'option get') cat " + store + ";; 'option update') printf %s \"$6\" > " + store + ";; search-replace*) printf '%s %s' \"$4\" \"$5\" > " + replaced + ";; esac\n"
			if err := os.WriteFile(filepath.Join(bin, "wp"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", wpUploadPathCommand(site))
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("output %q, want %q", got, c.want)
			}
			now, _ := os.ReadFile(store)
			real, _ := filepath.EvalSymlinks(site)
			if c.changed && string(now) != filepath.Join(real, "wp-content/uploads") && string(now) != filepath.Join(site, "wp-content/uploads") {
				t.Errorf("upload_path now %q", now)
			}
			sr, _ := os.ReadFile(replaced)
			if c.replaced == "" && len(sr) > 0 {
				t.Errorf("search-replace ran: %s", sr)
			}
			if c.replaced != "" && !strings.HasPrefix(string(sr), c.replaced+" ") {
				t.Errorf("search-replace got %q, want old folder %q", sr, c.replaced)
			}
			if !c.changed && string(now) != have {
				t.Errorf("upload_path changed to %q", now)
			}
		})
	}
}

func TestNoteMailClientHosts(t *testing.T) {
	r := &store.Report{}
	mx := cp4.Record{Type: "MX", Name: "", Content: "mail.intter.be."}
	a := cp4.Record{Type: "A", Name: "mail", Content: "1.2.3.4"}
	changes := []recordChange{{Old: &cp4.Record{Type: "MX", Content: "intter.be."}, New: &mx}, {New: &a}}
	if !noteMailClientHosts(r, changes) || len(r.MailClientHosts) != 1 || r.MailClientHosts[0] != "mail.intter.be" {
		t.Fatalf("got %v", r.MailClientHosts)
	}
	// A retry changes nothing.
	if noteMailClientHosts(r, changes) || len(r.MailClientHosts) != 1 {
		t.Errorf("second run: %v", r.MailClientHosts)
	}
	if noteMailClientHosts(r, []recordChange{{New: &a}}) {
		t.Error("an A record alone counted")
	}
}
