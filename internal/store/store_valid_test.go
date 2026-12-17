package store

import (
	"testing"
	"unicode/utf8"
)

func TestValidText(t *testing.T) {
	in := "Kapel\xEBle\n- ok ë"
	out := validText(in)
	if !utf8.ValidString(out) {
		t.Fatalf("not valid UTF-8: %q", out)
	}
	if out != "Kapel�le\n- ok ë" {
		t.Fatalf("got %q", out)
	}
	if validText("plain ë") != "plain ë" {
		t.Fatal("valid text changed")
	}
}
