package mail

import (
	"bytes"
	"fmt"
	"html/template"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"time"
)

// The handover message: put into a mailbox on the new mail server after
// its move (not sent: it is written into the Maildir), with what the
// mailbox kept on cPanel besides its mail as attachments, and how to
// import each part. The menu names of the webmail steps are Roundcube
// 1.6's own labels in each language (program/localization/*/labels.inc);
// keep them in step with the webmail.

// HandoverCalendar is one calendar file.
type HandoverCalendar struct {
	Name   string // "" for the default calendar
	Events int
	ICS    []byte
}

// HandoverSignature is one signature and the senders that use it.
type HandoverSignature struct {
	Identities []string
	HTML       bool
	Body       string // cleaned HTML (HTML) or plain text
	Text       string
}

// Handover is the message for one mailbox.
type Handover struct {
	To, Language string
	Contacts     int
	VCF, CSV     []byte
	Calendars    []HandoverCalendar
	Signatures   []HandoverSignature
	WebmailURL   string
}

// HandoverFile is an attachment.
type HandoverFile struct {
	Name, ContentType string
	Data              []byte
}

type handoverCopy struct {
	Greeting, Signoff                                                      string
	Subject, PartContacts, PartCalendar, PartCalendars                     string
	PartSignature, PartSignatures, And                                     string
	Intro, FilesTitle, FileContacts, FileContact, FileCSV                  string
	FileCalendar, FileCalendarOne, CalendarLabel, DefaultCalendar          string
	ContactsFile, CSVFile, CalendarFile                                    string
	ContactsTitle, Webmail, IPhone, Mac, Outlook, Android                  string
	WebContacts                                                            [5]string
	IPhoneContacts, MacContacts, OutlookContacts, AndroidContacts          string
	CalendarsTitle, CalendarsTitleMany, CalendarsIntro, CalendarsIntroMany string
	IPhoneCalendar, MacCalendar, OutlookCalendar, AndroidCalendar          string
	SigTitle, SigTitleMany, SigIntro, SigIntroMany, SigFor, SigApps        string
	WebSignature                                                           [5]string
	KeepMessage                                                            string
}

