package rewrite

import (
	"strings"
	"testing"
)

func TestCustomDBClassConstants(t *testing.T) {
	in := `<?php
/** De DB config klasse bevat de database inloggegevens als constante. */
class DBConfig {
	const DB_HOST = 'localhost';
	const DB_USERNAME='gensb_touwtre';
	const DB_PASSWORD='o\'ld';
	const DB_DATABASENAME='gensb_touwtrek_comp';
}`
	out, n := CustomDB(in, "gensb_touwtrek_comp", Creds{Name: "db37349", User: "db37349", Pass: "Np4", Host: "172.20.223.4"})
	if n != 4 {
		t.Fatalf("n = %d", n)
	}
	for _, want := range []string{"const DB_HOST = '172.20.223.4';", "const DB_USERNAME='db37349';", "const DB_PASSWORD='Np4';", "const DB_DATABASENAME='db37349';", "inloggegevens"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
}

func TestCustomDBVariablesAndDefines(t *testing.T) {
	vars := "<?php\n$dbhost = \"localhost\";\n$dbuser = \"acc_u\";\n$dbpass = \"x\";\n$dbname = \"acc_db\";\n$link = mysqli_connect($dbhost, $dbuser, $dbpass, $dbname);\n"
	if out, n := CustomDB(vars, "acc_db", newCreds); n != 4 || !strings.Contains(out, "$dbhost = '172.20.223.3';") || !strings.Contains(out, "mysqli_connect($dbhost") {
		t.Errorf("variables: n = %d\n%s", n, out)
	}
	defs := "<?php\ndefine('DB_SERVER', 'localhost');\ndefine('DB_USER', 'acc_u');\ndefine('DB_PASS', 'x');\ndefine('DB_NAME', 'acc_db');\n"
	if _, n := CustomDB(defs, "acc_db", newCreds); n != 4 {
		t.Errorf("defines: n = %d", n)
	}
}

func TestCustomDBLeavesUnclearFilesAlone(t *testing.T) {
	two := "<?php\n$dbhost='localhost';$dbuser='a';$dbpass='b';$dbname='acc_db';\n$smtp_user='mail@x.be';$smtp_pass='c';\n"
	if _, n := CustomDB(two, "acc_db", newCreds); n != 0 {
		t.Error("a second user/password (SMTP) must leave the file alone")
	}
	remote := "<?php\n$dbhost='db.example.com';$dbuser='a';$dbpass='b';$dbname='acc_db';\n"
	if _, n := CustomDB(remote, "acc_db", newCreds); n != 0 {
		t.Error("a database on another host must be left alone")
	}
	mention := "<?php\n// backup of acc_db\nexec('mysqldump acc_db');\n"
	if _, n := CustomDB(mention, "acc_db", newCreds); n != 0 {
		t.Error("a file that only mentions the name must be left alone")
	}
}

func TestPrestaShop(t *testing.T) {
	p17 := `<?php return array (
  'parameters' =>
  array (
    'database_host' => '127.0.0.1',
    'database_port' => '',
    'database_name' => 'cust8343_ps',
    'database_user' => 'cust8343_ps',
    'database_password' => 'old',
    'database_prefix' => 'ps_',
  ),
);`
	if ConfiguredDBName("app/config/parameters.php", p17) != "cust8343_ps" {
		t.Fatal("1.7 db name")
	}
	out, n := PrestaShop17(p17, newCreds)
	if n != 4 || !strings.Contains(out, "'database_host' => '172.20.223.3',") || !strings.Contains(out, "'database_prefix' => 'ps_',") {
		t.Errorf("1.7: n = %d\n%s", n, out)
	}
	p16 := "<?php\ndefine('_DB_SERVER_', 'localhost');\ndefine('_DB_NAME_', 'shop_ps');\ndefine('_DB_USER_', 'shop_u');\ndefine('_DB_PASSWD_', 'x');\ndefine('_DB_PREFIX_', 'ps_');\n"
	if ConfiguredDBName("config/settings.inc.php", p16) != "shop_ps" {
		t.Fatal("1.6 db name")
	}
	if out, n := PrestaShop16(p16, newCreds); n != 4 || !strings.Contains(out, "define('_DB_NAME_', 'db37708');") {
		t.Errorf("1.6: n = %d\n%s", n, out)
	}
	if _, n := PrestaShop16("<?php\ndefine('_DB_NAME_', 'x');\n", newCreds); n != 0 {
		t.Error("a settings.inc.php without _DB_PREFIX_ is not PrestaShop's")
	}
}
