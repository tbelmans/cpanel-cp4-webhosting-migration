package rewrite

import (
	"reflect"
	"strings"
	"testing"
)

func TestHTAccess(t *testing.T) {
	in := `# BEGIN cPanel-generated php ini directives, do not edit
<IfModule php7_module>
   php_flag display_errors Off
   php_value memory_limit 256M
</IfModule>
<IfModule lsapi_module>
   php_value max_execution_time 120
</IfModule>
# END cPanel-generated php ini directives, do not edit
RewriteEngine On
php_value upload_max_filesize "64M"
php_flag short_open_tag on
AddHandler application/x-httpd-ea-php74 .php .php7 .phtml
# php_value commented 1
AuthUserFile /home/bob/.htpasswds/public_html/passwd`
	out, ini, n := HTAccess(in)
	want := map[string]string{"display_errors": "Off", "memory_limit": "256M", "max_execution_time": "120", "upload_max_filesize": "64M", "short_open_tag": "On"}
	if !reflect.DeepEqual(ini, want) {
		t.Errorf("ini %v", ini)
	}
	if n != 3 {
		t.Errorf("changed %d, want 3 (two bare php_ lines and the handler)", n)
	}
	for _, l := range []string{"# [cpmigrate] php_value upload_max_filesize", "# [cpmigrate] AddHandler application/x-httpd-ea-php74", "   php_value memory_limit 256M", "RewriteEngine On"} {
		if !strings.Contains(out, l) {
			t.Errorf("output lacks %q:\n%s", l, out)
		}
	}
	if again, _, n2 := HTAccess(out); n2 != 0 || again != out {
		t.Errorf("second pass changed %d lines", n2)
	}
}

func TestUserINI(t *testing.T) {
	out, keys := UserINI("memory_limit = 1G\n", map[string]string{"memory_limit": "256M", "upload_max_filesize": "64M", "date.timezone": "Europe/Brussels"})
	if !reflect.DeepEqual(keys, []string{"date.timezone", "upload_max_filesize"}) {
		t.Errorf("keys %v", keys)
	}
	if !strings.Contains(out, "memory_limit = 1G") || strings.Contains(out, "256M") || !strings.Contains(out, "upload_max_filesize = 64M") {
		t.Errorf("out:\n%s", out)
	}
}

func TestHomePaths(t *testing.T) {
	in := `$log_path = '/home/bob/public_html/logs'; $x = "/home/bobby/x"; /home/bob-old/y /home/bob`
	out, n := HomePaths(in, "/home/bob", "/var/web/pp1")
	want := `$log_path = '/var/web/pp1/public_html/logs'; $x = "/home/bobby/x"; /home/bob-old/y /var/web/pp1`
	if out != want || n != 2 {
		t.Errorf("got %q (%d)", out, n)
	}
}

