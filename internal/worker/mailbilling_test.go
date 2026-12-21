package worker

import (
	"encoding/json"
	"testing"

	"github.com/xenius/cpanel-migration/internal/cp4"
)

func TestMailboxLine(t *testing.T) {
	var lines []cp4.MailboxBillingLine
	if err := json.Unmarshal([]byte(`[
		{"id": 1, "description": "Mailbox Level27 - Mailbox claud@frietamientjes.nl", "price": null},
		{"id": 2, "description": "Mailbox Level27 - Mailbox info@frietamientjes.nl", "price": null},
		{"id": 3, "description": "Mailbox Level27 - Mailbox mb07922", "price": 0},
		{"id": 4, "description": "Mailbox Level27 - Mailbox xinfo@frietamientjes.nl"}
	]`), &lines); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user, addr string
		id         int
		list       bool
	}{
		{"mb10297", "INFO@frietamientjes.nl", 2, true},
		{"mb07922", "new@example.be", 3, false},
		{"mb1", "fo@frietamientjes.nl", 0, false},
	} {
		l, ok := mailboxLine(lines, c.user, c.addr)
		if (c.id == 0) == ok || (ok && (l.ID != c.id || l.ListPrice() != c.list)) {
			t.Errorf("%s %s: got %d %v (list %v), want %d (list %v)", c.user, c.addr, l.ID, ok, l.ListPrice(), c.id, c.list)
		}
	}
	if !lines[3].ListPrice() {
		t.Error("a line without a price field is at the list price")
	}
}
