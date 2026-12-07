package handover

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/source"
)

// ---- iCalendar components ----------------------------------------------------

// component is one child of a VCALENDAR (VEVENT, VTODO, VTIMEZONE…): its
// logical lines from BEGIN to END, nested alarms included.
type component struct {
	kind  string
	lines []string
}

func (c component) first(name string) string {
	for _, l := range c.lines[1:] {
		if p := parseLine(l); p.name == name {
			return p.value
		}
		if strings.HasPrefix(strings.ToUpper(l), "BEGIN:") {
			break // not into a nested VALARM
		}
	}
	return ""
}

// components lists the children of the VCALENDARs in a text.
func components(text string) []component {
	var out []component
	depth := 0
	var cur *component
	for _, l := range unfold(text) {
		p := parseLine(l)
		switch p.name {
		case "BEGIN":
			depth++
			if depth == 2 {
				cur = &component{kind: strings.ToUpper(p.value)}
			}
		}
		if cur != nil {
			cur.lines = append(cur.lines, l)
		}
		if p.name == "END" {
			if depth == 2 && cur != nil {
				out = append(out, *cur)
				cur = nil
			}
			depth--
		}
	}
	return out
}

// calendarFile writes a VCALENDAR with the given time zones and items.
func calendarFile(name string, zones, items [][]string) []byte {
	var b bytes.Buffer
	for _, l := range []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Xenius//cpmigrate//EN", "CALSCALE:GREGORIAN"} {
		fold(&b, l)
	}
	if name != "" {
		fold(&b, "X-WR-CALNAME:"+escapeText(name))
	}
	for _, z := range zones {
		for _, l := range z {
			fold(&b, l)
		}
	}
	for _, it := range items {
		for _, l := range it {
			fold(&b, l)
		}
	}
	fold(&b, "END:VCALENDAR")
	return b.Bytes()
}

// davCalendar merges the items of one cpdavd calendar into one file: its
// events with the time zones they use. Tasks and journal entries are left
// out (counted in skipped).
func davCalendar(name string, items []string) (ics []byte, events, skipped int) {
	var zones, evs [][]string
	seenTZ := map[string]bool{}
	uids := map[string]bool{}
	for _, it := range items {
		for _, c := range components(it) {
			switch c.kind {
			case "VTIMEZONE":
				id := c.first("TZID")
				if !seenTZ[id] {
					seenTZ[id] = true
					zones = append(zones, c.lines)
				}
			case "VEVENT":
				evs = append(evs, c.lines)
				uid := c.first("UID")
				if uid == "" {
					uid = fmt.Sprint(len(evs))
				}
				uids[uid] = true
			default:
				skipped++
			}
		}
	}
	if len(evs) == 0 {
		return nil, 0, skipped
	}
	return calendarFile(name, zones, evs), len(uids), skipped
}

// ---- Roundcube's calendar (database driver) ----------------------------------

// zone is the server's time zone as an iCalendar TZID with its VTIMEZONE.
// Event times stay in it, so a weekly meeting keeps its hour across the
// change to and from summer time. A zone this cannot describe falls back
// to UTC.
type zone struct {
	loc   *time.Location
	tzid  string // "" writes UTC
	lines []string
}

func newZone(name string) zone {
	loc, err := time.LoadLocation(name)
	if err != nil || name == "" || name == "UTC" || name == "Etc/UTC" {
		return zone{loc: time.UTC}
	}
	y := time.Now().Year()
	_, std := time.Date(y, 1, 15, 12, 0, 0, 0, loc).Zone()
	_, dst := time.Date(y, 7, 15, 12, 0, 0, 0, loc).Zone()
	stdName, _ := time.Date(y, 1, 15, 12, 0, 0, 0, loc).Zone()
	dstName, _ := time.Date(y, 7, 15, 12, 0, 0, 0, loc).Zone()
	z := zone{loc: loc, tzid: name}
	if std == dst {
		z.lines = []string{"BEGIN:VTIMEZONE", "TZID:" + name, "BEGIN:STANDARD", "DTSTART:19700101T000000",
			"TZOFFSETFROM:" + offset(std), "TZOFFSETTO:" + offset(std), "TZNAME:" + stdName, "END:STANDARD", "END:VTIMEZONE"}
		return z
	}
	// The European rule: summer time from the last Sunday of March to the
	// last Sunday of October, changing at 01:00 UTC. Other rules: UTC.
	for _, m := range []time.Month{time.March, time.October} {
		at := lastSunday(y, m).Add(time.Hour)
		_, before := at.Add(-time.Minute).In(loc).Zone()
		_, after := at.Add(time.Minute).In(loc).Zone()
		want := [2]int{std, dst}
		if m == time.October {
			want = [2]int{dst, std}
		}
		if before != want[0] || after != want[1] {
			return zone{loc: time.UTC}
		}
	}
	z.lines = []string{"BEGIN:VTIMEZONE", "TZID:" + name,
		"BEGIN:DAYLIGHT", "TZOFFSETFROM:" + offset(std), "TZOFFSETTO:" + offset(dst), "TZNAME:" + dstName,
		fmt.Sprintf("DTSTART:19810329T%02d0000", 1+std/3600), "RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU", "END:DAYLIGHT",
		"BEGIN:STANDARD", "TZOFFSETFROM:" + offset(dst), "TZOFFSETTO:" + offset(std), "TZNAME:" + stdName,
		fmt.Sprintf("DTSTART:19961027T%02d0000", 1+dst/3600), "RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU", "END:STANDARD",
		"END:VTIMEZONE"}
	return z
}