func TestCronCommand(t *testing.T) {
	for in, want := range map[string]string{
		"cd /home/k/public_html && /usr/local/bin/php /home/k/public_html/wp-cron.php": "cd /var/web/pp1/public_html && php /var/web/pp1/public_html/wp-cron.php",
		"/opt/cpanel/ea-php74/root/usr/bin/php -q /home/k/a.php > /dev/null 2>&1":      "php -q /var/web/pp1/a.php > /dev/null 2>&1",
		"/opt/alt/php81/usr/bin/php /home/k/b.php":                                     "php /var/web/pp1/b.php",
		"wget -q -O - https://k.be/cron":                                               "wget -q -O - https://k.be/cron",
	} {
		if got := CronCommand(in, "/home/k", "/var/web/pp1"); got != want {
			t.Errorf("CronCommand(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestIndexOrder(t *testing.T) {
	out, changed := IndexOrder("RewriteEngine On\n")
	if !changed || !strings.HasPrefix(out, "# [cpmigrate]") || !strings.Contains(out, "\n"+IndexOrderLine+"\nRewriteEngine On\n") {
		t.Errorf("changed %v:\n%s", changed, out)
	}
	// Running it again changes nothing.
	if again, changed := IndexOrder(out); changed || again != out {
		t.Errorf("second run changed the file")
	}
	// The site's own choice is kept; a commented line is not a choice.
	if _, changed := IndexOrder("  directoryindex home.html\n"); changed {
		t.Errorf("an existing DirectoryIndex was overridden")
	}
	if _, changed := IndexOrder("# DirectoryIndex index.html\n"); !changed {
		t.Errorf("a commented DirectoryIndex counted as set")
	}
	if out, changed := IndexOrder(""); !changed || !strings.HasSuffix(out, IndexOrderLine+"\n") {
		t.Errorf("empty file: %q", out)
	}
}

func TestHTTPSBehindProxy(t *testing.T) {
	xfp := "RewriteCond %{HTTP:X-Forwarded-Proto} !https"
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"HTTPS !on", "RewriteEngine On\nRewriteCond %{HTTPS} !on\nRewriteRule (.*) https://%{HTTP_HOST}%{REQUEST_URI}",
			"RewriteEngine On\nRewriteCond %{HTTPS} !on\n" + xfp + "\nRewriteRule (.*) https://%{HTTP_HOST}%{REQUEST_URI}", 1},
		{"HTTPS off with flag, indented", "  RewriteCond %{HTTPS} off [NC]\n  RewriteRule ^ https://x/ [R=301,L]",
			"  RewriteCond %{HTTPS} off [NC]\n  " + xfp + "\n  RewriteRule ^ https://x/ [R=301,L]", 1},
		{"SERVER_PORT 80", "RewriteCond %{SERVER_PORT} 80\nRewriteRule ^ https://x/", "RewriteCond %{SERVER_PORT} 80\n" + xfp + "\nRewriteRule ^ https://x/", 1},
		{"already there", "RewriteCond %{HTTPS} off\n" + xfp + "\nRewriteRule ^ https://x/", "RewriteCond %{HTTPS} off\n" + xfp + "\nRewriteRule ^ https://x/", 0},
		{"with OR", "RewriteCond %{HTTPS} off [OR]\nRewriteCond %{HTTP_HOST} ^www\\. [NC]\nRewriteRule ^ https://x/", "RewriteCond %{HTTPS} off [OR]\nRewriteCond %{HTTP_HOST} ^www\\. [NC]\nRewriteRule ^ https://x/", 0},
		{"after an OR", "RewriteCond %{HTTP_HOST} ^www\\. [NC,OR]\nRewriteCond %{HTTPS} off\nRewriteRule ^ https://x/", "RewriteCond %{HTTP_HOST} ^www\\. [NC,OR]\nRewriteCond %{HTTPS} off\nRewriteRule ^ https://x/", 0},
		{"HTTPS on is not a redirect to https", "RewriteCond %{HTTPS} on\nRewriteRule ^ http://x/", "RewriteCond %{HTTPS} on\nRewriteRule ^ http://x/", 0},
		{"commented", "# RewriteCond %{HTTPS} off", "# RewriteCond %{HTTPS} off", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := HTTPSBehindProxy(c.in)
			if got != c.want || n != c.n {
				t.Errorf("got %d\n%s\nwant %d\n%s", n, got, c.n, c.want)
			}
		})
	}
}

func TestIncludePaths(t *testing.T) {
	in := "<?php\n  require_once \"/home/metalpro/public_html/beheer/lib/viewer_functions.php\";\n$x = 's:28:\"/home/metalpro/public_html/x\";';\ninclude('/home/metalpro/a.php');\n"
	want := "<?php\n  require_once \"/var/web/vd1/public_html/beheer/lib/viewer_functions.php\";\n$x = 's:28:\"/home/metalpro/public_html/x\";';\ninclude('/var/web/vd1/a.php');\n"
	got, n := IncludePaths(in, "/home/metalpro", "/var/web/vd1")
	if got != want || n != 2 {
		t.Errorf("got %d\n%s", n, got)
	}
}
