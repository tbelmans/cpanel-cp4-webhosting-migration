package mail

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
	"time"
)

// DNSChange asks a customer whose domain is on other nameservers to point
// it at the CP4 server: Xenius cannot change records it does not serve.
type DNSChange struct {
	To          string
	ClientName  string
	Domain      string
	Nameservers []string // the domain's current nameservers
	TargetIP    string   // the CP4 web server
	PreviewURL  string   // the site on CP4 (demo URL); optional
	Hosts       []string // names to point at TargetIP; default Domain and www.Domain
	Language    string   // "nl" (default), "fr", "en"
	// KeepMail are records that keep the domain's mail on the old server:
	// its MX or mail names lead through the names that move, so changing
	// those alone would take the mail to the web server.
	KeepMail []MailRecord
	// MailMove is where the domain's own mail move is.
	MailMove MailMoveState
	// Reminder: the mail was sent on SentOn and the names still do not
	// point at the new server.
	Reminder bool
	SentOn   time.Time
}

type dnsChangeCopy struct {
	Subject                                                       string
	Heading                                                       string
	Greeting                                                      string // %s = name; GreetingNone without one
	GreetingNone                                                  string
	Moved                                                         string
	External                                                      string
	Callout                                                       string
	ColType                                                       string
	ColName                                                       string
	ColValue                                                      string
	NoteAAAA                                                      string
	NoteCNAME                                                     string
	NoteMail                                                      string
	NoteMailKeep, NoteMailMoved, NoteMailWaiting, NoteMailPlanned string
	After                                                         string
	RemSubject, RemSent, RemIntro                                 string // the reminder: subject, "sent on %s", what is still to do
	Preview                                                       string
	Signoff                                                       string
}

