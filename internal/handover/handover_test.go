package handover

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/xenius/cpanel-migration/internal/source"
)

// logical is a file's unfolded lines joined by "\n", for searching.
func logical(b []byte) string { return strings.Join(unfold(string(b)), "\n") }

// checkLines: CRLF ends, at most 75 octets per line, BEGIN/END balanced.
func checkLines(t *testing.T, name string, b []byte) {
	t.Helper()
	if !bytes.HasSuffix(b, []byte("\r\n")) || bytes.Contains(bytes.ReplaceAll(b, []byte("\r\n"), nil), []byte("\n")) {
		t.Errorf("%s: lines must end in CRLF", name)
	}
	depth := 0
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\r\n"), "\r\n") {
		if len(l) > 75 {
			t.Errorf("%s: line over 75 octets: %q", name, l)
		}
		switch {
		case strings.HasPrefix(l, "BEGIN:"):
			depth++
		case strings.HasPrefix(l, "END:"):
			depth--
		}
	}
	if depth != 0 {
		t.Errorf("%s: BEGIN/END not balanced (%d)", name, depth)
	}
}

func TestFoldKeepsCharacters(t *testing.T) {
	line := "NOTE:" + strings.Repeat("één twee drie ", 20)
	var b bytes.Buffer
	fold(&b, line)
	checkLines(t, "fold", append([]byte("BEGIN:X\r\n"), append(b.Bytes(), []byte("END:X\r\n")...)...))
	if got := unfold(b.String()); len(got) != 1 || got[0] != line {
		t.Errorf("unfold(fold(x)) = %q", got)
	}
}

func contactsBox() *source.HandoverBox {
	return &source.HandoverBox{
		Address: "info@example.be",
		Contacts: []source.RCContact{
			{ID: 1, VCard: "BEGIN:VCARD\nVERSION:3.0\nN:Peeters;Jan;;;\nFN:Jan Peeters\nEMAIL;TYPE=INTERNET:jan@example.be\nTEL;TYPE=CELL:+32 470 12 34 56\nEND:VCARD"},
			{ID: 2, Name: "Els Janssens", Email: "els@example.be"},
		},
		Groups:  map[int]string{7: "Klanten, vast", 8: "Leeg"},
		Members: map[int][]int{1: {7}},
		DAVItems: map[string][]string{
			"addressbook": {
				// Jan again, as the phone synced him: the same contact.
				"BEGIN:VCARD\r\nVERSION:3.0\r\nUID:jan-1\r\nFN:Jan Peeters\r\nEMAIL:JAN@example.be\r\nTEL;TYPE=cell:+32470123456\r\nEND:VCARD\r\n",
				"BEGIN:VCARD\nVERSION:3.0\nUID:urn:uuid:ABC\nFN:Piet\nN:;Piet;;;\nEMAIL:piet@example.be\nADR;TYPE=WORK:;;Straat 1;Antwerpen;;2000;België\nORG:Bedrijf;Verkoop\nNOTE:Lijn 1\\nLijn 2\nEND:VCARD",
			},
			"addressbook-9f1c": {
				"BEGIN:VCARD\nVERSION:3.0\nX-ADDRESSBOOKSERVER-KIND:group\nFN:Leveranciers\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:abc\nEND:VCARD",
			},
		},
	}
}

