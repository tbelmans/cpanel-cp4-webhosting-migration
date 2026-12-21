package source

import (
	"strings"
	"testing"
)

const dumpzone = `{"metadata":{"result":1,"reason":"OK"},"data":{"zone":[{"record":[
{"Line":3,"type":"SOA","name":"puro26.be.","serial":"2026122104"},
{"Line":12,"type":"A","name":"mail.puro26.be.","address":"185.59.17.10","ttl":14400},
{"Line":23,"type":"MX","name":"puro26.be.","preference":"10","exchange":"mail.puro26.be","ttl":14400},
{"Line":31,"type":"TXT","name":"puro26.be.","txtdata":"v=spf1 a mx ?all","ttl":14400},
{"Line":35,"type":"SRV","name":"_autodiscover._tcp.puro26.be.","priority":"0","weight":"0","port":"443","target":"cpanelemaildiscovery.cpanel.net","ttl":14400},
{"Line":40,"type":"CNAME","name":"www.other.be.","cname":"x"}
]}]}}`

func TestParseZone(t *testing.T) {
	recs, err := ParseZone("puro26.be", dumpzone)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ZoneRecord{}
	for _, r := range recs {
		got[r.Type+" "+r.Name] = r
	}
	if len(recs) != 4 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	if r := got["MX "]; r.Content != "mail.puro26.be." || r.Priority != 10 || r.Line != 23 {
		t.Errorf("MX %+v", r)
	}
	if r := got["SRV _autodiscover._tcp"]; r.Content != "0 0 443 cpanelemaildiscovery.cpanel.net." {
		t.Errorf("SRV %+v", r)
	}
	if r := got["A mail"]; r.Content != "185.59.17.10" || r.TTL != 14400 {
		t.Errorf("A %+v", r)
	}
	if _, err := ParseZone("x.be", `{"metadata":{"result":0,"reason":"no zone"}}`); err == nil {
		t.Error("failed dump accepted")
	}
}

func TestZoneCommands(t *testing.T) {
	c, err := ZoneAddCommand("puro26.be", ZoneRecord{Type: "SRV", Name: "_autodiscover._tcp", Content: "0 5 443 autodiscover.level27.eu."})
	if err != nil || !strings.Contains(c, "addzonerecord domain='puro26.be' name='_autodiscover._tcp.puro26.be.'") || !strings.Contains(c, "priority=0 weight=5 port=443 target='autodiscover.level27.eu'") {
		t.Fatalf("%v %s", err, c)
	}
	c, _ = ZoneAddCommand("puro26.be", ZoneRecord{Type: "TXT", Content: `"v=spf1 a mx include:_spf.xenius.be ?all"`})
	if !strings.Contains(c, "name='puro26.be.'") || !strings.Contains(c, "txtdata='v=spf1 a mx include:_spf.xenius.be ?all'") {
		t.Fatal(c)
	}
	c, _ = ZoneEditCommand("puro26.be", 23, ZoneRecord{Type: "MX", Content: "smtp1.xenius.be.", Priority: 10})
	if !strings.Contains(c, "editzonerecord domain='puro26.be' line=23") || !strings.Contains(c, "preference=10 exchange='smtp1.xenius.be'") {
		t.Fatal(c)
	}
	// Values that would break the command line are quoted, bad input refused.
	c, _ = ZoneAddCommand("puro26.be", ZoneRecord{Type: "TXT", Content: "a'; rm -rf /"})
	if !strings.Contains(c, `txtdata='a'\''; rm -rf /'`) {
		t.Fatal(c)
	}
	if _, err := ZoneRemoveCommand("bad domain;", 3); err == nil {
		t.Error("bad domain accepted")
	}
	if _, err := ZoneAddCommand("x.be", ZoneRecord{Type: "SRV", Content: "0 5 x host."}); err == nil {
		t.Error("bad SRV accepted")
	}
	if err := ParseZoneChange(`{"metadata":{"result":0,"reason":"invalid"}}`); err == nil || err.Error() != "invalid" {
		t.Errorf("%v", err)
	}
}