var handoverLanguages = map[string]handoverCopy{
	"nl": {
		Greeting:     "Hallo,",
		Signoff:      "Vragen of hulp nodig? Antwoord gerust op dit bericht.",
		Subject:      "Je %s uit je oude mailbox",
		PartContacts: "contactpersonen", PartCalendar: "agenda", PartCalendars: "agenda's",
		PartSignature: "handtekening", PartSignatures: "handtekeningen", And: "en",
		Intro:        "Je mailbox %s is verhuisd naar het nieuwe mailplatform van Xenius; je mails en mappen staan er al. Wat je daarnaast in je oude mailbox bewaarde, vind je als bijlage bij dit bericht. Hieronder lees je per onderdeel hoe je het importeert.",
		FilesTitle:   "In de bijlagen",
		FileContacts: "%s: %d contactpersonen", FileContact: "%s: 1 contactpersoon",
		FileCSV:      "%s: dezelfde contactpersonen, voor Outlook",
		FileCalendar: "%s: %s, %d afspraken", FileCalendarOne: "%s: %s, 1 afspraak", CalendarLabel: "agenda ‘%s’", DefaultCalendar: "je agenda",
		ContactsFile: "contactpersonen.vcf", CSVFile: "contactpersonen-outlook.csv", CalendarFile: "agenda",

		ContactsTitle: "Contactpersonen importeren",
		Webmail:       "In de webmail (%s)",
		IPhone:        "Op een iPhone of iPad", Mac: "Op een Mac", Outlook: "In Outlook (Windows)", Android: "Op Android (Google)",
		WebContacts: [5]string{
			"Bewaar de bijlage %s op je computer (**Download**).",
			"Klik in de webmail op **Contactpersonen**.",
			"Klik bovenaan op **Importeren**.",
			"Kies bij **Importeer van bestand** het bestand %s. Zet **Importeer groepstoewijzingen** op **Allemaal (maak groepen aan indien nodig)** en laat **Vervang het complete adresboek** uitgevinkt.",
			"Klik op **Importeren**. Contactpersonen die al in je adresboek staan, worden overgeslagen.",
		},
		IPhoneContacts:  "Open dit bericht in de app Mail, tik op %s en tik daarna op de knop om alle contactpersonen toe te voegen.",
		MacContacts:     "Bewaar %s, open de app Contacten, kies in de menubalk **Archief > Importeer…** en kies het bestand.",
		OutlookContacts: "Bewaar %s. Kies in Outlook **Bestand > Openen en exporteren > Importeren/exporteren**, dan **Importeren uit een ander programma of bestand** en **Door komma's gescheiden waarden**. Kies het bestand en daarna de map **Contactpersonen**, en klik op **Voltooien**.",
		AndroidContacts: "Ga op een computer naar contacts.google.com, klik links op **Importeren** en kies %s. Je Android-telefoon neemt de contactpersonen daarna vanzelf over.",

		CalendarsTitle: "Je agenda importeren", CalendarsTitleMany: "Je agenda's importeren",
		CalendarsIntro:     "Importeer de agenda in het agendaprogramma dat je gebruikt.",
		CalendarsIntroMany: "Importeer de agenda's in het agendaprogramma dat je gebruikt, elk bestand apart.",
		IPhoneCalendar:     "Open dit bericht in de app Mail, tik op het agendabestand en tik daarna op de knop om alle afspraken toe te voegen. Kies de agenda waarin ze moeten komen.",
		MacCalendar:        "Bewaar het agendabestand, open de app Agenda en kies **Archief > Importeer…**, dan het bestand en de agenda waarin de afspraken moeten komen.",
		OutlookCalendar:    "Bewaar het agendabestand. Kies in Outlook **Bestand > Openen en exporteren > Importeren/exporteren**, dan **Een iCalendar-bestand (.ics) of vCalendar-bestand (.vcs) importeren**. Kies het bestand en klik op **Importeren**.",
		AndroidCalendar:    "Ga op een computer naar calendar.google.com, klik rechtsboven op het tandwiel en kies **Instellingen**, dan links **Importeren en exporteren**. Kies het bestand en de agenda en klik op **Importeren**.",

		SigTitle: "Je handtekening", SigTitleMany: "Je handtekeningen",
		SigIntro:     "Dit is de handtekening die je in de oude webmail gebruikte:",
		SigIntroMany: "Dit zijn de handtekeningen die je in de oude webmail gebruikte:",
		SigFor:       "Voor %s",
		WebSignature: [5]string{
			"Klik in de webmail op **Instellingen** en dan op **Identiteiten**.",
			"Klik op je e-mailadres.",
			"Heeft de handtekening opmaak (vet, kleur, een logo), kies dan boven het veld **Ondertekening** voor **Opgemaakt (HTML)**.",
			"Selecteer de handtekening hierboven, kopieer ze (Ctrl+C, op een Mac Cmd+C) en plak ze in het veld **Ondertekening** (Ctrl+V of Cmd+V).",
			"Klik op **Opslaan**.",
		},
		SigApps:     "In je mailprogramma plak je de handtekening op dezelfde manier: in Outlook (Windows) via **Bestand > Opties > E-mail > Handtekeningen**, in Apple Mail via **Mail > Instellingen > Handtekeningen**, op een iPhone of iPad via **Instellingen > Apps > Mail > Handtekening**.",
		KeepMessage: "Bewaar dit bericht tot alles geïmporteerd is.",
	},
	"fr": {
		Greeting:     "Bonjour,",
		Signoff:      "Une question ou besoin d'aide ? Répondez simplement à ce message.",
		Subject:      "Vos %s de votre ancienne boîte mail",
		PartContacts: "contacts", PartCalendar: "agenda", PartCalendars: "agendas",
		PartSignature: "signature", PartSignatures: "signatures", And: "et",
		Intro:        "Votre boîte mail %s a déménagé vers la nouvelle plateforme de messagerie de Xenius ; vos e-mails et dossiers y sont déjà. Ce que vous gardiez en plus dans votre ancienne boîte se trouve en pièce jointe de ce message. Vous lirez ci-dessous comment importer chaque élément.",
		FilesTitle:   "En pièce jointe",
		FileContacts: "%s : %d contacts", FileContact: "%s : 1 contact",
		FileCSV:      "%s : les mêmes contacts, pour Outlook",
		FileCalendar: "%s : %s, %d rendez-vous", FileCalendarOne: "%s : %s, 1 rendez-vous", CalendarLabel: "agenda « %s »", DefaultCalendar: "votre agenda",
		ContactsFile: "contacts.vcf", CSVFile: "contacts-outlook.csv", CalendarFile: "agenda",

		ContactsTitle: "Importer vos contacts",
		Webmail:       "Dans le webmail (%s)",
		IPhone:        "Sur iPhone ou iPad", Mac: "Sur Mac", Outlook: "Dans Outlook (Windows)", Android: "Sur Android (Google)",
		WebContacts: [5]string{
			"Enregistrez la pièce jointe %s sur votre ordinateur (**Télécharger**).",
			"Dans le webmail, cliquez sur **Contacts**.",
			"Cliquez en haut sur **Importer**.",
			"À **Importer d’un fichier**, choisissez le fichier %s. Réglez **Importer les affectations de groupe** sur **Tous (créer les groupes si nécessaire)** et laissez **Remplacer le carnet d’adresses entier** décoché.",
			"Cliquez sur **Importer**. Les contacts déjà présents dans votre carnet d’adresses sont ignorés.",
		},
		IPhoneContacts:  "Ouvrez ce message dans l’app Mail, touchez %s puis le bouton qui ajoute tous les contacts.",
		MacContacts:     "Enregistrez %s, ouvrez l’app Contacts, choisissez **Fichier > Importer…** dans la barre des menus et choisissez le fichier.",
		OutlookContacts: "Enregistrez %s. Dans Outlook, choisissez **Fichier > Ouvrir et exporter > Importer/Exporter**, puis **Importer à partir d’un autre programme ou fichier** et **Valeurs séparées par une virgule**. Choisissez le fichier, puis le dossier **Contacts**, et cliquez sur **Terminer**.",
		AndroidContacts: "Sur un ordinateur, allez sur contacts.google.com, cliquez à gauche sur **Importer** et choisissez %s. Votre téléphone Android reprend ensuite les contacts tout seul.",

		CalendarsTitle: "Importer votre agenda", CalendarsTitleMany: "Importer vos agendas",
		CalendarsIntro:     "Importez l’agenda dans le logiciel d’agenda que vous utilisez.",
		CalendarsIntroMany: "Importez les agendas dans le logiciel d’agenda que vous utilisez, un fichier à la fois.",
		IPhoneCalendar:     "Ouvrez ce message dans l’app Mail, touchez le fichier d’agenda puis le bouton qui ajoute tous les rendez-vous. Choisissez le calendrier où les placer.",
		MacCalendar:        "Enregistrez le fichier d’agenda, ouvrez l’app Calendrier et choisissez **Fichier > Importer…**, puis le fichier et le calendrier où placer les rendez-vous.",
		OutlookCalendar:    "Enregistrez le fichier d’agenda. Dans Outlook, choisissez **Fichier > Ouvrir et exporter > Importer/Exporter**, puis **Importer un fichier iCalendar (.ics) ou vCalendar (.vcs)**. Choisissez le fichier et cliquez sur **Importer**.",
		AndroidCalendar:    "Sur un ordinateur, allez sur calendar.google.com, cliquez sur la roue dentée en haut à droite et choisissez **Paramètres**, puis à gauche **Importer et exporter**. Choisissez le fichier et l’agenda et cliquez sur **Importer**.",

		SigTitle: "Votre signature", SigTitleMany: "Vos signatures",
		SigIntro:     "Voici la signature que vous utilisiez dans l’ancien webmail :",
		SigIntroMany: "Voici les signatures que vous utilisiez dans l’ancien webmail :",
		SigFor:       "Pour %s",
		WebSignature: [5]string{
			"Dans le webmail, cliquez sur **Paramètres** puis sur **Identités**.",
			"Cliquez sur votre adresse e-mail.",
			"Si la signature a une mise en forme (gras, couleur, logo), choisissez **HTML** au-dessus du champ **Signature**.",
			"Sélectionnez la signature ci-dessus, copiez-la (Ctrl+C, sur Mac Cmd+C) et collez-la dans le champ **Signature** (Ctrl+V ou Cmd+V).",
			"Cliquez sur **Enregistrer**.",
		},
		SigApps:     "Dans votre logiciel de messagerie, collez la signature de la même façon : dans Outlook (Windows) via **Fichier > Options > Courrier > Signatures**, dans Apple Mail via **Mail > Réglages > Signatures**, sur iPhone ou iPad via **Réglages > Apps > Mail > Signature**.",
		KeepMessage: "Conservez ce message jusqu’à ce que tout soit importé.",
	},
	"en": {
		Greeting:     "Hello,",
		Signoff:      "Questions or need help? Just reply to this message.",
		Subject:      "Your %s from your old mailbox",
		PartContacts: "contacts", PartCalendar: "calendar", PartCalendars: "calendars",
		PartSignature: "signature", PartSignatures: "signatures", And: "and",
		Intro:        "Your mailbox %s has moved to the new Xenius mail platform; your messages and folders are already there. What else you kept in your old mailbox is attached to this message. Below you can read how to import each part.",
		FilesTitle:   "Attached",
		FileContacts: "%s: %d contacts", FileContact: "%s: 1 contact",
		FileCSV:      "%s: the same contacts, for Outlook",
		FileCalendar: "%s: %s, %d events", FileCalendarOne: "%s: %s, 1 event", CalendarLabel: "calendar ‘%s’", DefaultCalendar: "your calendar",
		ContactsFile: "contacts.vcf", CSVFile: "contacts-outlook.csv", CalendarFile: "calendar",

		ContactsTitle: "Importing your contacts",
		Webmail:       "In the webmail (%s)",
		IPhone:        "On an iPhone or iPad", Mac: "On a Mac", Outlook: "In Outlook (Windows)", Android: "On Android (Google)",
		WebContacts: [5]string{
			"Save the attachment %s on your computer (**Download**).",
			"In the webmail, click **Contacts**.",
			"Click **Import** at the top.",
			"At **Import from file**, choose the file %s. Set **Import group assignments** to **All (create groups if necessary)** and leave **Replace the entire address book** unticked.",
			"Click **Import**. Contacts that are already in your address book are skipped.",
		},
		IPhoneContacts:  "Open this message in the Mail app, tap %s, then tap the button that adds all contacts.",
		MacContacts:     "Save %s, open the Contacts app, choose **File > Import…** in the menu bar and choose the file.",
		OutlookContacts: "Save %s. In Outlook choose **File > Open & Export > Import/Export**, then **Import from another program or file** and **Comma Separated Values**. Choose the file, then the **Contacts** folder, and click **Finish**.",
		AndroidContacts: "On a computer, go to contacts.google.com, click **Import** on the left and choose %s. Your Android phone picks up the contacts by itself after that.",

		CalendarsTitle: "Importing your calendar", CalendarsTitleMany: "Importing your calendars",
		CalendarsIntro:     "Import the calendar into the calendar app you use.",
		CalendarsIntroMany: "Import the calendars into the calendar app you use, one file at a time.",
		IPhoneCalendar:     "Open this message in the Mail app, tap the calendar file, then tap the button that adds all events. Choose the calendar to put them in.",
		MacCalendar:        "Save the calendar file, open the Calendar app and choose **File > Import…**, then the file and the calendar to put the events in.",
		OutlookCalendar:    "Save the calendar file. In Outlook choose **File > Open & Export > Import/Export**, then **Import an iCalendar (.ics) or vCalendar file (.vcs)**. Choose the file and click **Import**.",
		AndroidCalendar:    "On a computer, go to calendar.google.com, click the gear at the top right and choose **Settings**, then **Import & export** on the left. Choose the file and the calendar and click **Import**.",

		SigTitle: "Your signature", SigTitleMany: "Your signatures",
		SigIntro:     "This is the signature you used in the old webmail:",
		SigIntroMany: "These are the signatures you used in the old webmail:",
		SigFor:       "For %s",
		WebSignature: [5]string{
			"In the webmail, click **Settings**, then **Identities**.",
			"Click your email address.",
			"If the signature has formatting (bold, colour, a logo), choose **HTML** above the **Signature** field.",
			"Select the signature above, copy it (Ctrl+C, on a Mac Cmd+C) and paste it into the **Signature** field (Ctrl+V or Cmd+V).",
			"Click **Save**.",
		},
		SigApps:     "In your mail app you paste the signature the same way: in Outlook (Windows) via **File > Options > Mail > Signatures**, in Apple Mail via **Mail > Settings > Signatures**, on an iPhone or iPad via **Settings > Apps > Mail > Signature**.",
		KeepMessage: "Keep this message until everything is imported.",
	},
}

