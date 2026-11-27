// Package mail sends customer emails in the my.xenius.be layout: the same
// brand shell, logo and button as the panel's own mails
// (xenius-frontend/services/orchestrator/internal/email), kept in step by
// hand — this tool does not import the panel.
package mail

import (
	"bytes"
	"crypto/tls"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

// Config is the SMTP account mails go out through.
type Config struct {
	Host     string `json:"host"`
	Port     string `json:"port"` // "587" (STARTTLS, default) or "465" (TLS)
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`      // address, e.g. support@xenius.be
	FromName string `json:"from_name"` // default "Xenius"
	ReplyTo  string `json:"reply_to"`
	Bcc      string `json:"bcc"` // a copy of every mail, e.g. for the support inbox
	// RedirectTo sends every mail there instead of to the customer, with
	// the intended recipient in the subject: for testing.
	RedirectTo string `json:"redirect_to"`
}

// Ready reports whether mails can be sent.
func (c Config) Ready() bool { return c.Host != "" && c.From != "" }

// Message is one mail.
type Message struct {
	To      string
	Subject string
	HTML    string // the full document, logo as cid:xenius-logo
	Text    string
}

// Send delivers m. It returns the address it actually went to (the
// redirect address in test mode).
func Send(c Config, m Message) (string, error) {
	if !c.Ready() {
		return "", fmt.Errorf("mail is not configured (migration.smtp host and from)")
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return "", fmt.Errorf("recipient %q: %w", m.To, err)
	}
	subject := m.Subject
	rcpt := []string{to.Address}
	headerTo := to.String()
	// What callers compare with the address they asked for: the bare
	// address, not the "<address>" form of the header.
	sentTo := to.Address
	if c.RedirectTo != "" {
		sentTo = c.RedirectTo
		subject = "[TEST → " + to.Address + "] " + subject
		rcpt = []string{c.RedirectTo}
		headerTo = c.RedirectTo
	}
	if c.Bcc != "" {
		rcpt = append(rcpt, c.Bcc)
	}

	body, contentType, err := buildBody(m.HTML, m.Text)
	if err != nil {
		return "", err
	}
	fromAddr := c.From
	if a, err := mail.ParseAddress(c.From); err == nil {
		fromAddr = a.Address
	}
	name := c.FromName
	if name == "" {
		name = "Xenius"
	}
	var msg bytes.Buffer
	hdr := func(k, v string) { msg.WriteString(k + ": " + v + "\r\n") }
	hdr("From", (&mail.Address{Name: name, Address: fromAddr}).String())
	hdr("To", headerTo)
	if c.ReplyTo != "" {
		hdr("Reply-To", c.ReplyTo)
	}
	hdr("Subject", mime.QEncoding.Encode("UTF-8", subject))
	hdr("Date", time.Now().Format(time.RFC1123Z))
	hdr("Message-ID", fmt.Sprintf("<%d.cpmigrate@%s>", time.Now().UnixNano(), domainOf(fromAddr)))
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", contentType)
	msg.WriteString("\r\n")
	msg.Write(body)

	port := c.Port
	if port == "" {
		port = "587"
	}
	addr := net.JoinHostPort(c.Host, port)
	var auth smtp.Auth
	if c.Username != "" {
		auth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
	}
	if port == "465" {
		err = sendTLS(addr, c.Host, auth, fromAddr, rcpt, msg.Bytes())
	} else {
		err = smtp.SendMail(addr, auth, fromAddr, rcpt, msg.Bytes())
	}
	if err != nil {
		return "", fmt.Errorf("smtp %s: %w", addr, err)
	}
	return sentTo, nil
}

func domainOf(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		return addr[i+1:]
	}
	return "localhost"
}

func sendTLS(addr, host string, auth smtp.Auth, from string, to []string, msg []byte) error {
	conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer cl.Close()
	if auth != nil {
		if err := cl.Auth(auth); err != nil {
			return err
		}
	}
	if err := cl.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := cl.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return cl.Quit()
}

// ---- the brand shell (my.xenius.be layout) -----------------------------------

// xeniusLogo is the white lockup the panel's mails carry, a PNG (Gmail
// strips SVG), attached inline rather than linked.
//
//go:embed assets/xenius-logo.png
var xeniusLogo []byte

const logoCID = "xenius-logo"

// LogoDataURI is the logo for a preview in the browser, where cid: links
// do not resolve.
func LogoDataURI() string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(xeniusLogo)
}

// PreviewHTML is a rendered mail with the logo inlined for a browser.
func PreviewHTML(html string) string {
	return strings.ReplaceAll(html, "cid:"+logoCID, LogoDataURI())
}

// brandShell is the frame of every customer mail: green header with the
// white logo, the four-stop gradient rule, white card, "Xenius BV" footer.
// Tables and inline styles because this is email (Outlook renders via Word).
var brandShell = template.Must(template.New("brand-shell").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:0;background-color:#f4f7f6">
<div style="display:none;max-height:0;overflow:hidden;opacity:0">{{ .Preheader }}</div>

<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#f4f7f6;margin:0;padding:24px 12px">
  <tr>
    <td align="center">
      <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:560px;background-color:#ffffff;border-radius:14px;overflow:hidden;border:1px solid #e2eae8">

        <tr>
          <td style="background-color:#062D2A;padding:28px 32px 26px">
            <img src="cid:{{ .LogoCID }}" width="240" alt="Xenius — You&#39;re in control"
                 style="display:block;border:0;outline:none;text-decoration:none;width:240px;max-width:240px;height:auto">
          </td>
        </tr>

        <tr>
          <td height="4" style="height:4px;line-height:4px;font-size:0;background-color:#00b1ab;background-image:linear-gradient(135deg,#007b71 0%,#00b1ab 33%,#fbe778 67%,#f8c5c9 100%)">&nbsp;</td>
        </tr>

        <tr>
          <td style="padding:32px;font-family:Helvetica,Arial,sans-serif;font-size:15px;line-height:1.65;color:#14302d">
{{ .Content }}
          </td>
        </tr>

      </table>

      <div style="max-width:560px;padding:16px 8px 0;font-family:Helvetica,Arial,sans-serif;font-size:11px;line-height:1.6;color:#7d918e">Xenius BV</div>
    </td>
  </tr>
</table>
</body></html>
`))

