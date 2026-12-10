package mail

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
)

// Migrated tells a customer that the move of their website is finished:
// it runs on the new platform and its domain points there.
type Migrated struct {
	To         string
	ClientName string
	Domain     string
	PanelURL   string // the customer panel (my.xenius.be); optional
	Language   string // "nl" (default), "fr", "en"
	// MailMove is where the domain's own mail move is: the mail line says
	// so instead of "nothing changed for your email".
	MailMove MailMoveState
	// MailClientHosts are the domains whose MX the website move pointed at
	// mail.<domain>: the mail asks to change mail apps set up with the
	// domain itself (not once the mail moved to CP4).
	MailClientHosts []MailClientHost
}

type migratedCopy struct {
	Subject                             string
	Heading                             string
	Greeting                            string // %s = name; GreetingNone without one
	GreetingNone                        string
	Done                                string
	DoneAct                             string // Done without "nothing to do"
	Mail                                string
	MailMoved, MailWaiting, MailPlanned string
	Panel                               string
	Button                              string
	Check                               string
	Signoff                             string
}

var migratedLanguages = map[string]migratedCopy{
	"nl": {
		Subject:      "Je website %s is verhuisd naar ons nieuwe platform",
		Heading:      "Je website %s is verhuisd",
		Greeting:     "Beste %s,",
		GreetingNone: "Beste klant,",
		Done:         "De verhuis van je website %s naar het nieuwe hostingplatform van Xenius is afgerond. Je website draait nu op de nieuwe server en je domeinnaam wijst ernaar. Je hoeft zelf niets te doen.",
		DoneAct:      "De verhuis van je website %s naar het nieuwe hostingplatform van Xenius is afgerond. Je website draait nu op de nieuwe server en je domeinnaam wijst ernaar.",
		Mail:         "Aan je e-mail is niets veranderd: je mailboxen en instellingen blijven zoals ze waren.",
		MailMoved:    "Je e-mail staat al op het nieuwe mailplatform; daarover kreeg je eerder een aparte mail.",
		MailWaiting:  "Je e-mail verhuist apart: daarvoor stuurden we je op %s de records om aan te passen.",
		MailPlanned:  "Je e-mail verhuist apart op %s; daarover kreeg je een aparte mail.",
		Panel:        "Je hosting beheer je voortaan in ons klantenpaneel.",
		Button:       "Naar het klantenpaneel",
		Check:        "Kijk je website gerust even na. Merk je iets dat niet werkt zoals voorheen? Laat het ons weten, dan kijken we het meteen na.",
		Signoff:      "Vragen of hulp nodig? Antwoord gerust op deze mail.",
	},
	"fr": {
		Subject:      "Votre site %s a déménagé vers notre nouvelle plateforme",
		Heading:      "Votre site %s a déménagé",
		Greeting:     "Bonjour %s,",
		GreetingNone: "Bonjour,",
		Done:         "Le déménagement de votre site %s vers la nouvelle plateforme d'hébergement de Xenius est terminé. Votre site tourne maintenant sur le nouveau serveur et votre nom de domaine pointe vers celui-ci. Vous n'avez rien à faire.",
		DoneAct:      "Le déménagement de votre site %s vers la nouvelle plateforme d'hébergement de Xenius est terminé. Votre site tourne maintenant sur le nouveau serveur et votre nom de domaine pointe vers celui-ci.",
		Mail:         "Rien ne change pour vos e-mails : vos boîtes et vos réglages restent tels qu'ils étaient.",
		MailMoved:    "Votre messagerie est déjà sur la nouvelle plateforme ; vous avez reçu un e-mail séparé à ce sujet.",
		MailWaiting:  "Votre messagerie déménage séparément : nous vous avons envoyé le %s les enregistrements à modifier pour cela.",
		MailPlanned:  "Votre messagerie déménage séparément le %s ; vous avez reçu un e-mail séparé à ce sujet.",
		Panel:        "Vous gérez désormais votre hébergement dans notre espace client.",
		Button:       "Vers l'espace client",
		Check:        "N'hésitez pas à vérifier votre site. Quelque chose ne fonctionne plus comme avant ? Dites-le-nous, nous regardons cela tout de suite.",
		Signoff:      "Une question ou besoin d'aide ? Répondez simplement à cet e-mail.",
	},
	"en": {
		Subject:      "Your website %s has moved to our new platform",
		Heading:      "Your website %s has moved",
		Greeting:     "Dear %s,",
		GreetingNone: "Dear customer,",
		Done:         "The move of your website %s to Xenius' new hosting platform is finished. Your website now runs on the new server and your domain points to it. There is nothing you need to do.",
		DoneAct:      "The move of your website %s to Xenius' new hosting platform is finished. Your website now runs on the new server and your domain points to it.",
		Mail:         "Nothing has changed for your email: your mailboxes and settings are as they were.",
		MailMoved:    "Your email is already on the new mail platform; you got a separate mail about that earlier.",
		MailWaiting:  "Your email moves separately: on %s we sent you the records to change for it.",
		MailPlanned:  "Your email moves separately on %s; you got a separate mail about it.",
		Panel:        "From now on you manage your hosting in our customer panel.",
		Button:       "Go to the customer panel",
		Check:        "Feel free to check your website. Does something not work the way it did? Let us know and we will look into it right away.",
		Signoff:      "Questions or need a hand? Just reply to this email.",
	},
}

