package worker

import "testing"

func TestChoosePHP(t *testing.T) {
	offered := []string{"5.6", "7.0", "7.1", "7.2", "7.3", "7.4", "8.0", "8.1", "8.2", "8.3", "8.4", "8.5"}
	cases := []struct {
		want     string
		offered  []string
		got      string
		explains bool
	}{
		{"8.4", offered, "8.4", false},
		{"5.6", offered, "5.6", false},
		{"5.4", offered, "5.6", true}, // closest newer
		{"7.4", []string{"8.1", "8.3"}, "8.1", true},
		{"8.6", offered, "8.5", true}, // nothing newer: newest older
		{"8.2", nil, "8.2", false},    // list unknown: try as is
		{"", offered, "", false},
	}
	for _, c := range cases {
		got, why := ChoosePHP(c.want, c.offered)
		if got != c.got || (why != "") != c.explains {
			t.Errorf("ChoosePHP(%q, %v) = %q, %q", c.want, c.offered, got, why)
		}
	}
}
