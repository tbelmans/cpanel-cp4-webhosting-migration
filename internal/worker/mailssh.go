package worker

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/remote"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// The mail copy runs on the cPanel servers and logs in on the CP4 mail
// servers with the mail key kept on the cPanel servers. Whether that works
// is checked for every cPanel server and every mail server its accounts'
// mailboxes are on: when mailboxes are created there, before each copy,
// and on request. A failed check is shown on the Mail page with what to do
// (usually: add the public key to that mail server).

// mailServer is how the cPanel servers log in on a CP4 mail server:
// migration.mail_target, through its jump host.
func (w *Worker) mailServer(host string) source.MailServer {
	mt := w.cfg.Migration.MailTarget
	return source.MailServer{Host: host, Port: mt.Port, Login: mt.User, Key: mt.PrivateKey, Sudo: mt.Sudo,
		Jump: mt.JumpHost, JumpPort: mt.JumpPort, JumpLogin: mt.JumpUser}
}

// cpanelHost is the login on a configured cPanel server.
func (w *Worker) cpanelHost(name string) (remote.Host, bool) {
	s, ok := w.cfg.Migration.CPanelServers[name]
	if !ok {
		return remote.Host{}, false
	}
	return remote.Host{Addr: s.Host, Port: s.Port, User: s.User, KeyFile: s.PrivateKey, KnownHosts: w.knownHosts(), Sudo: s.Sudo}, true
}

// checkMailSSH tests whether the cPanel server (logged in as src) can log
// in on the mail server with the mail key and copy there, stores the
// result and returns it.
func (w *Worker) checkMailSSH(ctx context.Context, server string, src remote.Host, host string) store.MailSSH {
	mt := w.cfg.Migration.MailTarget
	ms := w.mailServer(host)
	base := path.Dir(mt.MailboxPath("x"))
	c := store.MailSSH{Server: server, MailHost: host, CheckedAt: time.Now()}
	cmd, err := source.MailSSHCheckCommand(ms, base)
	if err == nil {
		var out string
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		out, err = src.Run(cctx, cmd)
		cancel()
		if err == nil {
			problem, detail := source.ParseMailSSHCheck(out)
			c.OK, c.Problem = problem == "", problem
			c.Message = mailSSHMessage(problem, detail, server, host, ms, base)
		}
	}
	if err != nil {
		c.Problem, c.Message = source.SSHOther, fmt.Sprintf("Could not test the login of %s on %s: %v", server, host, err)
	}
	if err := w.st.SetMailSSH(c); err != nil {
		c.Message += fmt.Sprintf(" (not stored: %v)", err)
	}
	return c
}

// mailSSHMessage says what a check found, for a person, with what to do.
func mailSSHMessage(problem, detail, server, host string, ms source.MailServer, base string) string {
	switch problem {
	case "":
		return fmt.Sprintf("%s logs in on %s as %s with %s.", server, host, ms.Login, ms.Key)
	case source.SSHNoKey:
		return fmt.Sprintf("There is no mail key at %s on %s: put the private key there (readable by root).", ms.Key, server)
	case source.SSHDenied:
		if ms.Jump != "" && strings.Contains(detail, ms.Jump) {
			return fmt.Sprintf("%s cannot log in on the jump host %s as %s with %s: add the SSH key (the public half of %s) there, for %s.",
				server, ms.Jump, ms.JumpLogin, ms.Key, ms.Key, ms.JumpLogin)
		}
		via := ""
		if ms.Jump != "" {
			via = " (through " + ms.Jump + ")"
		}
		return fmt.Sprintf("%s cannot log in on %s%s as %s with %s: add the SSH key (the public half of %s) to the CP4 mail server %s, for %s.",
			server, host, via, ms.Login, ms.Key, ms.Key, host, ms.Login)
	case source.SSHUnreachable:
		if ms.Jump != "" && strings.Contains(detail, ms.Jump) {
			return fmt.Sprintf("%s cannot reach the jump host %s on port %d (%s): allow SSH from %s there.", server, ms.Jump, ms.JumpPort, detail, server)
		}
		if ms.Jump != "" {
			return fmt.Sprintf("%s cannot reach %s through %s (%s): the jump host must reach that mail server on port %d.", server, host, ms.Jump, detail, ms.Port)
		}
		return fmt.Sprintf("%s cannot reach %s on port %d (%s): allow SSH from %s to that mail server.", server, host, ms.Port, detail, server)
	case source.SSHHostKey:
		return fmt.Sprintf("%s's host key is not the one %s pinned in ~/.ssh/cpmigrate_mail_known_hosts. If the mail server was reinstalled, remove its line there.", host, server)
	case source.SSHNoRsync:
		return fmt.Sprintf("%s logs in on %s, but rsync is not installed there.", server, host)
	case source.SSHNoBase:
		return fmt.Sprintf("%s logs in on %s, but %s does not exist there.", server, host, base)
	}
	return fmt.Sprintf("The login of %s on %s failed: %s", server, host, detail)
}

// CheckMailSSH tests every cPanel server's login on the mail servers its
// accounts' mailboxes are on (one cPanel server, or all with "") and
// returns the results.
func (w *Worker) CheckMailSSH(ctx context.Context, server string) ([]store.MailSSH, error) {
	pairs, err := w.st.MailSSHPairs(server)
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		src, ok := w.cpanelHost(p.Server)
		if !ok {
			continue
		}
		w.checkMailSSH(ctx, p.Server, src, p.MailHost)
	}
	return w.st.MailSSHPairs(server)
}
