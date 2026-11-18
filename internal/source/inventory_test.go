package source

import (
	"reflect"
	"testing"
)

const userdata = `ertbrand.be: witsand==root==addon==ertbrand.be.witsand.be==/home/witsand/ertbrand.be==185.59.17.49:80==185.59.17.49:443====0==
witsand-uitgevers.com: witsand==root==parked==witsand.be==/home/witsand/public_html==185.59.17.49:80==185.59.17.49:443====0==
ertbrand.be.witsand.be: witsand==root==sub==witsand.be==/home/witsand/ertbrand.be==185.59.17.49:80==185.59.17.49:443====0==
witsand.be: witsand==root==main==witsand.be==/home/witsand/public_html==185.59.17.49:80==185.59.17.49:443====0==
blog.witsand.be: witsand==root==sub==witsand.be==/home/witsand/public_html/blog==185.59.17.49:80==185.59.17.49:443====0==
shop.witsand.be: witsand==root==sub==witsand.be==/home/witsand/public_html==185.59.17.49:80==185.59.17.49:443====0==
odd.be: witsand==root==addon==odd.be.witsand.be==/var/www/odd==185.59.17.49:80==185.59.17.49:443====0==
witsand.be.185-59-17-106.cpanel.site: witsand==root==parked==witsand.be==/home/witsand/public_html==185.59.17.49:80==185.59.17.49:443====0==
bbkph.be: bbkphcp==root==parked==bbkph-cpbntp.be==/home/bbkphcp/public_html==185.59.17.78:80==185.59.17.78:443====0==`

func TestPlanSites(t *testing.T) {
	ds := ParseUserDataDomains(userdata, "witsand")
	if len(ds) != 8 {
		t.Fatalf("parsed %d domains of witsand, want 8", len(ds))
	}
	if ds[0].IP != "185.59.17.49" {
		t.Errorf("IP %q", ds[0].IP)
	}
	sites, skipped := PlanSites(ds, "/home/witsand", "witsand.be", "/home/witsand/public_html")
	want := []Site{
		{Dir: "public_html", Main: true, Domains: []string{"witsand.be", "shop.witsand.be", "witsand-uitgevers.com"}},
		{Dir: "ertbrand.be", Domains: []string{"ertbrand.be"}},
		{Dir: "public_html/blog", Domains: []string{"blog.witsand.be"}},
	}
	if !reflect.DeepEqual(sites, want) {
		t.Errorf("sites\n got %+v\nwant %+v", sites, want)
	}
	if len(skipped) != 1 || skipped[0] != "odd.be: document root /var/www/odd is outside /home/witsand" {
		t.Errorf("skipped %v", skipped)
	}
}

func TestParseCrontab(t *testing.T) {
	crons, skipped := ParseCrontab(`SHELL="/usr/local/cpanel/bin/jailshell"
MAILTO=""
# a comment
*/5 * * * * cd /home/k/public_html && /usr/local/bin/php /home/k/public_html/wp-cron.php
0 10 * * 1   /usr/local/bin/php -q   /home/t/public_html/mail.php > /dev/null 2>&1
@daily /bin/sh /home/a/backup.sh
@reboot /home/a/start.sh
not a cron line
`)
	want := []Cron{
		{"*/5 * * * *", "cd /home/k/public_html && /usr/local/bin/php /home/k/public_html/wp-cron.php"},
		{"0 10 * * 1", "/usr/local/bin/php -q   /home/t/public_html/mail.php > /dev/null 2>&1"},
		{"0 0 * * *", "/bin/sh /home/a/backup.sh"},
	}
	if !reflect.DeepEqual(crons, want) {
		t.Errorf("crons\n got %q\nwant %q", crons, want)
	}
	if len(skipped) != 2 {
		t.Errorf("skipped %q", skipped)
	}
}

func TestParseFTPAndRedirects(t *testing.T) {
	ftp := ParseFTP(`{"result":{"status":1,"data":[{"user":"witsand","type":"main"},{"user":"witsand_logs","type":"logaccess"},{"user":"jan@witsand.be","type":"sub"}]}}`)
	if !reflect.DeepEqual(ftp, []string{"jan@witsand.be"}) {
		t.Errorf("ftp %v", ftp)
	}
	rs := ParseRedirects(`{"result":{"data":[{"urldomain":"aertecnica.be","sourceurl":"/","destination":"http://www.aertecnica.be/","statuscode":"301"}]}}`)
	if len(rs) != 1 || rs[0].Destination != "http://www.aertecnica.be/" || rs[0].Status != "301" {
		t.Errorf("redirects %+v", rs)
	}
}

func TestParseSelectorOptions(t *testing.T) {
	opts := ParseSelectorOptions(`TITLE:allow_url_fopen
DEFAULT:On
COMMENT:Allows PHP file functions to retrieve data.
TYPE:bool

TITLE:display_errors
DEFAULT:Off
COMMENT:Show errors.
TYPE:bool
VALUE:On

TITLE:memory_limit
DEFAULT:128M
TYPE:list
VALUE:512M
`)
	want := []PHPOption{{"display_errors", "On"}, {"memory_limit", "512M"}}
	if !reflect.DeepEqual(opts, want) {
		t.Errorf("got %v", opts)
	}
}
