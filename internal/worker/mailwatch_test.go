package worker

import (
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/store"
)

func TestClassifyMX(t *testing.T) {
	addrs := map[string][]string{
		"smtp1.xenius.be": {"10.0.0.1"}, "smtp2.xenius.be": {"10.0.0.2"}, "smtp1.level27.eu": {"10.0.0.1"},
		"mail.example.be": {"192.0.2.8"}, "example.be": {"192.0.2.8"}, "other.mx": {"198.51.100.1"},
	}
	addrsOf := func(h string) []string { return addrs[h] }
	cp4, cpanel := []string{"10.0.0.1", "10.0.0.2"}, []string{"192.0.2.8"}
	mx := func(pairs ...any) []*net.MX {
		var out []*net.MX
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, &net.MX{Host: pairs[i+1].(string) + ".", Pref: uint16(pairs[i].(int))})
		}
		return out
	}
	for name, c := range map[string]struct {
		records  []*net.MX
		want     mxState
		switched bool
	}{
		"the new servers":                    {mx(10, "smtp1.xenius.be", 20, "smtp2.xenius.be"), mxCP4, true},
		"another name for a new server":      {mx(10, "smtp1.level27.eu"), mxCP4, true},
		"cPanel kept as a backup":            {mx(10, "smtp1.xenius.be", 20, "smtp2.xenius.be", 30, "mail.example.be"), mxCP4Backup, true},
		"cPanel at the same preference":      {mx(10, "smtp1.xenius.be", 10, "mail.example.be"), mxShared, false},
		"cPanel first, new as a backup":      {mx(10, "mail.example.be", 20, "smtp1.xenius.be"), mxCPanel, false},
		"not changed (or changed back)":      {mx(0, "mail.example.be"), mxCPanel, false},
		"somewhere else":                     {mx(10, "other.mx"), mxElsewhere, false},
		"no MX: mail goes to the domain's A": {nil, mxCPanel, false},
	} {
		got := classifyMX(c.records, "example.be", addrsOf, cp4, cpanel)
		if got != c.want || got.switched() != c.switched {
			t.Errorf("%s: %q (switched %v), want %q", name, got, got.switched(), c.want)
		}
	}
	if got := classifyMX(mx(10, "smtp1.xenius.be"), "example.be", addrsOf, nil, cpanel); got != mxUnknown {
		t.Errorf("without the new servers' addresses nothing can be said: %q", got)
	}
}

func TestReminderDue(t *testing.T) {
	sent := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, c := range []struct {
		reminders int
		after     time.Duration
		want      bool
	}{
		{0, 2 * day, false}, {0, 3 * day, true},
		{1, 6 * day, false}, {1, 7 * day, true}, // an operator's reminder counts too
		{2, 13 * day, false}, {2, 14 * day, true},
		{3, 60 * day, false}, // three is all: then the overdue alert
	} {
		mv := store.MailMove{ActionMailAt: &sent, Reminders: c.reminders}
		if got := reminderDue(mv, sent.Add(c.after)); got != c.want {
			t.Errorf("%d reminder(s), after %v: %v", c.reminders, c.after, got)
		}
	}
	if reminderDue(store.MailMove{}, sent) {
		t.Error("no records mail yet: no reminder")
	}
}

func TestMoveProgress(t *testing.T) {
	at := time.Now()
	sws := []store.MailSwitch{
		{Domain: "a.be", SwitchedAt: &at, CatchUps: 1},                   // switched, gets its "moved" mail now
		{Domain: "b.be", SwitchedAt: &at, CatchUps: 5, MovedMailAt: &at}, // done
		{Domain: "c.be"},                  // waits for the customer
		{Domain: "d.be", StoppedAt: &at},  // stopped: not part of the move
		{Domain: "e.be", SwitchedAt: &at}, // switched, no catch-up yet
	}
	moved, active, done := moveProgress(sws)
	if !reflect.DeepEqual(moved, []string{"a.be"}) || active != 4 || done != 1 {
		t.Errorf("moved %v, active %d, done %d", moved, active, done)
	}
	// Once every domain that moves is done, the move is done, stopped ones
	// aside.
	sws = []store.MailSwitch{{Domain: "b.be", SwitchedAt: &at, CatchUps: 5, MovedMailAt: &at}, {Domain: "d.be", StoppedAt: &at}}
	if _, active, done := moveProgress(sws); active != 1 || done != 1 {
		t.Errorf("active %d, done %d", active, done)
	}
}

