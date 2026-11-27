package api

import "testing"

func TestDomainLines(t *testing.T) {
	if got := domainLines(nil); got != "" {
		t.Errorf("no domains: %q", got)
	}
	if got := domainLines([]string{"a.be", "b.nl"}); got != "a.be\nb.nl\n" {
		t.Errorf("got %q", got)
	}
}
