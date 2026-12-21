package cp4

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Mail: mailgroups hold domains, mailboxes (with their addresses) and
// forwarders. The calls and payloads follow what the Xenius customer panel
// and its orchestrator send (xenius-frontend src/lib/api/mail.ts).

// Mailgroup is a CP4 mailgroup.
type Mailgroup struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Organisation struct {
		ID int `json:"id"`
	} `json:"organisation"`
	Domains []MailgroupDomain `json:"domains"`
	// MailboxSystem is the mail server its mailboxes are on.
	MailboxSystem *SystemRef `json:"mailboxSystem"`
}

// SystemRef is a system as CP4 names it inside another object: its id and
// name (usually its hostname).
type SystemRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// MailgroupDomain is a domain linked to a mailgroup. Name is the label
// without the extension; the extension is in Domaintype.
type MailgroupDomain struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Domaintype struct {
		Extension string `json:"extension"`
	} `json:"domaintype"`
}

// Fullname is the domain's full name.
func (d MailgroupDomain) Fullname() string {
	if d.Domaintype.Extension != "" && !strings.HasSuffix(d.Name, "."+d.Domaintype.Extension) {
		return d.Name + "." + d.Domaintype.Extension
	}
	return d.Name
}

// Has reports whether the domain is linked to the mailgroup.
func (g Mailgroup) Has(domainID int) bool {
	for _, d := range g.Domains {
		if d.ID == domainID {
			return true
		}
	}
	return false
}

// FindMailgroups lists the mailgroups CP4 finds for a search text.
func (c *Client) FindMailgroups(ctx context.Context, filter string) ([]Mailgroup, error) {
	q := url.Values{"filter": {filter}, "limit": {"100"}}
	var resp struct {
		Mailgroups []Mailgroup `json:"mailgroups"`
	}
	if err := c.do(ctx, http.MethodGet, "/mailgroups?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Mailgroups, nil
}

// GetMailgroup reads one mailgroup.
func (c *Client) GetMailgroup(ctx context.Context, id int) (*Mailgroup, error) {
	var resp struct {
		Mailgroup Mailgroup `json:"mailgroup"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/mailgroups/%d", id), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Mailgroup, nil
}

// CreateMailgroup creates an empty mailgroup for an organisation.
func (c *Client) CreateMailgroup(ctx context.Context, orgID int, name string) (int, error) {
	var resp struct {
		Mailgroup struct {
			ID int `json:"id"`
		} `json:"mailgroup"`
	}
	if err := c.do(ctx, http.MethodPost, "/mailgroups", map[string]any{"name": name, "organisation": orgID}, &resp); err != nil {
		return 0, err
	}
	if resp.Mailgroup.ID == 0 {
		return 0, fmt.Errorf("CP4 POST /mailgroups: no mailgroup id in the answer")
	}
	return resp.Mailgroup.ID, nil
}

// WaitMailgroup polls a mailgroup until CP4 has finished with it (status
// ok). It returns the last state it read.
func (c *Client) WaitMailgroup(ctx context.Context, id int, timeout time.Duration) (*Mailgroup, error) {
	deadline := time.Now().Add(timeout)
	for {
		g, err := c.GetMailgroup(ctx, id)
		if err == nil && (g.Status == "ok" || g.Status == "error" || g.Status == "to_pay") {
			if g.Status != "ok" {
				return g, fmt.Errorf("mailgroup %d is %q", id, g.Status)
			}
			return g, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return g, fmt.Errorf("mailgroup %d still %q after %s", id, g.Status, timeout)
		}
		select {
		case <-ctx.Done():
			return g, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// pollEvery is how often the Wait functions ask again; tests shorten it.
var pollEvery = 3 * time.Second

// DomainMail is who a CP4 domain belongs to and which mailgroup has it (0:
// none).
func (c *Client) DomainMail(ctx context.Context, domainID int) (orgID, mailgroupID int, err error) {
	var resp struct {
		Domain struct {
			Organisation *struct {
				ID int `json:"id"`
			} `json:"organisation"`
			Mailgroup *struct {
				ID int `json:"id"`
			} `json:"mailgroup"`
		} `json:"domain"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/domains/%d", domainID), nil, &resp); err != nil {
		return 0, 0, err
	}
	if resp.Domain.Organisation != nil {
		orgID = resp.Domain.Organisation.ID
	}
	if resp.Domain.Mailgroup != nil {
		mailgroupID = resp.Domain.Mailgroup.ID
	}
	return orgID, mailgroupID, nil
}

// LinkMailgroupDomain adds a domain (zone) to a mailgroup without CP4
// managing its mail DNS (handleMailDns false). With it on, CP4 at once
// publishes its own MX, SPF and autodiscover records in the zone, which it
// then refuses to delete ("linked to a mailgroup"): for a zone CP4 serves,
// mail would go to the new mailboxes before anything is copied. The mail
// move sets the records itself at the switch.
func (c *Client) LinkMailgroupDomain(ctx context.Context, mailgroupID, domainID int) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/mailgroups/%d/domains", mailgroupID), map[string]any{"domain": domainID, "handleMailDns": false}, nil)
}