func lastSunday(y int, m time.Month) time.Time {
	t := time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	for t.Weekday() != time.Sunday {
		t = t.AddDate(0, 0, -1)
	}
	return t
}

func offset(sec int) string {
	sign := '+'
	if sec < 0 {
		sign, sec = '-', -sec
	}
	return fmt.Sprintf("%c%02d%02d", sign, sec/3600, sec%3600/60)
}

const dbTime = "2006-01-02 15:04:05"

// local parses a time Roundcube stored in the server's zone.
func (z zone) local(s string) (time.Time, bool) {
	t, err := time.ParseInLocation(dbTime, strings.TrimSpace(s), z.loc)
	return t, err == nil && t.Year() > 1900
}

// prop writes NAME;TZID=…:local time, or NAME:UTC time.
func (z zone) prop(name string, t time.Time) string {
	if z.tzid == "" {
		return name + ":" + t.UTC().Format("20060102T150405Z")
	}
	return name + ";TZID=" + z.tzid + ":" + t.In(z.loc).Format("20060102T150405")
}

func utcStamp(s string) (string, bool) {
	t, err := time.ParseInLocation(dbTime, strings.TrimSpace(s), time.UTC)
	if err != nil || t.Year() < 1900 {
		return "", false
	}
	return t.Format("20060102T150405Z"), true
}

var (
	rruleKeys   = map[string]bool{"FREQ": true, "UNTIL": true, "COUNT": true, "INTERVAL": true, "BYSECOND": true, "BYMINUTE": true, "BYHOUR": true, "BYDAY": true, "BYMONTHDAY": true, "BYYEARDAY": true, "BYWEEKNO": true, "BYMONTH": true, "BYSETPOS": true, "WKST": true}
	dateOnly    = regexp.MustCompile(`^\d{8}$`)
	dateTime    = regexp.MustCompile(`^\d{8}T\d{6}Z?$`)
	statusOK    = map[string]bool{"TENTATIVE": true, "CONFIRMED": true, "CANCELLED": true}
	roleOK      = map[string]bool{"CHAIR": true, "REQ-PARTICIPANT": true, "OPT-PARTICIPANT": true, "NON-PARTICIPANT": true}
	partstatOK  = map[string]bool{"NEEDS-ACTION": true, "ACCEPTED": true, "DECLINED": true, "TENTATIVE": true, "DELEGATED": true}
	legacyAlarm = regexp.MustCompile(`^([+-]?)(\d+)([SMHDW])$`)
	isoDuration = regexp.MustCompile(`^[+-]?P[0-9DTWHMS]+$`)
)

// recurrence turns the driver's rule ("FREQ=WEEKLY;BYDAY=MO;EXDATE=…")
// into RRULE, EXDATE and RDATE lines.
func (z zone) recurrence(rule string, start time.Time, allDay bool) []string {
	var rr []string
	var out []string
	dates := func(name, v string) {
		for _, d := range strings.Split(v, ",") {
			d = strings.TrimSpace(d)
			switch {
			case allDay && len(d) >= 8:
				out = append(out, name+";VALUE=DATE:"+d[:8])
			case dateOnly.MatchString(d):
				t, err := time.ParseInLocation("20060102", d, z.loc)
				if err == nil {
					t = time.Date(t.Year(), t.Month(), t.Day(), start.Hour(), start.Minute(), start.Second(), 0, z.loc)
					out = append(out, z.prop(name, t))
				}
			case dateTime.MatchString(d):
				var t time.Time
				var err error
				if strings.HasSuffix(d, "Z") {
					t, err = time.Parse("20060102T150405Z", d)
				} else {
					t, err = time.ParseInLocation("20060102T150405", d, z.loc)
				}
				if err == nil {
					out = append(out, z.prop(name, t))
				}
			}
		}
	}
	for _, part := range strings.Split(rule, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		k = strings.ToUpper(k)
		if !ok || v == "" {
			continue
		}
		switch {
		case k == "EXDATE" || k == "RDATE":
			dates(k, v)
		case k == "UNTIL":
			// RFC 5545: a date for all-day events, else UTC.
			switch {
			case allDay && len(v) >= 8:
				v = v[:8]
			case !allDay && dateOnly.MatchString(v):
				if t, err := time.ParseInLocation("20060102", v, z.loc); err == nil {
					v = t.Add(24*time.Hour - time.Second).UTC().Format("20060102T150405Z")
				}
			case !allDay && dateTime.MatchString(v) && !strings.HasSuffix(v, "Z"):
				if t, err := time.ParseInLocation("20060102T150405", v, z.loc); err == nil {
					v = t.UTC().Format("20060102T150405Z")
				}
			}
			rr = append(rr, k+"="+v)
		case rruleKeys[k]:
			rr = append(rr, k+"="+v)
		}
	}
	if containsFreq(rr) {
		out = append([]string{"RRULE:" + strings.Join(sortFreqFirst(rr), ";")}, out...)
	}
	return out
}

