package remote

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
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

// A reader that fails before it has read everything must not leave the
// writer, and with it the caller, waiting forever.
func TestPipeCmdsReaderExitsEarly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	from := exec.CommandContext(ctx, "sh", "-c", "head -c 5000000 /dev/zero")
	to := exec.CommandContext(ctx, "sh", "-c", "echo 'ERROR 1045 (28000): Access denied' >&2; exit 1")
	start := time.Now()
	_, _, toErr, toMsg, err := pipeCmds(from, to)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s: the writer was left waiting", time.Since(start))
	}
	if toErr == nil || !strings.Contains(toMsg, "Access denied") {
		t.Errorf("reader error = %v, message %q", toErr, toMsg)
	}
}

func TestPipeCmdsPassesData(t *testing.T) {
	from := exec.Command("sh", "-c", "head -c 3000000 /dev/zero")
	to := exec.Command("sh", "-c", "test $(wc -c) -eq 3000000")
	fromErr, _, toErr, toMsg, err := pipeCmds(from, to)
	if err != nil || fromErr != nil || toErr != nil {
		t.Errorf("err %v, writer %v, reader %v (%s)", err, fromErr, toErr, toMsg)
	}
}