var boldMarks = regexp.MustCompile(`\*\*(.+?)\*\*`)

// rich escapes s and turns **x** into bold.
func rich(s string) template.HTML {
	esc := template.HTMLEscapeString(s)
	return template.HTML(boldMarks.ReplaceAllString(esc, `<strong style="color:#062D2A">$1</strong>`)) // #nosec G203 -- escaped above
}

// plain drops the bold marks, for the text part.
func plain(s string) string { return boldMarks.ReplaceAllString(s, "$1") }

// fileSlug makes a calendar name safe and readable in a file name.
func fileSlug(s string) string {
	r := strings.NewReplacer("é", "e", "è", "e", "ê", "e", "ë", "e", "à", "a", "â", "a", "ä", "a", "ç", "c", "î", "i", "ï", "i",
		"ô", "o", "ö", "o", "ù", "u", "û", "u", "ü", "u", "É", "E", "È", "E", "À", "A", "Ç", "C")
	s = r.Replace(strings.TrimSpace(s))
	var b strings.Builder
	dash := false
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = strings.Trim(out[:40], "-")
	}
	return out
}

func joinParts(parts []string, and string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " " + and + " " + parts[len(parts)-1]
}

type handoverApp struct {
	Title   string
	Ordered bool
	Steps   []template.HTML
	steps   []string
}

