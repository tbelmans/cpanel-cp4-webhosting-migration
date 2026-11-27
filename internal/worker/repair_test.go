package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xenius/cpanel-migration/internal/aifix"
	"github.com/xenius/cpanel-migration/internal/store"
)

// localShell runs the commands the repair sends to the CP4 server in a
// local shell, with the error shape remote.Host gives.
type localShell struct{}

func (localShell) Run(ctx context.Context, cmd string) (string, error) {
	return localShell{}.RunInput(ctx, cmd, nil)
}

func (localShell) RunInput(ctx context.Context, cmd string, r io.Reader) (string, error) {
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr, c.Stdin = &out, &errb, r
	if err := c.Run(); err != nil {
		return out.String(), fmt.Errorf("ssh vd1@192.0.2.1: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// The commands use GNU tools (realpath -m, stat -c, chmod --reference), as
// the CP4 servers have them.
func gnuTools() bool {
	return exec.Command("sh", "-c", `realpath -m -- /nonexistent/x >/dev/null 2>&1 && stat -c %s -- / >/dev/null 2>&1`).Run() == nil
}

func TestRepairSiteCommands(t *testing.T) {
	if !gnuTools() {
		t.Skip("needs GNU coreutils (runs on Linux)")
	}
	ctx := context.Background()
	root := t.TempDir()
	home := filepath.Join(root, "vd1")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(home, "public_html", "inc"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "other"), 0o755))
	must(os.WriteFile(filepath.Join(root, "other", "secret.txt"), []byte("not yours\n"), 0o644))
	const original = "<?php\n$host = 'localhost';\n" // ends in a newline, which must survive
	must(os.WriteFile(filepath.Join(home, "public_html", "config.php"), []byte(original), 0o640))
	must(os.WriteFile(filepath.Join(home, "public_html", "inc", "it's.php"), []byte("<?php // localhost\n"), 0o644))
	must(os.WriteFile(filepath.Join(home, "public_html", "logo.bin"), []byte{0, 1, 2, 0, 3}, 0o644))
	must(os.Symlink(filepath.Join(root, "other"), filepath.Join(home, "public_html", "out")))
	must(os.Symlink(filepath.Join(home, "public_html", "config.php"), filepath.Join(home, "public_html", "link.php")))
	s := &repairSite{host: localShell{}, home: home, dirs: []string{"public_html"}}

	// Reading: exact bytes, and nothing outside the home, also through a link.
	if got, err := s.ReadFile(ctx, "public_html/config.php"); err != nil || got != original {
		t.Errorf("ReadFile: %q, %v", got, err)
	}
	for file, why := range map[string]string{
		"public_html/out/secret.txt": "leaves the account's home",
		"public_html/nope.php":       "no such file",
		"public_html/logo.bin":       "not a text file",
		"public_html":                "no such file",
	} {
		if got, err := s.ReadFile(ctx, file); err == nil || !strings.Contains(err.Error(), why) || got != "" {
			t.Errorf("ReadFile(%s) = %q, %v; want an error with %q", file, got, err, why)
		}
		if _, err := s.ReadFile(ctx, file); err != nil && strings.Contains(err.Error(), "ssh ") {
			t.Errorf("ReadFile(%s): the error still has the SSH wrapping: %v", file, err)
		}
	}
	if _, err := s.ListDir(ctx, "public_html/out"); err == nil {
		t.Error("ListDir followed a link out of the home")
	}
	if out, err := s.ListDir(ctx, "public_html"); err != nil || !strings.Contains(out, "config.php") {
		t.Errorf("ListDir: %v\n%s", err, out)
	}

	// Searching gives paths relative to the home, also for odd file names.
	out, err := s.Search(ctx, "local[h]ost", "public_html", "*.php")
	if err != nil || !strings.Contains(out, "public_html/config.php:2:$host = 'localhost';") || !strings.Contains(out, "public_html/inc/it's.php:1:") {
		t.Errorf("Search: %v\n%s", err, out)
	}
	// A search from the home does not look inside key and credential files.
	must(os.MkdirAll(filepath.Join(home, ".ssh"), 0o700))
	must(os.WriteFile(filepath.Join(home, ".ssh", "authorized_keys"), []byte("ssh-ed25519 AAAA localhost\n"), 0o600))
	must(os.WriteFile(filepath.Join(home, ".my.cnf"), []byte("host=localhost\n"), 0o600))
	must(os.WriteFile(filepath.Join(home, "public_html", "site.key"), []byte("localhost\n"), 0o600))
	out, err = s.Search(ctx, "localhost", ".", "")
	if err != nil || !strings.Contains(out, "public_html/config.php:2:") || strings.Contains(out, "authorized_keys") || strings.Contains(out, ".my.cnf") || strings.Contains(out, "site.key") {
		t.Errorf("Search from the home: %v\n%s", err, out)
	}
	if out, _ := s.Search(ctx, "'; echo pwned; '", "public_html", ""); strings.Contains(out, "pwned") {
		t.Errorf("the pattern was run as a command:\n%s", out)
	}

	// Writing keeps the first original, the mode and the exact bytes.
	const changed = "<?php\n$host = '172.20.171.7';\n"
	if created, err := s.WriteFile(ctx, "public_html/config.php", changed); err != nil || created {
		t.Fatalf("WriteFile: created %v, %v", created, err)
	}
	if created, err := s.WriteFile(ctx, "public_html/config.php", changed+"// again\n"); err != nil || created {
		t.Fatalf("second WriteFile: created %v, %v", created, err)
	}
	read := func(rel string) string {
		b, _ := os.ReadFile(filepath.Join(home, rel))
		return string(b)
	}
	if read("public_html/config.php") != changed+"// again\n" || read("public_html/config.php.pre-ai") != original {
		t.Errorf("after two writes: file %q, backup %q", read("public_html/config.php"), read("public_html/config.php.pre-ai"))
	}
	if fi, _ := os.Stat(filepath.Join(home, "public_html", "config.php")); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode is now %v", fi.Mode().Perm())
	}
	if created, err := s.WriteFile(ctx, "public_html/.user.ini", "display_errors = Off\n"); err != nil || !created {
		t.Errorf("new file: created %v, %v", created, err)
	}
	for file, why := range map[string]string{
		"public_html/out/x.txt":   "leaves the account's home",
		"public_html/link.php":    "", // resolves to config.php inside the home: allowed, and writes the real file
		"public_html/nodir/x.ini": "its folder does not exist",
	} {
		_, err := s.WriteFile(ctx, file, "x\n")
		if why == "" {
			if err != nil {
				t.Errorf("WriteFile(%s): %v", file, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("WriteFile(%s): %v; want an error with %q", file, err, why)
		}
	}
	if read("../other/x.txt") != "" || read("../other/secret.txt") != "not yours\n" {
		t.Error("something was written outside the home")
	}

	// Undo: the original back byte for byte, the backup gone, created files removed.
	must(s.Restore(ctx, "public_html/config.php", false))
	must(s.Restore(ctx, "public_html/.user.ini", true))
	if read("public_html/config.php") != original {
		t.Errorf("restored file: %q", read("public_html/config.php"))
	}
	for _, gone := range []string{"public_html/config.php.pre-ai", "public_html/.user.ini", "public_html/config.php.ai-tmp"} {
		if _, err := os.Stat(filepath.Join(home, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there", gone)
		}
	}
	if err := s.Restore(ctx, "public_html/config.php", false); err == nil || !strings.Contains(err.Error(), ".pre-ai copy is gone") {
		t.Errorf("second restore: %v", err)
	}
}

func TestSiteErr(t *testing.T) {
	for in, want := range map[string]string{
		"ssh vd1@194.32.155.74: exit status 4: no such file": "no such file",
		"ssh vd1@194.32.155.74: exit status 255: ":           "ssh vd1@194.32.155.74: exit status 255:",
		"ssh vd1@194.32.155.74: signal: killed: ":            "ssh vd1@194.32.155.74: signal: killed:",
		"something else": "something else",
	} {
		if got := siteErr(errors.New(in)).Error(); got != strings.TrimSpace(want) {
			t.Errorf("siteErr(%q) = %q, want %q", in, got, want)
		}
	}
	if siteErr(nil) != nil {
		t.Error("siteErr(nil)")
	}
}

func TestAIText(t *testing.T) {
	got := aiText(&store.AIRepair{Category: aifix.CategoryPlatform, Cause: "PHP 5.6 cannot log in to MySQL 8.4", NeedsHuman: []string{"change the database login"}, Stopped: "limit"}, nil)
	for _, want := range []string{"CP4 cannot run this site as it is", "Cause: PHP 5.6", "For a person: change the database login", "limit of steps"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if got := aiText(&store.AIRepair{Category: aifix.CategoryUnknown, Summary: "could not tell"}, errors.New("timeout")); !strings.Contains(got, "could not tell") || !strings.Contains(got, "broke off: timeout") {
		t.Errorf("got:\n%s", got)
	}
}

func TestMergeAIChangeAndDirs(t *testing.T) {
	ai := &store.AIRepair{}
	mergeAIChange(ai, store.AIChange{Path: "public_html/.user.ini", Created: true, Lines: 1, Reason: "a"})
	mergeAIChange(ai, store.AIChange{Path: "public_html/config.php", Lines: 2, Reason: "b"})
	mergeAIChange(ai, store.AIChange{Path: "public_html/.user.ini", Created: false, Lines: 3, Reason: "c"})
	if len(ai.Changes) != 2 || !ai.Changes[0].Created || ai.Changes[0].Lines != 3 || ai.Changes[0].Reason != "c" {
		t.Errorf("changes: %+v", ai.Changes)
	}
	tg := &store.Target{TargetHome: "/var/web/vd1", TargetDocroot: "/var/web/vd1/public_html"}
	if got := relSiteDirs(tg); len(got) != 1 || got[0] != "public_html" {
		t.Errorf("relSiteDirs without a report: %v", got)
	}
	tg.Report.Sites = []store.ReportSite{{Dir: "public_html"}, {Dir: "public_html/shop.be"}}
	if got := relSiteDirs(tg); len(got) != 2 || got[1] != "public_html/shop.be" {
		t.Errorf("relSiteDirs: %v", got)
	}
}
