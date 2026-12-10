package mail

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
)

// When a domain's MX was the domain itself, the website move points the MX
// at mail.<domain> (still on the cPanel server). A mail app set up with the
// domain itself as incoming or outgoing server then reaches the new web
// server and gets no mail: the website mails ask the customer to change it.

// MailClientHost is a domain whose mail apps must use Host (mail.<domain>)
// instead of the domain itself.
type MailClientHost struct{ Domain, Host string }

type mailClientCopy struct {
	Done  string // the website moved (the "migrated" mail)
	DNS   string // once the customer changes the records (the DNS mail)
	Pair  string // "%s → %s": the domain, the server to use
	After string
}

var mailClientLanguages = map[string]mailClientCopy{
	"nl": {
		Done:  "Belangrijk voor je e-mail: je mailboxen blijven op de oude server, maar je domeinnaam wijst nu naar je website op de nieuwe server. Staat in je mailprogramma (Outlook, Apple Mail, je smartphone) je domeinnaam zelf als inkomende of uitgaande server? Vervang die dan:",
		DNS:   "Belangrijk voor je e-mail: zodra je deze records aanpast, wijst je domeinnaam naar je website op de nieuwe server en niet meer naar je mailboxen. Staat in je mailprogramma (Outlook, Apple Mail, je smartphone) je domeinnaam zelf als inkomende of uitgaande server? Vervang die dan:",
		Pair:  "%s wordt %s",
		After: "Anders ontvang en verstuur je geen mail meer. Je gebruikersnaam, wachtwoord en andere instellingen blijven hetzelfde.",
	},
	"fr": {
		Done:  "Important pour vos e-mails : vos boîtes restent sur l'ancien serveur, mais votre nom de domaine pointe maintenant vers votre site sur le nouveau serveur. Votre logiciel de messagerie (Outlook, Apple Mail, votre smartphone) utilise-t-il votre nom de domaine lui-même comme serveur entrant ou sortant ? Remplacez-le alors :",
		DNS:   "Important pour vos e-mails : dès que vous modifiez ces enregistrements, votre nom de domaine pointe vers votre site sur le nouveau serveur et plus vers vos boîtes mail. Votre logiciel de messagerie (Outlook, Apple Mail, votre smartphone) utilise-t-il votre nom de domaine lui-même comme serveur entrant ou sortant ? Remplacez-le alors :",
		Pair:  "%s devient %s",
		After: "Sinon, vous ne recevrez et n'enverrez plus d'e-mails. Votre nom d'utilisateur, votre mot de passe et les autres réglages ne changent pas.",
	},
	"en": {
		Done:  "Important for your email: your mailboxes stay on the old server, but your domain name now points at your website on the new server. Does your mail app (Outlook, Apple Mail, your phone) use your domain name itself as incoming or outgoing server? Then replace it:",
		DNS:   "Important for your email: as soon as you change these records, your domain name points at your website on the new server and no longer at your mailboxes. Does your mail app (Outlook, Apple Mail, your phone) use your domain name itself as incoming or outgoing server? Then replace it:",
		Pair:  "%s becomes %s",
		After: "Otherwise you no longer receive or send mail. Your user name, password and other settings stay the same.",
	},
}