func TestSkipReason(t *testing.T) {
	at := time.Now()
	sws := []store.MailSwitch{
		{Domain: "switched.be", SwitchedAt: &at},
		{Domain: "own.be"},
		{Domain: "xenius.be", XeniusDNS: true},
		{Domain: "stopped.be", StoppedAt: &at},
	}
	toCP4 := func(string) mxState { return mxCP4 }
	notYet := func(string) mxState { return mxCPanel }
	for _, c := range []struct {
		domain string
		mx     func(string) mxState
		skip   bool
	}{
		{"switched.be", notYet, true},
		{"own.be", toCP4, true},     // the customer just changed the MX
		{"own.be", notYet, false},   // still on cPanel: mirrored
		{"xenius.be", toCP4, false}, // ours to switch: until then, mirrored
		{"stopped.be", toCP4, false},
		{"unknown.be", toCP4, false},
	} {
		if got := skipReason(sws, c.domain, c.mx) != ""; got != c.skip {
			t.Errorf("%s: skip %v", c.domain, got)
		}
	}
}

func TestSPFHasInclude(t *testing.T) {
	for spf, want := range map[string]bool{
		"v=spf1 a mx include:_spf.xenius.be ?all": true,
		"v=spf1 +include:_SPF.xenius.be -all":     true,
		"v=spf1 include:_spf.xenius.be.evil ~all": false,
		"v=spf1 a mx ip4:192.0.2.8 ~all":          false,
		"":                                        false,
	} {
		if got := spfHasInclude(spf, "_spf.xenius.be"); got != want {
			t.Errorf("%q: %v", spf, got)
		}
	}
}

func TestTryDue(t *testing.T) {
	now := time.Now()
	key := t.Name()
	if !tryDue(key, now, time.Hour) || tryDue(key, now.Add(30*time.Minute), time.Hour) || !tryDue(key, now.Add(61*time.Minute), time.Hour) {
		t.Error("a failing action must be tried at most once an hour")
	}
}

// The hash file is only replaced when its content changes, so a
// confirmation that it is loaded stays valid.
func TestReplaceHashFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail-hashes", "web8.passwd")
	t1 := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	first, err := replaceHashFile(path, "a@x.be:$6$s$h\n", store.HashFile{At: t1, Count: 1}, store.HashFile{}, false)
	if err != nil || !first.At.Equal(t1) || !first.CheckedAt.Equal(t1) {
		t.Fatalf("first: %+v %v", first, err)
	}
	t2 := t1.Add(24 * time.Hour)
	same, err := replaceHashFile(path, "a@x.be:$6$s$h\n", store.HashFile{At: t2, Count: 1}, first, true)
	if err != nil || !same.At.Equal(t1) || !same.CheckedAt.Equal(t2) {
		t.Errorf("unchanged: %+v %v (At must stay, CheckedAt move)", same, err)
	}
	t3 := t2.Add(24 * time.Hour)
	changed, err := replaceHashFile(path, "a@x.be:$6$s$NEW\n", store.HashFile{At: t3, Count: 1}, same, true)
	if b, _ := os.ReadFile(path); err != nil || !changed.At.Equal(t3) || string(b) != "a@x.be:$6$s$NEW\n" {
		t.Errorf("changed password: %+v %v, file %q", changed, err, b)
	}
	// A failed write before is no reason to keep the old file.
	failed := store.HashFile{At: t3, Error: "ssh failed"}
	if again, _ := replaceHashFile(path, "a@x.be:$6$s$NEW\n", store.HashFile{At: t3.Add(time.Hour)}, failed, true); !again.At.Equal(t3.Add(time.Hour)) {
		t.Errorf("after a failure the file is written again: %+v", again)
	}
}
