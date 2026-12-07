package source

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"mime"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// The mail migration's view of one cPanel account: what it has on the mail
// domains whose MX points at its server. The commands run as root, but the
// files in the account's home are the customer's: they are read as the
// account (runuser), so a symlink to a file the account may not read is
// refused by the kernel. MailInventoryCommand only reads,
// and it never prints a password hash: of each mailbox's hash it gives the
// kind (sha512, md5, locked, …). The hashes themselves are read by
// MailHashCommand, whose output goes into the hash file and nowhere else.

// MailInventoryCommand reads the account's mail setup. The account's mail
// domains come on stdin, one per line, checked with ValidDomain. Output
// lines start with a tag and a tab:
//
//	#pops      the answer of uapi Email list_pops_with_disk, as JSON
//	#mainmail  messages in the account's own (default) mailbox
//	#domain    a domain that follows
//	#hash      address, tab, kind of its password hash
//	#alias     domain, tab, a line of /etc/valiases/<domain>
//	#dfilter   a domain with a mail filter
//	#mfilter   a mailbox (address) with a mail filter
//	#rcube     a mailbox (address) with Roundcube data (contacts, settings)
//	#list      domain, tab, a Mailman list on it
//	#auto      address, tab, its autoresponder file in base64, tab, its .json
func MailInventoryCommand(user string) string {
	return `u=` + remote.Quote(user) + `
home=$(getent passwd "$u" | cut -d: -f6)
if [ -z "$home" ] || [ ! -d "$home" ]; then echo "no home directory for $u" >&2; exit 3; fi
printf '#pops\t'; uapi --user="$u" --output=json Email list_pops_with_disk 2>/dev/null | tr -d '\n'; echo
printf '#mainmail\t%s\n' "$(find "$home/mail/cur" "$home/mail/new" -maxdepth 1 -type f 2>/dev/null | wc -l)"
lists=$(ls /usr/local/cpanel/3rdparty/mailman/lists 2>/dev/null)
while IFS= read -r d; do
  [ -n "$d" ] || continue
  printf '#domain\t%s\n' "$d"
  if [ -f "$home/etc/$d/shadow" ]; then
    runuser -u "$u" -- awk -F: -v d="$d" '$1 != "" { p = $2; k = "other"
      if (p == "") k = "empty"; else if (p ~ /^[!*]/ || p ~ /^LOCK/) k = "locked"
      else if (p ~ /^\$6\$/) k = "sha512"; else if (p ~ /^\$5\$/) k = "sha256"; else if (p ~ /^\$1\$/) k = "md5"
      printf "#hash\t%s@%s\t%s\n", $1, d, k }' "$home/etc/$d/shadow" 2>/dev/null
  fi
  if [ -f "/etc/valiases/$d" ]; then
    while IFS= read -r line || [ -n "$line" ]; do printf '#alias\t%s\t%s\n' "$d" "$line"; done < "/etc/valiases/$d"
  fi
  if [ -s "/etc/vfilters/$d" ]; then printf '#dfilter\t%s\n' "$d"; fi
  for f in "$home/etc/$d"/*/filter; do
    if [ -s "$f" ]; then printf '#mfilter\t%s@%s\n' "$(basename "$(dirname "$f")")" "$d"; fi
  done
  for f in "$home/etc/$d"/*.rcube.db; do
    if [ -f "$f" ]; then printf '#rcube\t%s@%s\n' "$(basename "$f" .rcube.db)" "$d"; fi
  done
  printf '%s\n' "$lists" | while IFS= read -r l; do
    case "$l" in *_"$d") printf '#list\t%s\t%s\n' "$d" "${l%_"$d"}" ;; esac
  done
done
if [ -d "$home/.autorespond" ]; then
  for f in "$home/.autorespond"/*@*; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    case "$f" in *.json|*.conf) continue ;; esac
    printf '#auto\t%s\t%s\t' "$(basename "$f")" "$(runuser -u "$u" -- head -c 65536 -- "$f" 2>/dev/null | base64 | tr -d '\n')"
    if [ -f "$f.json" ] && [ ! -L "$f.json" ]; then runuser -u "$u" -- cat -- "$f.json" 2>/dev/null | tr -d '\n'; fi
    echo
  done
fi
`
}

