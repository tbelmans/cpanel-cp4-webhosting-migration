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

// MailMoveState is where a domain's mail move is, for the website mails
// (which must not contradict it).
type MailMoveState struct {
	Moved   bool      // the domain's mail is on the new platform
	Waiting bool      // the customer got the records to set for it, on SentOn
	SentOn  time.Time //
	Planned time.Time // the move's date, when it is planned and not started
}

// mailMoveLine says where the mail move is, in lang ("" when there is none).
func mailMoveLine(lang string, s MailMoveState, moved, waiting, planned string) string {
	c := mailMoveCopyFor(lang)
	switch {
	case s.Moved:
		return moved
	case s.Waiting:
		return fmt.Sprintf(waiting, c.longDate(s.SentOn))
	case !s.Planned.IsZero():
		return fmt.Sprintf(planned, c.longDate(s.Planned))
	}
	return ""
}

// MailRecord is one record to set.
type MailRecord struct{ Type, Name, Value string }

// MailAnnounce tells the customer when their mail moves.
type MailAnnounce struct {
	To, ClientName, Language string
	Domains                  []string // the mail domains that move
	Date                     time.Time
	// OwnDNS are the domains whose DNS the customer manages: they will
	// change records on the day.
	OwnDNS []string
	// ClientHost is the server mail apps use (default mail.xenius.be),
	// WebmailURL the webmail: the announcement gives the settings.
	ClientHost, WebmailURL string
}

// MailDNSAction gives the records to set, for the domains whose DNS the
// customer manages. Reminder: the records were sent before and have not
// changed yet.
type MailDNSAction struct {
	To, ClientName, Language string
	Domains                  []MailDomainRecords
	Reminder                 bool
	// SentOn is when the records were first sent (a reminder names it).
	SentOn time.Time
	// SPFOnly: the MX already points at the new servers, only the SPF
	// record is still missing (Domains then carry just that record).
	SPFOnly bool
}

// MailMoved tells the customer their mail has moved, with the settings.
type MailMoved struct {
	To, ClientName, Language string
	Domains                  []string
	// Mailboxes are the addresses that moved; each logs in with its own
	// address as the user name.
	Mailboxes              []string
	ClientHost, WebmailURL string
}

type mailMoveCopy struct {
	Greeting, GreetingNone string
	Signoff                string
	Months                 [12]string
	Weekdays               [7]string // Sunday first
	// Announcement
	AnnSubject, AnnHeading, AnnIntro, AnnKeep, AnnChange, AnnOwnDNS, AnnNoAction string
	AnnWebmail, ActNoteMailHost                                                  string
	// Action needed / reminder
	ActSubject, ActRemSubject, ActHeading, ActIntro, ActRemIntro, ActDomain string
	ActRemSent, ActSPFSubject, ActSPFHeading, ActSPFIntro, ActSPFAfter      string
	ColType, ColName, ColValue, ActNoteMX, ActNoteSPF, ActAfter             string
	// Moved
	MovSubject, MovHeading, MovDone, MovSettings, MovIncoming, MovOutgoing, MovPassword   string
	MovIncomingValue, MovOutgoingValue, MovPasswordValue, MovUser, MovUserValue, MovBoxes string
	MovAuto, MovWebmail, MovWebmailButton, MovNotMoved                                    string
}

