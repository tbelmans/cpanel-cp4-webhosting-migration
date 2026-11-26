package supportpal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateTicket(t *testing.T) {
	var got http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = *r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","message":"Successfully created new ticket!","data":{"id":42,"number":"3189840"}}`))
	}))
	defer srv.Close()

	c := Config{URL: srv.URL + "/", Token: "tok", DepartmentID: 2, StatusID: 1, PriorityID: 3}
	tk, err := CreateTicket(context.Background(), c, Ticket{UserEmail: "jan@example.be", UserName: "Jan", Subject: "DNS", Text: "A example.be 1.2.3.4"})
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != 42 || tk.Number != "3189840" {
		t.Fatalf("got %+v", tk)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/api/ticket/ticket" {
		t.Fatalf("request %s %s", got.Method, got.URL.Path)
	}
	if u, p, ok := got.BasicAuth(); !ok || u != "tok" || p != "X" {
		t.Fatalf("basic auth %q %q %v", u, p, ok)
	}
	for k, want := range map[string]string{
		"user_email": "jan@example.be", "user_firstname": "Jan", "department": "2", "status": "1", "priority": "3",
		"subject": "DNS", "text": "<p>A example.be 1.2.3.4</p>\n", "send_user_email": "0", "send_operators_email": "0",
	} {
		if v := got.PostForm.Get(k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	if got.PostForm.Has("brand") {
		t.Error("brand sent without brand_id")
	}
	if got.PostForm.Has("tag[]") {
		t.Error("tag sent without a tag configured")
	}
}

func TestTextHTML(t *testing.T) {
	got := TextHTML("Beste Jan,\r\n\r\nPas deze records aan:\n\nA  example.be  1.2.3.4\nA  www.example.be  1.2.3.4\n\n\nVragen? <support@example.be>\n")
	want := "<p>Beste Jan,</p>\n<p>Pas deze records aan:</p>\n<p>A  example.be  1.2.3.4<br>\nA  www.example.be  1.2.3.4</p>\n<p>Vragen? &lt;support@example.be&gt;</p>\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// The tag is found by name in the list, or created; a help desk that
// refuses the tag still gets the ticket, with a warning.
func TestCreateTicketTag(t *testing.T) {
	for _, tc := range []struct {
		name        string
		existing    string
		refuse      bool
		wantTag     string
		wantCreated bool
		wantWarning bool
	}{
		{"existing tag", `[{"id":3,"name":"other"},{"id":7,"name":"DNS-update-cpanel-migration"}]`, false, "7", false, false},
		{"new tag", `[{"id":3,"name":"other"}]`, false, "12", true, false},
		{"tag refused", `[]`, true, "", true, true},
	} {
		created := false
		var ticket http.Request
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/ticket/tag":
				_, _ = w.Write([]byte(`{"status":"success","message":null,"count":2,"data":` + tc.existing + `}`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/ticket/tag":
				created = true
				if tc.refuse {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"status":"error","message":"The name field is required.","data":null}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"success","message":"Successfully created new tag!","data":{"id":12,"name":"dns-update-cpanel-migration"}}`))
			default:
				_ = r.ParseForm()
				ticket = *r
				_, _ = w.Write([]byte(`{"status":"success","message":"ok","data":{"id":42,"number":"1"}}`))
			}
		}))
		c := Config{URL: srv.URL, Token: "tok", DepartmentID: 2, StatusID: 1, PriorityID: 3, Tag: "dns-update-cpanel-migration"}
		tk, err := CreateTicket(context.Background(), c, Ticket{UserEmail: "jan@example.be", Subject: "s", Text: "t"})
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := ticket.PostForm.Get("tag[]"); got != tc.wantTag {
			t.Errorf("%s: tag[] = %q, want %q", tc.name, got, tc.wantTag)
		}
		if created != tc.wantCreated {
			t.Errorf("%s: tag created = %v, want %v", tc.name, created, tc.wantCreated)
		}
		if (tk.Warning != "") != tc.wantWarning {
			t.Errorf("%s: warning = %q", tc.name, tk.Warning)
		}
	}
}

func TestCreateTicketErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"status":"error","message":"The department field is required.","data":null}`))
	}))
	defer srv.Close()

	c := Config{URL: srv.URL, Token: "secret-token", DepartmentID: 2, StatusID: 1, PriorityID: 3}
	_, err := CreateTicket(context.Background(), c, Ticket{UserEmail: "jan@example.be", Subject: "s", Text: "t"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 422") || !strings.Contains(err.Error(), "department field is required") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("token in error: %v", err)
	}

	if _, err := CreateTicket(context.Background(), Config{URL: srv.URL, Token: "x"}, Ticket{}); err == nil {
		t.Fatal("no error without department, status and priority")
	}
}