func TestContacts(t *testing.T) {
	e := Build(contactsBox(), "Europe/Brussels", time.Now())
	if e.Contacts != 3 {
		t.Fatalf("contacts = %d, want 3 (Jan once, Els, Piet; the group is not a contact)", e.Contacts)
	}
	checkLines(t, "vcf", e.VCF)
	cards := splitCards(string(e.VCF))
	byName := map[string]vcard{}
	for _, c := range cards {
		byName[unescapeText(c.first("FN"))] = c
	}
	if got := byName["Jan Peeters"].first("CATEGORIES"); got != `Klanten\, vast` {
		t.Errorf("Jan's categories = %q", got)
	}
	if got := byName["Piet"].first("CATEGORIES"); got != "Leveranciers" {
		t.Errorf("Piet's categories (from the Apple group) = %q", got)
	}
	if byName["Els Janssens"].first("EMAIL") != "els@example.be" {
		t.Errorf("Els without a stored vCard: %v", byName["Els Janssens"].lines)
	}
	if strings.Contains(string(e.VCF), "ADDRESSBOOKSERVER-KIND") {
		t.Error("the group card is in the file")
	}

	if !bytes.HasPrefix(e.CSV, []byte("\uFEFF")) {
		t.Error("the CSV has no byte order mark")
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(e.CSV, []byte("\uFEFF")))).ReadAll()
	if err != nil || len(rows) != 4 {
		t.Fatalf("csv: %v, %d rows", err, len(rows))
	}
	get := func(row []string, colName string) string { return row[col(colName)] }
	rowOf := map[string][]string{}
	for _, r := range rows[1:] {
		rowOf[get(r, "First Name")] = r
	}
	if r := rowOf["Jan"]; get(r, "Last Name") != "Peeters" || get(r, "Mobile Phone") != "+32 470 12 34 56" || get(r, "Categories") != "Klanten, vast" {
		t.Errorf("Jan in the CSV: %q", r)
	}
	if r := rowOf["Piet"]; get(r, "Company") != "Bedrijf" || get(r, "Department") != "Verkoop" || get(r, "Business Street") != "Straat 1" ||
		get(r, "Business City") != "Antwerpen" || get(r, "Business Country/Region") != "België" || get(r, "Notes") != "Lijn 1\nLijn 2" {
		t.Errorf("Piet in the CSV: %q", r)
	}
}

