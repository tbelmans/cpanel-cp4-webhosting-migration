package worker

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/store"
)

func TestBackCopyDue(t *testing.T) {
	undone := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	h := time.Hour
	at := func(d time.Duration) *time.Time { x := undone.Add(d); return &x }
	for name, c := range map[string]struct {
		sw          store.MailSwitch
		now         time.Duration
		due, counts bool
	}{
		"not reverted":                          {store.MailSwitch{}, 0, false, false},
		"switched again":                        {store.MailSwitch{UndoneAt: at(0), SwitchedAt: at(h)}, 2 * h, false, false},
		"own DNS, MX not back: first copy now":  {store.MailSwitch{UndoneAt: at(0)}, 0, true, false},
		"own DNS, MX not back: within the hour": {store.MailSwitch{UndoneAt: at(0), BackCopyAt: at(0)}, 59 * time.Minute, false, false},
		"own DNS, MX not back: an hour later":   {store.MailSwitch{UndoneAt: at(0), BackCopyAt: at(0)}, h, true, false},
		"MX back: the first counted copy":       {store.MailSwitch{UndoneAt: at(0), MXBackAt: at(5 * h), BackCopyAt: at(4 * h)}, 5 * h, true, true},
		"MX back: second waits an hour":         {store.MailSwitch{UndoneAt: at(0), MXBackAt: at(0), BackCopies: 1}, 30 * time.Minute, false, false},
		"MX back: second after an hour":         {store.MailSwitch{UndoneAt: at(0), MXBackAt: at(0), BackCopies: 1}, h, true, true},
		"MX back: fifth after three days":       {store.MailSwitch{UndoneAt: at(0), MXBackAt: at(0), BackCopies: 4}, 72 * h, true, true},
		"all five done":                         {store.MailSwitch{UndoneAt: at(0), MXBackAt: at(0), BackCopies: 5}, 300 * h, false, false},
	} {
		due, counts := backCopyDue(c.sw, undone.Add(c.now))
		if due != c.due || (due && counts != c.counts) {
			t.Errorf("%s: due %v counts %v, want %v %v", name, due, counts, c.due, c.counts)
		}
	}
}

// While a reverted domain's mail is copied back, nothing may mirror cPanel
// over the mail server again (it would delete what is not copied back) and
// the move cannot be planned again.
func TestRevertGuards(t *testing.T) {
	at := time.Now()
	sws := []store.MailSwitch{
		{Domain: "busy.be", UndoneAt: &at, BackCopies: 2},
		{Domain: "done.be", UndoneAt: &at, BackCopies: len(catchUpAt)},
	}
	notYet := func(string) mxState { return mxCPanel }
	if skipReason(sws, "busy.be", notYet) == "" {
		t.Error("a domain still copied back was mirrored")
	}
	if skipReason(sws, "done.be", notYet) != "" {
		t.Error("a domain copied back in full was not mirrored")
	}
	if why := revertBlocks(sws); !strings.Contains(why, "busy.be") || strings.Contains(why, "done.be") {
		t.Errorf("revertBlocks: %q", why)
	}
	if why := revertBlocks(sws[1:]); why != "" {
		t.Errorf("planned again after the copy back: %q", why)
	}
	for st, back := range map[mxState]bool{mxCPanel: true, mxElsewhere: true, mxCP4: false, mxCP4Backup: false, mxShared: false, mxUnknown: false} {
		if mxBack(st) != back {
			t.Errorf("mxBack(%q) = %v", st, !back)
		}
	}
}

// A reverted domain's MX is watched until it points at cPanel: pointing
// elsewhere starts the counted copies but alerts, pointing at the new
// servers again brings the hourly copies back.
func TestRevertMX(t *testing.T) {
	undone := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	sw := store.MailSwitch{Domain: "x.be", UndoneAt: &undone}
	now := undone.Add(time.Minute)
	if !revertMXDue(sw, now) {
		t.Fatal("not looked at after the revert")
	}
	if msg, warn := applyRevertMX(&sw, mxElsewhere, now); sw.MXBackAt == nil || !warn || !strings.Contains(msg, "no longer arrives") {
		t.Errorf("elsewhere: %+v %q %v", sw, msg, warn)
	}
	if a := revertMXAlert(sw); !strings.Contains(a, "may not arrive") || !strings.Contains(a, "mail.x.be") {
		t.Errorf("no alert for an MX elsewhere: %q", a)
	}
	if revertMXDue(sw, now.Add(5*time.Minute)) || !revertMXDue(sw, now.Add(mxWatchEvery)) {
		t.Error("an MX elsewhere must be looked at again every few minutes")
	}
	back := sw.MXBackAt
	now = now.Add(mxWatchEvery)
	if msg, warn := applyRevertMX(&sw, mxCPanel, now); sw.MXBackAt != back || warn || !strings.Contains(msg, "now points at the old cPanel server") {
		t.Errorf("elsewhere to cPanel: %+v %q %v", sw, msg, warn)
	}
	if revertMXAlert(sw) != "" || revertMXDue(sw, now.Add(time.Hour)) {
		t.Error("an MX on cPanel needs no alert and no more looks")
	}
	// The customer points the MX at the new servers again.
	sw.MXCheckedAt = nil
	if _, warn := applyRevertMX(&sw, mxCP4, now); sw.MXBackAt != nil || !warn {
		t.Errorf("back on CP4: %+v", sw)
	}
	if due, counts := backCopyDue(sw, now); counts || (!due && sw.BackCopyAt == nil) {
		t.Errorf("back on CP4 the copies are hourly again: due %v counts %v", due, counts)
	}
	// DNS without an answer changes nothing.
	before := sw
	if msg, _ := applyRevertMX(&sw, mxUnknown, now.Add(time.Hour)); msg != "" || sw.MXState != before.MXState || sw.MXBackAt != before.MXBackAt {
		t.Errorf("unknown: %+v %q", sw, msg)
	}
}