// MailboxInfo is one mailbox on the cPanel server.
type MailboxInfo struct {
	Address    string
	Local      string
	Domain     string
	QuotaBytes int64
	Unlimited  bool
	UsedBytes  int64
	// SuspendedLogin: the customer cannot log in; SuspendedIncoming: mail
	// to it is refused.
	SuspendedLogin    bool
	SuspendedIncoming bool
	// HashKind is what kind of password hash the mailbox has: sha512, md5,
	// sha256, locked (login suspended), empty, other, or missing (no line
	// in the domain's shadow file).
	HashKind string
}

// Forwarder is an address whose mail cPanel sends on to other addresses.
type Forwarder struct {
	Address      string
	Destinations []string
	// KeepCopy: the address is also delivered to its own mailbox.
	KeepCopy bool
}

// Autoresponder is an address's automatic reply.
type Autoresponder struct {
	Address string
	Subject string
	Body    string
	// Start and Stop bound when it answers (zero: no bound).
	Start, Stop time.Time
	// Active: it answers now.
	Active bool
	// Note says what was changed to fit CP4 (HTML turned to text, …).
	Note string
}

// MailInventory is what the account has on its mail domains.
type MailInventory struct {
	Mailboxes      []MailboxInfo
	Forwarders     []Forwarder
	Autoresponders []Autoresponder
	// MainMailMessages are the messages in the account's own mailbox, where
	// cPanel delivers mail to addresses without a mailbox by default.
	MainMailMessages int
	// NeedsPerson lists what the mail migration does not take along.
	NeedsPerson []string
}

// MailboxNameOK reports whether CP4 takes local as a mailbox's local part.
func MailboxNameOK(local string) bool { return cp4Local.MatchString(local) }

var cp4Local = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

// ValidAddress reports whether s is a plain e-mail address on a plain
// domain.
func ValidAddress(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && !strings.ContainsAny(local, " \t\"'\\:,<>()[];") && len(local) <= 64 && ValidDomain(domain)
}

