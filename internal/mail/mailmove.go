package mail

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
	"time"
)

// The mails of the mail migration, in the same layout and languages as
// the website's: an announcement when the move is planned, "action
// needed" on the day for domains whose DNS the customer manages (and a
// reminder), and "moved" with the new settings once the MX points at CP4.

// MailDomainRecords are the records a customer sets for one domain.
type MailDomainRecords struct {
	Domain      string
	Nameservers []string
	Records     []MailRecord
}

// MailRecord is one record to set.
type MailRecord struct{ Type, Name, Value string }

// MailboxLogin is a mailbox and its login on the new platform.
type MailboxLogin struct{ Address, Login string }

// MailAnnounce tells the customer when their mail moves.
type MailAnnounce struct {
	To, ClientName, Language string
	Domains                  []string // the mail domains that move
	Date                     time.Time
	// OwnDNS are the domains whose DNS the customer manages: they will
	// change records on the day.
	OwnDNS []string
}

// MailDNSAction gives the records to set, for the domains whose DNS the
// customer manages. Reminder: the records were sent before and have not
// changed yet.
type MailDNSAction struct {
	To, ClientName, Language string
	Domains                  []MailDomainRecords
	Reminder                 bool
}

// MailMoved tells the customer their mail has moved, with the settings.
type MailMoved struct {
	To, ClientName, Language string
	Domains                  []string
	Mailboxes                []MailboxLogin
	ClientHost, WebmailURL   string
}

type mailMoveCopy struct {
	Greeting, GreetingNone string
	Signoff                string
	Months                 [12]string
	Weekdays               [7]string // Sunday first
	// Announcement
	AnnSubject, AnnHeading, AnnIntro, AnnKeep, AnnChange, AnnOwnDNS, AnnNoAction string
	// Action needed / reminder
	ActSubject, ActRemSubject, ActHeading, ActIntro, ActRemIntro, ActDomain string
	ColType, ColName, ColValue, ActNoteMX, ActNoteSPF, ActAfter             string
	// Moved
	MovSubject, MovHeading, MovDone, MovSettings, MovIncoming, MovOutgoing, MovPassword   string
	MovIncomingValue, MovOutgoingValue, MovPasswordValue, MovLogins, ColAddress, ColLogin string
	MovAuto, MovWebmail, MovWebmailButton, MovNotMoved                                    string
}

