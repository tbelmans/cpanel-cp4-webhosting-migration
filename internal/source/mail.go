package source

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// MailboxesCommand lists the mailboxes of every cPanel user it reads from
// stdin (one per line): per user one line with the user, a tab, and the
// answer of `uapi Email list_pops_with_disk` as JSON. It only reads.
// The users are checked with ValidUser before they are sent.
//
// Its first line is "#ips", a tab, and the server's own addresses
// (hostname -I): what a domain's MX has to point at for its mail to be on
// this server.
const MailboxesCommand = `printf '#ips\t%s\n' "$(hostname -I 2>/dev/null)"; ` +
	`while IFS= read -r u; do [ -n "$u" ] || continue; printf '%s\t' "$u"; ` +
	`uapi --user="$u" --output=json Email list_pops_with_disk 2>/dev/null | tr -d '\n'; echo; done`

// ParseServerAddrs returns the server's own addresses from the first line
// of MailboxesCommand's output.
func ParseServerAddrs(out string) []string {
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "#ips\t"); ok {
			return strings.Fields(rest)
		}
	}
	return nil
}

// MailDomain is the mailboxes of one domain of an account.
type MailDomain struct {
	Domain    string
	Mailboxes int
	Suspended int // of them: login suspended
	Unlimited int // of them: without a quota
	// QuotaBytes is the sum of the quotas of the mailboxes that have one.
	QuotaBytes int64
	UsedBytes  int64
}

// number reads a JSON value cPanel gives as a number or as a string
// ("41943040", 0, "unlimited"); ok is false for anything else.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func truthy(v any) bool {
	f, ok := number(v)
	return ok && f != 0
}

// ParseMailboxes reads the output of MailboxesCommand. It returns the mail
// domains per user (a user without mailboxes has an empty list) and the
// users whose answer could not be read.
func ParseMailboxes(out string) (byUser map[string][]MailDomain, failed []string) {
	byUser = map[string][]MailDomain{}
	for _, line := range strings.Split(out, "\n") {
		user, raw, ok := strings.Cut(line, "\t")
		if !ok || user == "" || strings.HasPrefix(user, "#") {
			continue
		}
		var resp struct {
			Result *struct {
				Status any              `json:"status"`
				Data   []map[string]any `json:"data"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil || resp.Result == nil || !truthy(resp.Result.Status) {
			failed = append(failed, user)
			continue
		}
		domains := map[string]*MailDomain{}
		for _, m := range resp.Result.Data {
			name, _ := m["domain"].(string)
			if name == "" {
				// Older cPanel versions give only the address.
				if email, _ := m["email"].(string); strings.Contains(email, "@") {
					name = email[strings.LastIndex(email, "@")+1:]
				}
			}
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" {
				continue
			}
			d := domains[name]
			if d == nil {
				d = &MailDomain{Domain: name}
				domains[name] = d
			}
			d.Mailboxes++
			if truthy(m["suspended_login"]) {
				d.Suspended++
			}
			quota, hasQuota := number(m["_diskquota"])
			if s, _ := m["diskquota"].(string); strings.EqualFold(strings.TrimSpace(s), "unlimited") || !hasQuota || quota <= 0 {
				d.Unlimited++
			} else {
				d.QuotaBytes += int64(quota)
			}
			if used, ok := number(m["_diskused"]); ok && used > 0 {
				d.UsedBytes += int64(used)
			}
		}
		list := make([]MailDomain, 0, len(domains))
		for _, d := range domains {
			list = append(list, *d)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Domain < list[j].Domain })
		byUser[user] = list
	}
	sort.Strings(failed)
	return byUser, failed
}

// MailboxUsers is the stdin for MailboxesCommand: the valid users, one per
// line. skipped are the names that are not cPanel user names.
func MailboxUsers(users []string) (stdin string, skipped []string) {
	var b strings.Builder
	seen := map[string]bool{}
	for _, u := range users {
		if !ValidUser(u) {
			skipped = append(skipped, fmt.Sprintf("%q", u))
			continue
		}
		if !seen[u] {
			seen[u] = true
			b.WriteString(u + "\n")
		}
	}
	return b.String(), skipped
}