// ParseMailInventory reads the output of MailInventoryCommand for the given
// mail domains; anything on other domains is left out. now decides which
// autoresponders are active.
func ParseMailInventory(out string, domains []string, now time.Time) (*MailInventory, error) {
	want := map[string]bool{}
	for _, d := range domains {
		want[strings.ToLower(d)] = true
	}
	inv := &MailInventory{}
	kinds := map[string]string{}
	var pops string
	var sawPops bool
	aliases := map[string][]string{} // domain → valiases lines
	var filters, rcube []string
	lists := map[string][]string{}
	var autoLines []string
	for _, line := range strings.Split(out, "\n") {
		tag, rest, _ := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		switch tag {
		case "#pops":
			pops, sawPops = rest, true
		case "#mainmail":
			fmt.Sscanf(strings.TrimSpace(rest), "%d", &inv.MainMailMessages)
		case "#hash":
			if addr, kind, ok := strings.Cut(rest, "\t"); ok {
				kinds[strings.ToLower(addr)] = kind
			}
		case "#alias":
			if d, l, ok := strings.Cut(rest, "\t"); ok && want[strings.ToLower(d)] {
				aliases[strings.ToLower(d)] = append(aliases[strings.ToLower(d)], l)
			}
		case "#dfilter":
			if want[strings.ToLower(rest)] {
				filters = append(filters, rest)
			}
		case "#mfilter":
			if onDomain(rest, want) {
				filters = append(filters, rest)
			}
		case "#rcube":
			if onDomain(rest, want) {
				rcube = append(rcube, rest)
			}
		case "#list":
			if d, l, ok := strings.Cut(rest, "\t"); ok && want[strings.ToLower(d)] {
				lists[d] = append(lists[d], l+"@"+d)
			}
		case "#auto":
			autoLines = append(autoLines, rest)
		}
	}
	if !sawPops {
		return nil, fmt.Errorf("the server did not list the mailboxes")
	}
	boxes, err := parsePops(pops, want)
	if err != nil {
		return nil, err
	}
	mailbox := map[string]bool{}
	for i := range boxes {
		b := &boxes[i]
		b.HashKind = kinds[strings.ToLower(b.Address)]
		if b.HashKind == "" {
			b.HashKind = "missing"
		}
		mailbox[strings.ToLower(b.Address)] = true
	}
	inv.Mailboxes = boxes

	var needs []string
	autoAddr := map[string]bool{}
	for _, d := range sortedKeys(aliases) {
		for _, l := range aliases[d] {
			fw, notes, auto := parseAlias(l, d, inv.MainMailMessages)
			needs = append(needs, notes...)
			if auto != "" {
				autoAddr[strings.ToLower(auto)] = true
			}
			if fw != nil {
				inv.Forwarders = append(inv.Forwarders, *fw)
			}
		}
	}
	for _, raw := range autoLines {
		a, err := parseAutoresponder(raw, now)
		if err != nil || !onDomain(a.Address, want) {
			continue
		}
		if !mailbox[strings.ToLower(a.Address)] {
			if a.Active {
				needs = append(needs, fmt.Sprintf("Autoresponder on %s, which is not a mailbox: CP4 only has out-of-office on mailboxes", a.Address))
			}
			continue
		}
		inv.Autoresponders = append(inv.Autoresponders, a)
	}
	for _, b := range inv.Mailboxes {
		switch {
		case !MailboxNameOK(b.Local):
			needs = append(needs, fmt.Sprintf("Mailbox %s: CP4 does not take this name", b.Address))
		case b.HashKind == "empty" || b.HashKind == "missing" || b.HashKind == "other":
			needs = append(needs, fmt.Sprintf("Mailbox %s: no usable password hash (%s); it needs a new password on CP4", b.Address, b.HashKind))
		}
		if b.SuspendedIncoming {
			needs = append(needs, fmt.Sprintf("Mailbox %s refuses incoming mail on cPanel; CP4 will accept it", b.Address))
		}
	}
	for _, f := range filters {
		if strings.Contains(f, "@") {
			needs = append(needs, fmt.Sprintf("Mail filter on mailbox %s: not taken along", f))
		} else {
			needs = append(needs, fmt.Sprintf("Mail filter on domain %s: not taken along", f))
		}
	}
	for _, d := range sortedKeys(lists) {
		needs = append(needs, fmt.Sprintf("Mailing list(s) on %s: %s; CP4 has no mailing lists", d, strings.Join(lists[d], ", ")))
	}
	// Roundcube's contacts, calendars and signatures go along after the
	// switch, as files in a message in the mailbox (the handover); only its
	// other settings stay behind, which nobody has to act on.
	_ = rcube
	inv.NeedsPerson = dedupe(needs)
	return inv, nil
}

