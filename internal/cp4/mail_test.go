package cp4

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMailPayloads(t *testing.T) {
	type call struct {
		method, path string
		body         map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		calls = append(calls, call{r.Method, r.URL.RequestURI(), m})
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/mailgroups":
			_, _ = w.Write([]byte(`{"mailgroup":{"id":77}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/mailgroups/77/mailboxes":
			_, _ = w.Write([]byte(`{"mailbox":{"id":901,"name":"info","status":"to_create"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/mailgroups/77/mailforwarders":
			_, _ = w.Write([]byte(`{"mailforwarders":[{"id":5,"address":"sales@example.be","destination":["Info@example.be"," boss@gmail.com"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/mailgroups/77/mailboxes":
			_, _ = w.Write([]byte(`{"mailboxes":[{"id":901,"name":"info","username":"mb12345","status":"ok","quota":2048,"addresses":[{"id":1,"address":"Info@example.be"}],"primaryAddress":"info@example.be"},
				{"id":902,"name":"x","username":"mb2","status":"ok","addresses":[],"primaryAddress":{"address":"x@example.be"}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/domains/12":
			_, _ = w.Write([]byte(`{"domain":{"id":12,"organisation":{"id":3088},"mailgroup":{"id":77}}}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	cl := New(srv.URL, "tok")
	ctx := context.Background()

	if id, err := cl.CreateMailgroup(ctx, 3088, "example.be"); err != nil || id != 77 {
		t.Fatalf("CreateMailgroup = %d, %v", id, err)
	}
	if err := cl.LinkMailgroupDomain(ctx, 77, 12); err != nil {
		t.Fatal(err)
	}
	if mb, err := cl.CreateMailbox(ctx, 77, "info", "Secret123abcdefghijklmn"); err != nil || mb.ID != 901 {
		t.Fatalf("CreateMailbox = %+v, %v", mb, err)
	}
	if err := cl.AddMailboxAddress(ctx, 77, 901, "info@example.be"); err != nil {
		t.Fatal(err)
	}
	if err := cl.SetMailboxOOO(ctx, 77, Mailbox{ID: 901, Name: "info"}, "Weg", "Terug maandag"); err != nil {
		t.Fatal(err)
	}
	if err := cl.CreateMailForwarder(ctx, 77, "sales@example.be", []string{"info@example.be", "boss@gmail.com"}); err != nil {
		t.Fatal(err)
	}
	fws, err := cl.MailForwarders(ctx, 77)
	if err != nil || len(fws) != 1 || !reflect.DeepEqual(fws[0].Destinations(), []string{"info@example.be", "boss@gmail.com"}) {
		t.Fatalf("MailForwarders = %+v, %v", fws, err)
	}
	boxes, err := cl.Mailboxes(ctx, 77)
	if err != nil || len(boxes) != 2 {
		t.Fatalf("Mailboxes = %+v, %v", boxes, err)
	}
	if got := boxes[0].AddressList(); !reflect.DeepEqual(got, []string{"info@example.be", "info@example.be"}) {
		t.Errorf("addresses = %v", got)
	}
	if got := boxes[1].AddressList(); !reflect.DeepEqual(got, []string{"x@example.be"}) {
		t.Errorf("addresses from a primaryAddress object = %v", got)
	}
	if org, mg, err := cl.DomainMail(ctx, 12); err != nil || org != 3088 || mg != 77 {
		t.Errorf("DomainMail = %d, %d, %v", org, mg, err)
	}

	want := []call{
		{"POST", "/mailgroups", map[string]any{"name": "example.be", "organisation": float64(3088)}},
		{"POST", "/mailgroups/77/domains", map[string]any{"domain": float64(12), "handleMailDns": false}},
		{"POST", "/mailgroups/77/mailboxes", map[string]any{"name": "info", "password": "Secret123abcdefghijklmn"}},
		{"POST", "/mailgroups/77/mailboxes/901/addresses", map[string]any{"address": "info@example.be"}},
		{"PUT", "/mailgroups/77/mailboxes/901", map[string]any{"name": "info", "oooEnabled": true, "oooSubject": "Weg", "oooText": "Terug maandag"}},
		{"POST", "/mailgroups/77/mailforwarders", map[string]any{"address": "sales@example.be", "destination": "info@example.be,boss@gmail.com"}},
	}
	if !reflect.DeepEqual(calls[:len(want)], want) {
		t.Errorf("calls:\n%+v\nwant\n%+v", calls[:len(want)], want)
	}
}

func TestWaitMailboxToPay(t *testing.T) {
	old := pollEvery
	pollEvery = time.Millisecond
	defer func() { pollEvery = old }()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		status := "creating"
		if n > 2 {
			status = "to_pay"
		}
		_, _ = w.Write([]byte(`{"mailbox":{"id":901,"status":"` + status + `"}}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "tok").WaitMailbox(context.Background(), 77, 901, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "to_pay") {
		t.Fatalf("err = %v", err)
	}
}

func TestMailgroupDomainFullname(t *testing.T) {
	var d MailgroupDomain
	_ = json.Unmarshal([]byte(`{"id":1,"name":"example","domaintype":{"extension":"be"}}`), &d)
	if d.Fullname() != "example.be" {
		t.Errorf("Fullname = %q", d.Fullname())
	}
	d.Name = "example.be"
	if d.Fullname() != "example.be" {
		t.Errorf("Fullname of a full name = %q", d.Fullname())
	}
}

func TestMailServerHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/systems/24" {
			t.Errorf("request %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"system":{"id":24,"hostname":"mail-box1.test.be"}}`))
	}))
	defer srv.Close()
	cl := New(srv.URL, "tok")
	var g Mailgroup
	_ = json.Unmarshal([]byte(`{"mailgroup":{"id":7297,"mailboxSystem":{"id":24,"name":"Mail-Box1.test.be."}}}`), &struct {
		Mailgroup *Mailgroup `json:"mailgroup"`
	}{&g})
	if h, err := cl.MailServerHost(context.Background(), g.MailboxSystem); err != nil || h != "mail-box1.test.be" {
		t.Errorf("by name: %q, %v", h, err)
	}
	if h, err := cl.MailServerHost(context.Background(), &SystemRef{ID: 24, Name: "cp4-mail"}); err != nil || h != "mail-box1.test.be" {
		t.Errorf("by id: %q, %v", h, err)
	}
	if _, err := cl.MailServerHost(context.Background(), nil); err == nil {
		t.Error("no mail server accepted")
	}
}
