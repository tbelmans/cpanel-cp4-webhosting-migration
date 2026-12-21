package worker

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/store"
)

func TestMissingMX(t *testing.T) {
	want := []config.MXHost{{Host: "smtp1.xenius.be", Priority: 10}, {Host: "smtp2.xenius.be", Priority: 20}}
	old := []*net.MX{{Host: "nederpoort.be.", Pref: 0}}
	if got := missingMX(old, want); got != "smtp1.xenius.be" {
		t.Fatalf("old zone: %q", got)
	}
	half := []*net.MX{{Host: "SMTP1.xenius.be.", Pref: 10}}
	if got := missingMX(half, want); got != "smtp2.xenius.be" {
		t.Fatalf("half: %q", got)
	}
	served := []*net.MX{{Host: "smtp2.xenius.be.", Pref: 20}, {Host: "smtp1.xenius.be.", Pref: 10}}
	if got := missingMX(served, want); got != "" {
		t.Fatalf("served: %q", got)
	}
}

func TestSwitchGapConfig(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 2 * time.Minute, "5m": 5 * time.Minute, "0": 0, "nonsense": 2 * time.Minute, "-1m": 2 * time.Minute} {
		if got := (config.MailDNS{SwitchGap: in}).Gap(); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

func TestRouteGrace(t *testing.T) {
	sw := &store.MailSwitch{}
	if g := routeGrace(sw); g != minRouteGrace {
		t.Fatalf("no snapshot: %s", g)
	}
	sw.Snapshot = []byte(`[{"type":"MX","name":"","content":"mail.x.be.","priority":0,"ttl":14400},{"type":"A","name":"mail","content":"1.2.3.4","ttl":86400}]`)
	if g := routeGrace(sw); g != 4*time.Hour {
		t.Fatalf("cPanel snapshot: %s", g)
	}
}

func TestNSUnreachable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&net.DNSError{Err: "i/o timeout", Name: "x.be", IsTimeout: true}, true},
		{errors.New("lookup x.be on 127.0.0.53:53: read udp 185.59.17.33:36712->185.59.17.215:53: i/o timeout"), true},
		{errors.New("dial tcp 185.59.17.215:53: connect: no route to host (host unreachable)"), true},
		{&net.DNSError{Err: "no such host", Name: "x.be", IsNotFound: true}, false},
		{errors.New("server misbehaving"), false},
	} {
		if got := nsUnreachable(c.err); got != c.want {
			t.Errorf("%v: got %v, want %v", c.err, got, c.want)
		}
	}
}
