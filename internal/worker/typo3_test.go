package worker

import "testing"

func TestIniSetting(t *testing.T) {
	in := "memory_limit = 256M\n; auto_prepend_file = /old\nauto_prepend_file = \"/var/web/vd1/public_html/typo3conf/cpmigrate-fpm-paths.php\"\n"
	if got := iniSetting(in, "auto_prepend_file"); got != "/var/web/vd1/public_html/typo3conf/cpmigrate-fpm-paths.php" {
		t.Errorf("got %q", got)
	}
	if got := iniSetting("memory_limit=1G", "auto_prepend_file"); got != "" {
		t.Errorf("got %q", got)
	}
}
