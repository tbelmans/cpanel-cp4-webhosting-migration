// Package cp4 is the part of the Level27 CP4 REST API the migration uses.
//
// A project is built from a shared custom package (Cosmos) with a root task;
// the package decides the app, its PHP and MySQL components and where they
// are placed. Everything else here reads what was built or adjusts it.
package cp4

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), token: token, http: &http.Client{Timeout: 60 * time.Second}}
}

// APIError is a non-2xx answer.
type APIError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("CP4 %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// IsNotFound reports whether err is a CP4 404.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("CP4 %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("CP4 %s %s: read: %w", method, path, err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var buf bytes.Buffer
		if json.Compact(&buf, raw) != nil {
			buf.Reset()
			buf.Write(raw)
		}
		s := buf.String()
		if len(s) > 2000 {
			s = s[:2000] + "…"
		}
		return &APIError{Method: method, Path: path, Status: res.StatusCode, Body: s}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("CP4 %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// ---- organisations --------------------------------------------------------

// OrganisationRoles reads an organisation's roles ("Classic", "KMO", …).
func (c *Client) OrganisationRoles(ctx context.Context, orgID int) ([]string, error) {
	var out struct {
		Organisation struct {
			Roles []string `json:"roles"`
		} `json:"organisation"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/organisations/%d", orgID), nil, &out); err != nil {
		return nil, err
	}
	return out.Organisation.Roles, nil
}

// OrganisationName reads an organisation's name.
func (c *Client) OrganisationName(ctx context.Context, orgID int) (string, error) {
	var out struct {
		Organisation struct {
			Name string `json:"name"`
		} `json:"organisation"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/organisations/%d", orgID), nil, &out); err != nil {
		return "", err
	}
	return out.Organisation.Name, nil
}

// SetOrganisationRoles replaces an organisation's roles.
func (c *Client) SetOrganisationRoles(ctx context.Context, orgID int, roles []string) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/organisations/%d", orgID), map[string]any{"roles": roles}, nil)
}

// ---- billing ---------------------------------------------------------------

// BillableDetail is one line of a project's billable item: the package
// itself (product "custompackage_…", the one with a price) or one of its
// components.
type BillableDetail struct {
	ID          int    `json:"id"`
	Description string `json:"description"`
	DtExpires   int64  `json:"dtExpires"` // Unix time the paid period ends
	Product     struct {
		ID string `json:"id"`
	} `json:"product"`
	ProductPrice struct {
		Period int `json:"period"` // months
	} `json:"productPrice"`
}

// BillableDetails reads the lines of a project's billable item.
//
//	GET /apps/{id}/billableitem
func (c *Client) BillableDetails(ctx context.Context, appID int) ([]BillableDetail, error) {
	var resp struct {
		Billableitem struct {
			Details []BillableDetail `json:"details"`
		} `json:"billableitem"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/billableitem", appID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Billableitem.Details, nil
}

// SetBillableDetailExpiry sets when a line's paid period ends, which is
// when CP4 renews (and invoices) it. The price is left as it is.
//
//	PATCH /apps/{id}/billableitem/details/{detail} {"period", "price": "", "dtExpires"}
func (c *Client) SetBillableDetailExpiry(ctx context.Context, appID, detailID, period int, expires int64) error {
	body := map[string]any{"period": period, "price": "", "dtExpires": expires}
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/apps/%d/billableitem/details/%d", appID, detailID), body, nil)
}

// ---- packages and root tasks ---------------------------------------------

// SharedPackageID finds the shared custom package of a type ("cosmos").
// The ids differ per CP4 environment, so it is looked up by type.
func (c *Client) SharedPackageID(ctx context.Context, packageType string) (int, error) {
	q := url.Values{"showShared": {"1"}, "type": {packageType}, "limit": {"50"}}
	var resp struct {
		CustomPackages []struct {
			ID     int    `json:"id"`
			Type   string `json:"type"`
			Status string `json:"status"`
			Shared bool   `json:"shared"`
		} `json:"customPackages"`
	}
	if err := c.do(ctx, http.MethodGet, "/custompackages?"+q.Encode(), nil, &resp); err != nil {
		return 0, err
	}
	for _, p := range resp.CustomPackages {
		if p.Shared && p.Type == packageType && p.Status == "ok" {
			return p.ID, nil
		}
	}
	return 0, fmt.Errorf("no shared custom package of type %q", packageType)
}

// CreateRootTask starts building a project from a package.
//
//	POST /custompackages/{id}/roottasks {"organisation", "name"}
func (c *Client) CreateRootTask(ctx context.Context, packageID, orgID int, name string) (int, error) {
	var resp struct {
		RootTask struct {
			ID int `json:"id"`
		} `json:"rootTask"`
	}
	body := map[string]any{"organisation": orgID, "name": name}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/custompackages/%d/roottasks", packageID), body, &resp); err != nil {
		return 0, err
	}
	if resp.RootTask.ID == 0 {
		return 0, errors.New("CP4 created no root task")
	}
	return resp.RootTask.ID, nil
}

// RootTask is the part of GET /roottasks/{id} that is read.
type RootTask struct {
	ID       int    `json:"id"`
	Status   string `json:"status"` // busy, done, error, to_pay
	Entities []struct {
		EntityClass string          `json:"entityClass"`
		EntityID    string          `json:"entityId"`
		ExtraData   json.RawMessage `json:"extraData"`
	} `json:"rootTaskHasEntities"`
	Raw json.RawMessage `json:"-"`
}

func (c *Client) GetRootTask(ctx context.Context, id int) (*RootTask, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/roottasks/%d", id), nil, &raw); err != nil {
		return nil, err
	}
	var resp struct {
		RootTask RootTask `json:"rootTask"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	resp.RootTask.Raw = raw
	return &resp.RootTask, nil
}

// rootTaskFailure says which step of a failed root task went wrong, in
// CP4's own words. That is all GET /roottasks/{id} has: the reason behind
// it (e.g. "Missing available shared systemgroup") is only in the failure
// notification CP4 sends its operators, not in the API.
func rootTaskFailure(raw json.RawMessage) string {
	var resp struct {
		RootTask struct {
			Tasks []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
				Steps  []struct {
					Name    string `json:"name"`
					Status  string `json:"status"`
					FailMsg struct {
						EN string `json:"en"`
					} `json:"failMsg"`
				} `json:"taskSteps"`
			} `json:"tasks"`
		} `json:"rootTask"`
	}
	const where = "CP4's API does not give the reason: it is in the failure notification CP4 sends (Slack), under \"The real message\""
	if err := json.Unmarshal(raw, &resp); err == nil {
		for _, t := range resp.RootTask.Tasks {
			for _, st := range t.Steps {
				if st.Status != "error" {
					continue
				}
				msg := st.FailMsg.EN
				if msg == "" {
					msg = "failed"
				}
				return fmt.Sprintf("step %q of task %q: %s. %s", st.Name, t.Name, msg, where)
			}
		}
		for _, t := range resp.RootTask.Tasks {
			if t.Status == "error" {
				return fmt.Sprintf("task %q failed. %s", t.Name, where)
			}
		}
	}
	return "no failed step reported. " + where
}

// WaitRootTask polls a root task until it is done. A task that waits for
// payment (to_pay) is an error here: the organisation pays in advance.
//
// onPoll, when not nil, sees every state of the task while it runs: the app
// exists long before the task is done.
func (c *Client) WaitRootTask(ctx context.Context, id int, timeout time.Duration, onPoll func(*RootTask)) (*RootTask, error) {
	deadline := time.Now().Add(timeout)
	for {
		rt, err := c.GetRootTask(ctx, id)
		if err == nil && onPoll != nil {
			onPoll(rt)
		}
		if err == nil {
			switch rt.Status {
			case "done":
				return rt, nil
			case "error":
				return rt, fmt.Errorf("root task %d failed: %s", id, rootTaskFailure(rt.Raw))
			case "to_pay":
				return rt, fmt.Errorf("root task %d waits for payment (organisation has pre-payment on)", id)
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return rt, fmt.Errorf("root task %d still %q after %s", id, rt.Status, timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// Project is what a package root task created.
type Project struct {
	AppID            int
	PHPComponentID   int
	PHPComponentName string
	SSHUser          string
	SystemID         int
	MySQLComponentID int
	MySQLName        string
}

// ProjectFromRootTask reads the app and its PHP and MySQL components from a
// finished root task, matching components on their type.
func ProjectFromRootTask(rt *RootTask) Project {
	var p Project
	for _, e := range rt.Entities {
		id, _ := strconv.Atoi(e.EntityID)
		switch e.EntityClass {
		case `Level27\AppBundle\Entity\App`:
			if p.AppID == 0 {
				p.AppID = id
			}
		case `Level27\AppBundle\Entity\Appcomponent`:
			var comp struct {
				Name   string `json:"name"`
				Type   string `json:"appcomponenttype"`
				Params struct {
					User string `json:"user"`
				} `json:"appcomponentparameters"`
				System *struct {
					ID int `json:"id"`
				} `json:"system"`
			}
			_ = json.Unmarshal(e.ExtraData, &comp)
			switch comp.Type {
			case "php":
				if p.PHPComponentID == 0 {
					p.PHPComponentID, p.PHPComponentName, p.SSHUser = id, comp.Name, comp.Params.User
					if comp.System != nil {
						p.SystemID = comp.System.ID
					}
				}
			case "mysql":
				if p.MySQLComponentID == 0 {
					p.MySQLComponentID, p.MySQLName = id, comp.Name
				}
			}
		}
	}
	return p
}

// ---- apps and components -------------------------------------------------

// App is an entry of GET /apps.
type App struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Organisation struct {
		ID int `json:"id"`
	} `json:"organisation"`
}

// FindApp returns the organisation's app with exactly this name, or nil.
// Used before building, so a retry does not build a second project.
func (c *Client) FindApp(ctx context.Context, orgID int, name string) (*App, error) {
	q := url.Values{"organisationId": {strconv.Itoa(orgID)}, "name": {name}, "limit": {"100"}}
	var resp struct {
		Apps []App `json:"apps"`
	}
	if err := c.do(ctx, http.MethodGet, "/apps?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	for i, a := range resp.Apps {
		if a.Organisation.ID == orgID && strings.EqualFold(a.Name, name) && a.Status != "deleted" && a.Status != "to_delete" {
			return &resp.Apps[i], nil
		}
	}
	return nil, nil
}

// Component is an app component.
type Component struct {
	ID         int            `json:"id"`
	Name       string         `json:"name"`
	Type       string         `json:"appcomponenttype"`
	Status     string         `json:"status"`
	Parameters map[string]any `json:"appcomponentparameters"`
	System     *struct {
		ID int `json:"id"`
	} `json:"system"`
	Systemgroup *struct {
		ID      int `json:"id"`
		Systems []struct {
			ID int `json:"id"`
		} `json:"systems"`
	} `json:"systemgroup"`
}

// Param returns a component parameter as a string.
func (c Component) Param(key string) string {
	switch v := c.Parameters[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func (c *Client) Components(ctx context.Context, appID int) ([]Component, error) {
	var resp struct {
		Components []Component `json:"components"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/components?limit=200", appID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Components, nil
}

func (c *Client) Component(ctx context.Context, appID, componentID int) (*Component, error) {
	var resp struct {
		Component Component `json:"component"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/components/%d", appID, componentID), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Component, nil
}

// CreateComponent adds a component to an app and returns its id.
func (c *Client) CreateComponent(ctx context.Context, appID int, params map[string]any) (int, error) {
	var resp struct {
		Component struct {
			ID int `json:"id"`
		} `json:"component"`
	}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/apps/%d/components", appID), params, &resp); err != nil {
		return 0, err
	}
	if resp.Component.ID == 0 {
		return 0, errors.New("CP4 created no component")
	}
	return resp.Component.ID, nil
}

// DeleteComponent removes a component from an app.
//
//	DELETE /apps/{id}/components/{componentId}
func (c *Client) DeleteComponent(ctx context.Context, appID, componentID int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/apps/%d/components/%d", appID, componentID), nil, nil)
}

// PatchComponent changes component fields. CP4 wants name and type echoed
// on every update even when they do not change.
func (c *Client) PatchComponent(ctx context.Context, appID int, comp *Component, fields map[string]any) error {
	body := map[string]any{"name": comp.Name, "appcomponenttype": comp.Type}
	for k, v := range fields {
		body[k] = v
	}
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/apps/%d/components/%d", appID, comp.ID), body, nil)
}

// LinkSSHKey adds an SSH key to a component (keeping the ones it has) and
// waits until the key is active on the server.
func (c *Client) LinkSSHKey(ctx context.Context, appID, componentID, sshKeyID int, timeout time.Duration) error {
	keys := func(comp *Component) (ids []int, status string) {
		raw, _ := json.Marshal(comp.Parameters["sshkeys"])
		var list []struct {
			ID     int    `json:"id"`
			Status string `json:"appcomponentHasSshkeyStatus"`
		}
		_ = json.Unmarshal(raw, &list)
		for _, k := range list {
			ids = append(ids, k.ID)
			if k.ID == sshKeyID {
				status = k.Status
			}
		}
		return ids, status
	}
	comp, err := c.Component(ctx, appID, componentID)
	if err != nil {
		return err
	}
	ids, status := keys(comp)
	if status == "" {
		if err := c.PatchComponent(ctx, appID, comp, map[string]any{"sshkeys": append(ids, sshKeyID)}); err != nil {
			return fmt.Errorf("link SSH key %d: %w", sshKeyID, err)
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		comp, err = c.Component(ctx, appID, componentID)
		if err == nil {
			if _, status = keys(comp); status == "ok" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("SSH key %d not active on component %d after %s (status %q)", sshKeyID, componentID, timeout, status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// ComponentURL is a URL (vhost) on a component.
type ComponentURL struct {
	ID      int    `json:"id"`
	Content string `json:"content"`
	Primary bool   `json:"primary"`
	// HTTPS is true once a certificate is linked to the URL. Until then the
	// web server answers on 443 with the machine's own wildcard.
	HTTPS          bool `json:"https"`
	SSLForce       bool `json:"sslForce"`
	HandleDNS      bool `json:"handleDns"`
	Authentication bool `json:"authentication"`
}

func (c *Client) ComponentURLs(ctx context.Context, appID, componentID int) ([]ComponentURL, error) {
	var resp struct {
		URLs []ComponentURL `json:"urls"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/components/%d/urls?limit=200", appID, componentID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.URLs, nil
}

// AddURL adds a hostname to a component. handleDNS is false: DNS is only
// touched by the cutover step, after verification.
func (c *Client) AddURL(ctx context.Context, appID, componentID int, host string) error {
	body := map[string]any{
		"content": host, "sslForce": false, "sslCertificate": nil, "handleDns": false,
		"autoSslCertificate": true, "caching": false, "authentication": false, "enableMonitoring": false,
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/apps/%d/components/%d/urls", appID, componentID), body, nil)
}

// ---- certificates -----------------------------------------------------------

// SSLCertificate is a certificate of an app.
type SSLCertificate struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	SSLStatus string `json:"sslStatus"` // "ok" once issued
	Status    string `json:"status"`    // "creating", "ok", "…failed"
}

// Failed reports whether CP4 gave up on the certificate.
func (s SSLCertificate) Failed() bool {
	return strings.Contains(s.Status, "failed") || strings.Contains(s.SSLStatus, "failed")
}

func (c *Client) SSLCertificates(ctx context.Context, appID int) ([]SSLCertificate, error) {
	var resp struct {
		Certs []SSLCertificate `json:"sslCertificates"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/sslcertificates?limit=100", appID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Certs, nil
}

func (c *Client) SSLCertificate(ctx context.Context, appID, certID int) (*SSLCertificate, error) {
	var resp struct {
		Cert SSLCertificate `json:"sslCertificate"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/sslcertificates/%d", appID, certID), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Cert, nil
}

// RequestLetsEncrypt asks for one Let's Encrypt certificate covering hosts,
// named after the first. Every host must already resolve to the server:
// Let's Encrypt validates over http.
func (c *Client) RequestLetsEncrypt(ctx context.Context, appID int, hosts []string) (int, error) {
	var resp struct {
		Cert SSLCertificate `json:"sslCertificate"`
	}
	body := map[string]any{"name": hosts[0], "sslType": "letsencrypt", "autoSslCertificateUrls": strings.Join(hosts, ",")}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/apps/%d/sslcertificates", appID), body, &resp); err != nil {
		return 0, err
	}
	return resp.Cert.ID, nil
}

// LinkURLCertificate puts a URL on an issued certificate, which is what
// turns HTTPS on for it: an issued certificate alone changes nothing. CP4
// validates the whole URL on a PUT, so its other settings are echoed.
func (c *Client) LinkURLCertificate(ctx context.Context, appID, componentID int, u ComponentURL, certID int) error {
	body := map[string]any{
		"content": u.Content, "sslForce": u.SSLForce, "handleDns": u.HandleDNS,
		"authentication": u.Authentication, "sslCertificate": certID,
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/apps/%d/components/%d/urls/%d", appID, componentID, u.ID), body, nil)
}

// ---- crons ------------------------------------------------------------------

// Cron is a scheduled command on a component.
type Cron struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Command  string `json:"command"`
	Schedule string `json:"schedule"`
	Status   string `json:"status"` // "creating", "ok", "creating_failed", …
}

func (c *Client) Crons(ctx context.Context, appID, componentID int) ([]Cron, error) {
	var resp struct {
		Crons []Cron `json:"crons"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/components/%d/crons?limit=200", appID, componentID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Crons, nil
}

// CreateCron adds a cron job (schedule: five cron fields) and returns it.
// systemID is the server it runs on (CP4's selectedSystem, as the customer
// panel sends it); 0 leaves the choice to CP4.
func (c *Client) CreateCron(ctx context.Context, appID, componentID, systemID int, name, command, schedule string) (*Cron, error) {
	var resp struct {
		Cron Cron `json:"cron"`
	}
	body := map[string]any{"name": name, "command": command, "schedule": schedule}
	if systemID > 0 {
		body["selectedSystem"] = systemID
	}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/apps/%d/components/%d/crons", appID, componentID), body, &resp); err != nil {
		return nil, err
	}
	return &resp.Cron, nil
}

func (c *Client) GetCron(ctx context.Context, appID, componentID, cronID int) (*Cron, error) {
	var resp struct {
		Cron Cron `json:"cron"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d/components/%d/crons/%d", appID, componentID, cronID), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Cron, nil
}

func (c *Client) DeleteCron(ctx context.Context, appID, componentID, cronID int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/apps/%d/components/%d/crons/%d", appID, componentID, cronID), nil, nil)
}

// cronJob is a node of CP4's job history: the task that installs a cron on
// the server and what went wrong in it.
type cronJob struct {
	Msg     string          `json:"msg"`
	EClass  string          `json:"eClass"`
	EID     int             `json:"eId"`
	System  json.RawMessage `json:"system"`
	ExcCode json.RawMessage `json:"excCode"`
	ExcMsg  string          `json:"excMsg"`
	Jobs    []cronJob       `json:"jobs"`
}

// CronFailure returns what CP4's job history says went wrong with a cron
// that ended in a failed status: every error message of its tasks, with the
// task and the system it ran on. "" when the history holds no error for it.
func (c *Client) CronFailure(ctx context.Context, componentID, cronID int) (string, error) {
	var roots []struct {
		ID int `json:"id"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/jobs/history/appcomponent/%d?limit=20", componentID), nil, &roots); err != nil {
		return "", err
	}
	var found []string
	var walk func(n cronJob)
	walk = func(n cronJob) {
		if n.ExcMsg != "" && n.EID == cronID && strings.HasSuffix(n.EClass, "Cron") {
			line := n.Msg
			if sys := strings.Trim(string(n.System), `"`); sys != "" && sys != "null" {
				line += " (system " + sys + ")"
			}
			if code := strings.Trim(string(n.ExcCode), `"`); code != "" && code != "null" {
				line += ", code " + code
			}
			found = append(found, line+": "+n.ExcMsg)
		}
		for _, k := range n.Jobs {
			walk(k)
		}
	}
	for _, r := range roots {
		var tree cronJob
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/jobs/history/root/%d", r.ID), nil, &tree); err != nil {
			continue
		}
		walk(tree)
		if len(found) > 0 {
			break // newest first: the latest attempt for this cron
		}
	}
	return strings.Join(found, "; "), nil
}

// ---- systems ---------------------------------------------------------------

// SystemIPs returns a system's public IPv4 and IPv6 address.
func (c *Client) SystemIPs(ctx context.Context, systemID int) (v4, v6 string, err error) {
	var resp struct {
		System struct {
			Hostname string `json:"hostname"`
			Networks []struct {
				Internal bool `json:"netInternal"`
				IPs      []struct {
					IPv4       string `json:"ipv4"`
					PublicIPv4 string `json:"publicIpv4"`
					IPv6       string `json:"ipv6"`
					PublicIPv6 string `json:"publicIpv6"`
				} `json:"ips"`
			} `json:"networks"`
		} `json:"system"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systems/%d", systemID), nil, &resp); err != nil {
		return "", "", err
	}
	// A public address first, from any network: a web server also sits on
	// the customer network (10.x) and the internal one (172.x), in no fixed
	// order. A plain address on a non-internal network only as a fallback.
	for _, n := range resp.System.Networks {
		for _, ip := range n.IPs {
			if v4 == "" && ip.PublicIPv4 != "" {
				v4 = ip.PublicIPv4
			}
			if v6 == "" && ip.PublicIPv6 != "" {
				v6 = ip.PublicIPv6
			}
		}
	}
	for _, n := range resp.System.Networks {
		if n.Internal {
			continue
		}
		for _, ip := range n.IPs {
			if v4 == "" {
				v4 = ip.IPv4
			}
			if v6 == "" {
				v6 = ip.IPv6
			}
		}
	}
	if v4 == "" {
		return "", "", fmt.Errorf("system %d has no public IPv4", systemID)
	}
	return v4, v6, nil
}

// SystemHostname is the name a system answers to inside the platform; a
// shared database server takes connections there.
func (c *Client) SystemHostname(ctx context.Context, systemID int) (string, error) {
	var resp struct {
		System struct {
			Hostname string `json:"hostname"`
			FQDN     string `json:"fqdn"`
		} `json:"system"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systems/%d", systemID), nil, &resp); err != nil {
		return "", err
	}
	return first(resp.System.Hostname, resp.System.FQDN), nil
}

// ---- domains and records ---------------------------------------------------

// Domain is a CP4 domain (DNS zone).
type Domain struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Fullname   string `json:"fullname"`
	HandledDNS bool   `json:"dnsIsHandled"`
}

// FindDomain returns the CP4 domain with this full name, or nil.
func (c *Client) FindDomain(ctx context.Context, fullname string) (*Domain, error) {
	q := url.Values{"filter": {fullname}, "limit": {"50"}}
	var resp struct {
		Domains []Domain `json:"domains"`
	}
	if err := c.do(ctx, http.MethodGet, "/domains?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	for i, d := range resp.Domains {
		if strings.EqualFold(d.Fullname, fullname) {
			return &resp.Domains[i], nil
		}
	}
	return nil, nil
}

// DomainTypeID is CP4's domaintype for a domain's extension ("be",
// "co.uk"), from the domain check (which only reads).
func (c *Client) DomainTypeID(ctx context.Context, name, extension string, org int) (int, error) {
	q := url.Values{"name": {name}, "extension": {extension}}
	if org != 0 {
		q.Set("organisationId", strconv.Itoa(org))
	}
	var resp struct {
		DomaintypeID int `json:"domaintypeId"`
	}
	if err := c.do(ctx, http.MethodGet, "/domains/check?"+q.Encode(), nil, &resp); err != nil {
		return 0, err
	}
	if resp.DomaintypeID == 0 {
		return 0, fmt.Errorf("CP4 has no domain type for .%s", extension)
	}
	return resp.DomaintypeID, nil
}

// MostUsedLicensee is the organisation's most used domain contact; 0 when
// it has none or it is not a licensee contact.
func (c *Client) MostUsedLicensee(ctx context.Context, org int) (int, error) {
	// An organisation without contacts gets "domaincontact": [] instead
	// of an object.
	var resp struct {
		Contact json.RawMessage `json:"domaincontact"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/organisations/%d/domaincontacts/mostused", org), nil, &resp); err != nil {
		return 0, err
	}
	var contact struct {
		ID   int    `json:"id"`
		Type string `json:"type"`
	}
	if raw := bytes.TrimSpace(resp.Contact); len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &contact) != nil || contact.Type != "licensee" {
		return 0, nil
	}
	return contact.ID, nil
}

// Licensee is a domain contact of type licensee to create.
type Licensee struct {
	FirstName, LastName, OrganisationName, Email, Phone string
	Street, HouseNumber, Zip, City, Country, TaxNumber  string
}

// CreateLicensee adds a licensee domain contact to an organisation and
// returns its id.
func (c *Client) CreateLicensee(ctx context.Context, org int, l Licensee) (int, error) {
	body := map[string]any{"type": "licensee", "firstName": l.FirstName, "lastName": l.LastName, "organisationName": l.OrganisationName,
		"email": l.Email, "phone": l.Phone, "organisation": org}
	for k, v := range map[string]string{"street": l.Street, "houseNumber": l.HouseNumber, "zip": l.Zip, "city": l.City, "country": l.Country, "taxNumber": l.TaxNumber} {
		if v != "" {
			body[k] = v
		}
	}
	var resp struct {
		Contact struct {
			ID int `json:"id"`
		} `json:"domaincontact"`
	}
	if err := c.do(ctx, http.MethodPost, "/domaincontacts", body, &resp); err != nil {
		return 0, err
	}
	if resp.Contact.ID == 0 {
		return 0, fmt.Errorf("CP4 returned no contact id")
	}
	return resp.Contact.ID, nil
}

// AddDomainWithoutDNS adds a domain to an organisation without registering
// it (action "none") and without CP4 serving its DNS (handleDns false, the
// domain's own nameservers kept): only so a mailgroup can carry it. No
// billing information is sent.
func (c *Client) AddDomainWithoutDNS(ctx context.Context, name string, typeID, licensee, org int, nameservers []string) (*Domain, error) {
	body := map[string]any{"name": name, "action": "none", "handleDns": false, "domaintype": typeID,
		"domaincontactLicensee": licensee, "organisation": org}
	for i, ns := range nameservers {
		if i == 4 {
			break
		}
		body[fmt.Sprintf("nameserver%d", i+1)] = ns
	}
	var resp struct {
		Domain Domain `json:"domain"`
	}
	if err := c.do(ctx, http.MethodPost, "/domains", body, &resp); err != nil {
		return nil, err
	}
	return &resp.Domain, nil
}

// DomainBilled reports whether a domain has an active billable item with
// a price (what an added domain must not get).
func (c *Client) DomainBilled(ctx context.Context, domainID int) (bool, error) {
	var resp struct {
		Item *struct {
			Status     int `json:"status"`
			TotalPrice int `json:"totalPrice"`
		} `json:"billableitem"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/domains/%d/billableitem?doNotReturnFreeDetails=1", domainID), nil, &resp); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return resp.Item != nil && resp.Item.Status == 10 && resp.Item.TotalPrice > 0, nil
}

// Record is a DNS record; Name is relative to the zone, "" for the apex.
type Record struct {
	ID      int    `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"` // relative to the zone; "" (null in CP4) for the apex
	Content string `json:"content"`
	// TTL is not a record field in CP4 (it refuses one: "extra fields:
	// ttl"); the zone's TTL applies. Never sent.
	TTL      int `json:"ttl,omitempty"`
	Priority int `json:"priority,omitempty"` // MX
}

func (c *Client) Records(ctx context.Context, domainID int) ([]Record, error) {
	var resp struct {
		Records []Record `json:"records"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/domains/%d/records?limit=1000", domainID), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Records, nil
}

// recordBody is the JSON CP4 takes for a record. An MX always carries its
// priority: 0 is a valid one (cPanel's default) and CP4 refuses an MX
// without it ("Please choose a priority >= 0").
func recordBody(r Record) map[string]any {
	body := map[string]any{"type": r.Type, "name": r.Name, "content": r.Content}
	if r.Type == "MX" || r.Priority > 0 {
		body["priority"] = r.Priority
	}
	return body
}

func (c *Client) CreateRecord(ctx context.Context, domainID int, r Record) error {
	body := recordBody(r)
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/domains/%d/records", domainID), body, nil)
}

func (c *Client) UpdateRecord(ctx context.Context, domainID int, r Record) error {
	body := recordBody(r)
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/domains/%d/records/%d", domainID, r.ID), body, nil)
}

func (c *Client) DeleteRecord(ctx context.Context, domainID, recordID int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/domains/%d/records/%d", domainID, recordID), nil, nil)
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- system groups ---------------------------------------------------------

// AppSystemgroup returns the system group an app (package project) is in,
// or 0.
func (c *Client) AppSystemgroup(ctx context.Context, appID int) (int, error) {
	var resp struct {
		App struct {
			Systemgroup *struct {
				ID int `json:"id"`
			} `json:"systemgroup"`
		} `json:"app"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/apps/%d", appID), nil, &resp); err != nil {
		return 0, err
	}
	if resp.App.Systemgroup == nil {
		return 0, nil
	}
	return resp.App.Systemgroup.ID, nil
}

// GroupSystem is one machine in a system group.
type GroupSystem struct {
	ID   int
	Name string
}

// SystemgroupSystems lists the machines of a system group.
func (c *Client) SystemgroupSystems(ctx context.Context, groupID int) ([]GroupSystem, error) {
	var resp struct {
		Systemgroup struct {
			Systems []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"sg-systems"`
		} `json:"systemgroup"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systemgroups/%d", groupID), nil, &resp); err != nil {
		return nil, err
	}
	out := make([]GroupSystem, 0, len(resp.Systemgroup.Systems))
	for _, s := range resp.Systemgroup.Systems {
		out = append(out, GroupSystem{ID: s.ID, Name: s.Name})
	}
	return out, nil
}

// SystemCookbooks returns what runs on a system: cookbook type → version
// ("" when the cookbook has none), e.g. "php" → "", "mysql" → "8.4".
func (c *Client) SystemCookbooks(ctx context.Context, systemID int) (map[string]string, error) {
	var resp struct {
		Cookbooks []struct {
			Type   string          `json:"cookbooktype"`
			Params json.RawMessage `json:"cookbookparameters"`
		} `json:"cookbooks"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systems/%d/cookbooks", systemID), nil, &resp); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, cb := range resp.Cookbooks {
		out[strings.ToLower(cb.Type)] = cookbookVersion(cb.Params)
	}
	return out, nil
}

// cookbookVersion reads "version" from cookbook parameters, which CP4 sends
// as a string, {"value": …}, a list, or (for some cookbooks) an empty array
// instead of an object.
func cookbookVersion(raw json.RawMessage) string {
	var params map[string]any
	if json.Unmarshal(raw, &params) != nil {
		return ""
	}
	v := params["version"]
	if m, ok := v.(map[string]any); ok {
		v = m["value"]
	}
	if l, ok := v.([]any); ok && len(l) > 0 {
		v = l[0]
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// SystemPrivateIP is the address other machines in the platform reach a
// system on: its customer-network IPv4, else its internal one. A shared
// database server takes connections there, not on its public name.
func (c *Client) SystemPrivateIP(ctx context.Context, systemID int) (string, error) {
	var resp struct {
		System struct {
			Networks []struct {
				Internal bool `json:"netInternal"`
				Customer bool `json:"netCustomer"`
				IPs      []struct {
					IPv4 string `json:"ipv4"`
				} `json:"ips"`
			} `json:"networks"`
		} `json:"system"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systems/%d", systemID), nil, &resp); err != nil {
		return "", err
	}
	for _, want := range []func(internal, customer bool) bool{
		func(_, customer bool) bool { return customer },
		func(internal, _ bool) bool { return internal },
	} {
		for _, n := range resp.System.Networks {
			if !want(n.Internal, n.Customer) {
				continue
			}
			for _, ip := range n.IPs {
				if ip.IPv4 != "" {
					return ip.IPv4, nil
				}
			}
		}
	}
	return "", fmt.Errorf("system %d has no customer or internal IPv4", systemID)
}

// SystemPHPVersions lists the PHP versions a web server offers (its php
// cookbook's "versions"), e.g. ["5.6", …, "8.5"].
func (c *Client) SystemPHPVersions(ctx context.Context, systemID int) ([]string, error) {
	var resp struct {
		Cookbooks []struct {
			Type   string          `json:"cookbooktype"`
			Params json.RawMessage `json:"cookbookparameters"`
		} `json:"cookbooks"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/systems/%d/cookbooks", systemID), nil, &resp); err != nil {
		return nil, err
	}
	for _, cb := range resp.Cookbooks {
		if !strings.EqualFold(cb.Type, "php") {
			continue
		}
		var params struct {
			Versions struct {
				Value []string `json:"value"`
			} `json:"versions"`
		}
		if err := json.Unmarshal(cb.Params, &params); err != nil {
			return nil, fmt.Errorf("php cookbook on system %d: %w", systemID, err)
		}
		return params.Versions.Value, nil
	}
	return nil, fmt.Errorf("system %d has no php cookbook", systemID)
}
