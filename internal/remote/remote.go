// Package remote runs commands on servers with the system's ssh and rsync,
// key-based and non-interactive. Host keys are pinned on first contact in
// the state directory's known_hosts.
package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Host is a server and the login to use on it.
type Host struct {
	Addr       string // hostname or IP
	Port       int
	User       string
	KeyFile    string
	KnownHosts string
	// Sudo wraps every remote command in `sudo -n -H sh -c '…'` and runs
	// rsync's remote side under sudo. -n fails at once instead of asking
	// for a password; -H gives root's HOME, where cPanel keeps
	// /root/.my.cnf for mysqldump.
	Sudo bool
}

func (h Host) String() string { return h.User + "@" + h.Addr }

// sshOpts are the options shared by ssh and rsync -e.
func (h Host) sshOpts() []string {
	port := h.Port
	if port == 0 {
		port = 22
	}
	o := []string{
		"-p", strconv.Itoa(port),
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=20",
		"-o", "ServerAliveInterval=30",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "LogLevel=ERROR",
	}
	if h.KnownHosts != "" {
		o = append(o, "-o", "UserKnownHostsFile="+h.KnownHosts)
	}
	if h.KeyFile != "" {
		o = append(o, "-i", h.KeyFile, "-o", "IdentitiesOnly=yes")
	}
	return o
}

func (h Host) command(ctx context.Context, remoteCmd string) *exec.Cmd {
	if h.Sudo {
		remoteCmd = "sudo -n -H sh -c " + Quote(remoteCmd)
	}
	args := append(h.sshOpts(), h.User+"@"+h.Addr, remoteCmd)
	return exec.CommandContext(ctx, "ssh", args...)
}

// Run runs a shell command on the host and returns its stdout. A non-zero
// exit is an error carrying stderr.
func (h Host) Run(ctx context.Context, remoteCmd string) (string, error) {
	return h.RunInput(ctx, remoteCmd, nil)
}

// RunInput is Run with stdin fed from r.
func (h Host) RunInput(ctx context.Context, remoteCmd string, r io.Reader) (string, error) {
	cmd := h.command(ctx, remoteCmd)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &out, &errb, r
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("ssh %s: %w: %s", h, err, tail(errb.String(), 2000))
	}
	return out.String(), nil
}

// Pipe streams the stdout of srcCmd on src into the stdin of dstCmd on dst,
// without storing it locally. Both must exit 0.
func Pipe(ctx context.Context, src Host, srcCmd string, dst Host, dstCmd string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srcErr, srcMsg, dstErr, dstMsg, err := pipeCmds(src.command(ctx, srcCmd), dst.command(ctx, dstCmd))
	switch {
	case err != nil:
		return err
	case dstErr != nil && srcErr != nil:
		// Usually the target failed first and the source then lost its
		// reader: the target's message is the cause.
		return fmt.Errorf("target %s: %w: %s (source %s: %v: %s)", dst, dstErr, dstMsg, src, srcErr, srcMsg)
	case dstErr != nil:
		return fmt.Errorf("target %s: %w: %s", dst, dstErr, dstMsg)
	case srcErr != nil:
		return fmt.Errorf("source %s: %w: %s", src, srcErr, srcMsg)
	}
	return nil
}

// pipeCmds runs from with its stdout connected to to's stdin and waits for
// both. The pipe is handed to the two processes and closed here: when the
// reader exits early (a failed import), the writer gets a broken pipe and
// stops, instead of waiting forever on a pipe this process still holds
// open. It returns each side's exit error and the end of its stderr.
func pipeCmds(from, to *exec.Cmd) (fromErr error, fromMsg string, toErr error, toMsg string, err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, "", nil, "", err
	}
	var fromStderr, toStderr, toOut bytes.Buffer
	from.Stdout, from.Stderr = w, &fromStderr
	to.Stdin, to.Stdout, to.Stderr = r, &toOut, &toStderr
	if err := to.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, "", nil, "", err
	}
	r.Close()
	if err := from.Start(); err != nil {
		w.Close() // the reader sees the end of its input and exits
		_ = to.Wait()
		return nil, "", nil, "", err
	}
	w.Close()
	toDone := make(chan error, 1)
	go func() { toDone <- to.Wait() }()
	fromErr = from.Wait()
	toErr = <-toDone
	return fromErr, tail(fromStderr.String(), 2000), toErr, strings.TrimSpace(tail(toStderr.String(), 2000) + " " + tail(toOut.String(), 500)), nil
}

// Rsync copies src to dst, where either side is "host:path" built with
// Remote, or a local path. Only one side may be remote (rsync's own rule);
// the host's SSH options are used for it.
func Rsync(ctx context.Context, h Host, src, dst string, extra ...string) (string, error) {
	e := "ssh " + strings.Join(quoteAll(h.sshOpts()), " ")
	args := append([]string{"-a", "--delete", "--partial", "--numeric-ids", "--no-owner", "--no-group", "--stats", "-e", e}, extra...)
	if h.Sudo {
		args = append(args, "--rsync-path=sudo -n -H rsync")
	}
	args = append(args, src, dst)
	cmd := exec.CommandContext(ctx, "rsync", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("rsync %s → %s: %w: %s", src, dst, err, tail(errb.String(), 2000))
	}
	return out.String(), nil
}

// Remote is "user@host:path" for rsync.
func (h Host) Remote(path string) string { return h.User + "@" + h.Addr + ":" + path }

// Quote single-quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func quoteAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		if strings.ContainsAny(s, " '\"\\$") {
			out[i] = Quote(s)
		} else {
			out[i] = s
		}
	}
	return out
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
