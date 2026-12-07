package source

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// The mail copy (part 2) and its check (part 3). Both run on the cPanel
// server, as root: the copy pushes a mailbox's Maildir with rsync straight
// to the mail server CP4 put the mailbox on, logging in there with the mail
// key kept on the cPanel servers; the check counts the messages per folder
// on both sides. Nothing passes through the migration host.

// MailServer is how a cPanel server logs in on a CP4 mail server.
type MailServer struct {
	Host  string // the mail server
	Port  int
	Login string // the login on the mail server
	Key   string // the private key, on the cPanel server
	Sudo  bool   // commands on the mail server run through sudo -n
	// Jump is a host the connection goes through (ssh -W), for mail servers
	// on a private network; "" connects directly. The same key logs in on
	// it, as JumpLogin.
	Jump      string
	JumpPort  int
	JumpLogin string
}

// MailCopy says what to copy where.
type MailCopy struct {
	User, Domain, Local string // the cPanel account and the mailbox
	MailServer
	Dest        string // the mailbox's Maildir on the mail server
	Owner       string // "user:group" for the copied files; "" leaves them to Login
	BWLimitKBps int
}

var (
	validLogin = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	validDest  = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	validOwner = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}(:[a-z_][a-z0-9_-]{0,31})?$`)
)

// Check refuses values that should not reach a command line.
func (m MailServer) Check() error {
	switch {
	case !ValidDomain(m.Host):
		return fmt.Errorf("invalid mail server name %q", m.Host)
	case !validLogin.MatchString(m.Login):
		return fmt.Errorf("invalid mail server login %q", m.Login)
	case !validDest.MatchString(m.Key) || strings.Contains(m.Key, ".."):
		return fmt.Errorf("invalid key path %q", m.Key)
	case m.Port <= 0 || m.Port > 65535:
		return fmt.Errorf("invalid port %d", m.Port)
	case m.Jump != "" && (!ValidDomain(m.Jump) || !validLogin.MatchString(m.JumpLogin) || m.JumpPort <= 0 || m.JumpPort > 65535):
		return fmt.Errorf("invalid jump host %s@%s:%d", m.JumpLogin, m.Jump, m.JumpPort)
	}
	return nil
}

// Check refuses values that should not reach a command line.
func (c MailCopy) Check() error {
	switch {
	case !ValidUser(c.User):
		return fmt.Errorf("invalid cPanel user %q", c.User)
	case !ValidDomain(c.Domain):
		return fmt.Errorf("invalid mail domain %q", c.Domain)
	case !MailboxNameOK(c.Local):
		return fmt.Errorf("invalid mailbox name %q", c.Local)
	case !validDest.MatchString(c.Dest) || strings.Contains(c.Dest, ".."):
		return fmt.Errorf("invalid Maildir path %q", c.Dest)
	case c.Owner != "" && !validOwner.MatchString(c.Owner):
		return fmt.Errorf("invalid owner %q", c.Owner)
	}
	return c.MailServer.Check()
}

// mailKnownHosts is where the cPanel server pins the host keys of the
// mail servers and the jump host, apart from its own known_hosts. ssh
// expands the ~ itself, also inside the ProxyCommand.
const mailKnownHosts = "~/.ssh/cpmigrate_mail_known_hosts"

// sshOpts are the options of every ssh to a mail server or jump host:
// the mail key only, no questions, host keys pinned on first contact.
func (m MailServer) sshOpts() string {
	return "-i " + m.Key + " -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=20 -o ServerAliveInterval=30 -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=" + mailKnownHosts
}

// ssh is the ssh command line for the mail server. Through a jump host it
// carries a ProxyCommand with the same key: with ProxyJump, ssh would not
// use the -i key for the jump. The values are checked by Check (no spaces
// or quotes), so the single quotes hold.
func (m MailServer) ssh() string {
	s := "ssh " + m.sshOpts() + fmt.Sprintf(" -p %d", m.Port)
	if m.Jump != "" {
		s += fmt.Sprintf(" -o 'ProxyCommand=ssh %s -p %d -W %%h:%%p %s@%s'", m.sshOpts(), m.JumpPort, m.JumpLogin, m.Jump)
	}
	return s
}

const sshSetup = `mkdir -p "$HOME/.ssh" && chmod 700 "$HOME/.ssh"
`

// maildirGuard runs as root in a folder the customer controls ($src under
// $home, for account $u), so it does not trust the path: it changes into
// it, then checks where it really is (inside the account's own mail
// folder) and who owns it (the account). Everything after it works on the
// current directory ("."), which a symlink swapped in later cannot move.
const maildirGuard = `if [ -z "$home" ] || [ ! -d "$src" ]; then echo "no Maildir at $src" >&2; exit 3; fi
rhome=$(cd -P "$home" && pwd) || exit 3
cd -P "$src" || exit 3
here=$(pwd)
case "$here/" in "$rhome/mail/"*) ;; *) echo "the Maildir $src leads outside the account's mail folder: refused" >&2; exit 3 ;; esac
if [ "$(stat -c %U .)" != "$u" ]; then echo "the Maildir $src is not the account's own: refused" >&2; exit 3; fi
`

// source is the shell lines that find the mailbox's Maildir on cPanel and
// change into it (maildirGuard).
func (c MailCopy) source() string {
	return `u=` + remote.Quote(c.User) + `