type handoverSig struct {
	For  string
	HTML template.HTML
	Text string
	Rich bool
}

var handoverTmpl = template.Must(template.New("handover").Parse(`
{{ define "apps" }}{{ range . }}
<p style="margin:18px 0 6px;font-weight:700;color:#062D2A">{{ .Title }}</p>
{{ if .Ordered }}<ol style="margin:0 0 6px;padding-left:22px">{{ range .Steps }}<li style="margin:0 0 6px">{{ . }}</li>{{ end }}</ol>
{{ else }}{{ range .Steps }}<p style="margin:0 0 6px">{{ . }}</p>{{ end }}{{ end }}
{{ end }}{{ end }}
<p style="margin:0 0 20px;font-size:20px;line-height:1.35;color:#062D2A;font-weight:700">{{ .Heading }}</p>
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 20px">{{ .Intro }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 8px;background-color:#f3f7f6;border-radius:10px">
  <tr><td style="padding:14px 18px;font-family:Helvetica,Arial,sans-serif;font-size:14px;line-height:1.6;color:#14302d">
    <p style="margin:0 0 6px;font-weight:700;color:#062D2A">{{ .FilesTitle }}</p>
    {{ range .Files }}<p style="margin:0">{{ . }}</p>{{ end }}
  </td></tr>
</table>
{{ if .ContactApps }}
<p style="margin:28px 0 4px;padding-top:20px;border-top:1px solid #e2eae8;font-size:17px;font-weight:700;color:#062D2A">{{ .ContactsTitle }}</p>
{{ template "apps" .ContactApps }}
{{ end }}
{{ if .CalendarApps }}
<p style="margin:28px 0 4px;padding-top:20px;border-top:1px solid #e2eae8;font-size:17px;font-weight:700;color:#062D2A">{{ .CalendarsTitle }}</p>
<p style="margin:0 0 6px">{{ .CalendarsIntro }}</p>
{{ template "apps" .CalendarApps }}
{{ end }}
{{ if .Signatures }}
<p style="margin:28px 0 4px;padding-top:20px;border-top:1px solid #e2eae8;font-size:17px;font-weight:700;color:#062D2A">{{ .SigTitle }}</p>
<p style="margin:0 0 12px">{{ .SigIntro }}</p>
{{ range .Signatures }}
<p style="margin:0 0 4px;font-size:12px;color:#5c7a76">{{ .For }}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 14px;border:1px solid #dde6e4;border-radius:10px">
  <tr><td style="padding:14px 16px">{{ if .Rich }}{{ .HTML }}{{ else }}<div style="white-space:pre-wrap;font-family:Helvetica,Arial,sans-serif;font-size:14px">{{ .Text }}</div>{{ end }}</td></tr>
</table>
{{ end }}
{{ template "apps" .SignatureApps }}
<p style="margin:12px 0 6px">{{ .SigOther }}</p>
{{ end }}
<p style="margin:24px 0 0">{{ .Keep }}</p>
<p style="margin:28px 0 0;padding-top:20px;border-top:1px solid #e2eae8;font-size:13px;color:#4a615e">{{ .Signoff }}</p>
`))