func TestRoundcubeEvents(t *testing.T) {
	b := &source.HandoverBox{
		Address:   "info@example.be",
		Calendars: []source.RCCalendar{{ID: 1, Name: "Kalender"}},
		Events: []source.RCEvent{
			{ID: 1, CalendarID: 1, UID: "e1", Start: "2026-03-02 10:00:00", End: "2026-03-02 11:00:00", Created: "2026-02-01 08:00:00", Changed: "2026-02-02 08:00:00",
				Title: "Overleg, budget; Q1", Description: "Lijn1\nLijn2", FreeBusy: 1,
				Alarms:    `[{"action":"DISPLAY","trigger":"-PT15M"},{"action":"EMAIL","trigger":"@2026-03-01T09:00:00+01:00"}]`,
				Attendees: `[{"name":"Jan","email":"jan@example.be","role":"ORGANIZER"},{"name":"Els \"E\"","email":"els@example.be","role":"REQ-PARTICIPANT","status":"ACCEPTED","rsvp":true}]`},
			{ID: 2, CalendarID: 1, UID: "e2", Start: "2026-04-06 00:00:00", End: "2026-04-07 00:00:00", AllDay: true, Title: "Paasverlof", FreeBusy: 0},
			{ID: 3, CalendarID: 1, UID: "e3", Start: "2026-01-05 09:00:00", End: "2026-01-05 09:30:00", Title: "Weekstart", FreeBusy: 1,
				Recurrence: "FREQ=WEEKLY;INTERVAL=1;BYDAY=MO;UNTIL=20261231T230000Z;EXDATE=20260112T090000", Alarms: "-1H:DISPLAY"},
			{ID: 4, CalendarID: 1, RecurrenceID: 3, IsException: true, UID: "e3", Instance: "20260119T090000",
				Start: "2026-01-19 10:00:00", End: "2026-01-19 10:30:00", Title: "Weekstart (later)", FreeBusy: 1},
		},
	}
	e := Build(b, "Europe/Brussels", time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
	if len(e.Calendars) != 1 || e.Calendars[0].Events != 3 || e.Calendars[0].Name != "Kalender" {
		t.Fatalf("calendars: %+v", e.Calendars)
	}
	b.Calendars[0].Name = "Default" // the plugin's own first calendar goes out unnamed
	if e := Build(b, "Europe/Brussels", time.Now()); e.Calendars[0].Name != "" || strings.Contains(logical(e.Calendars[0].ICS), "X-WR-CALNAME") {
		t.Errorf("default calendar: %q", e.Calendars[0].Name)
	}
	ics := e.Calendars[0].ICS
	checkLines(t, "ics", ics)
	got := logical(ics)
	for _, want := range []string{
		"X-WR-CALNAME:Kalender", "TZID:Europe/Brussels", "TZOFFSETTO:+0200", "RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU",
		"DTSTART;TZID=Europe/Brussels:20260302T100000", "DTEND;TZID=Europe/Brussels:20260302T110000",
		"CREATED:20260201T080000Z", "DTSTAMP:20260202T080000Z",
		`SUMMARY:Overleg\, budget\; Q1`, `DESCRIPTION:Lijn1\nLijn2`,
		"TRIGGER:-PT15M", "TRIGGER;VALUE=DATE-TIME:20260301T080000Z",
		`ORGANIZER;CN="Jan":mailto:jan@example.be`, `ATTENDEE;CN="Els E";ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED:mailto:els@example.be`,
		"DTSTART;VALUE=DATE:20260406", "DTEND;VALUE=DATE:20260408", "TRANSP:TRANSPARENT",
		"RRULE:FREQ=WEEKLY;INTERVAL=1;BYDAY=MO;UNTIL=20261231T230000Z", "EXDATE;TZID=Europe/Brussels:20260112T090000", "TRIGGER:-PT1H",
		"RECURRENCE-ID;TZID=Europe/Brussels:20260119T090000", "DTSTART;TZID=Europe/Brussels:20260119T100000",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "RSVP") || strings.Contains(got, "METHOD") {
		t.Error("an import must not ask for replies")
	}
	if strings.Count(got, "BEGIN:VEVENT") != 4 {
		t.Errorf("want 4 VEVENTs (3 events, 1 exception):\n%s", got)
	}
}

func TestZoneFallback(t *testing.T) {
	z := newZone("UTC")
	at := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	if z.tzid != "" || z.prop("DTSTART", at) != "DTSTART:20260701T100000Z" {
		t.Errorf("UTC: %+v %s", z, z.prop("DTSTART", at))
	}
	if z := newZone("Europe/Brussels"); z.tzid != "Europe/Brussels" || len(z.lines) == 0 {
		t.Errorf("Brussels: %+v", z)
	}
	if z := newZone("Not/AZone"); z.tzid != "" {
		t.Errorf("unknown zone: %+v", z)
	}
}

func TestDAVCalendars(t *testing.T) {
	tz := "BEGIN:VTIMEZONE\nTZID:Europe/Brussels\nBEGIN:STANDARD\nDTSTART:19701025T030000\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\nEND:VTIMEZONE\n"
	ev := func(uid string) string {
		return "BEGIN:VCALENDAR\nVERSION:2.0\n" + tz + "BEGIN:VEVENT\nUID:" + uid + "\nDTSTART;TZID=Europe/Brussels:20260301T100000\nSUMMARY:x\nBEGIN:VALARM\nACTION:DISPLAY\nTRIGGER:-PT5M\nEND:VALARM\nEND:VEVENT\nEND:VCALENDAR\n"
	}
	b := &source.HandoverBox{
		Address: "info@example.be",
		DAVMeta: "[calendar]\ntype VCALENDAR\ndisplayname cPanel CalDAV Calendar\n[calendar-5a]\ndisplayname Werk\n[addressbook]\ndisplayname cPanel CardDAV Address Book\n",
		DAVItems: map[string][]string{
			"calendar":    {ev("a"), ev("b"), "BEGIN:VCALENDAR\nBEGIN:VTODO\nUID:t\nSUMMARY:taak\nEND:VTODO\nEND:VCALENDAR\n"},
			"calendar-5a": {ev("c")},
		},
	}
	e := Build(b, "Europe/Brussels", time.Now())
	if len(e.Calendars) != 2 || e.Calendars[0].Name != "" || e.Calendars[0].Events != 2 || e.Calendars[1].Name != "Werk" || e.Calendars[1].Events != 1 {
		t.Fatalf("calendars: %+v", e.Calendars)
	}
	got := logical(e.Calendars[0].ICS)
	if strings.Count(got, "BEGIN:VTIMEZONE") != 1 || strings.Count(got, "BEGIN:VALARM") != 2 || strings.Contains(got, "VTODO") {
		t.Errorf("merged calendar:\n%s", got)
	}
	checkLines(t, "dav", e.Calendars[0].ICS)
	if len(e.Left) != 1 || !strings.Contains(e.Left[0], "1 task or note") {
		t.Errorf("left: %v", e.Left)
	}
}

func TestSignatures(t *testing.T) {
	b := &source.HandoverBox{
		Address: "info@example.be",
		Identities: []source.RCIdentity{
			{Name: "Jan", Email: "jan@example.be", HTML: true, Signature: `<p onclick="x()"><b>Jan</b><script>alert(1)</script><br><a href="javascript:alert(1)">klik</a> <a href="https://example.be">site</a><iframe src="https://evil"></iframe><span style="color:red;background:url(x)">rood</span><custom>tekst</custom><img src="data:image/png;base64,iVBORw0KGgo="></p>`},
			{Name: "Info", Email: "info@example.be", HTML: true, Signature: `<p onclick="x()"><b>Jan</b><script>alert(1)</script><br><a href="javascript:alert(1)">klik</a> <a href="https://example.be">site</a><iframe src="https://evil"></iframe><span style="color:red;background:url(x)">rood</span><custom>tekst</custom><img src="data:image/png;base64,iVBORw0KGgo="></p>`},
			{Email: "jan@example.be", Signature: "Jan\n-- \nVoorbeeld BV"},
			{Email: "x@example.be", Signature: "   "},
		},
	}
	e := Build(b, "", time.Now())
	if len(e.Signatures) != 2 || len(e.Signatures[0].Identities) != 2 {
		t.Fatalf("signatures: %+v", e.Signatures)
	}
	got := e.Signatures[0].Body
	for _, bad := range []string{"onclick", "script", "alert", "javascript", "iframe", "url(", "<custom"} {
		if strings.Contains(strings.ToLower(got), bad) {
			t.Errorf("%q survived: %s", bad, got)
		}
	}
	for _, want := range []string{"<b>Jan</b>", `href="https://example.be"`, "tekst", "rood", `src="data:image/png;base64,iVBORw0KGgo="`} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lost: %s", want, got)
		}
	}
	if !strings.Contains(e.Signatures[0].Text, "Jan\nklik site") || e.Signatures[1].Body != "Jan\n-- \nVoorbeeld BV" || e.Signatures[1].HTML {
		t.Errorf("texts: %q / %+v", e.Signatures[0].Text, e.Signatures[1])
	}
}