home=$(getent passwd "$u" | cut -d: -f6)
src="$home/mail/"` + remote.Quote(c.Domain) + `"/"` + remote.Quote(c.Local) + `"/"
` + maildirGuard + sshSetup
}

// rsyncSafe keeps what the customer can put in a Maildir from reaching the
// mail server as anything but plain files and folders: no symlinks (the
// mail server's Dovecot would follow them), no devices or special files.
var rsyncSafe = []string{"--no-links", "--no-devices", "--no-specials"}

// excluded are Dovecot's caches and quota file: the mail server builds its
// own. dovecot-uidlist, dovecot-uidvalidity*, dovecot-keywords and
// subscriptions are copied, so mail apps keep their UIDs and flags and do
// not download everything again.
//
// The handover message (MailDeliverCommand) exists only on the mail
// server: it is excluded too, so a mirror copy does not delete it.
var mailCopyExcludes = []string{"dovecot.index*", "dovecot.list.index*", "maildirsize", "dovecot-acl-list", "*" + HandoverMarker + "-*"}

// MailCopyCommand copies one mailbox. rsync is incremental and deletes
// on the mail server what is gone on cPanel, so it can run again until the
// switch. A message that disappears during the copy (rsync exit 24) is not
// an error: the mailbox is in use.
func MailCopyCommand(c MailCopy) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	// The mail server's Dovecot reads the Maildir as its own user: the
	// files get its owner (Owner) and private modes, as CP4 makes them.
	args := append([]string{"rsync", "-a", "--delete", "--partial", "--stats", "--chmod=D700,F600"}, rsyncSafe...)
	for _, e := range mailCopyExcludes {
		args = append(args, "--exclude="+remote.Quote(e))
	}
	if c.BWLimitKBps > 0 {
		args = append(args, "--bwlimit="+strconv.Itoa(c.BWLimitKBps))
	}
	if c.Owner != "" {
		args = append(args, "--chown="+remote.Quote(c.Owner))
	} else {
		args = append(args, "--no-owner", "--no-group")
	}
	if c.Sudo {
		args = append(args, `--rsync-path='sudo -n rsync'`)
	}
	args = append(args, `-e "`+c.ssh()+`"`, "./", remote.Quote(c.Login+"@"+c.Host+":"+strings.TrimSuffix(c.Dest, "/")+"/"))
	return c.source() + `slow=""
if command -v ionice >/dev/null 2>&1; then slow="ionice -c3"; fi
nice -n 10 $slow ` + strings.Join(args, " ") + `
rc=$?
if [ "$rc" -eq 24 ]; then rc=0; fi
exit "$rc"
`, nil
}

// countFolders prints one line per Maildir folder of the current
// directory: the folder ("." for the inbox), the number of messages and
// their bytes. The handover message is not counted: it exists only on the
// mail server.
const countFolders = `for d in . .[!.]* ..?*; do
  [ -d "$d/cur" ] || [ -d "$d/new" ] || continue
  find "$d/cur" "$d/new" -maxdepth 1 -type f ! -name '*` + HandoverMarker + `-*' -printf '%s\n' 2>/dev/null | awk -v d="$d" '{n++; s+=$1} END {printf "%s\t%d\t%d\n", d, n, s}'