var mailMoveLanguages = map[string]mailMoveCopy{
	"nl": {
		Greeting: "Beste %s,", GreetingNone: "Beste klant,",
		Signoff:  "Vragen of hulp nodig? Antwoord gerust op deze mail.",
		Months:   [12]string{"januari", "februari", "maart", "april", "mei", "juni", "juli", "augustus", "september", "oktober", "november", "december"},
		Weekdays: [7]string{"zondag", "maandag", "dinsdag", "woensdag", "donderdag", "vrijdag", "zaterdag"},

		AnnSubject:  "Je e-mail verhuist op %s naar ons nieuwe platform",
		AnnHeading:  "Je e-mail verhuist op %s",
		AnnIntro:    "Op %s verhuizen we de mailboxen van %s naar het nieuwe mailplatform van Xenius.",
		AnnKeep:     "Je e-mailadressen, je wachtwoorden en al je mails en mappen gaan mee. Tijdens de verhuis blijft je mail gewoon binnenkomen: er gaat niets verloren.",
		AnnChange:   "Na de verhuis heeft je mailprogramma (Outlook, Apple Mail, je smartphone) nieuwe instellingen nodig. Die sturen we je op de dag zelf, met de gegevens per mailbox.",
		AnnOwnDNS:   "Je domeinnaam %s gebruikt nameservers die Xenius niet beheert. Op %s pas je daarom zelf enkele DNS-records aan bij de partij die je DNS beheert. De exacte records sturen we je die ochtend.",
		AnnNoAction: "Je hoeft nu niets te doen.",

		ActSubject:    "Actie nodig: pas vandaag de e-mailrecords van %s aan",
		ActRemSubject: "Herinnering: pas de e-mailrecords van %s aan",
		ActHeading:    "Je e-mail verhuist: pas je DNS-records aan",
		ActIntro:      "Vandaag verhuizen we je mailboxen naar het nieuwe mailplatform; al je mails staan er al klaar. Om de verhuis af te ronden moeten deze records aangepast worden bij de partij die je DNS beheert.",
		ActRemIntro:   "We zien nog geen wijziging aan je e-mailrecords. Tot ze aangepast zijn, komt je mail nog op de oude server binnen. Wil je deze records aanpassen bij de partij die je DNS beheert?",
		ActDomain:     "%s (nameservers: %s)",
		ColType:       "Type", ColName: "Naam", ColValue: "Waarde",
		ActNoteMX:  "Verwijder de andere MX-records.",
		ActNoteSPF: "Er mag maar één SPF-record zijn (een TXT-record dat begint met v=spf1): vervang het bestaande door deze waarde.",
		ActAfter:   "Zodra de records aangepast zijn, komt nieuwe mail op het nieuwe platform binnen. Mail die door caching nog even bij de oude server aankomt, zetten wij er de dagen erna vanzelf bij. Je hoeft ons niets te laten weten: zodra we de wijziging zien, krijg je de nieuwe instellingen voor je mailprogramma.",

		MovSubject:       "Je e-mail is verhuisd: de nieuwe instellingen voor je mailprogramma",
		MovHeading:       "Je e-mail is verhuisd",
		MovDone:          "De mailboxen van %s staan nu op het nieuwe mailplatform van Xenius. Je e-mailadressen en wachtwoorden zijn dezelfde gebleven en al je mails en mappen zijn meeverhuisd.",
		MovSettings:      "Stel je mailprogramma in met deze gegevens:",
		MovIncoming:      "Inkomende server (IMAP)",
		MovOutgoing:      "Uitgaande server (SMTP)",
		MovPassword:      "Wachtwoord",
		MovIncomingValue: "%s, poort 993, SSL/TLS",
		MovOutgoingValue: "%s, poort 465 (SSL/TLS) of 587 (STARTTLS)",
		MovPasswordValue: "ongewijzigd",
		MovLogins:        "Je gebruikersnaam per mailbox:",
		ColAddress:       "E-mailadres", ColLogin: "Gebruikersnaam",
		MovAuto:          "Outlook en de meeste smartphones vinden de nieuwe instellingen vaak zelf: geef dan je e-mailadres en wachtwoord op.",
		MovWebmail:       "Je mail lezen kan ook in je browser.",
		MovWebmailButton: "Naar webmail",
		MovNotMoved:      "Contactpersonen en handtekeningen die je in de oude webmail bewaarde, zijn niet meeverhuisd.",
	},
	"fr": {
		Greeting: "Bonjour %s,", GreetingNone: "Bonjour,",
		Signoff:  "Une question ou besoin d'aide ? Répondez simplement à cet e-mail.",
		Months:   [12]string{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
		Weekdays: [7]string{"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"},

		AnnSubject:  "Votre messagerie déménage le %s vers notre nouvelle plateforme",
		AnnHeading:  "Votre messagerie déménage le %s",
		AnnIntro:    "Le %s, nous déménageons les boîtes mail de %s vers la nouvelle plateforme de messagerie de Xenius.",
		AnnKeep:     "Vos adresses e-mail, vos mots de passe et tous vos messages et dossiers suivent. Pendant le déménagement, vos e-mails continuent d'arriver : rien ne se perd.",
		AnnChange:   "Après le déménagement, votre logiciel de messagerie (Outlook, Apple Mail, votre smartphone) aura besoin de nouveaux réglages. Nous vous les envoyons le jour même, avec les données de chaque boîte.",
		AnnOwnDNS:   "Votre nom de domaine %s utilise des serveurs de noms que Xenius ne gère pas. Le %s, vous modifierez donc vous-même quelques enregistrements DNS chez votre gestionnaire DNS. Nous vous enverrons les enregistrements exacts ce matin-là.",
		AnnNoAction: "Vous n'avez rien à faire pour l'instant.",

		ActSubject:    "Action requise : modifiez aujourd'hui les enregistrements e-mail de %s",
		ActRemSubject: "Rappel : modifiez les enregistrements e-mail de %s",
		ActHeading:    "Votre messagerie déménage : modifiez vos enregistrements DNS",
		ActIntro:      "Aujourd'hui, nous déménageons vos boîtes mail vers la nouvelle plateforme ; tous vos messages y sont déjà. Pour terminer, ces enregistrements doivent être modifiés chez votre gestionnaire DNS.",
		ActRemIntro:   "Nous ne voyons pas encore de changement dans vos enregistrements e-mail. Tant qu'ils ne sont pas modifiés, vos e-mails arrivent encore sur l'ancien serveur. Pouvez-vous modifier ces enregistrements chez votre gestionnaire DNS ?",
		ActDomain:     "%s (serveurs de noms : %s)",
		ColType:       "Type", ColName: "Nom", ColValue: "Valeur",
		ActNoteMX:  "Supprimez les autres enregistrements MX.",
		ActNoteSPF: "Il ne peut y avoir qu'un seul enregistrement SPF (un enregistrement TXT qui commence par v=spf1) : remplacez l'existant par cette valeur.",
		ActAfter:   "Dès que les enregistrements sont modifiés, les nouveaux e-mails arrivent sur la nouvelle plateforme. Ceux qui arrivent encore sur l'ancien serveur à cause du cache, nous les y ajoutons automatiquement les jours suivants. Inutile de nous prévenir : dès que nous voyons le changement, vous recevez les nouveaux réglages pour votre logiciel de messagerie.",

		MovSubject:       "Votre messagerie a déménagé : les nouveaux réglages pour votre logiciel",
		MovHeading:       "Votre messagerie a déménagé",
		MovDone:          "Les boîtes mail de %s sont maintenant sur la nouvelle plateforme de messagerie de Xenius. Vos adresses e-mail et vos mots de passe n'ont pas changé, et tous vos messages et dossiers ont suivi.",
		MovSettings:      "Configurez votre logiciel de messagerie avec ces données :",
		MovIncoming:      "Serveur entrant (IMAP)",
		MovOutgoing:      "Serveur sortant (SMTP)",
		MovPassword:      "Mot de passe",
		MovIncomingValue: "%s, port 993, SSL/TLS",
		MovOutgoingValue: "%s, port 465 (SSL/TLS) ou 587 (STARTTLS)",
		MovPasswordValue: "inchangé",
		MovLogins:        "Votre nom d'utilisateur par boîte :",
		ColAddress:       "Adresse e-mail", ColLogin: "Nom d'utilisateur",
		MovAuto:          "Outlook et la plupart des smartphones trouvent souvent les nouveaux réglages tout seuls : indiquez alors votre adresse e-mail et votre mot de passe.",
		MovWebmail:       "Vous pouvez aussi lire vos e-mails dans votre navigateur.",
		MovWebmailButton: "Vers le webmail",
		MovNotMoved:      "Les contacts et signatures enregistrés dans l'ancien webmail n'ont pas suivi.",
	},
	"en": {
		Greeting: "Dear %s,", GreetingNone: "Dear customer,",
		Signoff:  "Questions or need help? Just reply to this email.",
		Months:   [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		Weekdays: [7]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},

		AnnSubject:  "Your email moves to our new platform on %s",
		AnnHeading:  "Your email moves on %s",
		AnnIntro:    "On %s we move the mailboxes of %s to the new Xenius mail platform.",
		AnnKeep:     "Your email addresses, your passwords and all your messages and folders come along. During the move your mail keeps arriving: nothing is lost.",
		AnnChange:   "After the move your mail app (Outlook, Apple Mail, your phone) needs new settings. We send them to you on the day itself, with the details for each mailbox.",
		AnnOwnDNS:   "Your domain %s uses name servers Xenius does not manage. On %s you therefore change a few DNS records yourself, with whoever manages your DNS. We send you the exact records that morning.",
		AnnNoAction: "There is nothing you need to do now.",

		ActSubject:    "Action needed: change the email records of %s today",
		ActRemSubject: "Reminder: change the email records of %s",
		ActHeading:    "Your email is moving: change your DNS records",
		ActIntro:      "Today we move your mailboxes to the new mail platform; all your messages are already there. To finish the move, these records have to be changed with whoever manages your DNS.",
		ActRemIntro:   "We do not see a change to your email records yet. Until they are changed, your mail still arrives on the old server. Could you change these records with whoever manages your DNS?",
		ActDomain:     "%s (name servers: %s)",
		ColType:       "Type", ColName: "Name", ColValue: "Value",
		ActNoteMX:  "Remove the other MX records.",
		ActNoteSPF: "There may be only one SPF record (a TXT record that starts with v=spf1): replace the existing one with this value.",
		ActAfter:   "As soon as the records are changed, new mail arrives on the new platform. Mail that still reaches the old server for a while because of caching, we add automatically over the following days. No need to let us know: as soon as we see the change, you get the new settings for your mail app.",

		MovSubject:       "Your email has moved: the new settings for your mail app",
		MovHeading:       "Your email has moved",
		MovDone:          "The mailboxes of %s are now on the new Xenius mail platform. Your email addresses and passwords stayed the same, and all your messages and folders came along.",
		MovSettings:      "Set up your mail app with these details:",
		MovIncoming:      "Incoming server (IMAP)",
		MovOutgoing:      "Outgoing server (SMTP)",
		MovPassword:      "Password",
		MovIncomingValue: "%s, port 993, SSL/TLS",
		MovOutgoingValue: "%s, port 465 (SSL/TLS) or 587 (STARTTLS)",
		MovPasswordValue: "unchanged",
		MovLogins:        "Your user name per mailbox:",
		ColAddress:       "Email address", ColLogin: "User name",
		MovAuto:          "Outlook and most phones often find the new settings themselves: then enter your email address and password.",
		MovWebmail:       "You can also read your mail in your browser.",
		MovWebmailButton: "Go to webmail",
		MovNotMoved:      "Contacts and signatures you kept in the old webmail did not move.",
	},
}

func mailMoveCopyFor(lang string) mailMoveCopy { return mailMoveLanguages[LanguageFor(lang)] }

// longDate is "maandag 15 december 2026" in the mail's language.
func (c mailMoveCopy) longDate(t time.Time) string {
	return fmt.Sprintf("%s %d %s %d", c.Weekdays[t.Weekday()], t.Day(), c.Months[t.Month()-1], t.Year())
}

func (c mailMoveCopy) greeting(name string) string {
	if n := strings.TrimSpace(name); n != "" {
		return fmt.Sprintf(c.Greeting, n)
	}
	return c.GreetingNone
}

func joinDomains(d []string) string {
	switch len(d) {
	case 0:
		return ""
	case 1:
		return d[0]
	}
	return strings.Join(d[:len(d)-1], ", ") + " & " + d[len(d)-1]
}

var mailMoveTmpl = template.Must(template.New("mail-move").Parse(`
{{ define "head" }}<p style="margin:0 0 20px;font-size:20px;line-height:1.35;color:#062D2A;font-weight:700">{{ . }}</p>{{ end }}
{{ define "sign" }}<p style="margin:28px 0 0;padding-top:20px;border-top:1px solid #e2eae8;font-size:13px;color:#4a615e">{{ . }}</p>{{ end }}
{{ define "callout" }}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;background-color:#fdfaea;border-radius:10px">
  <tr><td width="4" style="width:4px;background-color:#F7E788;font-size:0;line-height:0">&nbsp;</td>
  <td style="padding:16px 18px;font-family:Helvetica,Arial,sans-serif;font-size:14px;line-height:1.6;color:#14302d">{{ . }}</td></tr></table>{{ end }}

{{ define "announce" }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 14px">{{ .Intro }}</p>
<p style="margin:0 0 14px">{{ .Keep }}</p>
<p style="margin:0 0 14px">{{ .Change }}</p>
{{ range .OwnDNS }}<p style="margin:0 0 14px;font-weight:700;color:#062D2A">{{ . }}</p>{{ end }}
{{ if .NoAction }}<p style="margin:0 0 14px">{{ .NoAction }}</p>{{ end }}
{{ template "sign" .Signoff }}
{{ end }}

{{ define "action" }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 20px">{{ .Intro }}</p>
{{ range .Domains }}
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Title }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 18px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px;background-color:#fdfaea;border-radius:10px">
  <tr>
    <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;color:#5c7a76">{{ $.ColType }}</td>
    <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;color:#5c7a76">{{ $.ColName }}</td>
    <td style="padding:6px 8px;border-bottom:1px solid #ece4b8;font-size:12px;color:#5c7a76">{{ $.ColValue }}</td>
  </tr>
  {{ range .Records }}
  <tr>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-weight:700;color:#062D2A">{{ .Type }}</td>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px">{{ .Name }}</td>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px;font-weight:700;color:#062D2A;word-break:break-all">{{ .Value }}</td>
  </tr>
  {{ end }}
</table>
{{ end }}
<p style="margin:0 0 4px;color:#4a615e">{{ .NoteMX }}</p>
<p style="margin:0 0 20px;color:#4a615e">{{ .NoteSPF }}</p>
<p style="margin:0 0 14px">{{ .After }}</p>
{{ template "sign" .Signoff }}
{{ end }}

{{ define "moved" }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 20px">{{ .Done }}</p>
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Settings }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px">
  {{ range .SettingsRows }}
  <tr>
    <td style="padding:8px;border-bottom:1px solid #e2eae8;color:#4a615e">{{ index . 0 }}</td>
    <td style="padding:8px;border-bottom:1px solid #e2eae8;font-weight:700;color:#062D2A">{{ index . 1 }}</td>
  </tr>
  {{ end }}
</table>
{{ if .Mailboxes }}
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Logins }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px">
  <tr>
    <td style="padding:6px 8px;border-bottom:1px solid #e2eae8;font-size:12px;color:#5c7a76">{{ .ColAddress }}</td>
    <td style="padding:6px 8px;border-bottom:1px solid #e2eae8;font-size:12px;color:#5c7a76">{{ .ColLogin }}</td>
  </tr>
  {{ range .Mailboxes }}
  <tr>
    <td style="padding:8px;border-bottom:1px solid #e2eae8">{{ .Address }}</td>
    <td style="padding:8px;border-bottom:1px solid #e2eae8;font-family:Menlo,Consolas,monospace;font-size:13px;font-weight:700;color:#062D2A">{{ .Login }}</td>
  </tr>
  {{ end }}
</table>
{{ end }}
<p style="margin:0 0 14px">{{ .Auto }}</p>
<p style="margin:0 0 14px">{{ .Webmail }}</p>
{{ if .WebmailURL }}
<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px"><tr>
  <td style="background-color:#287870;border-radius:10px">
    <a href="{{ .WebmailURL }}" style="display:inline-block;padding:13px 26px;font-family:Helvetica,Arial,sans-serif;font-size:15px;font-weight:700;color:#ffffff;text-decoration:none">{{ .WebmailButton }}</a>
  </td>
</tr></table>
{{ end }}
<p style="margin:0 0 14px;color:#4a615e">{{ .NotMoved }}</p>
{{ template "sign" .Signoff }}
{{ end }}
`))

func render(name, title string, data map[string]any) (string, error) {
	var body bytes.Buffer
	if err := mailMoveTmpl.ExecuteTemplate(&body, name, data); err != nil {
		return "", err
	}
	return wrapInShell(title, template.HTML(body.String())) // #nosec G203 -- escaped by mailMoveTmpl
}

// Render builds the announcement.
func (m MailAnnounce) Render() (Message, error) {
	if len(m.Domains) == 0 || m.Date.IsZero() {
		return Message{}, fmt.Errorf("domains and a date are needed")
	}
	c := mailMoveCopyFor(m.Language)
	date := c.longDate(m.Date)
	domains := joinDomains(m.Domains)
	var own []string
	for _, d := range m.OwnDNS {
		own = append(own, fmt.Sprintf(c.AnnOwnDNS, d, date))
	}
	noAction := c.AnnNoAction
	data := map[string]any{
		"Heading": fmt.Sprintf(c.AnnHeading, date), "Greeting": c.greeting(m.ClientName),
		"Intro": fmt.Sprintf(c.AnnIntro, date, domains), "Keep": c.AnnKeep, "Change": c.AnnChange,
		"OwnDNS": own, "NoAction": noAction, "Signoff": c.Signoff,
	}
	html, err := render("announce", data["Heading"].(string), data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s\n\n%s\n\n", data["Heading"], data["Greeting"], data["Intro"], c.AnnKeep, c.AnnChange)
	for _, o := range own {
		fmt.Fprintf(&t, "%s\n\n", o)
	}
	fmt.Fprintf(&t, "%s\n\n%s\n\nXenius BV\n", noAction, c.Signoff)
	return Message{To: m.To, Subject: fmt.Sprintf(c.AnnSubject, date), HTML: html, Text: t.String()}, nil
}

// Render builds the "action needed" mail, or its reminder.
func (m MailDNSAction) Render() (Message, error) {
	if len(m.Domains) == 0 {
		return Message{}, fmt.Errorf("no domain to give records for")
	}
	c := mailMoveCopyFor(m.Language)
	var names []string
	type dom struct {
		Title   string
		Records []MailRecord
	}
	var doms []dom
	for _, d := range m.Domains {
		names = append(names, d.Domain)
		ns := strings.Join(d.Nameservers, ", ")
		if ns == "" {
			ns = "?"
		}
		doms = append(doms, dom{Title: fmt.Sprintf(c.ActDomain, d.Domain, ns), Records: d.Records})
	}
	subject, intro := c.ActSubject, c.ActIntro
	if m.Reminder {
		subject, intro = c.ActRemSubject, c.ActRemIntro
	}
	data := map[string]any{
		"Heading": c.ActHeading, "Greeting": c.greeting(m.ClientName), "Intro": intro, "Domains": doms,
		"ColType": c.ColType, "ColName": c.ColName, "ColValue": c.ColValue,
		"NoteMX": c.ActNoteMX, "NoteSPF": c.ActNoteSPF, "After": c.ActAfter, "Signoff": c.Signoff,
	}
	html, err := render("action", c.ActHeading, data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n", c.ActHeading, data["Greeting"], intro)
	for _, d := range doms {
		fmt.Fprintf(&t, "%s\n", d.Title)
		for _, r := range d.Records {
			fmt.Fprintf(&t, "  %-6s %-28s %s\n", r.Type, r.Name, r.Value)
		}
		t.WriteString("\n")
	}
	fmt.Fprintf(&t, "- %s\n- %s\n\n%s\n\n%s\n\nXenius BV\n", c.ActNoteMX, c.ActNoteSPF, c.ActAfter, c.Signoff)
	return Message{To: m.To, Subject: fmt.Sprintf(subject, joinDomains(names)), HTML: html, Text: t.String()}, nil
}

// Render builds the "moved" mail.
func (m MailMoved) Render() (Message, error) {
	if len(m.Domains) == 0 || m.ClientHost == "" {
		return Message{}, fmt.Errorf("domains and the mail server name are needed")
	}
	c := mailMoveCopyFor(m.Language)
	rows := [][2]string{
		{c.MovIncoming, fmt.Sprintf(c.MovIncomingValue, m.ClientHost)},
		{c.MovOutgoing, fmt.Sprintf(c.MovOutgoingValue, m.ClientHost)},
		{c.MovPassword, c.MovPasswordValue},
	}
	webmail := m.WebmailURL
	if webmail != "" && !strings.HasPrefix(webmail, "https://") && !strings.HasPrefix(webmail, "http://") {
		webmail = "https://" + webmail
	}
	data := map[string]any{
		"Heading": c.MovHeading, "Greeting": c.greeting(m.ClientName), "Done": fmt.Sprintf(c.MovDone, joinDomains(m.Domains)),
		"Settings": c.MovSettings, "SettingsRows": rows, "Logins": c.MovLogins, "Mailboxes": m.Mailboxes,
		"ColAddress": c.ColAddress, "ColLogin": c.ColLogin, "Auto": c.MovAuto, "Webmail": c.MovWebmail,
		"WebmailURL": webmail, "WebmailButton": c.MovWebmailButton, "NotMoved": c.MovNotMoved, "Signoff": c.Signoff,
	}
	html, err := render("moved", c.MovHeading, data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s\n", c.MovHeading, data["Greeting"], data["Done"], c.MovSettings)
	for _, r := range rows {
		fmt.Fprintf(&t, "  %s: %s\n", r[0], r[1])
	}
	if len(m.Mailboxes) > 0 {
		fmt.Fprintf(&t, "\n%s\n", c.MovLogins)
		for _, b := range m.Mailboxes {
			fmt.Fprintf(&t, "  %s: %s\n", b.Address, b.Login)
		}
	}
	fmt.Fprintf(&t, "\n%s\n\n%s", c.MovAuto, c.MovWebmail)
	if webmail != "" {
		fmt.Fprintf(&t, " %s", webmail)
	}
	fmt.Fprintf(&t, "\n\n%s\n\n%s\n\nXenius BV\n", c.MovNotMoved, c.Signoff)
	return Message{To: m.To, Subject: c.MovSubject, HTML: html, Text: t.String()}, nil
}
