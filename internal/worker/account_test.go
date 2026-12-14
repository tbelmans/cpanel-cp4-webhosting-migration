package worker

import "testing"

func TestCpanelServiceName(t *testing.T) {
	for name, want := range map[string]bool{
		"cpanel.wbsrenault.be": true, "Webmail.wbsrenault.be": true, "whm.x.be": true,
		"wbsrenault.be": false, "shop.x.be": false, "webmailer.x.be": false, "cpanel": false,
	} {
		if got := cpanelServiceName(name); got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
