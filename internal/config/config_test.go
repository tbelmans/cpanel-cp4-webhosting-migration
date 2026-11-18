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