// files are the attachments with their names in the message's language.
func (h Handover) files(c handoverCopy) (files []HandoverFile, calNames []string) {
	if h.Contacts > 0 {
		files = append(files, HandoverFile{c.ContactsFile, "text/vcard; charset=UTF-8", h.VCF})
		if len(h.CSV) > 0 {
			files = append(files, HandoverFile{c.CSVFile, "text/csv; charset=UTF-8", h.CSV})
		}
	}
	used := map[string]bool{}
	for _, cal := range h.Calendars {
		name := c.CalendarFile
		if s := fileSlug(cal.Name); s != "" {
			name += "-" + s
		}
		base := name
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		used[name] = true
		files = append(files, HandoverFile{name + ".ics", "text/calendar; charset=UTF-8", cal.ICS})
		calNames = append(calNames, name+".ics")
	}
	return files, calNames
}

func (h Handover) render() (Message, []HandoverFile, error) {
	c := handoverLanguages[LanguageFor(h.Language)]
	if h.Contacts == 0 && len(h.Calendars) == 0 && len(h.Signatures) == 0 {
		return Message{}, nil, fmt.Errorf("nothing to hand over")
	}
	files, calNames := h.files(c)
	webmail := h.WebmailURL
	if webmail == "" {
		webmail = "https://webmail.xenius.be"
	}
	if !strings.HasPrefix(webmail, "http") {
		webmail = "https://" + webmail
	}
	webHost := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(webmail, "https://"), "http://"), "/")

	var parts []string
	if h.Contacts > 0 {
		parts = append(parts, c.PartContacts)
	}
	switch len(h.Calendars) {
	case 0:
	case 1:
		parts = append(parts, c.PartCalendar)
	default:
		parts = append(parts, c.PartCalendars)
	}
	switch len(h.Signatures) {
	case 0:
	case 1:
		parts = append(parts, c.PartSignature)
	default:
		parts = append(parts, c.PartSignatures)
	}
	subject := fmt.Sprintf(c.Subject, joinParts(parts, c.And))

	var fileLines []string
	if h.Contacts > 0 {
		if h.Contacts == 1 {
			fileLines = append(fileLines, fmt.Sprintf(c.FileContact, c.ContactsFile))
		} else {
			fileLines = append(fileLines, fmt.Sprintf(c.FileContacts, c.ContactsFile, h.Contacts))
		}
		if len(h.CSV) > 0 {
			fileLines = append(fileLines, fmt.Sprintf(c.FileCSV, c.CSVFile))
		}
	}
	for i, cal := range h.Calendars {
		name := c.DefaultCalendar
		if cal.Name != "" {
			name = fmt.Sprintf(c.CalendarLabel, cal.Name)
		}
		if cal.Events == 1 {
			fileLines = append(fileLines, fmt.Sprintf(c.FileCalendarOne, calNames[i], name))
		} else {
			fileLines = append(fileLines, fmt.Sprintf(c.FileCalendar, calNames[i], name, cal.Events))
		}
	}

	app := func(title string, ordered bool, steps ...string) handoverApp {
		a := handoverApp{Title: title, Ordered: ordered, steps: steps}
		for _, s := range steps {
			a.Steps = append(a.Steps, rich(s))
		}
		return a
	}
	var contactApps, calendarApps, sigApps []handoverApp
	if h.Contacts > 0 {
		w := c.WebContacts
		contactApps = []handoverApp{
			app(fmt.Sprintf(c.Webmail, webHost), true, fmt.Sprintf(w[0], c.ContactsFile), w[1], w[2], fmt.Sprintf(w[3], c.ContactsFile), w[4]),
			app(c.IPhone, false, fmt.Sprintf(c.IPhoneContacts, c.ContactsFile)),
			app(c.Mac, false, fmt.Sprintf(c.MacContacts, c.ContactsFile)),
		}
		if len(h.CSV) > 0 {
			contactApps = append(contactApps, app(c.Outlook, false, fmt.Sprintf(c.OutlookContacts, c.CSVFile)))
		}
		contactApps = append(contactApps, app(c.Android, false, fmt.Sprintf(c.AndroidContacts, c.ContactsFile)))
	}
	calIntro, calTitle := c.CalendarsIntro, c.CalendarsTitle
	if len(h.Calendars) > 0 {
		if len(h.Calendars) > 1 {
			calIntro, calTitle = c.CalendarsIntroMany, c.CalendarsTitleMany
		}
		calendarApps = []handoverApp{
			app(c.IPhone, false, c.IPhoneCalendar),
			app(c.Mac, false, c.MacCalendar),
			app(c.Outlook, false, c.OutlookCalendar),
			app(c.Android, false, c.AndroidCalendar),
		}
	}
	var sigs []handoverSig
	sigTitle, sigIntro := c.SigTitle, c.SigIntro
	if len(h.Signatures) > 1 {
		sigTitle, sigIntro = c.SigTitleMany, c.SigIntroMany
	}
	for _, s := range h.Signatures {
		sigs = append(sigs, handoverSig{For: fmt.Sprintf(c.SigFor, strings.Join(s.Identities, ", ")), Rich: s.HTML,
			HTML: template.HTML(s.Body), Text: s.Text}) // #nosec G203 -- s.Body is cleaned by handover.SanitizeHTML
	}
	if len(sigs) > 0 {
		w := c.WebSignature
		sigApps = []handoverApp{app(fmt.Sprintf(c.Webmail, webHost), true, w[0], w[1], w[2], w[3], w[4])}
	}

	var richFiles []template.HTML
	for _, f := range fileLines {
		richFiles = append(richFiles, rich(f))
	}
	data := map[string]any{
		"Heading": subject, "Greeting": c.Greeting, "Intro": fmt.Sprintf(c.Intro, h.To),
		"FilesTitle": c.FilesTitle, "Files": richFiles,
		"ContactsTitle": c.ContactsTitle, "ContactApps": contactApps,
		"CalendarsTitle": calTitle, "CalendarsIntro": calIntro, "CalendarApps": calendarApps,
		"SigTitle": sigTitle, "SigIntro": sigIntro, "Signatures": sigs, "SignatureApps": sigApps, "SigOther": rich(c.SigApps),
		"Keep": c.KeepMessage, "Signoff": c.Signoff,
	}
	var body bytes.Buffer
	if err := handoverTmpl.Execute(&body, data); err != nil {
		return Message{}, nil, err
	}
	html, err := wrapInShell(subject, template.HTML(body.String())) // #nosec G203 -- escaped by handoverTmpl
	if err != nil {
		return Message{}, nil, err
	}

	// The plain-text part.
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s:\n", subject, c.Greeting, fmt.Sprintf(c.Intro, h.To), c.FilesTitle)
	for _, f := range fileLines {
		fmt.Fprintf(&t, "  - %s\n", f)
	}
	writeApps := func(title string, apps []handoverApp) {
		fmt.Fprintf(&t, "\n\n%s\n%s\n", strings.ToUpper(title), strings.Repeat("=", len([]rune(title))))
		for _, a := range apps {
			fmt.Fprintf(&t, "\n%s\n", a.Title)
			for i, s := range a.steps {
				if a.Ordered {
					fmt.Fprintf(&t, "  %d. %s\n", i+1, plain(s))
				} else {
					fmt.Fprintf(&t, "  %s\n", plain(s))
				}
			}
		}
	}
	if len(contactApps) > 0 {
		writeApps(c.ContactsTitle, contactApps)
	}
	if len(calendarApps) > 0 {
		fmt.Fprintf(&t, "\n\n%s\n%s\n%s\n", strings.ToUpper(calTitle), strings.Repeat("=", len([]rune(calTitle))), calIntro)
		for _, a := range calendarApps {
			fmt.Fprintf(&t, "\n%s\n  %s\n", a.Title, plain(a.steps[0]))
		}
	}
	if len(sigs) > 0 {
		fmt.Fprintf(&t, "\n\n%s\n%s\n%s\n", strings.ToUpper(sigTitle), strings.Repeat("=", len([]rune(sigTitle))), sigIntro)
		for _, s := range h.Signatures {
			fmt.Fprintf(&t, "\n%s\n----\n%s\n----\n", fmt.Sprintf(c.SigFor, strings.Join(s.Identities, ", ")), s.Text)
		}
		for _, a := range sigApps {
			fmt.Fprintf(&t, "\n%s\n", a.Title)
			for i, s := range a.steps {
				fmt.Fprintf(&t, "  %d. %s\n", i+1, plain(s))
			}
		}
		fmt.Fprintf(&t, "\n%s\n", plain(c.SigApps))
	}
	fmt.Fprintf(&t, "\n%s\n\n%s\n\nXenius BV\n", c.KeepMessage, c.Signoff)
	return Message{To: h.To, Subject: subject, HTML: html, Text: t.String()}, files, nil
}

