package rewrite

import (
	"strings"
	"testing"
)

var creds = Creds{Name: "c4db", User: "c4user", Pass: `p'a"s$s\w`, Host: "db1.internal"}

func TestWPConfig(t *testing.T) {
	in := `<?php
define( 'DB_NAME', 'old_db' );
define("DB_USER", "old_user");
define('DB_PASSWORD','it\'s secret');
define( 'DB_HOST', 'localhost' );
define( 'DB_CHARSET', 'utf8mb4' );
$table_prefix = 'wp_';`
	out, n := WPConfig(in, creds)
	if n != 4 {
		t.Fatalf("replaced %d, want 4:\n%s", n, out)
	}
	for _, want := range []string{
		`define( 'DB_NAME', 'c4db' );`,
		`define("DB_USER", 'c4user');`,
		`define('DB_PASSWORD','p\'a"s$s\\w');`,
		`define( 'DB_HOST', 'db1.internal' );`,
		`define( 'DB_CHARSET', 'utf8mb4' );`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if WPDBName(in) != "old_db" {
		t.Errorf("WPDBName = %q", WPDBName(in))
	}
}

func TestDotEnv(t *testing.T) {
	in := "APP_NAME=Shop\nDB_HOST=127.0.0.1\nDB_DATABASE=shop\nDB_USERNAME=shop\nDB_PASSWORD=secret\nDATABASE_URL=\"mysql://a:b@localhost:3306/shop\"\n"
	out, n := DotEnv(in, creds)
	if n != 5 {
		t.Fatalf("replaced %d, want 5:\n%s", n, out)
	}
	for _, want := range []string{
		"DB_HOST=db1.internal\n", "DB_DATABASE=c4db\n", "DB_USERNAME=c4user\n",
		`DB_PASSWORD="p'a\"s\$s\\w"`, `DATABASE_URL="mysql://c4user:p%27a%22s%24s%5Cw@db1.internal/c4db"`,
		"APP_NAME=Shop",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
}

func TestJoomla(t *testing.T) {
	in := "<?php\nclass JConfig {\n\tpublic $host = 'localhost';\n\tpublic $user = 'u';\n\tpublic $password = 'p';\n\tpublic $db = 'd';\n\tpublic $dbprefix = 'jos_';\n}"
	out, n := Joomla(in, creds)
	if n != 4 {
		t.Fatalf("replaced %d, want 4:\n%s", n, out)
	}
	if !strings.Contains(out, "public $db = 'c4db';") || !strings.Contains(out, "public $dbprefix = 'jos_';") {
		t.Errorf("unexpected:\n%s", out)
	}
	if _, n := Joomla("<?php class Other { public $db = 'x'; }", creds); n != 0 {
		t.Errorf("rewrote a non-Joomla file")
	}
}
