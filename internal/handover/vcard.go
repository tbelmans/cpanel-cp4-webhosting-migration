package handover

import (
	"bytes"
	"encoding/csv"
	"sort"
	"strings"
)

// ---- content lines (vCard and iCalendar share the syntax) --------------------

// unfold splits a text into its logical lines: a line that starts with a
// space or a tab continues the one before (RFC 6350 3.2, RFC 5545 3.1).
func unfold(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")) && len(out) > 0 {
			out[len(out)-1] += l[1:]
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
	}
	return out
}

// fold writes a logical line as lines of at most 75 octets, without
// splitting a UTF-8 character, each ended by CRLF.
func fold(b *bytes.Buffer, line string) {
	first := true
	for len(line) > 0 {
		max := 75
		if !first {
			max = 74 // the leading space counts
		}
		n := len(line)
		if n > max {
			n = max
			for n > 0 && line[n]&0xC0 == 0x80 { // do not cut inside a character
				n--
			}
		}
		if !first {
			b.WriteByte(' ')
		}
		b.WriteString(line[:n])
		b.WriteString("\r\n")
		line = line[n:]
		first = false
	}
}

// prop is one content line: group.NAME;params:value.
type prop struct {
	name   string // upper case, without its group
	params map[string]string
	value  string
}

// parseLine splits a content line. The value starts at the first colon
// that is not inside a quoted parameter value.
func parseLine(l string) prop {
	inQuote := false
	colon := -1
	for i, r := range l {
		if r == '"' {
			inQuote = !inQuote
		}
		if r == ':' && !inQuote {
			colon = i
			break
		}
	}
	if colon < 0 {
		return prop{name: strings.ToUpper(l)}
	}
	head, value := l[:colon], l[colon+1:]
	parts := splitUnquoted(head, ';')
	name := strings.ToUpper(parts[0])
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	p := prop{name: name, value: value, params: map[string]string{}}
	for _, kv := range parts[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok { // vCard 2.1: TEL;CELL:…
			p.params["TYPE"] = strings.TrimSpace(strings.ToUpper(p.params["TYPE"] + "," + kv))
			continue
		}
		k = strings.ToUpper(k)
		v = strings.Trim(v, `"`)
		if old := p.params[k]; old != "" {
			v = old + "," + v
		}
		p.params[k] = v
	}
	return p
}

func splitUnquoted(s string, sep rune) []string {
	var out []string
	inQuote := false
	start := 0
	for i, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case r == sep && !inQuote:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// splitValue splits a structured value (N, ADR, ORG) or a list
// (CATEGORIES) at unescaped separators and unescapes the parts.
func splitValue(v string, sep byte) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\\' && i+1 < len(v) {
			i++
			switch v[i] {
			case 'n', 'N':
				cur.WriteByte('\n')
			default:
				cur.WriteByte(v[i])
			}
			continue
		}
		if c == sep {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	return append(out, cur.String())
}

func unescapeText(v string) string { return strings.Join(splitValue(v, 0), "") }