func containsFreq(rr []string) bool {
	for _, r := range rr {
		if strings.HasPrefix(r, "FREQ=") {
			return true
		}
	}
	return false
}

func sortFreqFirst(rr []string) []string {
	sort.SliceStable(rr, func(i, j int) bool { return strings.HasPrefix(rr[i], "FREQ=") && !strings.HasPrefix(rr[j], "FREQ=") })
	return rr
}

// alarmLines turns the driver's alarms (JSON, or the older "-15M:DISPLAY")
// into VALARMs that only show a reminder.
func alarmLines(raw, title string) []string {
	type alarm struct {
		Action  string `json:"action"`
		Trigger any    `json:"trigger"`
		Related string `json:"related"`
	}
	var alarms []alarm
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "[") {
		_ = json.Unmarshal([]byte(raw), &alarms)
	} else if raw != "" {
		trig, action, _ := strings.Cut(raw, ":")
		alarms = []alarm{{Action: action, Trigger: trig}}
	}
	if title == "" {
		title = "Reminder"
	}
	var out []string
	for _, a := range alarms {
		trig, _ := a.Trigger.(string)
		trig = strings.TrimSpace(trig)
		line := ""
		switch {
		case strings.HasPrefix(trig, "@"):
			if t, err := time.Parse(time.RFC3339, trig[1:]); err == nil {
				line = "TRIGGER;VALUE=DATE-TIME:" + t.UTC().Format("20060102T150405Z")
			} else if n, err := strconv.ParseInt(trig[1:], 10, 64); err == nil {
				line = "TRIGGER;VALUE=DATE-TIME:" + time.Unix(n, 0).UTC().Format("20060102T150405Z")
			}
		case isoDuration.MatchString(trig):
			line = "TRIGGER:" + trig
		case legacyAlarm.MatchString(trig):
			m := legacyAlarm.FindStringSubmatch(trig)
			sign := m[1]
			if sign == "+" {
				sign = ""
			}
			switch m[3] {
			case "D", "W":
				line = "TRIGGER:" + sign + "P" + m[2] + m[3]
			default:
				line = "TRIGGER:" + sign + "PT" + m[2] + m[3]
			}
		}
		if line == "" {
			continue
		}
		if strings.EqualFold(a.Related, "END") && strings.HasPrefix(line, "TRIGGER:") {
			line = "TRIGGER;RELATED=END:" + strings.TrimPrefix(line, "TRIGGER:")
		}
		out = append(out, "BEGIN:VALARM", "ACTION:DISPLAY", line, "DESCRIPTION:"+escapeText(title), "END:VALARM")
	}
	return out
}

// attendeeLines turns the driver's attendees (JSON) into ORGANIZER and
// ATTENDEE lines. No RSVP is asked: importing must not send invitations.
func attendeeLines(raw string) []string {
	var as []struct {
		Name   string `json:"name"`
		Email  string `json:"email"`
		Role   string `json:"role"`
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(raw), &as) != nil {
		return nil
	}
	var out []string
	for _, a := range as {
		email := strings.TrimSpace(a.Email)
		if email == "" || strings.ContainsAny(email, " \r\n;:\"") {
			continue
		}
		cn := ""
		if n := strings.Map(func(r rune) rune {
			if r == '"' || r == '\r' || r == '\n' {
				return -1
			}
			return r
		}, strings.TrimSpace(a.Name)); n != "" {
			cn = `;CN="` + n + `"`
		}
		role := strings.ToUpper(a.Role)
		if role == "ORGANIZER" {
			out = append(out, "ORGANIZER"+cn+":mailto:"+email)
			continue
		}
		params := cn
		if roleOK[role] {
			params += ";ROLE=" + role
		}
		if st := strings.ToUpper(a.Status); partstatOK[st] {
			params += ";PARTSTAT=" + st
		}
		out = append(out, "ATTENDEE"+params+":mailto:"+email)
	}
	return out
}

