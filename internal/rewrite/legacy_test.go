package rewrite

import (
	"strings"
	"testing"
)

var newCreds = Creds{Name: "db37708", User: "db37708", Pass: "Pw2x]]>y", Host: "172.20.223.3"}

func TestMagento1(t *testing.T) {
	in := `<?xml version="1.0"?>
<config>
    <global>
        <resources>
            <db><table_prefix><![CDATA[]]></table_prefix></db>
            <default_setup>
                <connection>
                    <host><![CDATA[localhost]]></host>
                    <username><![CDATA[nutrivid_mage]]></username>
                    <password><![CDATA[old]]></password>
                    <dbname><![CDATA[nutrivid_magento]]></dbname>
                    <initStatements><![CDATA[SET NAMES utf8]]></initStatements>
                    <active>1</active>
                </connection>
            </default_setup>
        </resources>
    </global>
</config>`
	if got := ConfiguredDBName("app/etc/local.xml", in); got != "nutrivid_magento" {
		t.Fatalf("db name %q", got)
	}
	out, n := Magento1(in, newCreds)
	if n != 4 {
		t.Fatalf("n = %d\n%s", n, out)
	}
	for _, want := range []string{"<host><![CDATA[172.20.223.3]]></host>", "<username><![CDATA[db37708]]></username>",
		"<password><![CDATA[Pw2x]]]]><![CDATA[>y]]></password>", "<dbname><![CDATA[db37708]]></dbname>", "<initStatements><![CDATA[SET NAMES utf8]]></initStatements>"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
	if ConfiguredDBName("app/etc/local.xml", out) != "db37708" {
		t.Error("rewritten file does not read back")
	}
	if _, n := Magento1("<config><global/></config>", newCreds); n != 0 {
		t.Error("a local.xml without default_setup must be left alone")
	}
}

func TestDrupal(t *testing.T) {
	d7 := `<?php
/**
 * Database settings:
 *   'database' => 'databasename',
 *   'username' => 'sqlusername',
 */
$databases = array (
  'default' =>
  array (
    'default' =>
    array (
      'database' => 'havermeu_d8',
      'username' => 'havermeu_user',
      'password' => 'o\'ld',
      'host' => 'localhost',
      'port' => '',
      'driver' => 'mysql',
      'prefix' => '',
    ),
  ),
);
`
	if got := ConfiguredDBName("sites/default/settings.php", d7); got != "havermeu_d8" {
		t.Fatalf("db name %q", got)
	}
	out, n := Drupal(d7, Creds{Name: "db1", User: "u1", Pass: "p'1", Host: "10.0.0.1"})
	if n != 4 {
		t.Fatalf("n = %d\n%s", n, out)
	}
	for _, want := range []string{"'database' => 'db1',", "'username' => 'u1',", `'password' => 'p\'1',`, "'host' => '10.0.0.1',", " *   'database' => 'databasename',", "'port' => '',"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
	d8 := "<?php\n$databases['default']['default'] = [\n  'database' => 'x',\n  'username' => 'y',\n  'password' => 'z',\n  'host' => 'localhost',\n];\n"
	if _, n := Drupal(d8, newCreds); n != 4 {
		t.Errorf("Drupal 8 short array: n = %d", n)
	}
	two := d7 + "$databases['legacy']['default'] = array('database' => 'other', 'username' => 'a', 'password' => 'b', 'host' => 'h');\n" +
		"$databases['x']['default'] = array(\n  'database' => 'other2',\n  'username' => 'a',\n  'password' => 'b',\n  'host' => 'h',\n);\n"
	if _, n := Drupal(two, newCreds); n != 0 {
		t.Error("several connections must be left for a person")
	}
	if _, n := Drupal("<?php\n$settings['hash_salt'] = 'x';\n", newCreds); n != 0 {
		t.Error("a settings.php without $databases must be left alone")
	}
}

func TestTYPO3(t *testing.T) {
	in := `<?php
$typo_db_username = 'camper_t3';
$typo_db_password = 'old';
$typo_db_host = 'localhost';
$typo_db = 'camper_typo3';
$TYPO3_CONF_VARS['SYS']['sitename'] = 'Camperinfo';
$typo_db = 'camper_t3live';	// Modified or inserted by TYPO3 Install Tool.
?>`
	if got := ConfiguredDBName("typo3conf/localconf.php", in); got != "camper_t3live" {
		t.Fatalf("db name %q (the last line wins)", got)
	}
	out, n := TYPO3(in, Creds{Name: "db9", User: "u9", Pass: "p9", Host: "10.0.0.9"})
	if n != 5 {
		t.Fatalf("n = %d\n%s", n, out)
	}
	if strings.Contains(out, "camper_t3live") || strings.Contains(out, "'old'") || !strings.Contains(out, "$typo_db_host = '10.0.0.9';") {
		t.Errorf("not rewritten:\n%s", out)
	}
	if _, n := TYPO3("<?php\n$foo = 'bar';\n", newCreds); n != 0 {
		t.Error("a file without $typo_db must be left alone")
	}
}

func TestFileForLegacy(t *testing.T) {
	for _, p := range []string{"/var/web/vd1/public_html/app/etc/local.xml", "/var/web/vd1/public_html/nec/sites/default/settings.php", "/var/web/vd1/public_html/typo3conf/localconf.php"} {
		if FileFor(p) == nil {
			t.Errorf("FileFor(%s) = nil", p)
		}
	}
}

func TestDrupal6(t *testing.T) {
	d6 := `<?php
 * Database URL format:
 *   $db_url = 'mysql://username:password@localhost/databasename';
$db_url = 'mysql://db37882:old%40pw@172.20.223.3/db37882';
$db_prefix = '';
`
	if got := ConfiguredDBName("sites/default/settings.php", d6); got != "db37882" {
		t.Fatalf("db name %q", got)
	}
	out, n := Drupal(d6, Creds{Name: "db1", User: "u1", Pass: "p'@/1", Host: "10.0.0.1"})
	if n != 1 {
		t.Fatalf("n = %d\n%s", n, out)
	}
	for _, want := range []string{"$db_url = 'mysql://u1:p%27%40%2F1@10.0.0.1/db1';\n", " *   $db_url = 'mysql://username:password@localhost/databasename';", "$db_prefix = '';"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
	if again, _ := Drupal(out, Creds{Name: "db1", User: "u1", Pass: "p'@/1", Host: "10.0.0.1"}); again != out {
		t.Error("a second run must change nothing")
	}
	mysqli := "<?php\n$db_url = \"mysqli://a:b@localhost/c\";\n"
	if out, n := Drupal(mysqli, newCreds); n != 1 || !strings.Contains(out, "'mysqli://") {
		t.Errorf("mysqli: n = %d\n%s", n, out)
	}
	arr := "<?php\n$db_url['default'] = 'mysql://a:b@localhost/c';\n$db_url['other'] = 'mysql://a:b@localhost/d';\n"
	if _, n := Drupal(arr, newCreds); n != 0 {
		t.Error("several connections must be left for a person")
	}
}