var dnsChangeLanguages = map[string]dnsChangeCopy{
	"nl": {
		Subject:         "Actie nodig: pas de DNS van %s aan",
		Heading:         "Je website %s verhuist naar ons nieuwe platform",
		Greeting:        "Beste %s,",
		GreetingNone:    "Beste klant,",
		Moved:           "We hebben je website %s overgezet naar het nieuwe hostingplatform van Xenius. Om de verhuis af te ronden moet je domeinnaam naar de nieuwe server wijzen.",
		External:        "Je domeinnaam gebruikt nameservers die Xenius niet beheert (%s). Daarom kunnen wij de DNS-records niet zelf aanpassen: dat gebeurt bij de partij die je DNS beheert.",
		Callout:         "Pas deze records aan:",
		ColType:         "Type",
		ColName:         "Naam",
		ColValue:        "Waarde",
		NoteAAAA:        "Staan er AAAA-records voor %s of www.%s? Verwijder die.",
		NoteCNAME:       "Is www een CNAME naar %s? Laat die dan staan.",
		NoteMail:        "Laat je MX- en andere e-mailrecords ongewijzigd.",
		NoteMailKeep:    "De MX- en mailrecords in de tabel houden je e-mail op de oude server tot die apart verhuist: zonder deze records komt je e-mail op de webserver terecht. Laat je andere e-mailrecords ongewijzigd.",
		NoteMailMoved:   "Je e-mail staat al op het nieuwe mailplatform: laat je MX- en andere e-mailrecords zoals ze nu zijn.",
		NoteMailWaiting: "Voor je e-mail stuurden we je op %s aparte records: zet die tegelijk, dan blijft je e-mail werken.",
		NoteMailPlanned: "Je e-mail verhuist apart op %s; daarover krijg je een aparte mail.",
		After:           "Je website draait al op de nieuwe server. Zodra de records aangepast zijn, komen bezoekers er vanzelf terecht; door caching kan dat enkele uren duren. Je hoeft ons niets te laten weten.",
		RemSubject:      "Herinnering: pas de DNS van %s aan",
		RemSent:         "Op %s stuurden we je de records hieronder.",
		RemIntro:        "We zien nog geen wijziging: je domeinnaam wijst nog naar de oude server, dus je bezoekers komen nog niet op je website op het nieuwe platform terecht. Wil je deze records aanpassen bij de partij die je DNS beheert?",
		Preview:         "Bekijk je website op de nieuwe server",
		Signoff:         "Vragen of hulp nodig? Antwoord gerust op deze mail.",
	},
	"fr": {
		Subject:         "Action requise : modifiez le DNS de %s",
		Heading:         "Votre site %s déménage vers notre nouvelle plateforme",
		Greeting:        "Bonjour %s,",
		GreetingNone:    "Bonjour,",
		Moved:           "Nous avons transféré votre site %s vers la nouvelle plateforme d'hébergement de Xenius. Pour terminer le déménagement, votre nom de domaine doit pointer vers le nouveau serveur.",
		External:        "Votre nom de domaine utilise des serveurs de noms qui ne sont pas gérés par Xenius (%s). Nous ne pouvons donc pas modifier les enregistrements DNS nous-mêmes : cela se fait chez le gestionnaire de votre DNS.",
		Callout:         "Modifiez ces enregistrements :",
		ColType:         "Type",
		ColName:         "Nom",
		ColValue:        "Valeur",
		NoteAAAA:        "Il y a des enregistrements AAAA pour %s ou www.%s ? Supprimez-les.",
		NoteCNAME:       "www est un CNAME vers %s ? Laissez-le tel quel.",
		NoteMail:        "Ne modifiez pas vos enregistrements MX ni les autres enregistrements e-mail.",
		NoteMailKeep:    "Les enregistrements MX et e-mail du tableau gardent vos e-mails sur l'ancien serveur jusqu'à leur déménagement séparé : sans eux, vos e-mails arriveraient sur le serveur web. Ne modifiez pas vos autres enregistrements e-mail.",
		NoteMailMoved:   "Votre messagerie est déjà sur la nouvelle plateforme : laissez vos enregistrements MX et e-mail tels qu'ils sont.",
		NoteMailWaiting: "Pour votre messagerie, nous vous avons envoyé le %s des enregistrements séparés : modifiez-les en même temps, ainsi vos e-mails continuent de fonctionner.",
		NoteMailPlanned: "Votre messagerie déménage séparément le %s ; vous recevrez un e-mail séparé à ce sujet.",
		After:           "Votre site tourne déjà sur le nouveau serveur. Dès que les enregistrements sont modifiés, les visiteurs y arrivent automatiquement ; à cause du cache, cela peut prendre quelques heures. Vous n'avez pas besoin de nous prévenir.",
		RemSubject:      "Rappel : modifiez le DNS de %s",
		RemSent:         "Le %s, nous vous avons envoyé les enregistrements ci-dessous.",
		RemIntro:        "Nous ne voyons pas encore de changement : votre nom de domaine pointe encore vers l'ancien serveur, vos visiteurs n'arrivent donc pas encore sur votre site sur la nouvelle plateforme. Pouvez-vous modifier ces enregistrements chez le gestionnaire de votre DNS ?",
		Preview:         "Voir votre site sur le nouveau serveur",
		Signoff:         "Une question ou besoin d'aide ? Répondez simplement à cet e-mail.",
	},
	"en": {
		Subject:         "Action needed: update the DNS of %s",
		Heading:         "Your website %s is moving to our new platform",
		Greeting:        "Dear %s,",
		GreetingNone:    "Dear customer,",
		Moved:           "We have moved your website %s to Xenius' new hosting platform. To finish the move, your domain has to point to the new server.",
		External:        "Your domain uses nameservers that Xenius does not manage (%s), so we cannot change its DNS records ourselves: that is done wherever your DNS is managed.",
		Callout:         "Please change these records:",
		ColType:         "Type",
		ColName:         "Name",
		ColValue:        "Value",
		NoteAAAA:        "Are there AAAA records for %s or www.%s? Remove them.",
		NoteCNAME:       "Is www a CNAME to %s? Then leave it as it is.",
		NoteMail:        "Leave your MX and other email records unchanged.",
		NoteMailKeep:    "The MX and mail records in the table keep your email on the old server until it moves separately: without them your email would reach the web server. Leave your other email records unchanged.",
		NoteMailMoved:   "Your email is already on the new mail platform: leave your MX and other email records as they are now.",
		NoteMailWaiting: "For your email we sent you separate records on %s: set those at the same time, so your email keeps working.",
		NoteMailPlanned: "Your email moves separately on %s; you will get a separate mail about it.",
		After:           "Your website is already running on the new server. As soon as the records are changed, visitors reach it on their own; caching can make that take a few hours. There is no need to let us know.",
		RemSubject:      "Reminder: update the DNS of %s",
		RemSent:         "On %s we sent you the records below.",
		RemIntro:        "We do not see a change yet: your domain still points to the old server, so your visitors do not reach your website on the new platform yet. Could you change these records with whoever manages your DNS?",
		Preview:         "View your website on the new server",
		Signoff:         "Questions or need a hand? Just reply to this email.",
	},
}