// eventLines is one row of the driver as a VEVENT. Instance rows (copies
// of a recurring event the driver stores for its own use) are not passed
// here: the master's RRULE stands for them.
func (z zone) eventLines(e source.RCEvent, mailbox string, now time.Time) []string {
	start, ok1 := z.local(e.Start)
	end, ok2 := z.local(e.End)
	if !ok1 {
		return nil
	}
	if !ok2 || end.Before(start) {
		end = start
	}
	uid := strings.TrimSpace(e.UID)
	if uid == "" {
		uid = fmt.Sprintf("cpmigrate-%d-%s", e.ID, mailbox)
	}
	l := []string{"BEGIN:VEVENT", "UID:" + uid}
	stamp, ok := utcStamp(e.Changed)
	if !ok {
		stamp = now.UTC().Format("20060102T150405Z")
	}
	l = append(l, "DTSTAMP:"+stamp)
	if c, ok := utcStamp(e.Created); ok {
		l = append(l, "CREATED:"+c)
	}
	if ok {
		l = append(l, "LAST-MODIFIED:"+stamp)
	}
	if e.AllDay {
		// Roundcube's all-day end is the last day; iCalendar's is the day after.
		last := end
		if last.Before(start) {
			last = start
		}
		l = append(l, "DTSTART;VALUE=DATE:"+start.Format("20060102"), "DTEND;VALUE=DATE:"+last.AddDate(0, 0, 1).Format("20060102"))
	} else {
		l = append(l, z.prop("DTSTART", start), z.prop("DTEND", end))
	}
	if e.IsException {
		inst := strings.TrimSpace(e.Instance)
		switch {
		case dateOnly.MatchString(inst):
			l = append(l, "RECURRENCE-ID;VALUE=DATE:"+inst)
		case dateTime.MatchString(inst):
			if t, err := time.ParseInLocation("20060102T150405", strings.TrimSuffix(inst, "Z"), z.loc); err == nil {
				if strings.HasSuffix(inst, "Z") {
					t, _ = time.Parse("20060102T150405Z", inst)
				}
				l = append(l, z.prop("RECURRENCE-ID", t))
			}
		default:
			if e.AllDay {
				l = append(l, "RECURRENCE-ID;VALUE=DATE:"+start.Format("20060102"))
			} else {
				l = append(l, z.prop("RECURRENCE-ID", start))
			}
		}
	} else if e.Recurrence != "" {
		l = append(l, z.recurrence(e.Recurrence, start, e.AllDay)...)
	}
	if e.Sequence > 0 {
		l = append(l, fmt.Sprintf("SEQUENCE:%d", e.Sequence))
	}
	l = append(l, "SUMMARY:"+escapeText(e.Title))
	for _, kv := range [][2]string{{"DESCRIPTION", e.Description}, {"LOCATION", e.Location}} {
		if strings.TrimSpace(kv[1]) != "" {
			l = append(l, kv[0]+":"+escapeText(kv[1]))
		}
	}
	if u := strings.TrimSpace(e.URL); u != "" && !strings.ContainsAny(u, "\r\n") {
		l = append(l, "URL:"+u)
	}
	if cats := strings.TrimSpace(e.Categories); cats != "" {
		var esc []string
		for _, c := range strings.Split(cats, ",") {
			if c = strings.TrimSpace(c); c != "" {
				esc = append(esc, escapeText(c))
			}
		}
		if len(esc) > 0 {
			l = append(l, "CATEGORIES:"+strings.Join(esc, ","))
		}
	}
	if st := strings.ToUpper(strings.TrimSpace(e.Status)); statusOK[st] {
		l = append(l, "STATUS:"+st)
	}
	if e.Priority > 0 && e.Priority <= 9 {
		l = append(l, fmt.Sprintf("PRIORITY:%d", e.Priority))
	}
	switch e.Sensitivity {
	case 1:
		l = append(l, "CLASS:PRIVATE")
	case 2:
		l = append(l, "CLASS:CONFIDENTIAL")
	}
	if e.FreeBusy == 0 {
		l = append(l, "TRANSP:TRANSPARENT")
	}
	l = append(l, attendeeLines(e.Attendees)...)
	l = append(l, alarmLines(e.Alarms, e.Title)...)
	return append(l, "END:VEVENT")
}
