package remote

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestSudoWrapsCommand(t *testing.T) {
	h := Host{Addr: "web2.example", User: "tom", Sudo: true}
	cmd := h.command(context.Background(), "whmapi1 --output=json version")
	last := cmd.Args[len(cmd.Args)-1]
	if last != `sudo -n -H sh -c 'whmapi1 --output=json version'` {
		t.Fatalf("remote command = %q", last)
	}
	h.Sudo = false
	if last := h.command(context.Background(), "true").Args; last[len(last)-1] != "true" {
		t.Fatalf("unwrapped command = %q", last[len(last)-1])
	}
}

// The wrapped command must run exactly like the original: the remote shell
// sees `sh -c '<cmd>'`, so quotes and backticks inside cmd have to survive.
// Checked with a local shell standing in for ssh, and `env` for sudo.
func TestSudoQuotingRoundTrip(t *testing.T) {
	inner := "printf '%s\\n' 'DEFINER=`root`@`localhost` VIEW' | sed -E 's/DEFINER=`[^`]+`@`[^`]+`//g'"
	h := Host{Sudo: true}
	wrapped := h.command(context.Background(), inner).Args
	remoteCmd := strings.Replace(wrapped[len(wrapped)-1], "sudo -n -H ", "env ", 1)

	want, err := exec.Command("sh", "-c", inner).Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command("sh", "-c", remoteCmd).Output()
	if err != nil {
		t.Fatalf("%s: %v", remoteCmd, err)
	}
	if string(got) != string(want) || strings.Contains(string(got), "DEFINER") {
		t.Fatalf("got %q, want %q", got, want)
	}
}
