package mail

import (
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func sample(lang string) DNSChange {
	return DNSChange{
		To: "steffen@example.be", ClientName: "Flex-Repair <Steffen>", Domain: "flex-repair.be",
		Nameservers: []string{"ns2.hostedby.be", "ns3.hostedby.eu"}, TargetIP: "195.225.166.14",
		PreviewURL: "a60aa0973.xenius.earthcontrol.be", Language: lang,
	}
}

func TestRenderEveryLanguage(t *testing.T) {
	for _, lang := range Languages {
		m, err := sample(lang).Render()
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		for _, want := range []string{"195.225.166.14", "www.flex-repair.be", "ns2.hostedby.be", "cid:xenius-logo", "https://a60aa0973.xenius.earthcontrol.be", "#062D2A"} {
			if !strings.Contains(m.HTML, want) {
				t.Errorf("%s: HTML lacks %q", lang, want)
			}
		}
		if strings.Contains(m.HTML, "<Steffen>") || !strings.Contains(m.HTML, "&lt;Steffen&gt;") {
			t.Errorf("%s: client name not escaped", lang)
		}
		if !strings.Contains(m.Text, "195.225.166.14") || !strings.Contains(m.Subject, "flex-repair.be") {
			t.Errorf("%s: text or subject incomplete: %q / %q", lang, m.Subject, m.Text)
		}
	}
	if _, err := (DNSChange{Domain: "x.be"}).Render(); err == nil {
		t.Error("rendered without a target IP")
	}
}

func TestRenderReminder(t *testing.T) {
	sent := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	for _, lang := range Languages {
		first, err := sample(lang).Render()
		if err != nil {
			t.Fatal(err)
		}
		m := sample(lang)
		m.Reminder, m.SentOn = true, sent
		r, err := m.Render()
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		c := dnsChangeLanguages[lang]
		if r.Subject == first.Subject || !strings.Contains(r.Subject, "flex-repair.be") {
			t.Errorf("%s: reminder subject %q", lang, r.Subject)
		}
		for _, want := range []string{"2026", c.RemIntro, "195.225.166.14", "www.flex-repair.be"} {
			if !strings.Contains(r.Text, want) {
				t.Errorf("%s: reminder text lacks %q", lang, want)
			}
		}
		if strings.Contains(r.Text, fmt.Sprintf(c.Moved, "flex-repair.be")) {
			t.Errorf("%s: the reminder still opens with the first mail's text", lang)
		}
	}
}

func TestRenderSeveralDomains(t *testing.T) {
	m := sample("en")
	m.Hosts = []string{"flex-repair.be", "www.flex-repair.be", "shop.flex-repair.be", "flexrepair.nl", "www.flexrepair.nl"}
	r, err := m.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range m.Hosts {
		if !strings.Contains(r.HTML, ">"+h+"<") || !strings.Contains(r.Text, h) {
			t.Errorf("%s missing from the mail", h)
		}
	}
}

func TestLanguageFor(t *testing.T) {
	for in, want := range map[string]string{"NL": "nl", "FR": "fr", "en-GB": "en", "": "nl", "DE": "nl"} {
		if got := LanguageFor(in); got != want {
			t.Errorf("LanguageFor(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSendThroughSMTP runs the mail through a minimal SMTP server and
// checks what arrives: redirect, BCC, headers, the inline logo.
func TestSendThroughSMTP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan struct {
		rcpt []string
		data string
	}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tp := textproto.NewConn(conn)
		tp.PrintfLine("220 test ESMTP")
		var rcpt []string
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			cmd := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				tp.PrintfLine("250 test")
			case strings.HasPrefix(cmd, "MAIL FROM"):
				tp.PrintfLine("250 ok")
			case strings.HasPrefix(cmd, "RCPT TO"):
				rcpt = append(rcpt, line[strings.Index(line, "<")+1:strings.Index(line, ">")])
				tp.PrintfLine("250 ok")
			case cmd == "DATA":
				tp.PrintfLine("354 go")
				b, _ := io.ReadAll(tp.DotReader())
				got <- struct {
					rcpt []string
					data string
				}{rcpt, string(b)}
				tp.PrintfLine("250 queued")
			case cmd == "QUIT":
				tp.PrintfLine("221 bye")
				return
			default:
				tp.PrintfLine("250 ok")
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := Config{Host: host, Port: port, From: "support@xenius.be", ReplyTo: "support@xenius.be", Bcc: "copy@xenius.be", RedirectTo: "tom@xenius.be"}
	m, _ := sample("nl").Render()
	sentTo, err := Send(cfg, m)
	if err != nil {
		t.Fatal(err)
	}
	if sentTo != "tom@xenius.be" {
		t.Errorf("sent to %q, want the redirect address", sentTo)
	}
	r := <-got
	if strings.Join(r.rcpt, ",") != "tom@xenius.be,copy@xenius.be" {
		t.Errorf("RCPT %v", r.rcpt)
	}
	for _, want := range []string{"Reply-To: support@xenius.be", "Content-ID: <xenius-logo>", "multipart/related", "To: tom@xenius.be", "Subject: =?UTF-8?q?[TEST"} {
		if !strings.Contains(r.data, want) {
			t.Errorf("message lacks %q", want)
		}
	}
}

func TestMigratedRender(t *testing.T) {
	for _, lang := range Languages {
		m, err := Migrated{To: "jan@example.be", ClientName: "Jan <b>", Domain: "example.be", PanelURL: "my.xenius.be", Language: lang}.Render()
		if err != nil {
			t.Fatal(lang, err)
		}
		if !strings.Contains(m.Subject, "example.be") || !strings.Contains(m.Text, "https://my.xenius.be") || !strings.Contains(m.HTML, `href="https://my.xenius.be"`) {
			t.Errorf("%s: domain or panel link missing (subject %q)", lang, m.Subject)
		}
		if strings.Contains(m.HTML, "Jan <b>") {
			t.Errorf("%s: client name not escaped", lang)
		}
	}
	m, _ := Migrated{Domain: "example.be"}.Render()
	if strings.Contains(m.Text, "http") || strings.Contains(m.HTML, "padding:13px 26px") {
		t.Error("panel link or button rendered without a panel URL")
	}
	if _, err := (Migrated{}).Render(); err == nil {
		t.Error("no error without a domain")
	}
}
