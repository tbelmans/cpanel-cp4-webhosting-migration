package source

import "testing"

func TestParseAccountSites(t *testing.T) {
	out := `{"metadata":{"result":1},"data":{"domains":[
	 {"user":"a","domain":"a.be","docroot":"/home/a/public_html"},
	 {"user":"a","domain":"parked.be","docroot":"/home/a/public_html/"},
	 {"user":"a","domain":"addon.be","docroot":"/home/a/public_html/addon.be"},
	 {"user":"a","domain":"addon.a.be","docroot":"/home/a/public_html/addon.be"},
	 {"user":"a","domain":"a.be.185-59-17-10.cpanel.site","docroot":"/home/a/tmp"},
	 {"user":"b","domain":"b.be","docroot":"/home/b/public_html"}]}}`
	got, err := ParseAccountSites(out)
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != 2 || got["b"] != 1 || len(got) != 2 {
		t.Errorf("got %v, want a:2 b:1", got)
	}
	if _, err := ParseAccountSites(`{"metadata":{"result":0,"reason":"denied"}}`); err == nil {
		t.Error("a refused list gave no error")
	}
}

func TestDumpCommandInnoDB(t *testing.T) {
	cmd := DumpCommandInnoDB("db1")
	want := ` | sed -E 's/^\) ENGINE=MyISAM/) ENGINE=InnoDB/'`
	if len(cmd) < len(want) || cmd[len(cmd)-len(want):] != want {
		t.Errorf("got %s", cmd)
	}
}
