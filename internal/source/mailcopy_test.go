package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func testCopy() MailCopy {
	return MailCopy{User: "exuser", Domain: "example.be", Local: "info", Dest: "/data/vmail/mb01055",
		MailServer: MailServer{Host: "mail-box1.test.be", Port: 22, Login: "root", Key: "/root/.ssh/cpmigrate_mail"}}
}

func TestMailCopyCheck(t *testing.T) {
	if err := testCopy().Check(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*MailCopy){
		"user":   func(c *MailCopy) { c.User = "ex user" },
		"domain": func(c *MailCopy) { c.Domain = "example.be;rm" },
		"local":  func(c *MailCopy) { c.Local = "../x" },
		"host":   func(c *MailCopy) { c.Host = "mail;rm -rf /" },
		"login":  func(c *MailCopy) { c.Login = "root@x" },
		"dest":   func(c *MailCopy) { c.Dest = "/data/vmail/../etc" },
		"dest2":  func(c *MailCopy) { c.Dest = "data/vmail/mb1" },
		"owner":  func(c *MailCopy) { c.Owner = "vmail:vmail;id" },
		"port":   func(c *MailCopy) { c.Port = 0 },
		"key":    func(c *MailCopy) { c.Key = "/root/.ssh/x key" },
		"key2":   func(c *MailCopy) { c.Key = "id_mail" },
	} {
		c := testCopy()
		mod(&c)
		if c.Check() == nil {
			t.Errorf("%s: accepted %+v", name, c)
		}
		if _, err := MailCopyCommand(c); err == nil {
			t.Errorf("%s: a command was built", name)
		}
	}
}

func TestMailCopyCommand(t *testing.T) {
	c := testCopy()
	c.Owner, c.BWLimitKBps, c.Sudo = "vmail:vmail", 5000, true
	cmd, err := MailCopyCommand(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`src="$home/mail/"'example.be'"/"'info'"/"`,
		"rsync -a --delete --partial --stats --chmod=D700,F600",
		"--exclude='dovecot.index*'", "--exclude='maildirsize'",
		"--bwlimit=5000", "--chown='vmail:vmail'", "--rsync-path='sudo -n rsync'",
		"UserKnownHostsFile=~/.ssh/cpmigrate_mail_known_hosts", `"$src" 'root@mail-box1.test.be:/data/vmail/mb01055/'`,
		`ssh -i /root/.ssh/cpmigrate_mail -o IdentitiesOnly=yes`,
		`if [ "$rc" -eq 24 ]; then rc=0; fi`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "dovecot-uidlist") {
		t.Error("dovecot-uidlist must be copied, not excluded")
	}
	c.Owner = ""
	cmd, _ = MailCopyCommand(c)
	if !strings.Contains(cmd, "--no-owner --no-group") {
		t.Errorf("without an owner the files must go to the login:\n%s", cmd)
	}
	count, err := MailCountCommand(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{cmd, count} {
		if out, err := exec.Command("sh", "-n", "-c", sh).CombinedOutput(); err != nil {
			t.Errorf("shell syntax: %v %s\n%s", err, out, sh)
		}
	}
	if !strings.Contains(count, `'root@mail-box1.test.be' 'sudo -n sh -c '\''cd '\''\'\'''`) {
		t.Errorf("the target count is not run through sh on the mail server:\n%s", count)
	}
}

// The count script itself, on a fake Maildir (needs GNU find for -printf).
func TestCountScript(t *testing.T) {
	if out, err := exec.Command("find", "--version").CombinedOutput(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU find")
	}
	dir := t.TempDir()
	write := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644)
	}
	write("cur/1", "12345")
	write("new/2", "123")
	write(".Sent/cur/3", "1")
	write(".Sent/tmp/4", "ignored")
	write("dovecot-uidlist", "x")
	out, err := exec.Command("sh", "-c", countScript(dir)).Output()
	if err != nil {
		t.Fatal(err)
	}
	mc, err := ParseMailCount("#source\n#target\n" + string(out))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]FolderCount{".": {2, 8}, ".Sent": {1, 1}}
	if !reflect.DeepEqual(mc.Target, want) {
		t.Errorf("counted %v, want %v", mc.Target, want)
	}
}

