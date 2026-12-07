// Package handover turns what a mailbox kept on cPanel outside its Maildir
// (source.HandoverBox) into files the customer can import anywhere: one
// vCard file and one Outlook CSV with every contact, one iCalendar file
// per calendar, and the signatures. It reads and writes nothing itself.
package handover

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/source"
)

// Calendar is one calendar as a file.
type Calendar struct {
	Name   string // "" for cPanel's default calendar
	Events int
	ICS    []byte
}

// Signature is one signature, with the identities (senders) that use it.
type Signature struct {
	Identities []string
	HTML       bool
	Body       string // cleaned HTML when HTML, else plain text
	Text       string // plain text
}

// Export is what goes to the customer for one mailbox.
type Export struct {
	Contacts   int
	VCF, CSV   []byte
	Calendars  []Calendar
	Signatures []Signature
	// Left lists what stays behind, for the operator.
	Left []string
}

// Empty reports whether there is nothing to hand over.
func (e Export) Empty() bool {
	return e.Contacts == 0 && len(e.Calendars) == 0 && len(e.Signatures) == 0
}

// Summary says what the export holds, for the operator.
func (e Export) Summary() string {
	var parts []string
	if e.Contacts > 0 {
		parts = append(parts, plural(e.Contacts, "contact", "contacts"))
	}
	if n := len(e.Calendars); n > 0 {
		ev := 0
		for _, c := range e.Calendars {
			ev += c.Events
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", plural(n, "calendar", "calendars"), plural(ev, "event", "events")))
	}
	if n := len(e.Signatures); n > 0 {
		parts = append(parts, plural(n, "signature", "signatures"))
	}
	if len(parts) == 0 {
		return "no contacts, calendars or signatures"
	}
	return strings.Join(parts, ", ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Language is a mailbox's Roundcube language as nl, fr or en; "" when it
// is none of them.
func Language(rc string) string {
	l := strings.ToLower(rc)
	for _, p := range []string{"nl", "fr", "en"} {
		if l == p || strings.HasPrefix(l, p+"_") || strings.HasPrefix(l, p+"-") {
			return p
		}
	}
	return ""
}

// defaultNames are the names cpdavd and Roundcube's calendar plugin give
// the calendars and address books they make themselves: such a calendar
// goes out unnamed ("your calendar").
var defaultNames = map[string]bool{"cpanel caldav calendar": true, "cpanel carddav address book": true, "default": true, "standaard": true, "défaut": true, "par défaut": true}

// Build makes the export of one mailbox. tz is the cPanel server's time
// zone, in which Roundcube stored its events.
func Build(b *source.HandoverBox, tz string, now time.Time) Export {
	var e Export
	if b == nil {
		return e
	}
	davNames := source.DAVNames(b.DAVMeta)
	var collections []string
	for c := range b.DAVItems {
		collections = append(collections, c)
	}
	sort.Slice(collections, func(i, j int) bool {
		// The default collection first, then the others by name.
		di, dj := !strings.Contains(collections[i], "-"), !strings.Contains(collections[j], "-")
		if di != dj {
			return di
		}
		return collections[i] < collections[j]
	})

	// Contacts: Roundcube's address book, then cpdavd's address books.
	var cards []vcard
	for _, c := range b.Contacts {
		found := splitCards(c.VCard)
		if len(found) == 0 {
			found = []vcard{minimalCard(c.Name, c.First, c.Surname, c.Email)}
		}
		var cats []string
		for _, g := range b.Members[c.ID] {
			if name := b.Groups[g]; name != "" {
				cats = append(cats, name)
			}
		}
		for _, v := range found {
			v.cats = cats
			cards = append(cards, v)
		}
	}
	groupOf := map[string][]string{} // member UID → group names
	var davCards []vcard
	for _, col := range collections {
		if !strings.HasPrefix(col, "addressbook") {
			continue
		}
		for _, item := range b.DAVItems[col] {
			for _, v := range splitCards(item) {
				if isGroup, members := v.group(); isGroup {
					name := unescapeText(v.first("FN"))
					for _, m := range members {
						groupOf[m] = append(groupOf[m], name)
					}
					continue
				}
				davCards = append(davCards, v)
			}
		}
	}
	for _, v := range davCards {
		v.cats = groupOf[normUID(v.first("UID"))]
		cards = append(cards, v)
	}
	// The same contact twice (in the webmail and on the phone, or twice in
	// one address book) goes out once: the fuller card, with the group
	// names of both.
	at := map[string]int{}
	var unique []vcard
	for _, v := range cards {
		k := v.key()
		i, dup := at[k]
		if !dup {
			at[k] = len(unique)
			unique = append(unique, v)
			continue
		}
		cats := append(append([]string(nil), unique[i].cats...), v.cats...)
		if len(v.lines) > len(unique[i].lines) {
			unique[i] = v
		}
		unique[i].cats = cats
	}
	if len(unique) > 0 {
		var vcf bytes.Buffer
		for _, v := range unique {
			v.write(&vcf)
		}
		e.Contacts, e.VCF, e.CSV = len(unique), vcf.Bytes(), outlookCSV(unique)
	}

	// Calendars: Roundcube's, then cpdavd's.
	z := newZone(tz)
	byCal := map[int][]source.RCEvent{}
	for _, ev := range b.Events {
		byCal[ev.CalendarID] = append(byCal[ev.CalendarID], ev)
	}
	cals := append([]source.RCCalendar(nil), b.Calendars...)
	known := map[int]bool{}
	for _, c := range cals {
		known[c.ID] = true
	}
	for id := range byCal {
		if !known[id] {
			cals = append(cals, source.RCCalendar{ID: id})
		}
	}
	sort.SliceStable(cals, func(i, j int) bool { return cals[i].ID < cals[j].ID })
	for _, c := range cals {
		var items [][]string
		events := 0
		for _, ev := range byCal[c.ID] {
			lines := z.eventLines(ev, b.Address, now)
			if lines == nil {
				continue
			}
			items = append(items, lines)
			if !ev.IsException {
				events++
			}
		}
		if events == 0 {
			continue
		}
		var zones [][]string
		if z.lines != nil {
			zones = [][]string{z.lines}
		}
		name := strings.TrimSpace(c.Name)
		if defaultNames[strings.ToLower(name)] {
			name = ""
		}
		e.Calendars = append(e.Calendars, Calendar{Name: name, Events: events, ICS: calendarFile(name, zones, items)})
	}
	skipped := 0
	for _, col := range collections {
		if !strings.HasPrefix(col, "calendar") {
			continue
		}
		name := davNames[col]
		if defaultNames[strings.ToLower(name)] {
			name = ""
		}
		ics, events, skip := davCalendar(name, b.DAVItems[col])
		skipped += skip
		if events > 0 {
			e.Calendars = append(e.Calendars, Calendar{Name: name, Events: events, ICS: ics})
		}
	}

	// Signatures, the same one once with every identity that uses it.
	idx := map[string]int{}
	for _, id := range b.Identities {
		sig := strings.TrimSpace(id.Signature)
		if sig == "" {
			continue
		}
		who := strings.TrimSpace(id.Email)
		if n := strings.TrimSpace(id.Name); n != "" {
			who = n + " <" + who + ">"
		}
		s := Signature{HTML: id.HTML, Identities: []string{who}}
		if id.HTML {
			s.Body, s.Text = SanitizeHTML(sig), PlainText(sig)
		} else {
			s.Body, s.Text = sig, sig
		}
		key := fmt.Sprint(s.HTML) + "|" + s.Body
		if i, ok := idx[key]; ok {
			e.Signatures[i].Identities = append(e.Signatures[i].Identities, who)
			continue
		}
		idx[key] = len(e.Signatures)
		e.Signatures = append(e.Signatures, s)
	}

	if b.EventAttachments > 0 {
		e.Left = append(e.Left, plural(b.EventAttachments, "file attached to calendar events", "files attached to calendar events")+" stay on cPanel")
	}
	if skipped > 0 {
		e.Left = append(e.Left, plural(skipped, "task or note", "tasks or notes")+" in the calendars stay on cPanel")
	}
	if b.DAVTooBig > 0 {
		e.Left = append(e.Left, plural(b.DAVTooBig, "calendar or contact item over 2 MB", "calendar or contact items over 2 MB")+" left out")
	}
	return e
}
