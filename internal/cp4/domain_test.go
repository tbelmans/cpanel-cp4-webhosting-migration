package cp4

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A mail domain is added without registration, DNS or billing info.
func TestAddDomainWithoutDNS(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/domains/check":
			if r.URL.Query().Get("name") != "backback" || r.URL.Query().Get("extension") != "be" {
				t.Errorf("check %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"success":true,"status":"registered","action":"none","domaintypeId":364}`))
		case r.Method == http.MethodGet && r.URL.Path == "/organisations/8148/domaincontacts/mostused":
			_, _ = w.Write([]byte(`{"domaincontact":{"id":16115,"type":"licensee"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/domains":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"domain":{"id":40001,"name":"backback","fullname":"backback.be","dnsIsHandled":false}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/domains/40001/billableitem":
			_, _ = w.Write([]byte(`{"billableitem":{"id":1,"status":10,"totalPrice":0}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL, "tok"), context.Background()
	typ, err := c.DomainTypeID(ctx, "backback", "be", 8148)
	if err != nil || typ != 364 {
		t.Fatalf("type %d %v", typ, err)
	}
	lic, err := c.MostUsedLicensee(ctx, 8148)
	if err != nil || lic != 16115 {
		t.Fatalf("licensee %d %v", lic, err)
	}
	d, err := c.AddDomainWithoutDNS(ctx, "backback.be", typ, lic, 8148, []string{"ns1.other.net", "ns2.other.net"})
	if err != nil || d.ID != 40001 || d.HandledDNS {
		t.Fatalf("add %+v %v", d, err)
	}
	if body["action"] != "none" || body["handleDns"] != false || body["nameserver1"] != "ns1.other.net" || body["nameserver2"] != "ns2.other.net" ||
		body["organisation"] != float64(8148) || body["domaincontactLicensee"] != float64(16115) || body["domaintype"] != float64(364) {
		t.Errorf("body %v", body)
	}
	if _, ok := body["externalInfo"]; ok {
		t.Error("billing information sent")
	}
	if billed, err := c.DomainBilled(ctx, 40001); err != nil || billed {
		t.Errorf("a free item counted as billed: %v %v", billed, err)
	}
}

// CP4 answers "domaincontact": [] for an organisation without contacts.
func TestMostUsedLicenseeNone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"domaincontact": []}`))
	}))
	defer srv.Close()
	if id, err := New(srv.URL, "tok").MostUsedLicensee(context.Background(), 7890); err != nil || id != 0 {
		t.Errorf("%d %v", id, err)
	}
}

func TestCreateLicensee(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/domaincontacts" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"domaincontact":{"id":20001,"type":"licensee"}}`))
	}))
	defer srv.Close()
	id, err := New(srv.URL, "tok").CreateLicensee(context.Background(), 7876, Licensee{FirstName: "Jan", LastName: "P", OrganisationName: "Jan P", Email: "j@x.be", Phone: "+32.4712", Country: "BE"})
	if err != nil || id != 20001 {
		t.Fatalf("%d %v", id, err)
	}
	if body["type"] != "licensee" || body["organisation"] != float64(7876) || body["email"] != "j@x.be" {
		t.Errorf("body %v", body)
	}
	if _, ok := body["taxNumber"]; ok {
		t.Error("an empty tax number was sent")
	}
}