// A missing CP4 zone is told apart from other DNS step failures, through
// the step error's code.
func TestNoZoneError(t *testing.T) {
	err := fail(store.CodeDNS, "no CP4 DNS zone found for %s: %w", "c-tunes.be", errNoZone)
	if !errors.Is(err, errNoZone) || codeOf(err, "") != store.CodeDNS {
		t.Errorf("%v: not recognised as a missing zone", err)
	}
	if errors.Is(fail(store.CodeDNS, "CP4 GET /domains: HTTP 401"), errNoZone) {
		t.Error("an API error counted as a missing zone")
	}
}

// A name without a certificate is tried again every half hour for a week,
// and its follow-up goes once it has one.
func TestHTTPSRetry(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var r store.Report
	if httpsDue(r, now) {
		t.Error("nothing missing, yet due")
	}
	r.SetNoHTTPS("mail.x.be", true, now)
	r.SetNoHTTPS("x.be", true, now)
	r.AddFollowUp("No certificate for x.be yet (request failed): …")
	r.AddFollowUp("Something else")
	tried := now
	r.HTTPSTriedAt = &tried
	if httpsDue(r, now.Add(10*time.Minute)) || !httpsDue(r, now.Add(httpsRetryEvery)) {
		t.Error("retry cadence wrong")
	}
	if httpsDue(r, now.Add(httpsRetryFor+time.Hour)) {
		t.Error("still retried after a week")
	}
	r.SetNoHTTPS("x.be", false, now)
	if len(r.NoHTTPS) != 1 || r.NoHTTPS[0] != "mail.x.be" || len(r.FollowUps) != 1 || r.HTTPSSince == nil {
		t.Errorf("after x.be got one: %+v", r)
	}
	r.SetNoHTTPS("mail.x.be", false, now)
	if len(r.NoHTTPS) != 0 || r.HTTPSSince != nil || httpsDue(r, now.Add(time.Hour)) {
		t.Errorf("all done: %+v", r)
	}
}

func TestAdoptLegacyNoHTTPS(t *testing.T) {
	now := time.Now()
	r := store.Report{FollowUps: []string{
		"No certificate for elspazmany.be, www.elspazmany.be (certificate 54490 was not issued within 5 minutes): visitors get a certificate warning. Request one in CP4 (SSL/TLS) and assign it to the URL.",
		"Cron job left out",
	}}
	adoptLegacyNoHTTPS(&r, now)
	if len(r.NoHTTPS) != 2 || r.NoHTTPS[1] != "www.elspazmany.be" || len(r.FollowUps) != 1 || !httpsDue(r, now) {
		t.Errorf("%+v", r)
	}
}

func TestLicenseeFrom(t *testing.T) {
	l := licenseeFrom(store.ClientContact{FirstName: "Jan", LastName: "Peeters", Email: "jan@x.be", Phone: "+32.471234567",
		Address: "Kerkstraat 12b", Zip: "2000", Town: "Antwerpen", Country: "be", VAT: "BE 0123 456 789"})
	if l.Street != "Kerkstraat" || l.HouseNumber != "12b" || l.OrganisationName != "Jan Peeters" || l.Country != "BE" || l.TaxNumber != "BE0123456789" {
		t.Errorf("%+v", l)
	}
	l = licenseeFrom(store.ClientContact{FirstName: "Jan", Company: "Peeters BV", Address: "Grote Markt"})
	if l.Street != "Grote Markt" || l.HouseNumber != "" || l.OrganisationName != "Peeters BV" || l.LastName != "Jan" {
		t.Errorf("%+v", l)
	}
}
