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
		"UserKnownHostsFile=~/.ssh/cpmigrate_mail_known_hosts", `./ 'root@mail-box1.test.be:/data/vmail/mb01055/'`,
		"--no-links --no-devices --no-specials", `cd -P "$src"`,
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

func TestMailCopyBackCommand(t *testing.T) {
	c := testCopy()
	if _, err := MailCopyBackCommand(c, -1); err == nil {
		t.Error("a negative time was accepted")
	}
	cmd, err := MailCopyBackCommand(c, 1764672000)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("shell syntax: %v %s\n%s", err, out, cmd)
	}
	for _, bad := range []string{"--delete", "--chown", "dovecot-uidlist", "--exclude"} {
		if strings.Contains(cmd, bad) {
			t.Errorf("the copy back must not use %s:\n%s", bad, cmd)
		}
	}
	for _, want := range []string{
		`-newerct @1764672000`, `*cpmigrate-handover-*`, // listed on the mail server, without the handover message
		`--files-from="$want"`, `--no-links`, `'root@mail-box1.test.be:/data/vmail/mb01055/' "$in/"`, // fetched into the staging folder
		`chown -R "$u:" "$in"`, `runuser -u "$u" -- sh -c`, // written by the account, not root
		`cd -P "$src"`, // maildirGuard
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if all, _ := MailCopyBackCommand(c, 0); strings.Contains(all, "-newerct") {
		t.Error("since 0 must list every message")
	}
	if found, copied := ParseCopyBack("noise\n#new\t5\n#copied\t4\n"); found != 5 || copied != 4 {
		t.Errorf("ParseCopyBack = %d, %d", found, copied)
	}
}

// The copy back on real files: only messages cPanel lacks (by name without
// flags), only Maildir message paths, never over an existing file.
func TestCopyBackSelection(t *testing.T) {
	dir := t.TempDir()
	staged, cpanel := filepath.Join(dir, "in"), filepath.Join(dir, "cpanel")
	put := func(root, p, body string) {
		f := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
		_ = os.WriteFile(f, []byte(body), 0o600)
	}
	// The base names cPanel has, and what the mail server listed.
	have := "1.A,S=1:2,S\n2.B,S=1:2,S\n"
	listed := strings.Join([]string{
		"cur/1.A,S=1:2,RS",               // read on the mail server: cPanel has it
		"new/3.C,S=1",                    // arrived after the switch: copy back
		".Archief/cur/4.D,S=1:2,S",       // in a folder made on the mail server: copy back
		".Sent/cur/2.B,S=1:2,S",          // the same on both sides
		"dovecot-uidlist", "tmp/5.E,S=1", // Dovecot's own, not delivered: never
		"../../etc/cur/x", "cur/../../x", ".Sent/../cur/y", "..x/cur/z", "/cur/x", // out of the Maildir: never
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(dir, "have"), []byte(have), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "new"), []byte(listed), 0o600)
	awk := exec.Command("awk", `NR==FNR { b=$0; sub(/:2,.*$/, "", b); have[b]=1; next }
     !/`+copyBackPath+`/ { next }
     { n=split($0, p, "/"); b=p[n]; sub(/:2,.*$/, "", b); if (!(b in have)) print }`, filepath.Join(dir, "have"), filepath.Join(dir, "new"))
	out, err := awk.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "new/3.C,S=1\n.Archief/cur/4.D,S=1:2,S\n"
	if string(out) != want {
		t.Fatalf("selected:\n%s", out)
	}
	// What rsync fetched, and a message that reached cPanel meanwhile.
	put(staged, "new/3.C,S=1", "server")
	put(staged, ".Archief/cur/4.D,S=1:2,S", "x")
	put(cpanel, "new/3.C,S=1", "cpanel")
	cmd := exec.Command("sh", "-c", copyBackIn, "sh", cpanel)
	cmd.Dir, cmd.Stdin = staged, strings.NewReader(want+"new/6.F,S=1\n") // 6 vanished during the fetch
	got, err := cmd.Output()
	if err != nil || !strings.Contains(string(got), "#copied\t1") {
		t.Fatalf("copy in: %v %q", err, got)
	}
	if b, _ := os.ReadFile(filepath.Join(cpanel, "new/3.C,S=1")); string(b) != "cpanel" {
		t.Error("an existing file on cPanel was overwritten")
	}
	if b, _ := os.ReadFile(filepath.Join(cpanel, ".Archief/cur/4.D,S=1:2,S")); string(b) != "x" {
		t.Error("the message in a new folder was not copied back")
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
	// set_always_accept answers with one object (web8, December 2026).
	set := `{"apiversion":3,"module":"Email","func":"set_always_accept","result":{"metadata":{},"messages":null,"status":1,"warnings":null,"errors":null,"data":{"status":1,"mxcheck":"remote","secondary":0,"remote":1,"statusmsg":"Set Always Accept Status to: remote","detected":"remote","checkmx":{"warnings":[],"local":0,"detected":"remote","remote":1,"mxcheck":"remote","changed":1},"local":0}}}`
	if got, err := ParseMailRouting(set); err != nil || got != "remote" {
		t.Errorf("set_always_accept: %q %v", got, err)
	}
	if got, err := ParseMailRouting(`{"result":{"status":1,"errors":null,"data":null}}`); err != nil || got != "" {
		t.Errorf("no data: %q %v", got, err)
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

// The guard before every copy and count, on real folders: a Maildir that
// is the account's own passes; one that leads elsewhere through a symlink
// is refused, and so is a symlinked mail folder.
func TestMaildirGuard(t *testing.T) {
	if out, err := exec.Command("stat", "--version").CombinedOutput(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU stat")
	}
	me, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	home, other := filepath.Join(dir, "home"), filepath.Join(dir, "other")
	for _, d := range []string{home + "/mail/example.be/info/cur", other + "/mail/x.be/boss/cur", dir + "/home2/mail/y.be"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(other+"/mail/x.be/boss", home+"/mail/example.be/steal")
	_ = os.Symlink(home+"/mail/example.be/info", home+"/mail/example.be/alias") // inside its own mail: fine
	_ = os.Symlink(other+"/mail", dir+"/home2/mail/link")
	run := func(home, src string) (string, error) {
		script := "u=" + strings.TrimSpace(string(me)) + "\nhome=" + home + "\nsrc=" + src + "\n" + maildirGuard + "pwd\n"
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run(home, home+"/mail/example.be/info/"); err != nil || !strings.HasSuffix(out, "/mail/example.be/info") {
		t.Errorf("own Maildir: %v %s", err, out)
	}
	if out, err := run(home, home+"/mail/example.be/alias/"); err != nil {
		t.Errorf("a symlink within the account's own mail folder: %v %s", err, out)
	}
	if out, err := run(home, home+"/mail/example.be/steal/"); err == nil || !strings.Contains(out, "refused") {
		t.Errorf("a symlink to another account's Maildir was followed: %s", out)
	}
	if out, err := run(dir+"/home2", dir+"/home2/mail/link/x.be/boss/"); err == nil || !strings.Contains(out, "refused") {
		t.Errorf("a symlinked folder on the way was followed: %s", out)
	}
}