func TestEmptyAndLanguage(t *testing.T) {
	if e := Build(&source.HandoverBox{Address: "a@b.be", Calendars: []source.RCCalendar{{ID: 1, Name: "Leeg"}}}, "", time.Now()); !e.Empty() || e.Summary() != "no contacts, calendars or signatures" {
		t.Errorf("empty: %+v %q", e, e.Summary())
	}
	for in, want := range map[string]string{"nl_NL": "nl", "fr_BE": "fr", "en_US": "en", "de_DE": "", "": "", "nl": "nl"} {
		if got := Language(in); got != want {
			t.Errorf("Language(%q) = %q", in, got)
		}
	}
}

func TestDuplicates(t *testing.T) {
	b := &source.HandoverBox{
		Address: "info@example.be",
		Contacts: []source.RCContact{
			{ID: 1, VCard: "BEGIN:VCARD\nVERSION:3.0\nFN:An\nEMAIL:an@example.be\nADR;TYPE=WORK:;;Kerkstraat 1;Gent;;9000;\nEND:VCARD"},
			{ID: 2, VCard: "BEGIN:VCARD\nVERSION:3.0\nFN:An\nEMAIL:an@example.be\nADR;TYPE=WORK:;;Markt 5;Brugge;;8000;\nEND:VCARD"},
			{ID: 3, VCard: "BEGIN:VCARD\nVERSION:3.0\nFN:Bart\nEMAIL:bart@example.be\nEND:VCARD"},
		},
		Groups:  map[int]string{1: "Webmail"},
		Members: map[int][]int{3: {1}},
		DAVItems: map[string][]string{"addressbook": {
			// Bart again, synced by a phone, with more on him.
			"BEGIN:VCARD\nVERSION:3.0\nUID:b\nFN:bart\nEMAIL;TYPE=WORK:Bart@Example.be\nNOTE:Leverancier\nBDAY:1980-02-03\nEND:VCARD",
			"BEGIN:VCARD\nVERSION:3.0\nX-ADDRESSBOOKSERVER-KIND:group\nFN:Telefoon\nX-ADDRESSBOOKSERVER-MEMBER:urn:uuid:b\nEND:VCARD",
		}},
	}
	e := Build(b, "", time.Now())
	if e.Contacts != 3 {
		t.Fatalf("contacts = %d, want 3: An twice (two addresses), Bart once", e.Contacts)
	}
	got := logical(e.VCF)
	if !strings.Contains(got, "NOTE:Leverancier") || !strings.Contains(got, "CATEGORIES:Webmail,Telefoon") {
		t.Errorf("Bart should be the fuller card with both groups:\n%s", got)
	}
}