// Languages are the languages the mail exists in.
var Languages = []string{"nl", "fr", "en"}

// LanguageFor maps a contact's language ("NL", "fr-BE", "") to one of
// Languages, Dutch by default.
func LanguageFor(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if _, ok := dnsChangeLanguages[l]; ok {
		return l
	}
	return "nl"
}

var dnsChangeTmpl = template.Must(template.New("dns-change").Parse(`
            <p style="margin:0 0 20px;font-size:20px;line-height:1.35;color:#062D2A;font-weight:700">{{ .Heading }}</p>

            <p style="margin:0 0 14px">{{ .Greeting }}</p>
            <p style="margin:0 0 14px">{{ .Moved }}</p>
            <p style="margin:0 0 20px">{{ .External }}</p>

            <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 24px;background-color:#fdfaea;border-radius:10px">
              <tr>
                <td width="4" style="width:4px;background-color:#F7E788;font-size:0;line-height:0">&nbsp;</td>
                <td style="padding:16px 18px;font-family:Helvetica,Arial,sans-serif;font-size:14px;line-height:1.6;color:#14302d">
                  <p style="margin:0 0 10px;font-weight:700;color:#062D2A">{{ .Callout }}</p>
                  <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 12px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px">
                    <tr>
                      <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;letter-spacing:0.06em;color:#5c7a76">{{ .ColType }}</td>
                      <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;letter-spacing:0.06em;color:#5c7a76">{{ .ColName }}</td>
                      <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;letter-spacing:0.06em;color:#5c7a76">{{ .ColValue }}</td>
                    </tr>
                    {{ range .Records }}
                    <tr>
                      <td style="padding:8px;border-bottom:1px solid #ece4b8;font-weight:700;color:#062D2A">{{ .Type }}</td>
                      <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px">{{ .Name }}</td>
                      <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px;font-weight:700;color:#062D2A">{{ .Value }}</td>
                    </tr>
                    {{ end }}
                  </table>
                  <p style="margin:0 0 4px;color:#4a615e">{{ .NoteAAAA }}</p>
                  <p style="margin:0 0 4px;color:#4a615e">{{ .NoteCNAME }}</p>
                  <p style="margin:0;color:#4a615e">{{ .NoteMail }}</p>
                </td>
              </tr>
            </table>

            {{ .MailClient }}
            <p style="margin:0 0 24px">{{ .After }}</p>

            {{ if .PreviewURL }}
            <table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr>
              <td style="background-color:#287870;border-radius:10px">
                <a href="{{ .PreviewURL }}" style="display:inline-block;padding:13px 26px;font-family:Helvetica,Arial,sans-serif;font-size:15px;font-weight:700;color:#ffffff;text-decoration:none">{{ .Preview }}</a>
              </td>
            </tr></table>
            {{ end }}

            <p style="margin:28px 0 0;padding-top:20px;border-top:1px solid #e2eae8;font-size:13px;color:#4a615e">{{ .Signoff }}</p>
`))

type dnsRecord struct{ Type, Name, Value string }

