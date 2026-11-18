package verify

import (
	"context"
	"net"
	"os"
	"testing"
	"time"
)

// TestLiveSelfCompare fetches a real site twice, once through its own IP
// pinned like a CP4 target: the score must be (close to) 1. Opt-in:
//
//	VERIFY_LIVE_DOMAIN=example.com go test ./internal/verify -run Live -v
//
// With VERIFY_LIVE_TARGET_IP the domain is compared with its copy on that
// server, as the VERIFY step does.
func TestLiveSelfCompare(t *testing.T) {
	domain := os.Getenv("VERIFY_LIVE_DOMAIN")
	if domain == "" {
		t.Skip("VERIFY_LIVE_DOMAIN not set")
	}
	ips, err := net.LookupIP(domain)
	if err != nil || len(ips) == 0 {
		t.Fatalf("resolve %s: %v", domain, err)
	}
	ip := os.Getenv("VERIFY_LIVE_TARGET_IP") // a migrated copy; default: the site itself
	for _, a := range ips {
		if ip != "" {
			break
		}
		if a.To4() != nil {
			ip = a.String()
			break
		}
	}
	r, err := Compare(context.Background(), Options{Domain: domain, TargetIP: ip, Threshold: 0.95, Timeout: 30 * time.Second, Pages: 8, Assets: 40})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s; notes %v", r.Summary(), r.Notes)
	for _, p := range r.Pages {
		t.Logf("  %s %d/%d %.3f %s", p.Path, p.SourceStatus, p.TargetStatus, p.Score, p.Note)
	}
	if !r.Passed {
		t.Fatalf("self-compare did not pass:\n%s", r.DiffPreview)
	}
}
