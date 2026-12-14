package source

import (
	"os/exec"
	"strings"
	"testing"
)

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

// TestDumpFilter runs the dump's sed script on lines from real dumps that
// CP4 refused: the old database's name in a view, MySQL 5.7's sql_mode and a
// DEFINER. Table rows keep all of it.
func TestDumpFilter(t *testing.T) {
	if _, err := exec.LookPath("sed"); err != nil {
		t.Skip("no sed")
	}
	cmd := dumpFilter("cust_db.1")
	script := strings.TrimSuffix(strings.TrimPrefix(cmd, " | sed -E '"), "'")
	in := strings.Join([]string{
		"/*!50001 VIEW `omzet` AS select sum(`cust_db.1`.`kas`.`bedrag`) AS `s` from `kas` where `cust_db.1`.`kas`.`type` > 0 */;",
		"/*!50003 SET sql_mode = 'STRICT_TRANS_TABLES,NO_AUTO_CREATE_USER,NO_ENGINE_SUBSTITUTION' */ ;",
		"/*!50003 SET sql_mode = 'NO_AUTO_CREATE_USER,NO_ENGINE_SUBSTITUTION' */ ;",
		"/*!50003 SET sql_mode = 'NO_ENGINE_SUBSTITUTION,NO_AUTO_CREATE_USER' */ ;",
		"/*!50013 DEFINER=`cust`@`localhost` SQL SECURITY DEFINER */",
		"`cust_dbx1`.`kas`",
		"INSERT INTO `log` VALUES (1,'`cust_db.1`.`kas` NO_AUTO_CREATE_USER DEFINER=`a`@`b`');",
	}, "\n") + "\n"
	want := strings.Join([]string{
		"/*!50001 VIEW `omzet` AS select sum(`kas`.`bedrag`) AS `s` from `kas` where `kas`.`type` > 0 */;",
		"/*!50003 SET sql_mode = 'STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION' */ ;",
		"/*!50003 SET sql_mode = 'NO_ENGINE_SUBSTITUTION' */ ;",
		"/*!50003 SET sql_mode = 'NO_ENGINE_SUBSTITUTION' */ ;",
		"/*!50013  SQL SECURITY DEFINER */",
		"`cust_dbx1`.`kas`",
		"INSERT INTO `log` VALUES (1,'`cust_db.1`.`kas` NO_AUTO_CREATE_USER DEFINER=`a`@`b`');",
	}, "\n") + "\n"
	c := exec.Command("sed", "-E", script)
	c.Stdin = strings.NewReader(in)
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func TestDumpCommands(t *testing.T) {
	if c := DumpCommand("db1"); !strings.Contains(c, "--skip-triggers") || strings.Contains(c, "--routines") {
		t.Errorf("the data dump holds code: %s", c)
	}
	c := CodeDumpCommand("db1")
	for _, f := range []string{"--no-data", "--no-create-info", "--triggers", "--add-drop-trigger", "--routines", "--events", "'db1'"} {
		if !strings.Contains(c, f) {
			t.Errorf("%s missing: %s", f, c)
		}
	}
	if _, err := parseDatabases(`{"result":{"status":1,"data":[{"database":"cust8209_ocean_d9.1"}]}}`); err != nil {
		t.Errorf("a database name with a dot: %v", err)
	}
}

func TestValidAccount(t *testing.T) {
	for s, want := range map[string]bool{
		"aapi": true, "dietiste.be": true, "www.flanger.org": true, "cust_1-a": true,
		"": false, "a..b": false, "dietiste.": false, ".x": false, "Abc": false, "a b": false, "a/b": false, "a;b": false,
	} {
		if got := ValidAccount(s); got != want {
			t.Errorf("ValidAccount(%q) = %v, want %v", s, got, want)
		}
	}
	if ValidUser("dietiste.be") {
		t.Error("the mail commands keep refusing a dot")
	}
}