var mailClientTmpl = template.Must(template.New("mail-client").Parse(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px;background-color:#fdfaea;border-radius:10px">
  <tr><td width="4" style="width:4px;background-color:#F7E788;font-size:0;line-height:0">&nbsp;</td>
  <td style="padding:16px 18px;font-family:Helvetica,Arial,sans-serif;font-size:14px;line-height:1.6;color:#14302d">
    <p style="margin:0 0 10px;font-weight:700;color:#062D2A">{{ .Intro }}</p>
    {{ range .Pairs }}<p style="margin:0 0 6px;font-family:Menlo,Consolas,monospace;font-size:13px;font-weight:700;color:#062D2A">{{ . }}</p>{{ end }}
    <p style="margin:10px 0 0">{{ .After }}</p>
  </td></tr></table>`))

// mailClientNotice is the request to change the mail apps' server, as HTML
// and text; empty without hosts. dns picks the DNS mail's wording.
func mailClientNotice(lang string, hosts []MailClientHost, dns bool) (template.HTML, string, error) {
	if len(hosts) == 0 {
		return "", "", nil
	}
	c := mailClientLanguages[LanguageFor(lang)]
	intro := c.Done
	if dns {
		intro = c.DNS
	}
	var pairs []string
	for _, h := range hosts {
		pairs = append(pairs, fmt.Sprintf(c.Pair, h.Domain, h.Host))
	}
	var b bytes.Buffer
	if err := mailClientTmpl.Execute(&b, map[string]any{"Intro": intro, "Pairs": pairs, "After": c.After}); err != nil {
		return "", "", err
	}
	var t strings.Builder
	t.WriteString(intro + "\n")
	for _, p := range pairs {
		t.WriteString("  " + p + "\n")
	}
	t.WriteString(c.After)
	return template.HTML(b.String()), t.String(), nil // #nosec G203 -- escaped by mailClientTmpl
}

// mailClientHosts are the domains whose MX the records send to
// mail.<domain>: an MX of the domain whose target is mail.<domain>.
func mailClientHosts(records []MailRecord) []MailClientHost {
	var out []MailClientHost
	for _, r := range records {
		if r.Type != "MX" {
			continue
		}
		f := strings.Fields(r.Value)
		if len(f) == 0 {
			continue
		}
		domain := strings.ToLower(strings.TrimSuffix(r.Name, "."))
		host := strings.ToLower(strings.TrimSuffix(f[len(f)-1], "."))
		if host == "mail."+domain {
			out = append(out, MailClientHost{Domain: domain, Host: host})
		}
	}
	return out
}

// MailClientNotice is the separate request for a customer whose website
// already moved, and whose "migrated" mail said nothing changed for their
// email, before that mail asked to change the mail apps' server.
type MailClientNotice struct {
	To, ClientName, Language string
	Domain                   string // the account's website
	Hosts                    []MailClientHost
}

type mailClientNoticeCopy struct {
	Subject, Heading, Intro string
}

var mailClientNoticeLanguages = map[string]mailClientNoticeCopy{
	"nl": {
		Subject: "Belangrijk: pas de server in je mailprogramma aan",
		Heading: "Eén instelling in je mailprogramma",
		Intro:   "Onlangs verhuisden we je website %s naar ons nieuwe hostingplatform. In onze mail daarover schreven we dat er aan je e-mail niets veranderde. Dat klopt niet helemaal: misschien moet je één instelling in je mailprogramma aanpassen.",
	},
	"fr": {
		Subject: "Important : modifiez le serveur dans votre logiciel de messagerie",
		Heading: "Un réglage de votre logiciel de messagerie",
		Intro:   "Nous avons récemment déménagé votre site %s vers notre nouvelle plateforme d'hébergement. Dans notre e-mail à ce sujet, nous écrivions que rien ne changeait pour vos e-mails. Ce n'est pas tout à fait exact : vous devez peut-être modifier un réglage de votre logiciel de messagerie.",
	},
	"en": {
		Subject: "Important: change the server in your mail app",
		Heading: "One setting in your mail app",
		Intro:   "We recently moved your website %s to our new hosting platform. In our mail about it we wrote that nothing changed for your email. That is not quite right: you may need to change one setting in your mail app.",
	},
}

var mailClientNoticeTmpl = template.Must(template.New("mail-client-notice").Parse(`
            <p style="margin:0 0 20px;font-size:20px;line-height:1.35;color:#062D2A;font-weight:700">{{ .Heading }}</p>
            <p style="margin:0 0 14px">{{ .Greeting }}</p>
            <p style="margin:0 0 20px">{{ .Intro }}</p>
            {{ .Notice }}
            <p style="margin:28px 0 0;padding-top:20px;border-top:1px solid #e2eae8;font-size:13px;color:#4a615e">{{ .Signoff }}</p>
`))

// Render builds the notice.
func (m MailClientNotice) Render() (Message, error) {
	if m.Domain == "" || len(m.Hosts) == 0 {
		return Message{}, fmt.Errorf("a domain and at least one mail server are needed")
	}
	lang := LanguageFor(m.Language)
	c, mc := mailClientNoticeLanguages[lang], migratedLanguages[lang]
	greeting := mc.GreetingNone
	if n := strings.TrimSpace(m.ClientName); n != "" {
		greeting = fmt.Sprintf(mc.Greeting, n)
	}
	noticeHTML, noticeText, err := mailClientNotice(lang, m.Hosts, false)
	if err != nil {
		return Message{}, err
	}
	intro := fmt.Sprintf(c.Intro, m.Domain)
	var body bytes.Buffer
	if err := mailClientNoticeTmpl.Execute(&body, map[string]any{
		"Heading": c.Heading, "Greeting": greeting, "Intro": intro, "Notice": noticeHTML, "Signoff": mc.Signoff,
	}); err != nil {
		return Message{}, err
	}
	html, err := wrapInShell(c.Heading, template.HTML(body.String())) // #nosec G203 -- escaped by mailClientNoticeTmpl
	if err != nil {
		return Message{}, err
	}
	text := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s\n\n%s\n\nXenius BV\n", c.Heading, greeting, intro, noticeText, mc.Signoff)
	return Message{To: m.To, Subject: c.Subject, HTML: html, Text: text}, nil
}
