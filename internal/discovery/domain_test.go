package discovery

import "testing"

func TestJobDomain(t *testing.T) {
	for in, want := range map[string]string{
		"www.debendevandenattesokken.be": "debendevandenattesokken.be",
		" WWW.FollowThatCar.com. ":       "followthatcar.com",
		"example.be":                     "example.be",
		"www.be":                         "www.be",
		"wwwexample.be":                  "wwwexample.be",
		"shop.www.example.be":            "shop.www.example.be",
	} {
		if got := jobDomain(in); got != want {
			t.Errorf("jobDomain(%q) = %q, want %q", in, got, want)
		}
	}
}