// escapeText escapes a TEXT value (RFC 6350 3.4, RFC 5545 3.3.11).
func escapeText(s string) string {
	r := strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`)
	return r.Replace(s)
}

// ---- vCards ------------------------------------------------------------------

// vcard is one contact: its logical lines between BEGIN and END.
type vcard struct {
	lines []string
	cats  []string // categories to add (group names)
}

// splitCards finds the vCards in a text.
func splitCards(text string) []vcard {
	var out []vcard
	var cur *vcard
	for _, l := range unfold(text) {
		p := parseLine(l)
		switch {
		case p.name == "BEGIN" && strings.EqualFold(p.value, "VCARD"):
			cur = &vcard{}
		case p.name == "END" && strings.EqualFold(p.value, "VCARD"):
			if cur != nil && len(cur.lines) > 0 {
				out = append(out, *cur)
			}
			cur = nil
		case cur != nil:
			cur.lines = append(cur.lines, l)
		}
	}
	return out
}

func (c vcard) props(name string) []prop {
	var out []prop
	for _, l := range c.lines {
		if p := parseLine(l); p.name == name {
			out = append(out, p)
		}
	}
	return out
}

func (c vcard) first(name string) string {
	if ps := c.props(name); len(ps) > 0 {
		return ps[0].value
	}
	return ""
}

func normUID(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	return strings.TrimPrefix(v, "urn:uuid:")
}

// group reports whether the card is a contact group (vCard 4 KIND, or
// Apple's X-ADDRESSBOOKSERVER-KIND), with its members' UIDs.
func (c vcard) group() (bool, []string) {
	kind := strings.ToLower(c.first("KIND") + c.first("X-ADDRESSBOOKSERVER-KIND"))
	if kind != "group" {
		return false, nil
	}
	var members []string
	for _, n := range []string{"MEMBER", "X-ADDRESSBOOKSERVER-MEMBER"} {
		for _, p := range c.props(n) {
			members = append(members, normUID(p.value))
		}
	}
	return true, members
}

// key is what makes two cards the same contact: the name, email
// addresses, phone numbers, postal addresses and company, compared without
// case, spacing or phone punctuation. The same person stored by Roundcube
// and synced by a phone differs only in UID, REV, PRODID, the types and the
// order of the lines. A card with none of them is compared on its text.
func (c vcard) key() string {
	norm := func(v string) string { return strings.ToLower(strings.Join(strings.Fields(unescapeText(v)), " ")) }
	list := func(name string, f func(string) string) string {
		var out []string
		for _, p := range c.props(name) {
			if v := f(p.value); v != "" {
				out = append(out, v)
			}
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	digits := func(v string) string {
		var d strings.Builder
		for _, r := range v {
			if r >= '0' && r <= '9' {
				d.WriteRune(r)
			}
		}
		return d.String()
	}
	adr := func(v string) string { return norm(strings.ReplaceAll(v, ";", " ")) }
	name, emails, tels := norm(c.first("FN")), list("EMAIL", norm), list("TEL", digits)
	if name == "" && emails == "" && tels == "" {
		return "text:" + strings.Join(c.lines, "\n")
	}
	return name + "|" + emails + "|" + tels + "|" + list("ADR", adr) + "|" + norm(strings.ReplaceAll(c.first("ORG"), ";", " "))
}

// write puts the card out, with its group names merged into CATEGORIES.
func (c vcard) write(b *bytes.Buffer) {
	var cats []string
	seen := map[string]bool{}
	addCat := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[strings.ToLower(s)] {
			seen[strings.ToLower(s)] = true
			cats = append(cats, s)
		}
	}
	fold(b, "BEGIN:VCARD")
	for _, l := range c.lines {
		if p := parseLine(l); p.name == "CATEGORIES" && len(c.cats) > 0 {
			for _, v := range splitValue(p.value, ',') {
				addCat(v)
			}
			continue
		}
		fold(b, l)
	}
	if len(c.cats) > 0 {
		for _, v := range c.cats {
			addCat(v)
		}
		esc := make([]string, len(cats))
		for i, v := range cats {
			esc[i] = escapeText(v)
		}
		fold(b, "CATEGORIES:"+strings.Join(esc, ","))
	}
	fold(b, "END:VCARD")
}

// minimalCard is a card for a Roundcube contact without a stored vCard.
func minimalCard(name, first, surname, email string) vcard {
	c := vcard{lines: []string{"VERSION:3.0"}}
	if name == "" {
		name = strings.TrimSpace(first + " " + surname)
	}
	if name == "" {
		name = email
	}
	c.lines = append(c.lines, "N:"+escapeText(surname)+";"+escapeText(first)+";;;", "FN:"+escapeText(name))
	for _, e := range strings.Split(email, ",") {
		if e = strings.TrimSpace(e); e != "" {
			c.lines = append(c.lines, "EMAIL;TYPE=INTERNET:"+e)
		}
	}
	return c
}

// ---- Outlook CSV -------------------------------------------------------------

// outlookColumns are the headers of Outlook's own contact export, which its
// import wizard (and Outlook on the web) map without help.
var outlookColumns = []string{
	"First Name", "Middle Name", "Last Name", "Title", "Suffix", "Company", "Department", "Job Title",
	"Business Street", "Business City", "Business State", "Business Postal Code", "Business Country/Region",
	"Home Street", "Home City", "Home State", "Home Postal Code", "Home Country/Region",
	"Business Phone", "Business Fax", "Home Phone", "Mobile Phone", "Other Phone",
	"E-mail Address", "E-mail 2 Address", "E-mail 3 Address", "Web Page", "Birthday", "Notes", "Categories",
}

func col(name string) int {
	for i, c := range outlookColumns {
		if c == name {
			return i
		}
	}
	panic("unknown Outlook column " + name)
}

// outlookRow maps a card to Outlook's columns.
func outlookRow(c vcard) []string {
	row := make([]string, len(outlookColumns))
	set := func(name, v string) {
		if i := col(name); row[i] == "" {
			row[i] = strings.TrimSpace(v)
		}
	}
	if n := c.first("N"); n != "" {
		f := splitValue(n, ';')
		for len(f) < 5 {
			f = append(f, "")
		}
		set("Last Name", f[0])
		set("First Name", f[1])
		set("Middle Name", f[2])
		set("Title", f[3])
		set("Suffix", f[4])
	}
	if row[col("First Name")] == "" && row[col("Last Name")] == "" {
		set("First Name", unescapeText(c.first("FN")))
	}
	if o := c.first("ORG"); o != "" {
		f := splitValue(o, ';')
		set("Company", f[0])
		if len(f) > 1 {
			set("Department", f[1])
		}
	}
	set("Job Title", unescapeText(c.first("TITLE")))
	for i, p := range c.props("EMAIL") {
		if i < 3 {
			set([]string{"E-mail Address", "E-mail 2 Address", "E-mail 3 Address"}[i], p.value)
		}
	}
	for _, p := range c.props("TEL") {
		t := strings.ToLower(p.params["TYPE"])
		switch {
		case strings.Contains(t, "fax"):
			set("Business Fax", p.value)
		case strings.Contains(t, "cell"), strings.Contains(t, "mobile"), strings.Contains(t, "iphone"):
			set("Mobile Phone", p.value)
		case strings.Contains(t, "work"):
			set("Business Phone", p.value)
		case strings.Contains(t, "home"):
			set("Home Phone", p.value)
		default:
			set("Other Phone", p.value)
		}
	}
	for _, p := range c.props("ADR") {
		f := splitValue(p.value, ';')
		for len(f) < 7 {
			f = append(f, "")
		}
		street := strings.TrimSpace(strings.TrimSpace(f[1] + " " + f[2]))
		kind := "Business"
		if strings.Contains(strings.ToLower(p.params["TYPE"]), "home") {
			kind = "Home"
		}
		if row[col(kind+" Street")] != "" || row[col(kind+" City")] != "" {
			continue
		}
		set(kind+" Street", street)
		set(kind+" City", f[3])
		set(kind+" State", f[4])
		set(kind+" Postal Code", f[5])
		set(kind+" Country/Region", f[6])
	}
	set("Web Page", c.first("URL"))
	if bd := c.first("BDAY"); len(bd) >= 10 && bd[4] == '-' {
		set("Birthday", bd[:10])
	} else if len(bd) == 8 {
		set("Birthday", bd[:4]+"-"+bd[4:6]+"-"+bd[6:8])
	}
	set("Notes", unescapeText(c.first("NOTE")))
	cats := c.cats
	for _, p := range c.props("CATEGORIES") {
		cats = append(cats, splitValue(p.value, ',')...)
	}
	set("Categories", strings.Join(cats, ";"))
	return row
}

// outlookCSV is the cards as an Outlook contacts CSV: UTF-8 with a byte
// order mark (Outlook needs it to read accents), CRLF line ends.
func outlookCSV(cards []vcard) []byte {
	var b bytes.Buffer
	b.WriteString("\uFEFF")
	w := csv.NewWriter(&b)
	w.UseCRLF = true
	_ = w.Write(outlookColumns)
	for _, c := range cards {
		_ = w.Write(outlookRow(c))
	}
	w.Flush()
	return b.Bytes()
}