var mailMoveLanguages = map[string]mailMoveCopy{
	"nl": {
		Greeting: "Beste %s,", GreetingNone: "Beste klant,",
		Signoff:  "Vragen of hulp nodig? Antwoord gerust op deze mail.",
		Months:   [12]string{"januari", "februari", "maart", "april", "mei", "juni", "juli", "augustus", "september", "oktober", "november", "december"},
		Weekdays: [7]string{"zondag", "maandag", "dinsdag", "woensdag", "donderdag", "vrijdag", "zaterdag"},

		AnnSubject:      "Je e-mail verhuist op %s naar ons nieuwe platform",
		AnnHeading:      "Je e-mail verhuist op %s",
		AnnIntro:        "Op %s verhuizen we de mailboxen van %s naar het nieuwe mailplatform van Xenius.",
		AnnKeep:         "Je e-mailadressen, je wachtwoorden en al je mails en mappen gaan mee. Tijdens de verhuis blijft je mail gewoon binnenkomen: er gaat niets verloren.",
		AnnChange:       "Je mailprogramma (Outlook, Apple Mail, je smartphone) blijft in de meeste gevallen gewoon werken: je wachtwoord verhuist mee. Stel je een mailprogramma opnieuw in of wil je je instellingen nakijken, gebruik dan deze gegevens:",
		AnnWebmail:      "Je mail lezen in je browser kan na de verhuis via %s.",
		ActNoteMailHost: "Bestaat %s al als A- of AAAA-record, verwijder dat record dan: het CNAME-record hierboven komt in de plaats.",

		AnnOwnDNS:   "Je domeinnaam %s gebruikt nameservers die Xenius niet beheert. Op %s pas je daarom zelf enkele DNS-records aan bij de partij die je DNS beheert. De exacte records sturen we je die ochtend.",
		AnnNoAction: "Je hoeft nu niets te doen.",

		ActSubject:    "Actie nodig: pas vandaag de e-mailrecords van %s aan",
		ActRemSubject: "Herinnering: pas de e-mailrecords van %s aan",
		ActHeading:    "Je e-mail verhuist: pas je DNS-records aan",
		ActIntro:      "Vandaag verhuizen we je mailboxen naar het nieuwe mailplatform; al je mails staan er al klaar. Om de verhuis af te ronden moeten deze records aangepast worden bij de partij die je DNS beheert.",
		ActRemIntro:   "We zien nog geen wijziging aan je e-mailrecords. Tot ze aangepast zijn, komt je mail nog op de oude server binnen. Wil je deze records aanpassen bij de partij die je DNS beheert?",
		ActDomain:     "%s (nameservers: %s)",
		ColType:       "Type", ColName: "Naam", ColValue: "Waarde",
		ActRemSent:    "Op %s stuurden we je de e-mailrecords hieronder.",
		ActSPFSubject: "Nog één record voor de e-mail van %s",
		ActSPFHeading: "Nog één e-mailrecord aan te passen",
		ActSPFIntro:   "Je e-mail komt nu binnen op het nieuwe mailplatform: bedankt om de records aan te passen. Eén record staat nog niet goed: het SPF-record. Zonder dat record kunnen andere mailservers de mails die je verstuurt weigeren of als spam zien. Wil je het aanpassen bij de partij die je DNS beheert?",
		ActSPFAfter:   "Je hoeft ons niets te laten weten: we kijken zelf of het record goed staat.",
		ActNoteMX:     "Verwijder de andere MX-records.",
		ActNoteSPF:    "Er mag maar één SPF-record zijn (een TXT-record dat begint met v=spf1): vervang het bestaande door deze waarde.",
		ActAfter:      "Zodra de records aangepast zijn, komt nieuwe mail op het nieuwe platform binnen. Mail die door caching nog even bij de oude server aankomt, zetten wij er de dagen erna vanzelf bij. Je hoeft ons niets te laten weten: zodra we de wijziging zien, krijg je een bevestiging.",

		MovSubject:       "Je e-mail is verhuisd naar het nieuwe mailplatform",
		MovHeading:       "Je e-mail is verhuisd",
		MovDone:          "De mailboxen van %s staan nu op het nieuwe mailplatform van Xenius. Je e-mailadressen en wachtwoorden zijn dezelfde gebleven en al je mails en mappen zijn meeverhuisd.",
		MovSettings:      "Je mailprogramma werkt in de meeste gevallen gewoon verder. Stel je het opnieuw in of wil je het nakijken, gebruik dan deze gegevens:",
		MovIncoming:      "Inkomende server (IMAP)",
		MovOutgoing:      "Uitgaande server (SMTP)",
		MovPassword:      "Wachtwoord",
		MovIncomingValue: "%s, poort 993, SSL/TLS",
		MovOutgoingValue: "%s, poort 465 (SSL/TLS) of 587 (STARTTLS)",
		MovPasswordValue: "ongewijzigd",
		MovUser:          "Gebruikersnaam",
		MovUserValue:     "je volledige e-mailadres",
		MovBoxes:         "Deze mailboxen zijn verhuisd:",
		MovAuto:          "Stel je een nieuw toestel in? Outlook en de meeste smartphones vinden de instellingen vaak zelf: geef dan je e-mailadres en wachtwoord op.",
		MovWebmail:       "Je mail lezen kan ook in je browser.",
		MovWebmailButton: "Naar webmail",
		MovNotMoved:      "Had je in een mailbox contactpersonen, agenda's of handtekeningen? Dan staat daar een apart bericht met die bestanden als bijlage en de uitleg om ze te importeren.",
	},
	"fr": {
		Greeting: "Bonjour %s,", GreetingNone: "Bonjour,",
		Signoff:  "Une question ou besoin d'aide ? Répondez simplement à cet e-mail.",
		Months:   [12]string{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
		Weekdays: [7]string{"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"},

		AnnSubject:      "Votre messagerie déménage le %s vers notre nouvelle plateforme",
		AnnHeading:      "Votre messagerie déménage le %s",
		AnnIntro:        "Le %s, nous déménageons les boîtes mail de %s vers la nouvelle plateforme de messagerie de Xenius.",
		AnnKeep:         "Vos adresses e-mail, vos mots de passe et tous vos messages et dossiers suivent. Pendant le déménagement, vos e-mails continuent d'arriver : rien ne se perd.",
		AnnChange:       "Votre logiciel de messagerie (Outlook, Apple Mail, votre smartphone) continue de fonctionner dans la plupart des cas : votre mot de passe suit. Si vous configurez un logiciel à nouveau ou voulez vérifier vos réglages, utilisez ces données :",
		AnnWebmail:      "Après le déménagement, vous pouvez lire vos e-mails dans votre navigateur via %s.",
		ActNoteMailHost: "Si %s existe déjà comme enregistrement A ou AAAA, supprimez cet enregistrement : l'enregistrement CNAME ci-dessus le remplace.",

		AnnOwnDNS:   "Votre nom de domaine %s utilise des serveurs de noms que Xenius ne gère pas. Le %s, vous modifierez donc vous-même quelques enregistrements DNS chez votre gestionnaire DNS. Nous vous enverrons les enregistrements exacts ce matin-là.",
		AnnNoAction: "Vous n'avez rien à faire pour l'instant.",

		ActSubject:    "Action requise : modifiez aujourd'hui les enregistrements e-mail de %s",
		ActRemSubject: "Rappel : modifiez les enregistrements e-mail de %s",
		ActHeading:    "Votre messagerie déménage : modifiez vos enregistrements DNS",
		ActIntro:      "Aujourd'hui, nous déménageons vos boîtes mail vers la nouvelle plateforme ; tous vos messages y sont déjà. Pour terminer, ces enregistrements doivent être modifiés chez votre gestionnaire DNS.",
		ActRemIntro:   "Nous ne voyons pas encore de changement dans vos enregistrements e-mail. Tant qu'ils ne sont pas modifiés, vos e-mails arrivent encore sur l'ancien serveur. Pouvez-vous modifier ces enregistrements chez votre gestionnaire DNS ?",
		ActDomain:     "%s (serveurs de noms : %s)",
		ColType:       "Type", ColName: "Nom", ColValue: "Valeur",
		ActRemSent:    "Le %s, nous vous avons envoyé les enregistrements e-mail ci-dessous.",
		ActSPFSubject: "Encore un enregistrement pour la messagerie de %s",
		ActSPFHeading: "Encore un enregistrement e-mail à modifier",
		ActSPFIntro:   "Vos e-mails arrivent maintenant sur la nouvelle plateforme de messagerie : merci d'avoir modifié les enregistrements. Un enregistrement n'est pas encore correct : l'enregistrement SPF. Sans lui, d'autres serveurs de messagerie peuvent refuser les e-mails que vous envoyez ou les classer comme spam. Pouvez-vous le modifier chez votre gestionnaire DNS ?",
		ActSPFAfter:   "Inutile de nous prévenir : nous vérifions nous-mêmes que l'enregistrement est correct.",
		ActNoteMX:     "Supprimez les autres enregistrements MX.",
		ActNoteSPF:    "Il ne peut y avoir qu'un seul enregistrement SPF (un enregistrement TXT qui commence par v=spf1) : remplacez l'existant par cette valeur.",
		ActAfter:      "Dès que les enregistrements sont modifiés, les nouveaux e-mails arrivent sur la nouvelle plateforme. Ceux qui arrivent encore sur l'ancien serveur à cause du cache, nous les y ajoutons automatiquement les jours suivants. Inutile de nous prévenir : dès que nous voyons le changement, vous recevez une confirmation.",

		MovSubject:       "Votre messagerie a déménagé vers la nouvelle plateforme",
		MovHeading:       "Votre messagerie a déménagé",
		MovDone:          "Les boîtes mail de %s sont maintenant sur la nouvelle plateforme de messagerie de Xenius. Vos adresses e-mail et vos mots de passe n'ont pas changé, et tous vos messages et dossiers ont suivi.",
		MovSettings:      "Votre logiciel de messagerie continue de fonctionner dans la plupart des cas. Si vous le configurez à nouveau ou voulez le vérifier, utilisez ces données :",
		MovIncoming:      "Serveur entrant (IMAP)",
		MovOutgoing:      "Serveur sortant (SMTP)",
		MovPassword:      "Mot de passe",
		MovIncomingValue: "%s, port 993, SSL/TLS",
		MovOutgoingValue: "%s, port 465 (SSL/TLS) ou 587 (STARTTLS)",
		MovPasswordValue: "inchangé",
		MovUser:          "Nom d'utilisateur",
		MovUserValue:     "votre adresse e-mail complète",
		MovBoxes:         "Ces boîtes mail ont déménagé :",
		MovAuto:          "Vous configurez un nouvel appareil ? Outlook et la plupart des smartphones trouvent souvent les réglages tout seuls : indiquez alors votre adresse e-mail et votre mot de passe.",
		MovWebmail:       "Vous pouvez aussi lire vos e-mails dans votre navigateur.",
		MovWebmailButton: "Vers le webmail",
		MovNotMoved:      "Une boîte mail contenait des contacts, agendas ou signatures ? Vous y trouverez un message séparé avec ces fichiers en pièce jointe et les explications pour les importer.",
	},
	"en": {
		Greeting: "Dear %s,", GreetingNone: "Dear customer,",
		Signoff:  "Questions or need help? Just reply to this email.",
		Months:   [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		Weekdays: [7]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},

		AnnSubject:      "Your email moves to our new platform on %s",
		AnnHeading:      "Your email moves on %s",
		AnnIntro:        "On %s we move the mailboxes of %s to the new Xenius mail platform.",
		AnnKeep:         "Your email addresses, your passwords and all your messages and folders come along. During the move your mail keeps arriving: nothing is lost.",
		AnnChange:       "Your mail app (Outlook, Apple Mail, your phone) keeps working in most cases: your password comes along. If you set up an app again or want to check its settings, use these details:",
		AnnWebmail:      "After the move you can read your mail in your browser at %s.",
		ActNoteMailHost: "If %s already exists as an A or AAAA record, remove that record: the CNAME record above takes its place.",

		AnnOwnDNS:   "Your domain %s uses name servers Xenius does not manage. On %s you therefore change a few DNS records yourself, with whoever manages your DNS. We send you the exact records that morning.",
		AnnNoAction: "There is nothing you need to do now.",

		ActSubject:    "Action needed: change the email records of %s today",
		ActRemSubject: "Reminder: change the email records of %s",
		ActHeading:    "Your email is moving: change your DNS records",
		ActIntro:      "Today we move your mailboxes to the new mail platform; all your messages are already there. To finish the move, these records have to be changed with whoever manages your DNS.",
		ActRemIntro:   "We do not see a change to your email records yet. Until they are changed, your mail still arrives on the old server. Could you change these records with whoever manages your DNS?",
		ActDomain:     "%s (name servers: %s)",
		ColType:       "Type", ColName: "Name", ColValue: "Value",
		ActRemSent:    "On %s we sent you the email records below.",
		ActSPFSubject: "One more record for the email of %s",
		ActSPFHeading: "One email record still to change",
		ActSPFIntro:   "Your email now arrives on the new mail platform: thank you for changing the records. One record is not right yet: the SPF record. Without it, other mail servers may refuse the mail you send or mark it as spam. Could you change it with whoever manages your DNS?",
		ActSPFAfter:   "No need to let us know: we check ourselves that the record is right.",
		ActNoteMX:     "Remove the other MX records.",
		ActNoteSPF:    "There may be only one SPF record (a TXT record that starts with v=spf1): replace the existing one with this value.",
		ActAfter:      "As soon as the records are changed, new mail arrives on the new platform. Mail that still reaches the old server for a while because of caching, we add automatically over the following days. No need to let us know: as soon as we see the change, you get a confirmation.",

		MovSubject:       "Your email has moved to the new mail platform",
		MovHeading:       "Your email has moved",
		MovDone:          "The mailboxes of %s are now on the new Xenius mail platform. Your email addresses and passwords stayed the same, and all your messages and folders came along.",
		MovSettings:      "Your mail app keeps working in most cases. If you set it up again or want to check it, use these details:",
		MovIncoming:      "Incoming server (IMAP)",
		MovOutgoing:      "Outgoing server (SMTP)",
		MovPassword:      "Password",
		MovIncomingValue: "%s, port 993, SSL/TLS",
		MovOutgoingValue: "%s, port 465 (SSL/TLS) or 587 (STARTTLS)",
		MovPasswordValue: "unchanged",
		MovUser:          "User name",
		MovUserValue:     "your full email address",
		MovBoxes:         "These mailboxes moved:",
		MovAuto:          "Setting up a new device? Outlook and most phones often find the settings themselves: then enter your email address and password.",
		MovWebmail:       "You can also read your mail in your browser.",
		MovWebmailButton: "Go to webmail",
		MovNotMoved:      "Did a mailbox have contacts, calendars or signatures? Then it has a separate message with those files attached and how to import them.",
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

// defaultClientHost is the server mail apps use when none is configured.
const defaultClientHost = "mail.xenius.be"

// settingsRows are the mail app settings: incoming and outgoing server,
// user name (the full address), password (unchanged).
func (c mailMoveCopy) settingsRows(host string) [][2]string {
	if host == "" {
		host = defaultClientHost
	}
	return [][2]string{
		{c.MovIncoming, fmt.Sprintf(c.MovIncomingValue, host)},
		{c.MovOutgoing, fmt.Sprintf(c.MovOutgoingValue, host)},
		{c.MovUser, c.MovUserValue},
		{c.MovPassword, c.MovPasswordValue},
	}
}

// webmailHost is a webmail URL as people read it (no scheme or slash).
func webmailHost(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimSuffix(u, "/")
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

{{ define "settings" }}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px">
  {{ range . }}
  <tr>
    <td style="padding:8px;border-bottom:1px solid #e2eae8;color:#4a615e">{{ index . 0 }}</td>
    <td style="padding:8px;border-bottom:1px solid #e2eae8;font-weight:700;color:#062D2A">{{ index . 1 }}</td>
  </tr>
  {{ end }}
</table>{{ end }}

{{ define "announce" }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 14px">{{ .Intro }}</p>
<p style="margin:0 0 14px">{{ .Keep }}</p>
<p style="margin:0 0 8px">{{ .Change }}</p>
{{ template "settings" .SettingsRows }}
{{ if .Webmail }}<p style="margin:0 0 14px">{{ .Webmail }}</p>{{ end }}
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
{{ if .NoteMX }}<p style="margin:0 0 4px;color:#4a615e">{{ .NoteMX }}</p>{{ end }}
{{ if .NoteMailHost }}<p style="margin:0 0 4px;color:#4a615e">{{ .NoteMailHost }}</p>{{ end }}

<p style="margin:0 0 20px;color:#4a615e">{{ .NoteSPF }}</p>
<p style="margin:0 0 14px">{{ .After }}</p>
{{ template "sign" .Signoff }}
{{ end }}

{{ define "moved" }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 20px">{{ .Done }}</p>
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Settings }}</p>
{{ template "settings" .SettingsRows }}
{{ if .Mailboxes }}
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Boxes }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;border-collapse:collapse;font-family:Helvetica,Arial,sans-serif;font-size:14px">
  {{ range .Mailboxes }}
  <tr><td style="padding:6px 8px;border-bottom:1px solid #e2eae8;color:#062D2A">{{ . }}</td></tr>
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
	rows := c.settingsRows(m.ClientHost)
	webmail := ""
	if u := webmailHost(m.WebmailURL); u != "" {
		webmail = fmt.Sprintf(c.AnnWebmail, u)
	}
	data := map[string]any{
		"Heading": fmt.Sprintf(c.AnnHeading, date), "Greeting": c.greeting(m.ClientName),
		"Intro": fmt.Sprintf(c.AnnIntro, date, domains), "Keep": c.AnnKeep, "Change": c.AnnChange,
		"SettingsRows": rows, "Webmail": webmail,
		"OwnDNS": own, "NoAction": noAction, "Signoff": c.Signoff,
	}
	html, err := render("announce", data["Heading"].(string), data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s\n\n%s\n", data["Heading"], data["Greeting"], data["Intro"], c.AnnKeep, c.AnnChange)
	for _, r := range rows {
		fmt.Fprintf(&t, "  %s: %s\n", r[0], r[1])
	}
	t.WriteString("\n")
	if webmail != "" {
		fmt.Fprintf(&t, "%s\n\n", webmail)
	}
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
	subject, heading, intro, noteMX, after := c.ActSubject, c.ActHeading, c.ActIntro, c.ActNoteMX, c.ActAfter
	switch {
	case m.SPFOnly:
		subject, heading, intro, noteMX, after = c.ActSPFSubject, c.ActSPFHeading, c.ActSPFIntro, "", c.ActSPFAfter
	case m.Reminder:
		subject, intro = c.ActRemSubject, c.ActRemIntro
		if !m.SentOn.IsZero() {
			intro = fmt.Sprintf(c.ActRemSent, c.longDate(m.SentOn)) + " " + intro
		}
	}
	var mailHosts []string
	for _, d := range m.Domains {
		for _, r := range d.Records {
			if r.Type == "CNAME" && strings.HasPrefix(r.Name, "mail.") {
				mailHosts = append(mailHosts, r.Name)
			}
		}
	}
	noteMailHost := ""
	if len(mailHosts) > 0 {
		noteMailHost = fmt.Sprintf(c.ActNoteMailHost, joinDomains(mailHosts))
	}
	data := map[string]any{
		"NoteMailHost": noteMailHost,
		"Heading":      heading, "Greeting": c.greeting(m.ClientName), "Intro": intro, "Domains": doms,
		"ColType": c.ColType, "ColName": c.ColName, "ColValue": c.ColValue,
		"NoteMX": noteMX, "NoteSPF": c.ActNoteSPF, "After": after, "Signoff": c.Signoff,
	}
	html, err := render("action", heading, data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n", heading, data["Greeting"], intro)
	for _, d := range doms {
		fmt.Fprintf(&t, "%s\n", d.Title)
		for _, r := range d.Records {
			fmt.Fprintf(&t, "  %-6s %-28s %s\n", r.Type, r.Name, r.Value)
		}
		t.WriteString("\n")
	}
	if noteMX != "" {
		fmt.Fprintf(&t, "- %s\n", noteMX)
	}
	if noteMailHost != "" {
		fmt.Fprintf(&t, "- %s\n", noteMailHost)
	}

	fmt.Fprintf(&t, "- %s\n\n%s\n\n%s\n\nXenius BV\n", c.ActNoteSPF, after, c.Signoff)
	return Message{To: m.To, Subject: fmt.Sprintf(subject, joinDomains(names)), HTML: html, Text: t.String()}, nil
}

// Render builds the "moved" mail.
func (m MailMoved) Render() (Message, error) {
	if len(m.Domains) == 0 || m.ClientHost == "" {
		return Message{}, fmt.Errorf("domains and the mail server name are needed")
	}
	c := mailMoveCopyFor(m.Language)
	rows := c.settingsRows(m.ClientHost)
	webmail := m.WebmailURL
	if webmail != "" && !strings.HasPrefix(webmail, "https://") && !strings.HasPrefix(webmail, "http://") {
		webmail = "https://" + webmail
	}
	data := map[string]any{
		"Heading": c.MovHeading, "Greeting": c.greeting(m.ClientName), "Done": fmt.Sprintf(c.MovDone, joinDomains(m.Domains)),
		"Settings": c.MovSettings, "SettingsRows": rows, "Boxes": c.MovBoxes, "Mailboxes": m.Mailboxes,
		"Auto": c.MovAuto, "Webmail": c.MovWebmail,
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
		fmt.Fprintf(&t, "\n%s\n", c.MovBoxes)
		for _, b := range m.Mailboxes {
			fmt.Fprintf(&t, "  %s\n", b)
		}
	}
	fmt.Fprintf(&t, "\n%s\n\n%s", c.MovAuto, c.MovWebmail)
	if webmail != "" {
		fmt.Fprintf(&t, " %s", webmail)
	}
	fmt.Fprintf(&t, "\n\n%s\n\n%s\n\nXenius BV\n", c.MovNotMoved, c.Signoff)
	return Message{To: m.To, Subject: c.MovSubject, HTML: html, Text: t.String()}, nil
}