done
`

// countScript counts the folders of the Maildir dir. A missing dir gives
// "#missing".
func countScript(dir string) string {
	return `cd ` + remote.Quote(dir) + ` 2>/dev/null || { echo "#missing"; exit 0; }
` + countFolders
}

// MailCountCommand counts the messages per folder of one mailbox on cPanel
// ("#source") and on the mail server ("#target"). It only reads.
func MailCountCommand(c MailCopy) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	target := "sh -c " + remote.Quote(countScript(c.Dest))
	if c.Sudo {
		target = "sudo -n " + target
	}
	return c.source() + `echo "#source"
` + countFolders + `echo "#target"
` + c.ssh() + ` ` + remote.Quote(c.Login+"@"+c.Host) + ` ` + remote.Quote(target) + `
`, nil
}

// FolderCount is the messages of one Maildir folder.
type FolderCount struct {
	Messages int
	Bytes    int64
}

// MailCount is a mailbox's folders on both sides.
type MailCount struct {
	Source, Target map[string]FolderCount
	// TargetMissing: the Maildir does not exist on the mail server.
	TargetMissing bool
}

// ParseMailCount reads the output of MailCountCommand.
func ParseMailCount(out string) (MailCount, error) {
	mc := MailCount{Source: map[string]FolderCount{}, Target: map[string]FolderCount{}}
	side := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch line {
		case "#source", "#target":
			side = line
			continue
		case "#missing":
			if side == "#target" {
				mc.TargetMissing = true
			}
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 3 || side == "" {
			continue
		}
		n, err1 := strconv.Atoi(f[1])
		b, err2 := strconv.ParseInt(f[2], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		folder := strings.TrimPrefix(f[0], "./")
		if side == "#source" {
			mc.Source[folder] = FolderCount{n, b}
		} else {
			mc.Target[folder] = FolderCount{n, b}
		}
	}
	if side != "#target" {
		return mc, fmt.Errorf("the count did not reach the mail server")
	}
	return mc, nil
}

// Totals adds up one side.
func Totals(m map[string]FolderCount) (messages int, bytes int64) {
	for _, f := range m {
		messages += f.Messages
		bytes += f.Bytes
	}
	return messages, bytes
}

// FolderName is how a Maildir folder is shown: "INBOX" for the inbox,
// "Sent" for ".Sent", "INBOX.Sent" stays as it is without its dot.
func FolderName(dir string) string {
	if dir == "." || dir == "" {
		return "INBOX"
	}
	return strings.TrimPrefix(dir, ".")
}

// Differences lists the folders whose message count differs, worst first.
func (m MailCount) Differences() []string {
	seen := map[string]bool{}
	type diff struct {
		name     string
		src, dst int
	}
	var ds []diff
	for _, side := range []map[string]FolderCount{m.Source, m.Target} {
		for dir := range side {
			if seen[dir] {
				continue
			}
			seen[dir] = true
			s, t := m.Source[dir].Messages, m.Target[dir].Messages
			if s != t {
				ds = append(ds, diff{FolderName(dir), s, t})
			}
		}
	}
	sort.Slice(ds, func(i, j int) bool {
		a, b := abs(ds[i].src-ds[i].dst), abs(ds[j].src-ds[j].dst)
		if a != b {
			return a > b
		}
		return ds[i].name < ds[j].name
	})
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, fmt.Sprintf("%s: %d on cPanel, %d on the mail server", d.name, d.src, d.dst))
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

var (
	reRsyncFiles = regexp.MustCompile(`Number of regular files transferred:\s*([\d,.]+)`)
	reRsyncBytes = regexp.MustCompile(`Total transferred file size:\s*([\d,.]+)`)
)

// ParseRsyncStats reads how many files and bytes rsync --stats sent.
func ParseRsyncStats(out string) (files int, bytes int64) {
	num := func(re *regexp.Regexp) int64 {
		m := re.FindStringSubmatch(out)
		if m == nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.NewReplacer(",", "", ".", "").Replace(m[1]), 10, 64)
		return n
	}
	return int(num(reRsyncFiles)), num(reRsyncBytes)
}

// MailSSHCheckCommand tests, on a cPanel server, whether it can log in on a
// mail server with the mail key, and whether the mail server has rsync and
// the directory the Maildirs go in (base). It only reads.
func MailSSHCheckCommand(m MailServer, base string) (string, error) {
	if err := m.Check(); err != nil {
		return "", err
	}
	if !validDest.MatchString(base) || strings.Contains(base, "..") {
		return "", fmt.Errorf("invalid directory %q", base)
	}
	probe := `echo cpmigrate-ok; test -d ` + remote.Quote(base) + ` && echo base-ok; command -v rsync >/dev/null 2>&1 && echo rsync-ok`
	if m.Sudo {
		probe = `echo cpmigrate-ok; sudo -n test -d ` + remote.Quote(base) + ` && echo base-ok; sudo -n rsync --version >/dev/null 2>&1 && echo rsync-ok`
	}
	return sshSetup + `if [ ! -r ` + remote.Quote(m.Key) + ` ]; then echo "#nokey"; exit 0; fi
