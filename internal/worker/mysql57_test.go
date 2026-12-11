package worker

import "testing"

func TestLegacyMySQL(t *testing.T) {
	for in, want := range map[string]string{"5.6": "5.7", "5.4": "5.7", "5": "5.7", "7.0": "5.7", "7.1": "5.7", "7.2": "", "7.4": "", "8.4": "", "": "", "native": ""} {
		if got := legacyMySQL(in); got != want {
			t.Errorf("legacyMySQL(%q) = %q, want %q", in, got, want)
		}
	}
}
