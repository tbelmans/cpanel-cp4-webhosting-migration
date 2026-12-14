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

func TestMODX(t *testing.T) {
	evo := "<?php\n$database_type     = 'mysqli';\n$database_server   = 'localhost';\n$database_user     = 'lamaison_adm';\n" +
		"$database_password = 'old\\'pw';\n$database_connection_charset = 'utf8';\n$dbase             = '`lamaison_lmbl`';\n$table_prefix      = 'lmbl_';\n"
	out, n := MODX(evo, creds)
	if n != 4 {
		t.Fatalf("evolution: replaced %d, want 4:\n%s", n, out)
	}
	for _, want := range []string{
		"$database_server   = 'db1.internal';",
		"$database_user     = 'c4user';",
		`$database_password = 'p\'a"s$s\\w';`,
		"$dbase             = '`c4db`';",
		"$table_prefix      = 'lmbl_';",
		"$database_type     = 'mysqli';",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("evolution: missing %s in:\n%s", want, out)
		}
	}
	if got := ConfiguredDBName("manager/includes/config.inc.php", evo); got != "lamaison_lmbl" {
		t.Errorf("evolution database name = %q", got)
	}

	revo := "<?php\n$database_type = 'mysql';\n$database_server = 'localhost';\n$database_user = \"modx\";\n$database_password = 'x';\n" +
		"$dbase = 'modx_site';\n$database_dsn = 'mysql:host=localhost;dbname=modx_site;charset=utf8';\n$modx_core_path= '/home/u/public_html/core/';\n"
	out, n = MODX(revo, creds)
	if n != 5 {
		t.Fatalf("revolution: replaced %d, want 5:\n%s", n, out)
	}
	for _, want := range []string{
		"$dbase = 'c4db';",
		"$database_dsn = 'mysql:host=db1.internal;dbname=c4db;charset=utf8';",
		"$modx_core_path= '/home/u/public_html/core/';",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("revolution: missing %s in:\n%s", want, out)
		}
	}
	if got := ConfiguredDBName("core/config/config.inc.php", revo); got != "modx_site" {
		t.Errorf("revolution database name = %q", got)
	}

	// Another application's config.inc.php is left alone.
	other := "<?php\n$database_server = 'localhost';\n$cfg['x'] = 1;\n"
	if out, n := MODX(other, creds); n != 0 || out != other {
		t.Errorf("unrelated file changed (%d)", n)
	}
}

func TestFileFor(t *testing.T) {
	for p, want := range map[string]string{
		"/var/web/vd1/public_html/wp-config.php":                   "wp-config.php",
		"/var/web/vd1/public_html/shop/.env":                       ".env",
		"/var/web/vd1/public_html/manager/includes/config.inc.php": "manager/includes/config.inc.php",
		"/var/web/vd1/public_html/x/core/config/config.inc.php":    "core/config/config.inc.php",
		"configuration.php":                                        "configuration.php",
		"/var/web/vd1/public_html/lib/config.inc.php":              "",
		"/var/web/vd1/public_html/my-wp-config.php":                "",
	} {
		got := ""
		if f := FileFor(p); f != nil {
			got = f.Path
		}
		if got != want {
			t.Errorf("FileFor(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestCMSBuilder(t *testing.T) {
	in := `<?php /* This is a PHP data file */ if (!@$LOADSTRUCT) { die("This is not a program file."); }
return array (
  'adminEmail' => 'info@example.be',
  'installPath' => '/home/u/public_html/beheer',
  'mail' => array(
    'hostname' => 'smtp.example.be',
    'password' => 'mailpw',
  ),
  'mysql' => array(
    'hostname' => 'localhost',
    'database' => 'u_cms',
    'username' => 'u_adm',
    'password' => 'old\'pw',
    'tablePrefix' => 'cms_',
  ),
  'programVersion' => '2.63',
);`
	out, n := CMSBuilder(in, creds)
	if n != 4 {
		t.Fatalf("replaced %d, want 4:\n%s", n, out)
	}
	for _, want := range []string{
		"    'hostname' => 'db1.internal',\n    'database' => 'c4db',\n    'username' => 'c4user',\n",
		`    'password' => 'p\'a"s$s\\w',` + "\n    'tablePrefix' => 'cms_',",
		"    'hostname' => 'smtp.example.be',\n    'password' => 'mailpw',", // the mail block is not the database
		"'installPath' => '/home/u/public_html/beheer'",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if got := ConfiguredDBName("data/settings.dat.php", in); got != "u_cms" {
		t.Errorf("database name = %q", got)
	}
	if f := FileFor("/var/web/vd1/public_html/beheer/data/settings.dat.php"); f == nil || f.Path != "data/settings.dat.php" {
		t.Errorf("FileFor did not find the settings file: %+v", f)
	}
	// Another file of that name is left alone.
	other := "<?php return array('mysql' => array(\n 'hostname' => 'x',\n ),\n);"
	if out, n := CMSBuilder(other, creds); n != 0 || out != other {
		t.Errorf("unrelated file changed (%d)", n)
	}
}

func TestCMSBuilderINI(t *testing.T) {
	in := ";<?php die('This is not a program file.'); exit; ?>\n\nadminEmail = \"info@example.be\"\n\n[mysql]\nhostname = \"localhost\"\ndatabase = \"metalpro_cms\"\nusername = \"metalpro_kovali\"\npassword = \"old\"\ntablePrefix = \"cms_\"\n\n[wysiwyg]\nusername = \"keep\"\n"
	if got := ConfiguredDBName("data/settings.dat.php", in); got != "metalpro_cms" {
		t.Fatalf("ConfiguredDBName = %q", got)
	}
	out, n := CMSBuilder(in, Creds{Name: "db37055", User: "db37055", Pass: "n3w-Pass", Host: "172.20.171.7"})
	want := ";<?php die('This is not a program file.'); exit; ?>\n\nadminEmail = \"info@example.be\"\n\n[mysql]\nhostname = \"172.20.171.7\"\ndatabase = \"db37055\"\nusername = \"db37055\"\npassword = \"n3w-Pass\"\ntablePrefix = \"cms_\"\n\n[wysiwyg]\nusername = \"keep\"\n"
	if n != 4 || out != want {
		t.Errorf("got %d\n%s", n, out)
	}
	if _, n := CMSBuilder(in, Creds{Name: "d", User: "u", Pass: `a"b`, Host: "h"}); n != 0 {
		t.Error("a password with a double quote was written")
	}
}

func TestDotEnvAddsHost(t *testing.T) {
	in := "DB_NAME=vandevelde_live\nDB_USER=vandevelde_liveu\nDB_PASSWORD='x'\nWP_ENV=production"
	out, n := DotEnv(in, creds)
	if n != 4 || !strings.HasSuffix(out, "WP_ENV=production\nDB_HOST=db1.internal\n") {
		t.Fatalf("n = %d:\n%s", n, out)
	}
	if again, n2 := DotEnv(out, creds); again != out || n2 != 4 {
		t.Errorf("a second run must not add another DB_HOST (n = %d):\n%s", n2, again)
	}
	if out, n := DotEnv("APP_KEY=x\n", creds); n != 0 || out != "APP_KEY=x\n" {
		t.Errorf("a .env without database settings must be left alone: %q", out)
	}
}
