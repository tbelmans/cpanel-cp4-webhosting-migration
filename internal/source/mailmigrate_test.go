package source

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
	"time"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestParseMailInventory(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	pops := `{"result":{"status":1,"data":[` +
		`{"email":"info@example.be","_diskquota":1073741824,"diskquota":"1024","_diskused":524288,"suspended_login":0,"suspended_incoming":0},` +
		`{"email":"Jan@example.be","_diskquota":0,"diskquota":"unlimited","_diskused":"2048","suspended_login":1,"suspended_incoming":0},` +
		`{"email":"old@example.be","_diskquota":0,"diskquota":"unlimited","_diskused":0,"suspended_login":0,"suspended_incoming":1},` +
		`{"email":"_bad@example.be","_diskquota":0,"diskquota":"unlimited","_diskused":0},` +
		`{"email":"info@other.be","_diskquota":0,"diskquota":"unlimited","_diskused":0}]}}`
	out := strings.Join([]string{
		"#pops\t" + pops,
		"#mainmail\t12",
		"#domain\texample.be",
		"#hash\tinfo@example.be\tsha512",
		"#hash\tjan@example.be\tlocked",
		"#hash\told@example.be\tmd5",
		"#alias\texample.be\t*: exuser",
		"#alias\texample.be\tsales@example.be: info@example.be, boss@gmail.com",
		"#alias\texample.be\tinfo@example.be: info@example.be,\"|/usr/local/cpanel/bin/autorespond info@example.be /home/exuser/.autorespond\"",
		"#alias\texample.be\tpipe@example.be: \"|/home/exuser/bin/handler.php\"",
		"#alias\texample.be\tlocal@example.be: exuser",
		"#alias\texample.be\tlist@example.be: \"|/usr/local/cpanel/3rdparty/mailman/mail/mailman post list_example.be\"",
		"#alias\tother.be\tx@other.be: y@gmail.com",
		"#dfilter\texample.be",
		"#mfilter\tinfo@example.be",
		"#rcube\tinfo@example.be",
		"#list\texample.be\tlist",
		"#auto\tinfo@example.be\t" + b64("From: \"Info\" <info@example.be>\nSubject: =?utf-8?Q?Afwezig_=E2=80=93_terug?=\nContent-Type: text/plain; charset=\"utf-8\"\n\nIk ben terug op maandag.\n") + "\t{\"interval\":8,\"start\":null,\"stop\":null}",
		"#auto\told@example.be\t" + b64("Subject: Weg\n\nweg\n") + "\t{\"interval\":8,\"start\":1700000000,\"stop\":1700100000}",
		"#auto\tsales@example.be\t" + b64("Subject: Sales\n\nbusy\n") + "\t{}",
		"",
	}, "\n")
	inv, err := ParseMailInventory(out, []string{"example.be"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if inv.MainMailMessages != 12 {
		t.Errorf("main mail = %d", inv.MainMailMessages)
	}
	var got []string
	for _, b := range inv.Mailboxes {
		got = append(got, b.Address+" "+b.HashKind)
	}
	want := []string{"_bad@example.be missing", "info@example.be sha512", "jan@example.be locked", "old@example.be md5"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mailboxes = %v, want %v", got, want)
	}
	if b := inv.Mailboxes[1]; b.QuotaBytes != 1<<30 || b.UsedBytes != 524288 || b.Unlimited {
		t.Errorf("info quota/use = %+v", b)
	}
	if b := inv.Mailboxes[2]; !b.Unlimited || !b.SuspendedLogin || b.UsedBytes != 2048 {
		t.Errorf("jan = %+v", b)
	}
	wantFw := []Forwarder{{Address: "sales@example.be", Destinations: []string{"info@example.be", "boss@gmail.com"}}}
	if !reflect.DeepEqual(inv.Forwarders, wantFw) {
		t.Errorf("forwarders = %+v", inv.Forwarders)
	}
	if len(inv.Autoresponders) != 2 {
		t.Fatalf("autoresponders = %+v", inv.Autoresponders)
	}
	a := inv.Autoresponders[0]
	if a.Address != "info@example.be" || a.Subject != "Afwezig – terug" || a.Body != "Ik ben terug op maandag." || !a.Active {
		t.Errorf("info autoresponder = %+v", a)
	}
	if inv.Autoresponders[1].Active {
		t.Errorf("an autoresponder whose stop date passed is active: %+v", inv.Autoresponders[1])
	}
	needs := strings.Join(inv.NeedsPerson, "\n")
	for _, w := range []string{
		"unknown addresses on example.be goes to the cPanel account's own mailbox", "holds 12 messages",
		"pipe@example.be is handed to a program",
		"local@example.be goes to the account's own mailbox",
		"Mailbox _bad@example.be: CP4 does not take this name",
		"old@example.be refuses incoming mail",
		"Mail filter on domain example.be", "Mail filter on mailbox info@example.be",
		"list@example.be; CP4 has no mailing lists",
		"Autoresponder on sales@example.be, which is not a mailbox",
	} {
		if !strings.Contains(needs, w) {
			t.Errorf("needs-a-person list misses %q:\n%s", w, needs)
		}
	}
	// Roundcube's contacts, calendars and signatures go along (the handover).
	if strings.Contains(needs, "Roundcube") {
		t.Errorf("Roundcube data is listed as staying behind:\n%s", needs)
	}
	if strings.Contains(needs, "other.be") {
		t.Errorf("a domain that was not asked for is in the list:\n%s", needs)
	}
	if strings.Contains(needs, "jan@example.be: no usable") {
		t.Errorf("a locked login is not a missing hash:\n%s", needs)
	}
}

func TestParseMailInventoryRefusal(t *testing.T) {
	if _, err := ParseMailInventory("#mainmail\t0\n", []string{"example.be"}, time.Now()); err == nil {
		t.Error("output without the mailbox list was accepted")
	}
	if _, err := ParseMailInventory(`#pops	{"result":{"status":0,"errors":["denied"]}}`, []string{"example.be"}, time.Now()); err == nil {
		t.Error("a refused mailbox list was accepted")
	}
}

func TestAutoresponderHTMLAndLatin1(t *testing.T) {
	raw := "a@example.be\t" + b64("Subject: Hi\nContent-Type: text/html; charset=iso-8859-1\n\n<p>Caf\xe9 &amp; co</p><br>bye") + "\t"
	a, err := parseAutoresponder(raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if a.Body != "Café & co\n\n\nbye" || a.Note == "" {
		t.Errorf("body = %q note = %q", a.Body, a.Note)
	}
}

func TestMailHashes(t *testing.T) {
	in := MailHashInput([][2]string{{"exuser", "example.be"}, {"exuser", "example.be"}, {"bad user", "example.be"}, {"exuser", "x;rm -rf"}})
	if in != "exuser\texample.be\n" {
		t.Errorf("input = %q", in)
	}
	out := "info@example.be:$6$salt$abc/def\nold@example.be:$1$salt$xyz\nbad@example.be:LOCKED$6$x$y\nempty@example.be:\n#missing\tother\tother.be\nweird line\n"
	h, missing := ParseMailHashes(out)
	want := map[string]string{"info@example.be": "$6$salt$abc/def", "old@example.be": "$1$salt$xyz"}
	if !reflect.DeepEqual(h, want) {
		t.Errorf("hashes = %v", h)
	}
	if !reflect.DeepEqual(missing, []string{"other other.be"}) {
		t.Errorf("missing = %v", missing)
	}
}

func TestMailboxNameOK(t *testing.T) {
	for name, ok := range map[string]bool{"info": true, "jan.peeters": true, "a+b": true, "_x": false, "": false, "a b": false, strings.Repeat("a", 65): false} {
		if MailboxNameOK(name) != ok {
			t.Errorf("MailboxNameOK(%q) = %v", name, !ok)
		}
	}
}

func TestMailInventoryCommandQuotesUser(t *testing.T) {
	cmd := MailInventoryCommand("exuser")
	if !strings.HasPrefix(cmd, "u='exuser'\n") {
		t.Errorf("command starts %q", cmd[:20])
	}
}