// Render builds the mail.
func (m DNSChange) Render() (Message, error) {
	if m.Domain == "" || m.TargetIP == "" {
		return Message{}, fmt.Errorf("domain and target IP are needed")
	}
	c := dnsChangeLanguages[LanguageFor(m.Language)]
	greeting := c.GreetingNone
	if n := strings.TrimSpace(m.ClientName); n != "" {
		greeting = fmt.Sprintf(c.Greeting, n)
	}
	ns := strings.Join(m.Nameservers, ", ")
	if ns == "" {
		ns = "?"
	}
	hosts := m.Hosts
	if len(hosts) == 0 {
		hosts = []string{m.Domain, "www." + m.Domain}
	}
	var records []dnsRecord
	for _, h := range hosts {
		records = append(records, dnsRecord{"A", h, m.TargetIP})
	}
	// The mail note: never "leave your MX unchanged" when that would break
	// the mail or contradict its own move.
	lang := LanguageFor(m.Language)
	noteMail := c.NoteMail
	var clientHosts []MailClientHost
	switch {
	case m.MailMove.Moved || m.MailMove.Waiting:
		noteMail = mailMoveLine(lang, m.MailMove, c.NoteMailMoved, c.NoteMailWaiting, "")
	case len(m.KeepMail) > 0:
		noteMail = c.NoteMailKeep
		for _, r := range m.KeepMail {
			records = append(records, dnsRecord{r.Type, r.Name, r.Value})
		}
		clientHosts = mailClientHosts(m.KeepMail)
	}
	if p := mailMoveLine(lang, MailMoveState{Planned: m.MailMove.Planned}, "", "", c.NoteMailPlanned); p != "" && !m.MailMove.Moved && !m.MailMove.Waiting {
		noteMail += " " + p
	}
	subject, moved := fmt.Sprintf(c.Subject, m.Domain), fmt.Sprintf(c.Moved, m.Domain)
	if m.Reminder {
		subject, moved = fmt.Sprintf(c.RemSubject, m.Domain), c.RemIntro
		if !m.SentOn.IsZero() {
			moved = fmt.Sprintf(c.RemSent, mailMoveCopyFor(lang).longDate(m.SentOn.Local())) + " " + moved
		}
	}
	preview := m.PreviewURL
	if preview != "" && !strings.HasPrefix(preview, "http://") && !strings.HasPrefix(preview, "https://") {
		preview = "https://" + preview
	}
	clientHTML, clientText, err := mailClientNotice(lang, clientHosts, true)
	if err != nil {
		return Message{}, err
	}
	data := map[string]any{
		"MailClient": clientHTML,
		"Heading":    fmt.Sprintf(c.Heading, m.Domain),
		"Greeting":   greeting,
		"Moved":      moved,
		"External":   fmt.Sprintf(c.External, ns),
		"Callout":    c.Callout,
		"ColType":    c.ColType,
		"ColName":    c.ColName,
		"ColValue":   c.ColValue,
		"Records":    records,
		"NoteAAAA":   fmt.Sprintf(c.NoteAAAA, m.Domain, m.Domain),
		"NoteCNAME":  fmt.Sprintf(c.NoteCNAME, m.Domain),
		"NoteMail":   noteMail,
		"After":      c.After,
		"PreviewURL": preview,
		"Preview":    c.Preview,
		"Signoff":    c.Signoff,
	}
	var body bytes.Buffer
	if err := dnsChangeTmpl.Execute(&body, data); err != nil {
		return Message{}, err
	}
	html, err := wrapInShell(fmt.Sprintf(c.Heading, m.Domain), template.HTML(body.String())) // #nosec G203 -- escaped by dnsChangeTmpl
	if err != nil {
		return Message{}, err
	}

	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s\n\n%s\n\n", data["Heading"], greeting, data["Moved"], data["External"], c.Callout)
	for _, r := range records {
		fmt.Fprintf(&t, "  %-5s %-28s %s\n", r.Type, r.Name, r.Value)
	}
	fmt.Fprintf(&t, "\n- %s\n- %s\n- %s\n\n", data["NoteAAAA"], data["NoteCNAME"], noteMail)
	if clientText != "" {
		fmt.Fprintf(&t, "%s\n\n", clientText)
	}
	fmt.Fprintf(&t, "%s\n", c.After)
	if preview != "" {
		fmt.Fprintf(&t, "\n%s: %s\n", c.Preview, preview)
	}
	fmt.Fprintf(&t, "\n%s\n\nXenius BV\n", c.Signoff)

	return Message{To: m.To, Subject: subject, HTML: html, Text: t.String()}, nil
}
