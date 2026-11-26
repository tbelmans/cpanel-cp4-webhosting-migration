package supportpal_test

import (
	"context"
	"os"
	"testing"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/supportpal"
)

// TestLiveCreateTicket opens a real ticket in the help desk of the config
// file named by SUPPORTPAL_LIVE_CONFIG, for the address in
// SUPPORTPAL_LIVE_EMAIL (default: migration.smtp.redirect_to), with the DNS
// instructions mail of a made-up account as its text.
func TestLiveCreateTicket(t *testing.T) {
	path := os.Getenv("SUPPORTPAL_LIVE_CONFIG")
	if path == "" {
		t.Skip("SUPPORTPAL_LIVE_CONFIG not set")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	to := os.Getenv("SUPPORTPAL_LIVE_EMAIL")
	if to == "" {
		to = cfg.Migration.SMTP.RedirectTo
	}
	if to == "" {
		t.Fatal("set SUPPORTPAL_LIVE_EMAIL or migration.smtp.redirect_to")
	}
	m, err := mail.DNSChange{
		To: "klant@example.be", ClientName: "Test Klant", Domain: "example.be",
		Nameservers: []string{"ns1.example.net", "ns2.example.net"}, TargetIP: "192.0.2.10", Language: "nl",
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	tk, err := supportpal.CreateTicket(context.Background(), cfg.Migration.Support, supportpal.Ticket{
		UserEmail: to, Subject: "[TEST → klant@example.be] " + m.Subject, Text: m.Text,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ticket #%s (id %d) opened for %s", tk.Number, tk.ID, to)
}
