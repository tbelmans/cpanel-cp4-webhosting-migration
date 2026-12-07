package mail

import (
	"fmt"
	"html/template"
	"strings"
	"time"
)

// MailReverted tells the customer their mail is back on the previous mail
// server (an operator reverted the move): what arrived on the new platform
// since the switch is put back in their mailboxes, mail apps set up with
// the new platform's server go back to mail.<domain>, and the domains on
// their own DNS get the records to set back.
type MailReverted struct {
	To, ClientName, Language string
	// Domains are the domains whose mail went back; Since is when the first
	// of them switched.
	Domains []string
	Since   time.Time
	// ClientHost is the new platform's server, which mail apps leave
	// (default mail.xenius.be).
	ClientHost string
	// OwnDNS are the records to change back, per domain on the customer's
	// own DNS.
	OwnDNS []RevertRecords
	// Ignore are domains the customer got records for that need not be set
	// any more: the move stopped before they switched.
	Ignore []string
}

// RevertRecords are the records a customer sets and removes for one domain.
type RevertRecords struct {
	Domain      string
	Nameservers []string
	Set, Remove []MailRecord
}

type mailRevertCopy struct {
	Subject, Heading, Intro, Keep, Apps, HostMany string
	DNS, Set, Remove, DNSAfter, Ignore            string
}

var mailRevertLanguages = map[string]mailRevertCopy{
	"nl": {
		Subject:  "Je e-mail werkt opnieuw op de vorige mailserver",
		Heading:  "Je e-mail staat terug op de vorige mailserver",
		Intro:    "We hebben de verhuis van de e-mail van %s teruggedraaid: je mailboxen werken opnieuw op de vorige mailserver, zoals voor de verhuis.",
		Keep:     "De mail die je sinds %s op het nieuwe mailplatform ontving, zetten we automatisch terug in je mailbox. Er gaat niets verloren.",
		Apps:     "Stelde je een mailprogramma in met %s? Gebruik dan opnieuw %s als inkomende en uitgaande server. Je gebruikersnaam en wachtwoord blijven dezelfde; heb je je wachtwoord na de verhuis gewijzigd, gebruik dan je vorige.",
		HostMany: "mail. gevolgd door je domeinnaam (bijvoorbeeld %s)",
		DNS:      "Je domeinnaam %s gebruikt nameservers die Xenius niet beheert. Pas daarom deze records aan bij de partij die je DNS beheert:",
		Set:      "Instellen:",
		Remove:   "Verwijderen:",
		DNSAfter: "Tot de records aangepast zijn, komt nieuwe mail nog op het nieuwe platform binnen: we zetten die telkens in je mailbox. Je hoeft ons niets te laten weten: we zien de wijziging zelf.",
		Ignore:   "Voor %s hoef je niets te doen: de e-mailrecords die we je eerder stuurden, zijn niet meer nodig. Laat je DNS zoals hij is.",
	},
	"fr": {
		Subject:  "Votre messagerie fonctionne à nouveau sur l'ancien serveur",
		Heading:  "Votre messagerie est de retour sur l'ancien serveur",
		Intro:    "Nous avons annulé le déménagement de la messagerie de %s : vos boîtes mail fonctionnent à nouveau sur l'ancien serveur de messagerie, comme avant le déménagement.",
		Keep:     "Les e-mails reçus sur la nouvelle plateforme depuis le %s, nous les remettons automatiquement dans votre boîte mail. Rien ne se perd.",
		Apps:     "Avez-vous configuré un logiciel de messagerie avec %s ? Utilisez alors à nouveau %s comme serveur entrant et sortant. Votre nom d'utilisateur et votre mot de passe restent les mêmes ; si vous avez changé votre mot de passe après le déménagement, utilisez l'ancien.",
		HostMany: "mail. suivi de votre nom de domaine (par exemple %s)",
		DNS:      "Votre nom de domaine %s utilise des serveurs de noms que Xenius ne gère pas. Modifiez donc ces enregistrements chez votre gestionnaire DNS :",
		Set:      "À configurer :",
		Remove:   "À supprimer :",
		DNSAfter: "Tant que les enregistrements ne sont pas modifiés, les nouveaux e-mails arrivent encore sur la nouvelle plateforme : nous les remettons chaque fois dans votre boîte mail. Inutile de nous prévenir : nous voyons le changement nous-mêmes.",
		Ignore:   "Pour %s, vous n'avez rien à faire : les enregistrements e-mail que nous vous avons envoyés ne sont plus nécessaires. Laissez votre DNS tel quel.",
	},
	"en": {
		Subject:  "Your email works on the previous mail server again",
		Heading:  "Your email is back on the previous mail server",
		Intro:    "We have reversed the move of the email of %s: your mailboxes work on the previous mail server again, as they did before the move.",
		Keep:     "We automatically put the mail you received on the new mail platform since %s back in your mailbox. Nothing is lost.",
		Apps:     "Did you set up a mail app with %s? Then use %s again as the incoming and outgoing server. Your user name and password stay the same; if you changed your password after the move, use your previous one.",
		HostMany: "mail. followed by your domain name (for example %s)",
		DNS:      "Your domain %s uses name servers Xenius does not manage. Change these records with whoever manages your DNS:",
		Set:      "Set:",
		Remove:   "Remove:",
		DNSAfter: "Until the records are changed, new mail still arrives on the new platform: we keep putting it in your mailbox. No need to let us know: we see the change ourselves.",
		Ignore:   "For %s there is nothing you need to do: the email records we sent you before are no longer needed. Leave your DNS as it is.",
	},
}