out=$(` + m.ssh() + ` ` + remote.Quote(m.Login+"@"+m.Host) + ` ` + remote.Quote(probe) + ` 2>&1 </dev/null)
rc=$?
printf '#rc\t%s\n' "$rc"
printf '%s\n' "$out" | tail -n 8
`, nil
}

// Problems a mail server login can have.
const (
	SSHNoKey       = "nokey"       // no mail key on the cPanel server
	SSHDenied      = "denied"      // the mail server does not accept the key
	SSHUnreachable = "unreachable" // no connection on the port
	SSHHostKey     = "hostkey"     // the mail server's host key changed
	SSHNoRsync     = "norsync"     // logged in, but rsync is missing
	SSHNoBase      = "nobase"      // logged in, but the Maildir directory is missing
	SSHOther       = "other"
)

// ParseMailSSHCheck reads the output of MailSSHCheckCommand: "" when the
// login works and the mail server is ready, else a problem and the last
// line ssh printed.
func ParseMailSSHCheck(out string) (problem, detail string) {
	if strings.Contains(out, "#nokey") {
		return SSHNoKey, ""
	}
	rc := ""
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if v, ok := strings.CutPrefix(l, "#rc\t"); ok {
			rc = v
			continue
		}
		if l != "" {
			lines = append(lines, l)
		}
	}
	text := strings.Join(lines, "\n")
	last := ""
	if len(lines) > 0 {
		last = lines[len(lines)-1]
	}
	switch {
	case rc == "0" && strings.Contains(text, "cpmigrate-ok"):
		switch {
		case !strings.Contains(text, "rsync-ok"):
			return SSHNoRsync, ""
		case !strings.Contains(text, "base-ok"):
			return SSHNoBase, ""
		}
		return "", ""
	case strings.Contains(text, "Permission denied"):
		return SSHDenied, last
	case strings.Contains(text, "Host key verification failed"), strings.Contains(text, "REMOTE HOST IDENTIFICATION HAS CHANGED"):
		return SSHHostKey, last
	case strings.Contains(text, "timed out"), strings.Contains(text, "Connection refused"), strings.Contains(text, "No route to host"),
		strings.Contains(text, "Could not resolve hostname"), strings.Contains(text, "Network is unreachable"):
		return SSHUnreachable, last
	}
	if last == "" {
		last = "no answer"
	}
	return SSHOther, last
}

// MailCatchUpCommand copies, after the MX switch, the messages that arrived
// in the mailbox on cPanel since the last copy (since, Unix time) and are
// not on the mail server yet. From the switch on the mailbox lives on the
// mail server, so it never deletes or overwrites there, and never copies
// Dovecot's own files: the mail server numbers the new messages itself.
//
// A message is the same on both sides when its Maildir file name matches
// up to the flags (":2,…"): a message read or moved on the mail server is
// not copied again.
func MailCatchUpCommand(c MailCopy, since int64) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	if since <= 0 {
		return "", fmt.Errorf("a catch-up copy needs the time of the last copy")
	}
	list := "cd " + remote.Quote(c.Dest) + ` 2>/dev/null && find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f -printf '%f\n'`
	if c.Sudo {
		list = "sudo -n sh -c " + remote.Quote(list)
	} else {
		list = "sh -c " + remote.Quote(list)
	}
	rsync := append([]string{"rsync", "-a", "--files-from=\"$want\"", "--stats", "--chmod=D700,F600"}, rsyncSafe...)
	if c.BWLimitKBps > 0 {
		rsync = append(rsync, "--bwlimit="+strconv.Itoa(c.BWLimitKBps))
	}
	if c.Owner != "" {
		rsync = append(rsync, "--chown="+remote.Quote(c.Owner))
	} else {
		rsync = append(rsync, "--no-owner", "--no-group")
	}
	if c.Sudo {
		rsync = append(rsync, `--rsync-path='sudo -n rsync'`)
	}
	rsync = append(rsync, `-e "`+c.ssh()+`"`, "./", remote.Quote(c.Login+"@"+c.Host+":"+strings.TrimSuffix(c.Dest, "/")+"/"))
	return c.source() + `tmp=$(mktemp -d) || exit 4
