package rewrite

import (
	"strings"
	"testing"
)

const ocConfig = `<?php
$CONFIG = array (
  'instanceid' => 'ocabc123',
  'trusted_domains' =>
  array (
    0 => 'cloud.example.be',
  ),
  'datadirectory' => '/home/cust0090/cloud.example.be/.data',
  'dbtype' => 'mysql',
  'version' => '10.16.0.0',
  'dbname' => 'cust0090_ow1',
  'dbhost' => 'localhost',
  'dbtableprefix' => 'ow_',
  'dbuser' => 'cust0090_ow1',
  'dbpassword' => 'old',
  'installed' => true,
);
`

func TestOwnCloud(t *testing.T) {
	if got := OwnCloudDBName(ocConfig); got != "cust0090_ow1" {
		t.Fatalf("db name %q", got)
	}
	out, n := OwnCloud(ocConfig, &Creds{Name: "db1", User: "u1", Pass: "p'1", Host: "172.20.0.4"}, "/home/cust0090", "/var/web/vd1/")
	if n != 5 {
		t.Fatalf("n = %d\n%s", n, out)
	}
	for _, want := range []string{
		`'datadirectory' => '/var/web/vd1/cloud.example.be/.data',`,
		`'dbname' => 'db1',`, `'dbhost' => '172.20.0.4',`, `'dbuser' => 'u1',`, `'dbpassword' => 'p\'1',`,
		`'dbtableprefix' => 'ow_',`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s\n%s", want, out)
		}
	}
	// Run again: nothing left to do.
	if _, n := OwnCloud(out, nil, "/home/cust0090", "/var/web/vd1"); n != 0 {
		t.Fatalf("second run changed %d value(s)", n)
	}
}

func TestOwnCloudLeavesOthers(t *testing.T) {
	other := "<?php\n$config['dbname'] = 'x';\n"
	if out, n := OwnCloud(other, &Creds{Name: "y"}, "/home/a", "/var/web/b"); n != 0 || out != other {
		t.Fatal("another application's config.php changed")
	}
	// A data folder outside the home stays.
	in := strings.Replace(ocConfig, "/home/cust0090/cloud.example.be/.data", "/srv/data", 1)
	if out, n := OwnCloud(in, nil, "/home/cust0090", "/var/web/vd1"); n != 0 || out != in {
		t.Fatalf("data folder outside the home changed (%d)", n)
	}
	// A home that is only a prefix of another name is not this home.
	in = strings.Replace(ocConfig, "/home/cust0090/", "/home/cust00901/", 1)
	if _, n := OwnCloud(in, nil, "/home/cust0090", "/var/web/vd1"); n != 0 {
		t.Fatal("other home rewritten")
	}
}
