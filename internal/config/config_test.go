package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadDefaultsFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "my.cnf")
	os.WriteFile(f, []byte("[mysqld]\nuser=mysql\n\n[client]\nuser = root\npassword=\"s3cr=t\"\n"), 0o600)
	d := DB{DefaultsFile: f}
	if err := d.readDefaultsFile(); err != nil {
		t.Fatal(err)
	}
	if d.User != "root" || d.Password != "s3cr=t" {
		t.Fatalf("got user %q password %q", d.User, d.Password)
	}
	d = DB{DefaultsFile: f, User: "xenius"}
	d.readDefaultsFile()
	if d.User != "xenius" {
		t.Fatalf("explicit user overwritten: %q", d.User)
	}
}

func TestRecipients(t *testing.T) {
	write := func(recipients string) string {
		f := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(f, []byte(`{"cp4":{"api_url":"https://api.example.be/v1"},"migration":{"recipients":`+recipients+`}}`), 0o600)
		return f
	}
	c, err := Load(write(`{"3088": " Lauren <lauren@omnito.be> "}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ClientEmail(3088, "steve@omnito.be"); got != "lauren@omnito.be" {
		t.Errorf("client with an override: %q", got)
	}
	if got := c.ClientEmail(1392, "wim@example.be"); got != "wim@example.be" {
		t.Errorf("client without one: %q", got)
	}
	for _, bad := range []string{`{"3088": "lauren at omnito"}`, `{"3088": ""}`, `{"0": "lauren@omnito.be"}`} {
		if _, err := Load(write(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if c, err := Load(write(`null`)); err != nil || c.ClientEmail(3088, "steve@omnito.be") != "steve@omnito.be" {
		t.Errorf("no recipients: %v", err)
	}
}