// Mailbox is a CP4 mailbox. Username is its IMAP/SMTP login (mbXXXXX), not
// its address. Quota is in MB; 0 means none.
type Mailbox struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Username   string `json:"username"`
	Status     string `json:"status"`
	Quota      int    `json:"quota"`
	OOOEnabled bool   `json:"oooEnabled"`
	Addresses  []struct {
		ID      int    `json:"id"`
		Address string `json:"address"`
	} `json:"addresses"`
	PrimaryAddress json.RawMessage `json:"primaryAddress"`
	// System is the mail server the mailbox is on.
	System *SystemRef `json:"system"`
}

// AddressList is every address of the mailbox, lower case.
func (m Mailbox) AddressList() []string {
	var out []string
	for _, a := range m.Addresses {
		if a.Address != "" {
			out = append(out, strings.ToLower(a.Address))
		}
	}
	// primaryAddress is a string, or an object with an address.
	var s string
	if json.Unmarshal(m.PrimaryAddress, &s) == nil && s != "" {
		out = append(out, strings.ToLower(s))
	} else {
		var o struct {
			Address string `json:"address"`
		}
		if json.Unmarshal(m.PrimaryAddress, &o) == nil && o.Address != "" {
			out = append(out, strings.ToLower(o.Address))
		}
	}
	return out
}

// Mailboxes lists a mailgroup's mailboxes.
func (c *Client) Mailboxes(ctx context.Context, mailgroupID int) ([]Mailbox, error) {
	var resp struct {
		Mailboxes []Mailbox `json:"mailboxes"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/mailgroups/%d/mailboxes?limit=1000", mailgroupID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Mailboxes, nil
}

// GetMailbox reads one mailbox.
func (c *Client) GetMailbox(ctx context.Context, mailgroupID, mailboxID int) (*Mailbox, error) {
	var resp struct {
		Mailbox Mailbox `json:"mailbox"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/mailgroups/%d/mailboxes/%d", mailgroupID, mailboxID), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Mailbox, nil
}

// CreateMailbox creates a mailbox. name is a label (CP4 shows it); the
// address is added with AddMailboxAddress once the mailbox is ready.
func (c *Client) CreateMailbox(ctx context.Context, mailgroupID int, name, password string) (*Mailbox, error) {
	var resp struct {
		Mailbox Mailbox `json:"mailbox"`
	}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/mailgroups/%d/mailboxes", mailgroupID), map[string]any{"name": name, "password": password}, &resp); err != nil {
		return nil, err
	}
	if resp.Mailbox.ID == 0 {
		return nil, fmt.Errorf("CP4 POST /mailgroups/%d/mailboxes: no mailbox id in the answer", mailgroupID)
	}
	return &resp.Mailbox, nil
}