func TestParseMailCount(t *testing.T) {
	out := "#source\n.\t10\t1000\n.Sent\t5\t500\n.Drafts\t0\t0\n#target\n.\t9\t900\n.Sent\t5\t500\n.Trash\t2\t20\n"
	mc, err := ParseMailCount(out)
	if err != nil {
		t.Fatal(err)
	}
	if n, b := Totals(mc.Source); n != 15 || b != 1500 {
		t.Errorf("source totals %d %d", n, b)
	}
	want := []string{"Trash: 0 on cPanel, 2 on the mail server", "INBOX: 10 on cPanel, 9 on the mail server"}
	if got := mc.Differences(); !reflect.DeepEqual(got, want) {
		t.Errorf("differences %v", got)
	}
	if mc, _ := ParseMailCount("#source\n.\t1\t1\n#target\n#missing\n"); !mc.TargetMissing {
		t.Error("a missing Maildir on the mail server was not noticed")
	}
	if _, err := ParseMailCount("#source\n.\t1\t1\n"); err == nil {
		t.Error("output that never reached the mail server was accepted")
	}
}

func TestParseRsyncStats(t *testing.T) {
	out := "Number of files: 1,204 (reg: 1,180, dir: 24)\nNumber of regular files transferred: 1,170\nTotal file size: 98,765,432 bytes\nTotal transferred file size: 97,000,001 bytes\n"
	if f, b := ParseRsyncStats(out); f != 1170 || b != 97000001 {
		t.Errorf("files %d bytes %d", f, b)
	}
	if f, b := ParseRsyncStats("nothing"); f != 0 || b != 0 {
		t.Errorf("no stats: %d %d", f, b)
	}
}

func TestMailSSHCheck(t *testing.T) {
	m := testCopy().MailServer
	cmd, err := MailSSHCheckCommand(m, "/data/vmail")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("shell syntax: %v %s\n%s", err, out, cmd)
	}
	for _, want := range []string{`if [ ! -r '/root/.ssh/cpmigrate_mail' ]; then echo "#nokey"`, `'root@mail-box1.test.be'`, `test -d '\''/data/vmail'\'' && echo base-ok`} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if _, err := MailSSHCheckCommand(m, "/data/../etc"); err == nil {
		t.Error("a path with .. was accepted")
	}
	for out, want := range map[string]string{
		"#rc\t0\ncpmigrate-ok\nbase-ok\nrsync-ok\n": "",
		"#nokey\n": SSHNoKey,
		"#rc\t255\nroot@mail-box1.test.be: Permission denied (publickey).\n":                                  SSHDenied,
		"#rc\t255\nssh: connect to host mail-box1.test.be port 22: Connection timed out\n":                    SSHUnreachable,
		"#rc\t255\nssh: Could not resolve hostname mail-box1.test.be: Name or service not known\n":            SSHUnreachable,
		"#rc\t255\n@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed.\n": SSHHostKey,
		"#rc\t0\ncpmigrate-ok\nbase-ok\n":  SSHNoRsync,
		"#rc\t0\ncpmigrate-ok\nrsync-ok\n": SSHNoBase,
		"#rc\t1\nsomething odd\n":          SSHOther,
	} {
		if got, _ := ParseMailSSHCheck(out); got != want {
			t.Errorf("%q: problem %q, want %q", out, got, want)
		}
	}
	if _, detail := ParseMailSSHCheck("#rc\t255\nroot@x: Permission denied (publickey).\n"); detail != "root@x: Permission denied (publickey)." {
		t.Errorf("detail %q", detail)
	}
}

func TestMailCatchUpCommand(t *testing.T) {
	c := testCopy()
	if _, err := MailCatchUpCommand(c, 0); err == nil {
		t.Error("a catch-up without the last copy's time was built")
	}
	cmd, err := MailCatchUpCommand(c, 1764672000)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("shell syntax: %v %s\n%s", err, out, cmd)
	}
	for _, bad := range []string{"--delete", "dovecot-uidlist", "--exclude"} {
		if strings.Contains(cmd, bad) {
			t.Errorf("the catch-up must not use %s:\n%s", bad, cmd)
		}
	}
	for _, want := range []string{`touch -d @1764672000`, `--files-from="$want"`, `-newer "$tmp/since"`, `'root@mail-box1.test.be:/data/vmail/mb01055/'`} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q", want)
		}
	}
	if n := ParseCatchUp("noise\n#new\t17\nmore"); n != 17 {
		t.Errorf("ParseCatchUp = %d", n)
	}
}

