package source

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// TestLiveInventory reads a real account, read-only. Opt-in:
//
//	SOURCE_LIVE_HOST=web2.hostedby.eu SOURCE_LIVE_PORT=2234 SOURCE_LIVE_SSH_USER=tom SOURCE_LIVE_KEY=~/.ssh/key \
//	SOURCE_LIVE_KNOWN_HOSTS=state/known_hosts SOURCE_LIVE_USER=witsand SOURCE_LIVE_DOMAIN=witsand.be go test ./internal/source -run LiveInventory -v
func TestLiveInventory(t *testing.T) {
	host := os.Getenv("SOURCE_LIVE_HOST")
	if host == "" {
		t.Skip("SOURCE_LIVE_HOST not set")
	}
	port, _ := strconv.Atoi(os.Getenv("SOURCE_LIVE_PORT"))
	h := remote.Host{Addr: host, Port: port, User: os.Getenv("SOURCE_LIVE_SSH_USER"), KeyFile: os.Getenv("SOURCE_LIVE_KEY"),
		KnownHosts: os.Getenv("SOURCE_LIVE_KNOWN_HOSTS"), Sudo: true}
	user, domain := os.Getenv("SOURCE_LIVE_USER"), os.Getenv("SOURCE_LIVE_DOMAIN")
	acct, err := Inspect(context.Background(), h, user, domain)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := ReadInventory(context.Background(), h, user)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("home %s, %d MB, docroot %s", inv.Home, inv.HomeSizeMB, acct.Docroot)
	for _, d := range inv.Domains {
		t.Logf("domain %-28s %-6s %s (%s)", d.Name, d.Type, d.Docroot, d.IP)
	}
	sites, skipped := PlanSites(inv.Domains, inv.Home, domain, acct.Docroot)
	for _, s := range sites {
		t.Logf("site %-20s main=%v %v", s.Dir, s.Main, s.Domains)
	}
	t.Logf("skipped %v; crons %v (skipped %v); ftp %v; redirects %v; php options %v; extensions %v",
		skipped, inv.Crons, inv.CronSkipped, inv.FTPUsers, inv.Redirects, inv.PHPOptions, inv.PHPExtensions)
}