// wrapInShell puts already-escaped content inside the brand frame.
func wrapInShell(preheader string, content template.HTML) (string, error) {
	var out bytes.Buffer
	err := brandShell.Execute(&out, map[string]any{"Preheader": preheader, "LogoCID": logoCID, "Content": content})
	return out.String(), err
}

// ---- MIME --------------------------------------------------------------------

// buildBody is multipart/related (the logo) around multipart/alternative
// (plain text, then HTML).
func buildBody(html, text string) ([]byte, string, error) {
	var alt bytes.Buffer
	aw := multipart.NewWriter(&alt)
	for _, p := range []struct{ ct, body string }{{"text/plain; charset=UTF-8", text}, {"text/html; charset=UTF-8", html}} {
		w, err := aw.CreatePart(textproto.MIMEHeader{"Content-Type": {p.ct}, "Content-Transfer-Encoding": {"base64"}})
		if err != nil {
			return nil, "", err
		}
		if err := base64Lines(w, []byte(p.body)); err != nil {
			return nil, "", err
		}
	}
	if err := aw.Close(); err != nil {
		return nil, "", err
	}

	var rel bytes.Buffer
	rw := multipart.NewWriter(&rel)
	w, err := rw.CreatePart(textproto.MIMEHeader{"Content-Type": {`multipart/alternative; boundary="` + aw.Boundary() + `"`}})
	if err != nil {
		return nil, "", err
	}
	if _, err := w.Write(alt.Bytes()); err != nil {
		return nil, "", err
	}
	img, err := rw.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"image/png"},
		"Content-Transfer-Encoding": {"base64"},
		"Content-ID":                {"<" + logoCID + ">"},
		"Content-Disposition":       {`inline; filename="xenius-logo.png"`},
	})
	if err != nil {
		return nil, "", err
	}
	if err := base64Lines(img, xeniusLogo); err != nil {
		return nil, "", err
	}
	if err := rw.Close(); err != nil {
		return nil, "", err
	}
	return rel.Bytes(), `multipart/related; type="multipart/alternative"; boundary="` + rw.Boundary() + `"`, nil
}

func base64Lines(w interface{ Write([]byte) (int, error) }, data []byte) error {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 0 {
		n := min(76, len(enc))
		if _, err := w.Write([]byte(enc[:n] + "\r\n")); err != nil {
			return err
		}
		enc = enc[n:]
	}
	return nil
}