// Render is the message without its attachments, for a preview.
func (h Handover) Render() (Message, error) {
	m, _, err := h.render()
	return m, err
}

// Bytes is the whole message as it is stored in the Maildir: headers,
// the text and HTML parts with the logo, and the files, with LF line ends
// as Maildir files have them.
func (h Handover) Bytes(c Config, now time.Time) ([]byte, error) {
	m, files, err := h.render()
	if err != nil {
		return nil, err
	}
	to, err := mail.ParseAddress(h.To)
	if err != nil {
		return nil, fmt.Errorf("mailbox %q: %w", h.To, err)
	}
	from := c.From
	if a, err := mail.ParseAddress(c.From); err == nil {
		from = a.Address
	}
	if from == "" {
		return nil, fmt.Errorf("no sender: migration.smtp.from is empty")
	}
	name := c.FromName
	if name == "" {
		name = "Xenius"
	}
	related, relType, err := buildBody(m.HTML, m.Text)
	if err != nil {
		return nil, err
	}
	var mixed bytes.Buffer
	mw := multipart.NewWriter(&mixed)
	w, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {relType}})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(related); err != nil {
		return nil, err
	}
	for _, f := range files {
		a, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {f.ContentType + `; name="` + f.Name + `"`},
			"Content-Transfer-Encoding": {"base64"},
			"Content-Disposition":       {`attachment; filename="` + f.Name + `"`},
		})
		if err != nil {
			return nil, err
		}
		if err := base64Lines(a, f.Data); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	var msg bytes.Buffer
	hdr := func(k, v string) { msg.WriteString(k + ": " + v + "\r\n") }
	hdr("From", (&mail.Address{Name: name, Address: from}).String())
	hdr("To", to.String())
	if c.ReplyTo != "" {
		hdr("Reply-To", c.ReplyTo)
	}
	hdr("Subject", mime.QEncoding.Encode("UTF-8", m.Subject))
	hdr("Date", now.Format(time.RFC1123Z))
	hdr("Message-ID", fmt.Sprintf("<%d.cpmigrate-handover@%s>", now.UnixNano(), domainOf(from)))
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", `multipart/mixed; boundary="`+mw.Boundary()+`"`)
	msg.WriteString("\r\n")
	msg.Write(mixed.Bytes())
	return bytes.ReplaceAll(msg.Bytes(), []byte("\r\n"), []byte("\n")), nil
}

// MaxHandoverBytes caps the message: above it, the files stay behind and
// the operator is told.
const MaxHandoverBytes = 25 << 20