trap 'rm -rf "$tmp"' EXIT
touch -d @` + strconv.FormatInt(since, 10) + ` "$tmp/since"
have="$tmp/have"; new="$tmp/new"; want="$tmp/want"
` + c.ssh() + ` ` + remote.Quote(c.Login+"@"+c.Host) + ` ` + remote.Quote(list) + ` > "$have" || { echo "cannot list the mailbox on the mail server" >&2; exit 4; }
find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f -newer "$tmp/since" -printf '%P\n' > "$new"
awk 'NR==FNR { b=$0; sub(/:2,.*$/, "", b); have[b]=1; next }
     { n=split($0, p, "/"); b=p[n]; sub(/:2,.*$/, "", b); if (!(b in have)) print }' "$have" "$new" > "$want"
printf '#new\t%s\n' "$(wc -l < "$want" | tr -d ' ')"
[ -s "$want" ] || exit 0
nice -n 10 ` + strings.Join(rsync, " ") + `
rc=$?
if [ "$rc" -eq 24 ]; then rc=0; fi
exit "$rc"
`, nil
}

// copyBackIn runs as the account (runuser), in the staging folder: it
// copies each fetched message ($want on stdin, paths relative to the
// Maildir) into the Maildir $1, never over an existing file. As the
// account, a symlink the customer put in their Maildir leads nowhere they
// could not write themselves.
const copyBackIn = `here=$1; n=0
while IFS= read -r f; do
  [ -f "$f" ] || continue
  d=${f%/*}
  [ -d "$here/$d" ] || mkdir -p "$here/$d" || exit 6
  [ -e "$here/$f" ] && continue
  cp -p "$f" "$here/$f" || exit 6
  n=$((n+1))
done
printf '#copied\t%s\n' "$n"
`

// copyBackPath is a Maildir message path as the copy back takes it: the
// inbox's or a folder's cur/ or new/ ("cur/x", ".Sent/cur/x"), nothing
// that could climb out of the Maildir.
const copyBackPath = `^(\.[^.\/][^\/]*\/)?(cur|new)\/[^\/]+$`

// MailCopyBackCommand copies back to cPanel the messages that arrived in a
// mailbox on the mail server and are not on cPanel, after the account's
// mail was reverted to cPanel. The mail server's copy stays as it is.
//
// It runs on the cPanel server as root, but root writes nothing in the
// customer's folder: rsync fetches the messages into a private staging
// folder, which is then given to the account, and the account copies them
// into its own Maildir (copyBackIn).
//
// since (Unix time; 0 for all) limits the mail server's list to files
// changed after it: the last mirror before the switch, when both sides
// were the same. A message is the same on both sides when its Maildir file
// name matches up to the flags (":2,…"), so one read or flagged on the mail
// server is not copied back again. Only messages are taken (cur/ and new/
// of the inbox and its folders), never Dovecot's own files or the handover
// message, which belongs to the mail server.
func MailCopyBackCommand(c MailCopy, since int64) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	if since < 0 {
		return "", fmt.Errorf("invalid time %d", since)
	}
	newer := ""
	if since > 0 {
		newer = " -newerct @" + strconv.FormatInt(since, 10)
	}
	list := "cd " + remote.Quote(c.Dest) + ` 2>/dev/null && find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f` + newer + ` ! -name '*` + HandoverMarker + `-*' -printf '%P\n'`
	if c.Sudo {
		list = "sudo -n sh -c " + remote.Quote(list)
	} else {
		list = "sh -c " + remote.Quote(list)
	}
	rsync := append([]string{"rsync", "-a", "--files-from=\"$want\"", "--stats", "--chmod=D700,F600", "--no-owner", "--no-group"}, rsyncSafe...)
	if c.BWLimitKBps > 0 {
		rsync = append(rsync, "--bwlimit="+strconv.Itoa(c.BWLimitKBps))
	}
	if c.Sudo {
		rsync = append(rsync, `--rsync-path='sudo -n rsync'`)
	}
	rsync = append(rsync, `-e "`+c.ssh()+`"`, remote.Quote(c.Login+"@"+c.Host+":"+strings.TrimSuffix(c.Dest, "/")+"/"), `"$in/"`)
	return c.source() + `tmp=$(mktemp -d) || exit 4
in=$(mktemp -d) || exit 4
trap 'rm -rf "$tmp" "$in"' EXIT
have="$tmp/have"; new="$tmp/new"; want="$tmp/want"
` + c.ssh() + ` ` + remote.Quote(c.Login+"@"+c.Host) + ` ` + remote.Quote(list) + ` > "$new" || { echo "cannot list the mailbox on the mail server" >&2; exit 4; }
find . \( -path '*/cur/*' -o -path '*/new/*' \) -type f -printf '%f\n' > "$have"
awk 'NR==FNR { b=$0; sub(/:2,.*$/, "", b); have[b]=1; next }
     !/` + copyBackPath + `/ { next }
     { n=split($0, p, "/"); b=p[n]; sub(/:2,.*$/, "", b); if (!(b in have)) print }' "$have" "$new" > "$want"
printf '#new\t%s\n' "$(wc -l < "$want" | tr -d ' ')"
[ -s "$want" ] || exit 0
nice -n 10 ` + strings.Join(rsync, " ") + `
rc=$?
if [ "$rc" -ne 0 ] && [ "$rc" -ne 24 ]; then exit "$rc"; fi
chown -R "$u:" "$in" || exit 5
cd "$in" || exit 5
runuser -u "$u" -- sh -c ` + remote.Quote(copyBackIn) + ` sh "$here" < "$want"
`, nil
}

// ParseCopyBack reads how many messages a copy back found on the mail
// server that cPanel did not have, and how many it put on cPanel.
func ParseCopyBack(out string) (found, copied int) {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if v, ok := strings.CutPrefix(l, "#new\t"); ok {
			found, _ = strconv.Atoi(strings.TrimSpace(v))
		}
		if v, ok := strings.CutPrefix(l, "#copied\t"); ok {
			copied, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	return found, copied
}

// ParseCatchUp reads how many messages a catch-up copy found to copy.
func ParseCatchUp(out string) int {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "#new\t"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// Mail routing of a domain on cPanel (Email list_mxs / set_always_accept):
// "auto" (cPanel decides from the MX), "local", "secondary" or "remote".
// At the switch it becomes "remote": cPanel then sends mail for the domain
// to its MX, also mail from other accounts on the same server, instead of
// delivering it to the old mailbox.
var mailRoutings = map[string]bool{"auto": true, "local": true, "secondary": true, "remote": true}

// MailRoutingCommand reads a domain's routing. It only reads.
func MailRoutingCommand(user, domain string) (string, error) {
	if !ValidUser(user) || !ValidDomain(domain) {
		return "", fmt.Errorf("invalid account %q or domain %q", user, domain)
	}
	return "uapi --user=" + remote.Quote(user) + " --output=json Email list_mxs domain=" + remote.Quote(domain), nil
}

// SetMailRoutingCommand sets a domain's routing.
func SetMailRoutingCommand(user, domain, routing string) (string, error) {
	if !ValidUser(user) || !ValidDomain(domain) || !mailRoutings[routing] {
		return "", fmt.Errorf("invalid account %q, domain %q or routing %q", user, domain, routing)
	}
	return "uapi --user=" + remote.Quote(user) + " --output=json Email set_always_accept domain=" + remote.Quote(domain) + " mxcheck=" + routing, nil
}

// ParseMailRouting reads the answer of MailRoutingCommand or
// SetMailRoutingCommand: the routing it reports, "" when it names none.
// list_mxs answers with a list of domains, set_always_accept with one
// object.
func ParseMailRouting(out string) (string, error) {
	var resp struct {
		Result *struct {
			Status any             `json:"status"`
			Errors any             `json:"errors"`
			Data   json.RawMessage `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil || resp.Result == nil {
		return "", fmt.Errorf("cPanel's answer is not readable")
	}
	if !truthy(resp.Result.Status) {
		return "", fmt.Errorf("cPanel refused: %v", resp.Result.Errors)
	}
	var data []map[string]any
	if d := bytes.TrimSpace(resp.Result.Data); len(d) > 0 && d[0] == '{' {
		var one map[string]any
		if err := json.Unmarshal(d, &one); err != nil {
			return "", fmt.Errorf("cPanel's answer is not readable")
		}
		data = append(data, one)
	} else if len(d) > 0 && d[0] == '[' {
		if err := json.Unmarshal(d, &data); err != nil {
			return "", fmt.Errorf("cPanel's answer is not readable")
		}
	}
	for _, d := range data {
		if v, _ := d["mxcheck"].(string); mailRoutings[v] {
			return v, nil
		}
	}
	return "", nil
}

// HandoverMarker is in the file name of the handover message: one message
// per mailbox, put in its INBOX on the mail server after the switch, with
// the contacts, calendars and signatures it had on cPanel as attachments.
const HandoverMarker = "cpmigrate-handover"

var validHandoverID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// deliverScript runs on the mail server: it writes stdin as a new message
// into the Maildir dest, through tmp/ as Maildir wants, unless a message
// with the same id is already there (read or not). It prints "#delivered"
// or "#already".
func deliverScript(dest, id, owner string) string {
	mark := remote.Quote("." + HandoverMarker + "-" + id + ".")
	chown := ""
	if owner != "" {
		chown = `chown ` + remote.Quote(owner) + ` "tmp/$name" || { rm -f "tmp/$name"; exit 4; }
`
	}
	return `cd ` + remote.Quote(dest) + ` 2>/dev/null || { echo "the mailbox ` + dest + ` is not on the mail server" >&2; exit 3; }
for d in new cur tmp; do
  if [ ! -d "$d" ] || [ -L "$d" ]; then echo "the mailbox ` + dest + ` has no $d folder" >&2; exit 3; fi
done
if ls -1 new cur 2>/dev/null | grep -q -F -- ` + mark + `; then cat >/dev/null; echo "#already"; exit 0; fi
umask 077
name="$(date +%s)` + "." + HandoverMarker + "-" + id + `.cpmigrate"
cat > "tmp/$name" || { rm -f "tmp/$name"; exit 4; }
if [ ! -s "tmp/$name" ]; then rm -f "tmp/$name"; echo "the message was empty" >&2; exit 4; fi
` + chown + `mv "tmp/$name" "new/$name" || exit 4
echo "#delivered"
`
}

// MailDeliverCommand puts the message on its stdin into the INBOX of a
// mailbox on its mail server, from the cPanel server, over the same login
// as the copy. id names the message (HandoverMarker-id), so running it
// again does not deliver it twice. It only adds a file: nothing in the
// mailbox is changed.
func MailDeliverCommand(c MailCopy, id string) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	if !validHandoverID.MatchString(id) {
		return "", fmt.Errorf("invalid message id %q", id)
	}
	target := "sh -c " + remote.Quote(deliverScript(strings.TrimSuffix(c.Dest, "/"), id, c.Owner))
	if c.Sudo {
		target = "sudo -n " + target
	}
	return sshSetup + c.ssh() + ` ` + remote.Quote(c.Login+"@"+c.Host) + ` ` + remote.Quote(target) + `
`, nil
}

// ParseDeliver reads the output of MailDeliverCommand: whether the message
// was put there now (false: it was there already).
func ParseDeliver(out string) (delivered bool, err error) {
	switch {
	case strings.Contains(out, "#delivered"):
		return true, nil
	case strings.Contains(out, "#already"):
		return false, nil
	}
	return false, fmt.Errorf("the mail server did not confirm the message")
}