var migratedTmpl = template.Must(template.New("migrated").Parse(`
            <p style="margin:0 0 20px;font-size:20px;line-height:1.35;color:#062D2A;font-weight:700">{{ .Heading }}</p>

            <p style="margin:0 0 14px">{{ .Greeting }}</p>
            <p style="margin:0 0 14px">{{ .Done }}</p>
            {{ .MailClient }}
            {{ if .Mail }}<p style="margin:0 0 14px">{{ .Mail }}</p>{{ end }}
            <p style="margin:0 0 24px">{{ .Check }}</p>

            {{ if .PanelURL }}
            <p style="margin:0 0 14px">{{ .Panel }}</p>
            <table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr>
              <td style="background-color:#287870;border-radius:10px">
                <a href="{{ .PanelURL }}" style="display:inline-block;padding:13px 26px;font-family:Helvetica,Arial,sans-serif;font-size:15px;font-weight:700;color:#ffffff;text-decoration:none">{{ .Button }}</a>
              </td>
            </tr></table>
            {{ end }}

            <p style="margin:28px 0 0;padding-top:20px;border-top:1px solid #e2eae8;font-size:13px;color:#4a615e">{{ .Signoff }}</p>
`))

// Render builds the mail.
func (m Migrated) Render() (Message, error) {
	if m.Domain == "" {
		return Message{}, fmt.Errorf("a domain is needed")
	}
	c := migratedLanguages[LanguageFor(m.Language)]
	greeting := c.GreetingNone
	if n := strings.TrimSpace(m.ClientName); n != "" {
		greeting = fmt.Sprintf(c.Greeting, n)
	}
	panel := strings.TrimSpace(m.PanelURL)
	if panel != "" && !strings.HasPrefix(panel, "http://") && !strings.HasPrefix(panel, "https://") {
		panel = "https://" + panel
	}
	heading := fmt.Sprintf(c.Heading, m.Domain)
	done := fmt.Sprintf(c.Done, m.Domain)
	mailLine := c.Mail
	if l := mailMoveLine(LanguageFor(m.Language), m.MailMove, c.MailMoved, c.MailWaiting, c.MailPlanned); l != "" {
		mailLine = l
	}
	// The MX now leads to mail.<domain>: mail apps set up with the domain
	// itself must change, unless the mail already moved to CP4.
	var clients []MailClientHost
	if !m.MailMove.Moved {
		clients = m.MailClientHosts
	}
	clientHTML, clientText, err := mailClientNotice(m.Language, clients, false)
	if err != nil {
		return Message{}, err
	}
	if clientText != "" {
		done = fmt.Sprintf(c.DoneAct, m.Domain)
		if mailLine == c.Mail {
			mailLine = ""
		}
	}
	data := map[string]any{
		"MailClient": clientHTML,
		"Heading":    heading, "Greeting": greeting, "Done": done, "Mail": mailLine, "Check": c.Check,
		"Panel": c.Panel, "PanelURL": panel, "Button": c.Button, "Signoff": c.Signoff,
	}
	var body bytes.Buffer
	if err := migratedTmpl.Execute(&body, data); err != nil {
		return Message{}, err
	}
	html, err := wrapInShell(heading, template.HTML(body.String())) // #nosec G203 -- escaped by migratedTmpl
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n", heading, greeting, done)
	if clientText != "" {
		fmt.Fprintf(&t, "%s\n\n", clientText)
	}
	if mailLine != "" {
		fmt.Fprintf(&t, "%s\n\n", mailLine)
	}
	fmt.Fprintf(&t, "%s\n", c.Check)
	if panel != "" {
		fmt.Fprintf(&t, "\n%s\n%s: %s\n", c.Panel, c.Button, panel)
	}
	fmt.Fprintf(&t, "\n%s\n\nXenius BV\n", c.Signoff)
	return Message{To: m.To, Subject: fmt.Sprintf(c.Subject, m.Domain), HTML: html, Text: t.String()}, nil
}