var _ = template.Must(mailMoveTmpl.New("reverted").Parse(`
{{ define "records" }}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 14px;border-collapse:collapse;table-layout:fixed;font-family:Helvetica,Arial,sans-serif;font-size:14px;background-color:#fdfaea;border-radius:10px">
  <colgroup><col width="16%"><col width="46%"><col width="38%"></colgroup>
  {{ range . }}
  <tr>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-weight:700;color:#062D2A">{{ .Type }}</td>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px;word-break:break-all">{{ .Name }}</td>
    <td style="padding:8px;border-bottom:1px solid #ece4b8;font-family:Menlo,Consolas,monospace;font-size:13px;font-weight:700;color:#062D2A;word-break:break-all">{{ .Value }}</td>
  </tr>
  {{ end }}
</table>{{ end }}
{{ template "head" .Heading }}
<p style="margin:0 0 14px">{{ .Greeting }}</p>
<p style="margin:0 0 14px">{{ .Intro }}</p>
<p style="margin:0 0 14px">{{ .Keep }}</p>
<p style="margin:0 0 20px">{{ .Apps }}</p>
{{ range .OwnDNS }}
<p style="margin:0 0 8px;font-weight:700;color:#062D2A">{{ .Intro }}</p>
<p style="margin:0 0 6px;color:#4a615e">{{ $.Set }}</p>
{{ template "records" .Set }}
{{ if .Remove }}<p style="margin:0 0 6px;color:#4a615e">{{ $.Remove }}</p>
{{ template "records" .Remove }}{{ end }}
{{ end }}
{{ if .OwnDNS }}<p style="margin:0 0 14px">{{ .DNSAfter }}</p>{{ end }}
{{ if .Ignore }}<p style="margin:0 0 14px">{{ .Ignore }}</p>{{ end }}
{{ template "sign" .Signoff }}
`))

// Render builds the mail.
func (m MailReverted) Render() (Message, error) {
	if len(m.Domains) == 0 || m.Since.IsZero() {
		return Message{}, fmt.Errorf("the domains that went back and their switch date are needed")
	}
	c := mailMoveCopyFor(m.Language)
	r := mailRevertLanguages[LanguageFor(m.Language)]
	host := m.ClientHost
	if host == "" {
		host = defaultClientHost
	}
	back := "mail." + m.Domains[0]
	if len(m.Domains) > 1 {
		back = fmt.Sprintf(r.HostMany, back)
	}
	type own struct {
		Intro       string
		Set, Remove []MailRecord
	}
	var owns []own
	for _, d := range m.OwnDNS {
		owns = append(owns, own{Intro: fmt.Sprintf(r.DNS, d.Domain), Set: d.Set, Remove: d.Remove})
	}
	ignore := ""
	if len(m.Ignore) > 0 {
		ignore = fmt.Sprintf(r.Ignore, joinDomains(m.Ignore))
	}
	data := map[string]any{
		"Heading": r.Heading, "Greeting": c.greeting(m.ClientName),
		"Intro": fmt.Sprintf(r.Intro, joinDomains(m.Domains)), "Keep": fmt.Sprintf(r.Keep, c.longDate(m.Since)),
		"Apps": fmt.Sprintf(r.Apps, host, back), "OwnDNS": owns, "Set": r.Set, "Remove": r.Remove,
		"DNSAfter": r.DNSAfter, "Ignore": ignore, "Signoff": c.Signoff,
	}
	html, err := render("reverted", r.Heading, data)
	if err != nil {
		return Message{}, err
	}
	var t strings.Builder
	fmt.Fprintf(&t, "%s\n\n%s\n\n%s\n\n%s\n\n%s\n\n", r.Heading, data["Greeting"], data["Intro"], data["Keep"], data["Apps"])
	for _, o := range owns {
		fmt.Fprintf(&t, "%s\n%s\n", o.Intro, r.Set)
		for _, rec := range o.Set {
			fmt.Fprintf(&t, "  %-6s %-28s %s\n", rec.Type, rec.Name, rec.Value)
		}
		if len(o.Remove) > 0 {
			fmt.Fprintf(&t, "%s\n", r.Remove)
			for _, rec := range o.Remove {
				fmt.Fprintf(&t, "  %-6s %-28s %s\n", rec.Type, rec.Name, rec.Value)
			}
		}
		t.WriteString("\n")
	}
	if len(owns) > 0 {
		fmt.Fprintf(&t, "%s\n\n", r.DNSAfter)
	}
	if ignore != "" {
		fmt.Fprintf(&t, "%s\n\n", ignore)
	}
	fmt.Fprintf(&t, "%s\n\nXenius BV\n", c.Signoff)
	return Message{To: m.To, Subject: r.Subject, HTML: html, Text: t.String()}, nil
}
