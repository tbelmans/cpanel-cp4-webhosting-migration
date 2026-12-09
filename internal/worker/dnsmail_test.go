package worker

import (
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/store"
)

func TestDNSReminderDue(t *testing.T) {
	sent := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	at := func(d time.Duration) *time.Time { v := sent.Add(d); return &v }
	for _, c := range []struct {
		name      string
		reminders int
		last      *time.Time
		after     time.Duration
		want      bool
	}{
		{"before the first", 0, nil, 2 * day, false},
		{"first", 0, nil, 3 * day, true},
		{"second too early", 1, at(3 * day), 6 * day, false},
		{"second", 1, at(3 * day), 7 * day, true},
		{"third", 2, at(7 * day), 14 * day, true},
		{"all sent", 3, at(14 * day), 60 * day, false},
		// Mailed weeks ago: the reminders do not all go at once.
		{"long wait, first", 0, nil, 30 * day, true},
		{"long wait, right after the first", 1, at(30 * day), 30*day + 10*time.Minute, false},
		{"long wait, three days later", 1, at(30 * day), 33 * day, true},
	} {
		job := &store.Job{DNSEmailSentAt: &sent, DNSReminders: c.reminders, DNSReminderAt: c.last}
		if got := dnsReminderDue(job, sent.Add(c.after)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if dnsReminderDue(&store.Job{}, sent) {
		t.Error("never mailed: no reminder")
	}
}

func TestDNSMailable(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		job  store.Job
		want bool
	}{
		{store.Job{IsXeniusNS: &no, TargetServerIP: "185.3.217.53"}, true},
		{store.Job{IsXeniusNS: &yes, TargetServerIP: "185.3.217.53"}, false}, // Xenius DNS without a CP4 zone: no customer mail
		{store.Job{TargetServerIP: "185.3.217.53"}, false},                    // nameservers not checked yet
		{store.Job{IsXeniusNS: &no}, false},
	} {
		if got := DNSMailable(&c.job) == nil; got != c.want {
			t.Errorf("%+v: %v", c.job, got)
		}
	}
}
