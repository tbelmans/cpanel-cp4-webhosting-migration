package mail

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func testHandover(lang string) Handover {
	return Handover{
		To: "info@example.be", Language: lang, Contacts: 124,
		VCF: []byte("BEGIN:VCARD\r\nFN:Jan\r\nEND:VCARD\r\n"), CSV: []byte("\uFEFFFirst Name\r\nJan\r\n"),
		Calendars: []HandoverCalendar{
			{Events: 312, ICS: []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n")},
			{Name: "Équipe & co", Events: 1, ICS: []byte("BEGIN:VCALENDAR\r\nX-WR-CALNAME:team\r\nEND:VCALENDAR\r\n")},
		},
		Signatures: []HandoverSignature{
			{Identities: []string{"Jan <jan@example.be>", "info@example.be"}, HTML: true, Body: "<b>Jan</b><br>Voorbeeld BV", Text: "Jan\nVoorbeeld BV"},
			{Identities: []string{"x@example.be"}, Body: "<not html> & co", Text: "<not html> & co"},
		},
		WebmailURL: "https://webmail.xenius.be",
	}
}

// parts reads a stored message back: its headers, its text and HTML, and
// its attachments by file name.
func parts(t *testing.T, raw []byte) (*mail.Message, string, string, map[string][]byte) {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	var text, html string
	var walk func(ct string, body io.Reader)
	walk = func(ct string, body io.Reader) {
		mt, params, err := mime.ParseMediaType(ct)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(mt, "multipart/") {
			t.Fatalf("not multipart: %s", mt)
		}
		r := multipart.NewReader(body, params["boundary"])
		for {
			p, err := r.NextPart()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			pct := p.Header.Get("Content-Type")
			if strings.HasPrefix(pct, "multipart/") {
				walk(pct, p)
				continue
			}
			data, _ := io.ReadAll(p) // the reader decodes nothing: base64 by hand
			dec := decodeB64(t, data)
			switch {
			case p.FileName() != "" && strings.HasPrefix(p.Header.Get("Content-Disposition"), "attachment"):
				files[p.FileName()] = dec
			case strings.HasPrefix(pct, "text/plain"):
				text = string(dec)
			case strings.HasPrefix(pct, "text/html"):
				html = string(dec)
			}
		}
	}
	walk(m.Header.Get("Content-Type"), m.Body)
	return m, text, html, files
}

func TestHandoverMessage(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	cfg := Config{From: "Xenius Support <support@xenius.be>", FromName: "Xenius"}
	want := map[string]struct {
		subject string
		files   []string
		labels  []string
	}{
		"nl": {"Je contactpersonen, agenda's en handtekeningen uit je oude mailbox",
			[]string{"contactpersonen.vcf", "contactpersonen-outlook.csv", "agenda.ics", "agenda-Equipe-co.ics"},
			[]string{"Contactpersonen", "Importeren", "Importeer van bestand", "Importeer groepstoewijzingen", "Allemaal (maak groepen aan indien nodig)", "Vervang het complete adresboek", "Instellingen", "Identiteiten", "Ondertekening", "Opgemaakt (HTML)", "Opslaan", "Door komma's gescheiden waarden"}},
		"fr": {"Vos contacts, agendas et signatures de votre ancienne boîte mail",
			[]string{"contacts.vcf", "contacts-outlook.csv", "agenda.ics", "agenda-Equipe-co.ics"},
			[]string{"Importer d’un fichier", "Importer les affectations de groupe", "Tous (créer les groupes si nécessaire)", "Remplacer le carnet d’adresses entier", "Paramètres", "Identités", "Enregistrer", "Valeurs séparées par une virgule"}},
		"en": {"Your contacts, calendars and signatures from your old mailbox",
			[]string{"contacts.vcf", "contacts-outlook.csv", "calendar.ics", "calendar-Equipe-co.ics"},
			[]string{"Import from file", "Import group assignments", "All (create groups if necessary)", "Replace the entire address book", "Settings", "Identities", "Signature", "Save", "Comma Separated Values"}},
	}
	for lang, w := range want {
		h := testHandover(lang)
		raw, err := h.Bytes(cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("\r")) {
			t.Errorf("%s: a Maildir file has LF line ends", lang)
		}
		m, text, html, files := parts(t, raw)
		subject, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
		if subject != w.subject || m.Header.Get("To") != "<info@example.be>" || !strings.Contains(m.Header.Get("From"), "support@xenius.be") {
			t.Errorf("%s headers: %q %q %q", lang, subject, m.Header.Get("To"), m.Header.Get("From"))
		}
		for i, name := range w.files {
			src := [][]byte{h.VCF, h.CSV, h.Calendars[0].ICS, h.Calendars[1].ICS}[i]
			if !bytes.Equal(files[name], src) {
				t.Errorf("%s: attachment %s = %q", lang, name, files[name])
			}
		}
		if len(files) != 4 {
			t.Errorf("%s: attachments %v", lang, files)
		}
		for _, l := range w.labels {
			if !strings.Contains(html, l) && !strings.Contains(html, strings.ReplaceAll(l, "'", "&#39;")) {
				t.Errorf("%s: the HTML misses %q", lang, l)
			}
			if !strings.Contains(text, l) {
				t.Errorf("%s: the text misses %q", lang, l)
			}
		}
		for _, part := range []string{text, html} {
			for _, bad := range []string{"%!", "%s", "%d", "**"} {
				if strings.Contains(part, bad) {
					t.Errorf("%s: leftover %q", lang, bad)
				}
			}
		}
		if !strings.Contains(html, "<b>Jan</b><br>Voorbeeld BV") || !strings.Contains(html, "&lt;not html&gt; &amp; co") || !strings.Contains(text, "<not html> & co") {
			t.Errorf("%s: signatures:\n%s", lang, html)
		}
		if !strings.Contains(text, "312") || !strings.Contains(text, "124") || !strings.Contains(text, "webmail.xenius.be") {
			t.Errorf("%s text:\n%s", lang, text)
		}
	}
}

func TestHandoverOnlyWhatThereIs(t *testing.T) {
	h := Handover{To: "info@example.be", Language: "nl", Contacts: 1, VCF: []byte("x")}
	m, err := h.Render()
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Je contactpersonen uit je oude mailbox" || strings.Contains(m.Text, "AGENDA") || strings.Contains(m.Text, "HANDTEKENING") ||
		!strings.Contains(m.Text, "contactpersonen.vcf: 1 contactpersoon") || strings.Contains(m.Text, "Outlook (Windows)") {
		t.Errorf("contacts only, without a CSV:\n%s\n%s", m.Subject, m.Text)
	}
	if _, err := (Handover{To: "a@b.be"}).Render(); err == nil {
		t.Error("an empty handover must not render")
	}
	if _, err := testHandover("nl").Bytes(Config{}, time.Now()); err == nil {
		t.Error("no sender must be an error")
	}
}

func decodeB64(t *testing.T, data []byte) []byte {
	t.Helper()
	out, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(data)), ""))
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	return out
}
