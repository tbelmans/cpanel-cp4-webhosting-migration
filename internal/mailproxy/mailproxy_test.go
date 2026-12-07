package mailproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProvision(t *testing.T) {
	var got struct {
		path, auth, ctype, body string
	}
	reply := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got.path, got.auth, got.ctype, got.body = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(b)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}
	six := `"services":[{"service":"imaps","port":993,"success":true},{"service":"smtps","port":465,"success":true}]`
	for name, c := range map[string]struct {
		code   int
		body   string
		action string
		is     error
		says   string
	}{
		"created":         {201, `{"success":true,"status":"active","action":"created",` + six + `}`, "created", nil, ""},
		"already there":   {200, `{"success":true,"status":"active","action":"already_exists"}`, "already_exists", nil, ""},
		"a service fails": {201, `{"success":true,"action":"created","services":[{"service":"pop3s","port":995,"success":false}]}`, "", nil, "pop3s on port 995"},
		"busy":            {409, `{"success":false,"error_code":"busy","error":"Another engine operation is running"}`, "", ErrBusy, ""},
		"rate limited":    {429, `<html>Too Many Requests</html>`, "", ErrBusy, ""},
		"dns not yet":     {422, `{"success":false,"error_code":"dns_validation_failed","error":"Unexpected IPv4 records via 1.1.1.1: []"}`, "", ErrDNS, "1.1.1.1"},
		"bad hostname":    {422, `{"success":false,"error_code":"invalid_hostname","error":"Reserved hostname"}`, "", nil, "Reserved hostname"},
		"bad token":       {401, `{"detail":"Unauthorized"}`, "", nil, "token was refused"},
		"not allowed":     {403, `<html>403 Forbidden</html>`, "", nil, "allowlist"},
		"server error":    {500, `{"success":false,"error_code":"operation_failed","error":"certbot failed"}`, "", nil, "certbot failed"},
	} {
		srv := httptest.NewServer(reply(c.code, c.body))
		action, err := New(srv.URL+"/api/v1/", "sekrit-token").Provision(context.Background(), "Mail.Voorbeeld.be.")
		srv.Close()
		if action != c.action {
			t.Errorf("%s: action %q, want %q", name, action, c.action)
		}
		if c.action == "" && err == nil {
			t.Errorf("%s: no error", name)
		}
		if c.is != nil && !errors.Is(err, c.is) {
			t.Errorf("%s: %v is not %v", name, err, c.is)
		}
		if c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
			t.Errorf("%s: %v does not say %q", name, err, c.says)
		}
		if err != nil && strings.Contains(err.Error(), "sekrit") {
			t.Errorf("%s: the token is in the error: %v", name, err)
		}
		var body map[string]string
		_ = json.Unmarshal([]byte(got.body), &body)
		if got.path != "/api/v1/domains" || got.auth != "Bearer sekrit-token" || got.ctype != "application/json" || len(body) != 1 || body["hostname"] != "mail.voorbeeld.be" {
			t.Errorf("%s: request %+v", name, got)
		}
	}
	if _, err := New("http://127.0.0.1:1", "t").Provision(context.Background(), "mail x.be"); err == nil {
		t.Error("a host name with a space was sent")
	}
}
