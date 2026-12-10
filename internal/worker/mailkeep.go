package worker

// Mail stays on the cPanel server: when a domain's web records move to
// CP4, every mail record that reached the old server through those names
// must keep reaching it. cPanel zones often have "MX example.be." (mail via
// the apex) and "mail CNAME example.be." — moving the apex would take mail
// along to a server that has no mailboxes.

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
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

// applyRecordChanges makes keepMail's changes in a zone.
func (w *Worker) applyRecordChanges(ctx context.Context, zoneID int, changes []recordChange, lg mailLog) error {
	for _, c := range changes {
		var err error
		switch {
		case c.Old != nil && c.New != nil:
			err = w.cp4.UpdateRecord(ctx, zoneID, *c.New)
		case c.Old != nil:
			err = w.cp4.DeleteRecord(ctx, zoneID, c.Old.ID)
		default:
			err = w.cp4.CreateRecord(ctx, zoneID, *c.New)
		}
		if err != nil {
			return fmt.Errorf("keep mail on the cPanel server (%s): %w", c.Why, err)
		}
		lg.Info("mail: %s", c.Why)
	}
	return nil
}

// mailSwitched reports whether the account's mail of domain moved to CP4.
func (w *Worker) mailSwitched(jobID int, domain string) bool {
	sws, err := w.st.MailSwitches(jobID)
	if err != nil {
		return false
	}
	for _, s := range sws {
		if strings.EqualFold(s.Domain, domain) && s.SwitchedAt != nil {
			return true
		}
	}
	return false
}

// noteMailClientHosts records the mail.<domain> names keepMail pointed an
// MX at: mail apps set up with the domain itself must use them now. It
// reports whether the report changed.
func noteMailClientHosts(r *store.Report, changes []recordChange) bool {
	changed := false
	for _, c := range changes {
		if c.New == nil || c.New.Type != "MX" {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(c.New.Content, "."))
		if !slices.Contains(r.MailClientHosts, host) {
			r.MailClientHosts = append(r.MailClientHosts, host)
			changed = true
		}
	}
	return changed
}

// keepMailAfterUndo runs keepMail on a domain whose mail switch was undone
// when its website already moved to CP4: the records put back may send
// mail through the domain itself ("MX example.be."), which now leads to
// the CP4 web server.
func (w *Worker) keepMailAfterUndo(ctx context.Context, job *store.Job, cpanelAddrs []string, domain string, lg mailLog) error {
	zone, sub, err := w.findZone(ctx, domain)
	if err != nil || sub != "" {
		return err
	}
	records, err := w.cp4.Records(ctx, zone.ID)
	if err != nil {
		return err
	}
	full := strings.ToLower(zone.Fullname)
	moved := false
	for _, r := range records {
		if r.Type == "A" && (r.Name == "" || r.Name == "@") && !slices.Contains(cpanelAddrs, r.Content) {
			moved = true
		}
	}
	if !moved {
		return nil
	}
	oldIP := job.Target.SourceIP
	for _, a := range cpanelAddrs {
		if oldIP != "" {
			break
		}
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			oldIP = a
		}
	}
	if oldIP == "" {
		return fmt.Errorf("the website of %s is on CP4 and the cPanel server's address is not known: point its MX and mail.%s at the cPanel server by hand", full, full)
	}
	return w.applyRecordChanges(ctx, zone.ID, keepMail(records, full, "", oldIP, []string{full, "www." + full}, w.cfg.Migration.DNSTTL), lg)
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