// WaitMailbox polls a mailbox until it is ready (status ok, with a login).
// A mailbox that waits for payment (to_pay) or failed is an error.
func (c *Client) WaitMailbox(ctx context.Context, mailgroupID, mailboxID int, timeout time.Duration) (*Mailbox, error) {
	deadline := time.Now().Add(timeout)
	for {
		m, err := c.GetMailbox(ctx, mailgroupID, mailboxID)
		if err == nil {
			switch m.Status {
			case "ok":
				if m.Username != "" {
					return m, nil
				}
			case "to_pay":
				return m, fmt.Errorf("mailbox %d waits for payment (to_pay): the mailgroup's billing has to be set first", mailboxID)
			case "error":
				return m, fmt.Errorf("CP4 could not create mailbox %d (status error)", mailboxID)
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return m, fmt.Errorf("mailbox %d still %q after %s", mailboxID, m.Status, timeout)
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// AddMailboxAddress gives a mailbox an address.
func (c *Client) AddMailboxAddress(ctx context.Context, mailgroupID, mailboxID int, address string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/mailgroups/%d/mailboxes/%d/addresses", mailgroupID, mailboxID), map[string]any{"address": address}, nil)
}

// SetMailboxOOO turns a mailbox's out-of-office reply on with this subject
// and text. CP4 wants the name with every update.
func (c *Client) SetMailboxOOO(ctx context.Context, mailgroupID int, m Mailbox, subject, text string) error {
	body := map[string]any{"name": m.Name, "oooEnabled": true, "oooSubject": subject, "oooText": text}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/mailgroups/%d/mailboxes/%d", mailgroupID, m.ID), body, nil)
}

// MailForwarder is a CP4 forwarder: mail to Address goes to Destination
// (GET gives a list; POST takes a comma-separated string).
type MailForwarder struct {
	ID          int             `json:"id"`
	Address     string          `json:"address"`
	Destination json.RawMessage `json:"destination"`
	Status      string          `json:"status"`
}

// Destinations is the forwarder's destinations, lower case.
func (f MailForwarder) Destinations() []string {
	var list []string
	if json.Unmarshal(f.Destination, &list) != nil {
		var s string
		if json.Unmarshal(f.Destination, &s) == nil {
			list = strings.Split(s, ",")
		}
	}
	out := []string{}
	for _, d := range list {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// MailForwarders lists a mailgroup's forwarders.
func (c *Client) MailForwarders(ctx context.Context, mailgroupID int) ([]MailForwarder, error) {
	var resp struct {
		Forwarders []MailForwarder `json:"mailforwarders"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/mailgroups/%d/mailforwarders?limit=1000", mailgroupID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Forwarders, nil
}

// CreateMailForwarder creates a forwarder.
func (c *Client) CreateMailForwarder(ctx context.Context, mailgroupID int, address string, destinations []string) error {
	body := map[string]any{"address": address, "destination": strings.Join(destinations, ",")}
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/mailgroups/%d/mailforwarders", mailgroupID), body, nil)
}

// MailServerHost is the hostname of a mail server CP4 names: the name when
// it is a hostname, else the system's own hostname.
func (c *Client) MailServerHost(ctx context.Context, ref *SystemRef) (string, error) {
	if ref == nil || (ref.ID == 0 && ref.Name == "") {
		return "", fmt.Errorf("CP4 names no mail server")
	}
	if strings.Contains(ref.Name, ".") {
		return strings.ToLower(strings.TrimSuffix(ref.Name, ".")), nil
	}
	if ref.ID == 0 {
		return "", fmt.Errorf("mail server %q has no id to look up its hostname", ref.Name)
	}
	h, err := c.SystemHostname(ctx, ref.ID)
	if err != nil {
		return "", err
	}
	if h == "" {
		return "", fmt.Errorf("system %d has no hostname", ref.ID)
	}
	return strings.ToLower(strings.TrimSuffix(h, ".")), nil
}

// MailboxBillingLine is one line of a mailgroup's billable item: one per
// mailbox, its description ending in the mailbox's address or login.
type MailboxBillingLine struct {
	ID           int             `json:"id"`
	Description  string          `json:"description"`
	Price        json.RawMessage `json:"price"` // null: the product's list price
	DtExpires    int64           `json:"dtExpires"`
	ProductPrice struct {
		Period int `json:"period"`
	} `json:"productPrice"`
}

// ListPrice reports whether the line is at the product's list price (no
// price of its own set).
func (l MailboxBillingLine) ListPrice() bool {
	p := strings.TrimSpace(string(l.Price))
	return p == "" || p == "null"
}

// MailgroupBilling reads the lines of a mailgroup's billable item.
//
//	GET /mailgroups/{id}/billableitem
func (c *Client) MailgroupBilling(ctx context.Context, mailgroupID int) ([]MailboxBillingLine, error) {
	var resp struct {
		Billableitem struct {
			Details []MailboxBillingLine `json:"details"`
		} `json:"billableitem"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/mailgroups/%d/billableitem", mailgroupID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Billableitem.Details, nil
}

// SetMailgroupLineFree gives a line of a mailgroup's billable item price 0,
// keeping its period and paid-until date. CP4 has no "do not invoice"
// switch; a price of its own on the line is what it takes (tried on
// staging, 2026-12-21: the item's price drops to 0, autoRenew stays on).
// Price "" puts the list price back.
//
//	PATCH /mailgroups/{id}/billableitem/details/{detail} {"period", "price": "0", "dtExpires"}
func (c *Client) SetMailgroupLineFree(ctx context.Context, mailgroupID int, l MailboxBillingLine) error {
	body := map[string]any{"period": l.ProductPrice.Period, "price": "0", "dtExpires": l.DtExpires}
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/mailgroups/%d/billableitem/details/%d", mailgroupID, l.ID), body, nil)
}
