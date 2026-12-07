package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoverCommandSyntax(t *testing.T) {
	for name, script := range map[string]string{"command": HandoverCommand("example"), "reader": handoverReader, "deliver": deliverScript("/data/vmail/mb1", "1-ab", "virtualmail:virtualmail")} {
		if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
	if got := HandoverInput([]string{"info@example.be", "bad address@x.be", "a;b@x.be", "x@y.be"}); got != "info@example.be\nx@y.be\n" {
		t.Errorf("HandoverInput = %q", got)
	}
}

// The reader on a fake home: a real Roundcube SQLite file and a cpdavd
// folder, with text that would break a naive output format.
func TestHandoverReader(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("needs sqlite3")
	}
	home := t.TempDir()
	db := filepath.Join(home, "etc/example.be/info.rcube.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	schema := `
CREATE TABLE users (user_id integer PRIMARY KEY, username text, language varchar(16));
CREATE TABLE contacts (contact_id integer PRIMARY KEY, user_id int, del int default 0, name text, email text, firstname text, surname text, vcard text);
CREATE TABLE contactgroups (contactgroup_id integer PRIMARY KEY, user_id int, del int default 0, name text);
CREATE TABLE contactgroupmembers (contactgroup_id int, contact_id int);
CREATE TABLE identities (identity_id integer PRIMARY KEY, user_id int, del int default 0, standard int, name text, organization text, email text, signature text, html_signature int);
CREATE TABLE calendars (calendar_id integer PRIMARY KEY, user_id int, name text, color text);
CREATE TABLE events (event_id integer PRIMARY KEY, calendar_id int, recurrence_id int default 0, uid text, instance text default '', isexception int default 0,
  created text, changed text, sequence int default 0, start text, end text, recurrence text, title text, description text, location text default '',
  categories text default '', url text default '', all_day int default 0, free_busy int, priority int default 0, sensitivity int default 0,
  status text default '', alarms text, attendees text);
CREATE TABLE attachments (attachment_id integer PRIMARY KEY, event_id int);
INSERT INTO users VALUES (1, 'info@example.be', 'nl_NL');
INSERT INTO contacts VALUES (1, 1, 0, 'Jan', 'jan@example.be', 'Jan', 'P', 'BEGIN:VCARD' || char(13,10) || 'FN:Jan	"tab"' || char(10) || 'END:VCARD');
INSERT INTO contacts VALUES (2, 1, 1, 'Weg', 'weg@example.be', '', '', '');
INSERT INTO contactgroups VALUES (5, 1, 0, 'Klanten');
INSERT INTO contactgroupmembers VALUES (5, 1);
INSERT INTO identities VALUES (1, 1, 0, 1, 'Info', '', 'info@example.be', '<b>Info</b>' || char(10) || 'tel', 1);
INSERT INTO calendars VALUES (3, 1, 'Werk', '#ff0000');
INSERT INTO events (event_id, calendar_id, uid, created, changed, start, end, recurrence, title, description, free_busy, alarms, attendees)
  VALUES (10, 3, 'u10', '2026-01-01 00:00:00', '2026-01-01 00:00:00', '2026-03-02 10:00:00', '2026-03-02 11:00:00', 'FREQ=DAILY', 'Over|leg', 'a' || char(9) || 'b', NULL, NULL, NULL);
INSERT INTO events (event_id, calendar_id, recurrence_id, uid, start, end, title, description) VALUES (11, 3, 10, 'u10', '2026-03-03 10:00:00', '2026-03-03 11:00:00', 'instance', '');
INSERT INTO attachments VALUES (1, 10);
`
	if out, err := exec.Command("sqlite3", db, schema).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	dav := filepath.Join(home, ".caldav/info@example.be")
	for _, d := range []string{"calendar", "addressbook-77"} {
		if err := os.MkdirAll(filepath.Join(dav, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ics := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d1\r\nSUMMARY:dav\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	_ = os.WriteFile(filepath.Join(dav, ".metadata"), []byte("[calendar]\ndisplayname Mijn agenda\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dav, "calendar/d1.ics"), []byte(ics), 0o644)
	_ = os.WriteFile(filepath.Join(dav, "addressbook-77/p.vcf"), []byte("BEGIN:VCARD\nFN:Piet\nEND:VCARD\n"), 0o644)
	secret := filepath.Join(t.TempDir(), "secret.ics")
	_ = os.WriteFile(secret, []byte("not yours"), 0o644)
	_ = os.Symlink(secret, filepath.Join(dav, "calendar/link.ics")) // never followed

	out, err := exec.Command("sh", "-c", handoverReader, "reader", home, "info@example.be", "none@example.be").CombinedOutput()
	if err != nil {
		t.Fatalf("reader: %v %s", err, out)
	}
	h := ParseHandover("#tz\tEurope/Brussels\n" + string(out))
	b := h.Boxes["info@example.be"]
	if h.TZ != "Europe/Brussels" || b == nil || h.Boxes["none@example.be"] == nil {
		t.Fatalf("parsed: %+v\n%s", h, out)
	}
	if b.Language != "nl_NL" || len(b.Contacts) != 1 || b.Contacts[0].VCard != "BEGIN:VCARD\r\nFN:Jan\t\"tab\"\nEND:VCARD" {
		t.Errorf("contacts: %q %+v", b.Language, b.Contacts)
	}
	if b.Groups[5] != "Klanten" || len(b.Members[1]) != 1 || b.Members[1][0] != 5 {
		t.Errorf("groups: %v %v", b.Groups, b.Members)
	}
	if len(b.Identities) != 1 || !b.Identities[0].HTML || !b.Identities[0].Standard || b.Identities[0].Signature != "<b>Info</b>\ntel" {
		t.Errorf("identities: %+v", b.Identities)
	}
	if len(b.Calendars) != 1 || b.Calendars[0].Name != "Werk" || len(b.Events) != 1 {
		t.Fatalf("calendars %+v events %+v (the instance row must not come along)", b.Calendars, b.Events)
	}
	if ev := b.Events[0]; ev.Title != "Over|leg" || ev.Description != "a\tb" || ev.Recurrence != "FREQ=DAILY" || ev.FreeBusy != 1 || ev.Start != "2026-03-02 10:00:00" {
		t.Errorf("event: %+v", ev)
	}
	if b.EventAttachments != 1 || DAVNames(b.DAVMeta)["calendar"] != "Mijn agenda" {
		t.Errorf("attachments %d, meta %q", b.EventAttachments, b.DAVMeta)
	}
	if len(b.DAVItems["calendar"]) != 1 || b.DAVItems["calendar"][0] != ics || len(b.DAVItems["addressbook-77"]) != 1 {
		t.Errorf("dav items (the symlink must be skipped): %q", b.DAVItems)
	}
}

func TestParseHandoverRefuses(t *testing.T) {
	h := ParseHandover("#box\tnot an address\n#rc-contact\t1\t00\t\t\t\t\n#box\tok@example.be\n#dav-item\tcalendar/../x\taGk=\n#dav-item\tcalendar-ok\taGk=\n#rc-event\ttoo\tfew\n")
	if len(h.Boxes) != 1 {
		t.Fatalf("boxes: %v", h.Boxes)
	}
	b := h.Boxes["ok@example.be"]
	if len(b.DAVItems) != 1 || b.DAVItems["calendar-ok"][0] != "hi" || len(b.Events) != 0 {
		t.Errorf("box: %+v", b)
	}
}

// The delivery on a real Maildir: written once, through tmp/, and not again
// when it is there, read or unread.
func TestDeliverScript(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"new", "cur", "tmp"} {
		_ = os.MkdirAll(filepath.Join(dir, d), 0o700)
	}
	run := func(stdin string) (string, error) {
		cmd := exec.Command("sh", "-c", deliverScript(dir, "960-abc", ""))
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	msg := "Subject: x\n\nbody\n"
	if out, err := run(msg); err != nil || !strings.Contains(out, "#delivered") {
		t.Fatalf("first: %v %s", err, out)
	}
	news, _ := os.ReadDir(filepath.Join(dir, "new"))
	tmps, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	if len(news) != 1 || len(tmps) != 0 || !strings.Contains(news[0].Name(), ".cpmigrate-handover-960-abc.") {
		t.Fatalf("new %v tmp %v", news, tmps)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "new", news[0].Name())); string(b) != msg {
		t.Errorf("content %q", b)
	}
	// Read by the customer: Dovecot moves it to cur/ with flags.
	_ = os.Rename(filepath.Join(dir, "new", news[0].Name()), filepath.Join(dir, "cur", news[0].Name()+":2,S"))
	if out, err := run(msg); err != nil || !strings.Contains(out, "#already") {
		t.Fatalf("again: %v %s", err, out)
	}
	if news, _ = os.ReadDir(filepath.Join(dir, "new")); len(news) != 0 {
		t.Errorf("delivered twice: %v", news)
	}
	// Another mailbox's id is not "already there".
	cmd := exec.Command("sh", "-c", deliverScript(dir, "960-abcd", ""))
	cmd.Stdin = strings.NewReader("")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "empty") {
		t.Errorf("an empty message must fail: %v %s", err, out)
	}
	if tmps, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(tmps) != 0 {
		t.Errorf("tmp left behind: %v", tmps)
	}
	cmd = exec.Command("sh", "-c", deliverScript(filepath.Join(dir, "missing"), "1-a", ""))
	cmd.Stdin = strings.NewReader(msg)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "not on the mail server") {
		t.Errorf("missing Maildir: %v %s", err, out)
	}
}

func TestHandoverKeptByCopy(t *testing.T) {
	c := MailCopy{User: "example", Domain: "example.be", Local: "info", Dest: "/data/vmail/mb01",
		MailServer: MailServer{Host: "mail-box1.test.be", Port: 22, Login: "root", Key: "/root/.ssh/cpmigrate_mail"}}
	cp, _ := MailCopyCommand(c)
	if !strings.Contains(cp, `--exclude='*cpmigrate-handover-*'`) {
		t.Error("the mirror copy would delete the handover message")
	}
	count, _ := MailCountCommand(c)
	// Once on cPanel, once inside the quoted script for the mail server.
	if strings.Count(count, "-name ") != 2 || strings.Count(count, "*cpmigrate-handover-*") != 2 {
		t.Error("the count would see the handover message as a difference")
	}
	if _, err := MailDeliverCommand(c, "1-ab;rm"); err == nil {
		t.Error("a bad id was accepted")
	}
	d, err := MailDeliverCommand(c, "960-0a1b2c")
	if err != nil || !strings.Contains(d, "'root@mail-box1.test.be'") || !strings.Contains(d, "cpmigrate-handover-960-0a1b2c") {
		t.Errorf("deliver: %v\n%s", err, d)
	}
	for out, want := range map[string]bool{"#delivered\n": true, "#already\n": false} {
		if got, err := ParseDeliver(out); err != nil || got != want {
			t.Errorf("ParseDeliver(%q) = %v %v", out, got, err)
		}
	}
	if _, err := ParseDeliver(""); err == nil {
		t.Error("no confirmation must be an error")
	}
}
