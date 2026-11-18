package worker

// Mail stays on the cPanel server: when a domain's web records move to
// CP4, every mail record that reached the old server through those names
// must keep reaching it. cPanel zones often have "MX example.be." (mail via
// the apex) and "mail CNAME example.be." — moving the apex would take mail
// along to a server that has no mailboxes.

import (
	"strings"

	"github.com/xenius/cpanel-migration/internal/cp4"
)

// mailHosts are names that serve mail (or mail clients) and must stay on
// the old server when they lead to a name that moves.
var mailHosts = []string{"mail", "webmail", "smtp", "imap", "pop", "pop3", "autodiscover", "autoconfig", "cpanel", "webdisk"}

// recordChange is one change to a zone: Old is nil for a new record, New is
// nil to delete Old.
type recordChange struct {
	Old *cp4.Record
	New *cp4.Record
	Why string
}

// fqdn is a record name or target as a full lower-case name without the
// trailing dot. Targets in CP4 end in a dot; names are relative to the zone.
func fqdn(name, zone string, isTarget bool) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" || n == "@" {
		return zone
	}
	if strings.HasSuffix(n, ".") {
		return strings.TrimSuffix(n, ".")
	}
	if isTarget && strings.Contains(n, ".") {
		// A target without a trailing dot that already contains the zone.
		if n == zone || strings.HasSuffix(n, "."+zone) {
			return n
		}
	}
	return n + "." + zone
}

// keepMail returns the changes that keep mail on the old server (oldIP)
// when the names in moving (full names) are pointed at CP4. sub is the
// moving domain relative to the zone ("" for the apex).
func keepMail(records []cp4.Record, zone, sub, oldIP string, moving []string, ttl int) []recordChange {
	move := map[string]bool{}
	for _, m := range moving {
		move[strings.ToLower(m)] = true
	}
	var changes []recordChange
	byName := map[string][]cp4.Record{}
	for _, r := range records {
		n := fqdn(r.Name, zone, false)
		byName[n] = append(byName[n], r)
	}
	leadsToMoving := func(target string) bool {
		if move[target] {
			return true
		}
		for _, r := range byName[target] {
			if r.Type == "CNAME" && move[fqdn(r.Content, zone, true)] {
				return true
			}
		}
		return false
	}

	// 1. Mail and mail-client names that are a CNAME into a moving name
	// become an A record on the old server.
	replaced := map[string]bool{}
	for _, h := range mailHosts {
		name := joinName(h, sub)
		full := fqdn(name, zone, false)
		for _, r := range byName[full] {
			if r.Type == "CNAME" && move[fqdn(r.Content, zone, true)] {
				old := r
				changes = append(changes,
					recordChange{Old: &old, Why: full + " is a CNAME to " + r.Content + ": it would follow the website to CP4"},
					recordChange{New: &cp4.Record{Type: "A", Name: name, Content: oldIP, TTL: ttl}, Why: full + " stays on the cPanel server for mail"})
				replaced[full] = true
			}
		}
	}

	// 2. MX records whose target is (or leads to) a moving name point at
	// mail.<domain> instead, which gets an A record on the old server if it
	// has none.
	mailName := joinName("mail", sub)
	mailFull := fqdn(mailName, zone, false)
	needMailA := false
	for _, r := range records {
		if r.Type != "MX" || fqdn(r.Name, zone, false) != fqdn(sub, zone, false) {
			continue
		}
		target := fqdn(r.Content, zone, true)
		if target == mailFull || !leadsToMoving(target) {
			continue
		}
		old := r
		nr := r
		nr.Content = mailFull + "."
		changes = append(changes, recordChange{Old: &old, New: &nr, Why: "MX " + target + " would follow the website to CP4"})
		needMailA = true
	}
	if needMailA && !replaced[mailFull] {
		hasAddr := false
		for _, r := range byName[mailFull] {
			switch r.Type {
			case "A", "AAAA":
				hasAddr = true
			case "CNAME":
				if !move[fqdn(r.Content, zone, true)] {
					hasAddr = true // a CNAME elsewhere: leave it
				}
			}
		}
		if !hasAddr {
			changes = append(changes, recordChange{New: &cp4.Record{Type: "A", Name: mailName, Content: oldIP, TTL: ttl}, Why: mailFull + " stays on the cPanel server for mail"})
		}
	}
	return changes
}
