package worker

import (
	"strings"
	"testing"
	"time"
)

func TestBuildDiagnosis(t *testing.T) {
	out := strings.Join([]string{
		"Fri Nov 27 10:15:00 2026",
		"==FILE logs/http-vd1-error.log",
		// Before the check: left out.
		"[Fri Nov 27 08:00:00.000001 2026] [proxy_fcgi:error] [pid 1:tid 2] [client 1.2.3.4:0] AH01071: Got error 'PHP message: PHP Fatal error:  Allowed memory size of 1 bytes exhausted'",
		"[Fri Nov 27 10:14:10.371698 2026] [proxy_fcgi:error] [pid 11:tid 22] [client 1.2.3.4:0] AH01071: Got error 'PHP message: PHP Fatal error:  Uncaught Error: Call to undefined function mysql_connect() in /var/web/vd1/public_html/db.php:3'",
		"[Fri Nov 27 10:14:12.371698 2026] [proxy_fcgi:error] [pid 12:tid 23] [client 1.2.3.5:0] AH01071: Got error 'PHP message: PHP Fatal error:  Uncaught Error: Call to undefined function mysql_connect() in /var/web/vd1/public_html/db.php:3'",
		"[Fri Nov 27 10:14:13.000000 2026] [authz_core:error] [pid 12:tid 23] [client 1.2.3.5:0] AH01630: client denied by server configuration: /var/web/vd1/public_html/server-status",
		"#0 a stack trace line without a time",
		"==FILE public_html/error_log",
		"[27-Nov-2026 10:14:30 Europe/Brussels] PHP Warning:  include(/home/olduser/inc/x.php): failed to open stream: No such file or directory in /var/web/vd1/public_html/index.php on line 2",
	}, "\n")
	d := buildDiagnosis(out, 3*time.Minute, []string{"/: target answered HTTP 500 (source 200)"},
		diagContext{PHPVersion: "7.4", SourceHome: "/home/olduser", TargetHome: "/var/web/vd1"})
	if len(d.Messages) != 2 {
		t.Fatalf("messages = %q, want 2", d.Messages)
	}
	if !strings.HasPrefix(d.Messages[0], "logs/http-vd1-error.log: (2×) AH01071") {
		t.Errorf("first message = %q", d.Messages[0])
	}
	text := d.Text()
	for _, want := range []string{"mysql_* functions", "it is on 7.4 now", "Search the site's PHP and config files for /home/olduser and replace it by /var/web/vd1"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnosis lacks %q:\n%s", want, text)
		}
	}
	for _, not := range []string{"memory", "server-status", "%!", "{php}", "{src}", "{dst}"} {
		if strings.Contains(text, not) {
			t.Errorf("diagnosis holds %q:\n%s", not, text)
		}
	}
}

func TestBuildDiagnosisFromNotes(t *testing.T) {
	// Nothing in the logs: the comparison's own notes give the suggestion.
	d := buildDiagnosis("Fri Nov 27 10:15:00 2026\n", time.Minute, []string{"/: target answered HTTP 404 (source 200)"}, diagContext{})
	if len(d.Messages) != 0 || len(d.Suggestions) != 1 || !strings.Contains(d.Suggestions[0], "404") {
		t.Errorf("got %+v", d)
	}
	// What the page printed is matched like a log line.
	d = buildDiagnosis("", time.Minute, []string{"/: target page shows an error: Access denied for user '"}, diagContext{})
	if len(d.Suggestions) != 1 || !strings.Contains(d.Suggestions[0], "wrong user or password") {
		t.Errorf("got %+v", d)
	}
	if (diagnosis{}).Text() != "" {
		t.Error("empty diagnosis has text")
	}
}

// Every suggestion must be free of formatting leftovers.
func TestDiagRulesText(t *testing.T) {
	for _, r := range append(append([]diagRule{}, diagRules...), noteRules...) {
		if strings.Contains(r.suggest, "%[") || strings.Contains(r.suggest, "%%") {
			t.Errorf("leftover format verb in %q", r.suggest)
		}
	}
}
