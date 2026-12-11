package worker

import (
	"testing"

	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/store"
)

func TestVhostSite(t *testing.T) {
	r := &store.Report{Sites: []store.ReportSite{
		{Dir: "public_html", Main: true, ComponentID: 10},
		{Dir: "public_html/blog", Domains: []string{"blog.example.be"}, ComponentID: 11},
	}}
	if _, err := vhostSite(r, 10); err == nil {
		t.Error("the website itself must not be removable")
	}
	if _, err := vhostSite(r, 99); err == nil {
		t.Error("an unknown component must be refused")
	}
	if _, err := vhostSite(r, 0); err == nil {
		t.Error("component 0 must be refused")
	}
	s, err := vhostSite(r, 11)
	if err != nil || s.Dir != "public_html/blog" {
		t.Fatalf("got %v, %v", s, err)
	}

	comp := &cp4.Component{ID: 11, Type: "phplegacy", Parameters: map[string]any{"path": "/public_html/blog/"}}
	if err := vhostMatches(comp, s); err != nil {
		t.Errorf("matching component refused: %v", err)
	}
	comp.Parameters["path"] = "/public_html"
	if err := vhostMatches(comp, s); err == nil {
		t.Error("a component on another folder must be refused")
	}
	comp.Parameters["path"], comp.Type = "/public_html/blog", "php"
	if err := vhostMatches(comp, s); err == nil {
		t.Error("a component of another type must be refused")
	}
}

func TestDomainsLeaveRemovedOut(t *testing.T) {
	r := store.Report{Sites: []store.ReportSite{
		{Dir: "public_html", Main: true, Domains: []string{"example.be"}},
		{Dir: "old.be", Domains: []string{"old.be"}, Removed: true},
		{Dir: "new.be", Domains: []string{"new.be"}},
	}}
	got := r.Domains()
	if len(got) != 2 || got[0] != "example.be" || got[1] != "new.be" {
		t.Errorf("Domains() = %v", got)
	}
}