// The selection of the catch-up on real files: only messages newer than
// the last copy whose name (without flags) is not on the mail server.
func TestCatchUpSelection(t *testing.T) {
	if out, err := exec.Command("find", "--version").CombinedOutput(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU find and touch")
	}
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	put := func(root, p string, old bool) {
		f := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
		_ = os.WriteFile(f, []byte("x"), 0o644)
		if old {
			_ = exec.Command("touch", "-d", "@1000000000", f).Run()
		}
	}
	put(src, "cur/1.A,S=1:2,S", true)        // copied before the switch
	put(src, "new/2.B,S=1", false)           // arrived after: copy
	put(src, ".Sent/cur/3.C,S=1:2,S", false) // arrived after: copy
	put(src, "new/4.D,S=1", false)           // arrived after, but already read and moved on the mail server
	put(dst, "cur/1.A,S=1:2,S", false)
	put(dst, ".Archive/cur/4.D,S=1:2,RS", false)
	script := `cd ` + dst + ` && find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f -printf '%f\n' > ` + dir + `/have
touch -d @1500000000 ` + dir + `/since
cd ` + src + ` && find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f -newer ` + dir + `/since -printf '%P\n' > ` + dir + `/new
awk 'NR==FNR { b=$0; sub(/:2,.*$/, "", b); have[b]=1; next }
     { n=split($0, p, "/"); b=p[n]; sub(/:2,.*$/, "", b); if (!(b in have)) print }' ` + dir + `/have ` + dir + `/new`
	out, err := exec.Command("sh", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(out))
	sort.Strings(lines)
	if got := strings.Join(lines, "\n"); got != ".Sent/cur/3.C,S=1:2,S\nnew/2.B,S=1" {
		have, _ := os.ReadFile(filepath.Join(dir, "have"))
		newer, _ := os.ReadFile(filepath.Join(dir, "new"))
		t.Errorf("selected:\n%s\nhave:\n%s\nnew:\n%s", got, have, newer)
	}
}

func TestMailRouting(t *testing.T) {
	if cmd, err := SetMailRoutingCommand("exuser", "example.be", "remote"); err != nil || cmd != "uapi --user='exuser' --output=json Email set_always_accept domain='example.be' mxcheck=remote" {
		t.Errorf("set: %q %v", cmd, err)
	}
	for _, bad := range [][3]string{{"ex user", "example.be", "remote"}, {"exuser", "example.be;id", "remote"}, {"exuser", "example.be", "off"}} {
		if _, err := SetMailRoutingCommand(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	got, err := ParseMailRouting(`{"result":{"status":1,"errors":null,"data":[{"local":1,"alwaysaccept":0,"detected":"local","mx":"mail.example.be","mxcheck":"auto"}]}}`)
	if err != nil || got != "auto" {
		t.Errorf("routing %q %v", got, err)
	}
	if _, err := ParseMailRouting(`{"result":{"status":0,"errors":["denied"]}}`); err == nil {
		t.Error("a refusal was accepted")
	}
}

func TestMailServerJump(t *testing.T) {
	m := testCopy().MailServer
	m.Jump, m.JumpPort, m.JumpLogin = "mail.level27.eu", 22, "root"
	if err := m.Check(); err != nil {
		t.Fatal(err)
	}
	got := m.ssh()
	want := `-o 'ProxyCommand=ssh -i /root/.ssh/cpmigrate_mail -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=20 -o ServerAliveInterval=30 -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=~/.ssh/cpmigrate_mail_known_hosts -p 22 -W %h:%p root@mail.level27.eu'`
	if !strings.Contains(got, want) {
		t.Errorf("ssh without the jump:\n%s", got)
	}
	c := testCopy()
	c.MailServer = m
	for _, build := range []func() (string, error){
		func() (string, error) { return MailCopyCommand(c) },
		func() (string, error) { return MailCountCommand(c) },
		func() (string, error) { return MailCatchUpCommand(c, 1764672000) },
		func() (string, error) { return MailSSHCheckCommand(m, "/data/vmail") },
	} {
		cmd, err := build()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(cmd, "ProxyCommand=ssh") {
			t.Errorf("a command goes around the jump:\n%s", cmd)
		}
		if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
			t.Errorf("shell syntax: %v %s\n%s", err, out, cmd)
		}
	}
	// What rsync gets as -e: it splits on spaces and keeps the quoted ProxyCommand whole.
	cmd, _ := MailCopyCommand(c)
	if !strings.Contains(cmd, `-e "ssh -i /root/.ssh/cpmigrate_mail`) || !strings.Contains(cmd, `-W %h:%p root@mail.level27.eu'"`) {
		t.Errorf("rsync -e:\n%s", cmd)
	}
	for _, bad := range []func(*MailServer){
		func(m *MailServer) { m.Jump = "mail.level27.eu;id" },
		func(m *MailServer) { m.JumpLogin = "root x" },
		func(m *MailServer) { m.JumpPort = 0 },
	} {
		x := m
		bad(&x)
		if x.Check() == nil {
			t.Errorf("accepted %+v", x)
		}
	}
}
