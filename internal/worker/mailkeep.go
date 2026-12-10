package worker

// Mail stays on the cPanel server: when a domain's web records move to
// CP4, every mail record that reached the old server through those names
// must keep reaching it. cPanel zones often have "MX example.be." (mail via
// the apex) and "mail CNAME example.be." — moving the apex would take mail
// along to a server that has no mailboxes.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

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

// legacyMailRecords reads, from the domain's own nameservers ("host:port"),
// the records keepMail looks at: the apex's A and MX, and the mail host
// names as a CNAME or an A. It is for zones outside CP4 (the legacy DNS),
// where the records cannot be listed; names are relative to domain.
func legacyMailRecords(ctx context.Context, domain string, servers []string) []cp4.Record {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, srv := range servers {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, srv)
		}}
		mxs, err := r.LookupMX(ctx, domain)
		var dnsErr *net.DNSError
		if err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
			continue // this nameserver did not answer: ask the next
		}
		var recs []cp4.Record
		for _, a := range lookupV4(ctx, r, domain) {
			recs = append(recs, cp4.Record{Type: "A", Name: "", Content: a})
		}
		for _, mx := range mxs {
			recs = append(recs, cp4.Record{Type: "MX", Name: "", Content: dotted(mx.Host), Priority: int(mx.Pref)})
		}
		for _, h := range mailHosts {
			full := h + "." + domain
			if cname, err := r.LookupCNAME(ctx, full); err == nil && !strings.EqualFold(strings.TrimSuffix(cname, "."), full) {
				recs = append(recs, cp4.Record{Type: "CNAME", Name: h, Content: dotted(cname)})
				continue
			}
			for _, a := range lookupV4(ctx, r, full) {
				recs = append(recs, cp4.Record{Type: "A", Name: h, Content: a})
			}
		}
		return recs
	}
	return nil
}

func lookupV4(ctx context.Context, r *net.Resolver, host string) []string {
	ips, _ := r.LookupIP(ctx, "ip4", host)
	var out []string
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func dotted(name string) string {
	return strings.TrimSuffix(strings.ToLower(name), ".") + "."
}

// changesText says the changes for an operator to make by hand, in zone
// file terms: "MX 0 mail.example.be. instead of example.be.", "mail A
// 185.59.17.49 instead of the CNAME to example.be.".
func changesText(changes []recordChange, zone string) string {
	removed := map[string]cp4.Record{}
	for _, c := range changes {
		if c.Old != nil && c.New == nil {
			removed[fqdn(c.Old.Name, zone, false)] = *c.Old
		}
	}
	var out []string
	for _, c := range changes {
		switch {
		case c.Old != nil && c.New != nil:
			out = append(out, fmt.Sprintf("%s MX %d %s instead of %s", fqdn(c.New.Name, zone, false), c.New.Priority, c.New.Content, c.Old.Content))
		case c.New != nil:
			name := fqdn(c.New.Name, zone, false)
			s := fmt.Sprintf("%s %s %s", name, c.New.Type, c.New.Content)
			if old, ok := removed[name]; ok {
				s += fmt.Sprintf(" instead of the %s to %s", old.Type, old.Content)
			}
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}