func onDomain(addr string, want map[string]bool) bool {
	_, d, ok := strings.Cut(addr, "@")
	return ok && want[strings.ToLower(d)]
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// parsePops reads uapi's mailbox list: the mailboxes on the wanted domains.
func parsePops(raw string, want map[string]bool) ([]MailboxInfo, error) {
	var resp struct {
		Result *struct {
			Status any              `json:"status"`
			Errors any              `json:"errors"`
			Data   []map[string]any `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || resp.Result == nil {
		return nil, fmt.Errorf("the server's mailbox list is not readable")
	}
	if !truthy(resp.Result.Status) {
		return nil, fmt.Errorf("cPanel refused the mailbox list: %v", resp.Result.Errors)
	}
	var out []MailboxInfo
	for _, m := range resp.Result.Data {
		email, _ := m["email"].(string)
		email = strings.ToLower(strings.TrimSpace(email))
		local, domain, ok := strings.Cut(email, "@")
		if !ok || !want[domain] {
			continue
		}
		b := MailboxInfo{Address: email, Local: local, Domain: domain,
			SuspendedLogin: truthy(m["suspended_login"]), SuspendedIncoming: truthy(m["suspended_incoming"])}
		quota, hasQuota := number(m["_diskquota"])
		if s, _ := m["diskquota"].(string); strings.EqualFold(strings.TrimSpace(s), "unlimited") || !hasQuota || quota <= 0 {
			b.Unlimited = true
		} else {
			b.QuotaBytes = int64(quota)
		}
		if used, ok := number(m["_diskused"]); ok && used > 0 {
			b.UsedBytes = int64(used)
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out, nil
}

// parseAlias reads one line of /etc/valiases/<domain>. It returns the
// forwarder it makes (nil when none), what needs a person, and the address
// when the line runs an autoresponder.
func parseAlias(line, domain string, mainMail int) (fw *Forwarder, needs []string, auto string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, nil, ""
	}
	addr, rest, ok := strings.Cut(line, ":")
	if !ok {
		return nil, nil, ""
	}
	addr = strings.ToLower(strings.TrimSpace(addr))
	rest = strings.TrimSpace(rest)
	if addr == "*" {
		return nil, catchAll(rest, domain, mainMail), ""
	}
	if !strings.Contains(addr, "@") {
		addr += "@" + domain
	}
	f := &Forwarder{Address: addr}
	for _, d := range splitDestinations(rest) {
		switch {
		case strings.HasPrefix(d, "|") && strings.Contains(d, "autorespond"):
			auto = addr
		case strings.HasPrefix(d, "|") && strings.Contains(d, "mailman"):
			// a list's own address: reported with the list
		case strings.HasPrefix(d, "|"):
			needs = append(needs, fmt.Sprintf("%s is handed to a program on cPanel (%s): not taken along", addr, clipText(d, 80)))
		case strings.HasPrefix(d, ":fail:") || strings.HasPrefix(d, ":blackhole:"):
			needs = append(needs, fmt.Sprintf("%s rejects or discards its mail on cPanel (%s): not taken along", addr, clipText(d, 60)))
		case strings.HasPrefix(d, "/"):
			needs = append(needs, fmt.Sprintf("%s is written to a file on cPanel (%s): not taken along", addr, d))
		case strings.Contains(d, "@"):
			if strings.EqualFold(d, addr) {
				f.KeepCopy = true
			} else {
				f.Destinations = append(f.Destinations, strings.ToLower(d))
			}
		default:
			needs = append(needs, fmt.Sprintf("%s goes to the account's own mailbox (%s) on cPanel: not taken along", addr, d))
		}
	}
	if len(f.Destinations) == 0 {
		return nil, needs, auto
	}
	return f, needs, auto
}

// catchAll describes what a domain does with mail to addresses it does not
// have, when a person has to look at it.
func catchAll(rest, domain string, mainMail int) []string {
	r := strings.TrimSpace(rest)
	switch {
	case r == "" || strings.HasPrefix(r, ":fail:") || strings.HasPrefix(r, ":blackhole:"):
		return nil // rejected or discarded: what CP4 does too
	case strings.Contains(r, "@"):
		return []string{fmt.Sprintf("Catch-all on %s: mail to unknown addresses goes to %s. CP4 has no catch-all", domain, clipText(r, 120))}
	case strings.HasPrefix(r, "|"):
		return []string{fmt.Sprintf("Catch-all on %s is handed to a program (%s): not taken along", domain, clipText(r, 80))}
	}
	note := fmt.Sprintf("Mail to unknown addresses on %s goes to the cPanel account's own mailbox. After the switch it bounces", domain)
	if mainMail > 0 {
		note += fmt.Sprintf(" (that mailbox holds %d messages; check whether an address without a mailbox is in use)", mainMail)
	}
	return []string{note}
}

// splitDestinations splits a valiases right-hand side on commas outside
// double quotes, without the quotes.
func splitDestinations(s string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	flush := func() {
		if v := strings.TrimSpace(b.String()); v != "" {
			out = append(out, strings.Trim(v, `"`))
		}
		b.Reset()
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			b.WriteRune(r)
		case r == ',' && !quoted:
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return out
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var reTag = regexp.MustCompile(`(?s)<[^>]*>`)

// parseAutoresponder reads one #auto line: the address, the file in base64
// (headers, a blank line, the body) and the .json with interval, start and
// stop.
func parseAutoresponder(raw string, now time.Time) (Autoresponder, error) {
	parts := strings.SplitN(raw, "\t", 3)
	if len(parts) < 2 {
		return Autoresponder{}, fmt.Errorf("short line")
	}
	a := Autoresponder{Address: strings.ToLower(strings.TrimSpace(parts[0]))}
	if !ValidAddress(a.Address) {
		return a, fmt.Errorf("not an address")
	}
	data, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return a, err
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	head, body, _ := strings.Cut(text, "\n\n")
	isHTML := false
	for _, h := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "subject":
			dec := new(mime.WordDecoder)
			if s, err := dec.DecodeHeader(v); err == nil {
				v = s
			}
			a.Subject = v
		case "content-type":
			isHTML = strings.Contains(strings.ToLower(v), "text/html")
		}
	}
	if !utf8.ValidString(body) {
		body = latin1(body) // cPanel writes the body in the charset of its Content-Type, usually ISO-8859-1 when not UTF-8
	}
	if isHTML {
		body = html.UnescapeString(reTag.ReplaceAllString(strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n", "</p>", "\n\n").Replace(body), ""))
		a.Note = "the reply was HTML on cPanel and is plain text on CP4"
	}
	a.Body = strings.TrimSpace(body)
	if a.Subject == "" {
		a.Subject = "Out of office"
	}
	if len(parts) == 3 && strings.TrimSpace(parts[2]) != "" {
		var cfg map[string]any
		if json.Unmarshal([]byte(parts[2]), &cfg) == nil {
			if v, ok := number(cfg["start"]); ok && v > 0 {
				a.Start = time.Unix(int64(v), 0)
			}
			if v, ok := number(cfg["stop"]); ok && v > 0 {
				a.Stop = time.Unix(int64(v), 0)
			}
		}
	}
	a.Active = (a.Start.IsZero() || !a.Start.After(now)) && (a.Stop.IsZero() || a.Stop.After(now))
	if a.Active && !a.Stop.IsZero() {
		note := "cPanel stops it on " + a.Stop.Format("2006-01-02") + "; CP4 keeps it on until someone turns it off"
		if a.Note != "" {
			note = a.Note + "; " + note
		}
		a.Note = note
	}
	return a, nil
}

func latin1(s string) string {
	r := make([]rune, len(s))
	for i := 0; i < len(s); i++ {
		r[i] = rune(s[i])
	}
	return string(r)
}

// MailHashCommand prints "address:hash" for every mailbox of the user and
// domain pairs on stdin ("user<TAB>domain", one per line) whose password
// hash is a crypt hash CP4's mail server can check ($1$, $5$, $6$). Locked
// and empty ones are left out. A pair without a shadow file gives a
// "#missing" line. Its output must only ever go into the hash file.
const MailHashCommand = `t=$(printf '\t')
while IFS="$t" read -r u d; do
  [ -n "$u" ] && [ -n "$d" ] || continue
  home=$(getent passwd "$u" | cut -d: -f6)
  if [ -z "$home" ] || [ ! -f "$home/etc/$d/shadow" ]; then printf '#missing\t%s\t%s\n' "$u" "$d"; continue; fi
  runuser -u "$u" -- awk -F: -v d="$d" '$1 != "" && $2 ~ /^\$[156]\$/ { printf "%s@%s:%s\n", $1, d, $2 }' "$home/etc/$d/shadow" 2>/dev/null
done
`

// MailHashInput is the stdin for MailHashCommand. Pairs that are not a
// cPanel user and a plain domain are left out.
func MailHashInput(pairs [][2]string) string {
	var b strings.Builder
	seen := map[[2]string]bool{}
	for _, p := range pairs {
		if !ValidUser(p[0]) || !ValidDomain(p[1]) || seen[p] {
			continue
		}
		seen[p] = true
		b.WriteString(p[0] + "\t" + p[1] + "\n")
	}
	return b.String()
}

var reCryptHash = regexp.MustCompile(`^\$[156]\$[^\s:]+$`)

// ParseMailHashes reads the output of MailHashCommand: the hash per address,
// and the user/domain pairs whose shadow file was not found.
func ParseMailHashes(out string) (hashes map[string]string, missing []string) {
	hashes = map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if rest, ok := strings.CutPrefix(line, "#missing\t"); ok {
			missing = append(missing, strings.Replace(rest, "\t", " ", 1))
			continue
		}
		addr, hash, ok := strings.Cut(line, ":")
		addr = strings.ToLower(addr)
		if !ok || !ValidAddress(addr) || !reCryptHash.MatchString(hash) {
			continue
		}
		hashes[addr] = hash
	}
	return hashes, missing
}
