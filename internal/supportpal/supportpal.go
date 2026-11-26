// Package supportpal opens tickets in the SupportPal help desk
// (support.xenius.be) through its REST API.
package supportpal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config is the help desk and where new tickets go. The department, status
// and priority are SupportPal ids (Operator panel → Settings → Tickets).
type Config struct {
	URL          string `json:"url"`   // e.g. https://support.xenius.be
	Token        string `json:"token"` // API token with read/write access
	DepartmentID int    `json:"department_id"`
	StatusID     int    `json:"status_id"`
	PriorityID   int    `json:"priority_id"`
	BrandID      int    `json:"brand_id"` // optional; the default brand when 0
	// Tag is the name of a tag put on every ticket; it is created in
	// SupportPal when it does not exist yet. Empty or "-": no tag.
	Tag string `json:"tag"`
}

// Ready reports whether tickets can be opened.
func (c Config) Ready() bool {
	return c.URL != "" && c.Token != "" && c.DepartmentID > 0 && c.StatusID > 0 && c.PriorityID > 0
}

// Ticket is a new ticket, opened in the name of the user with this email
// address (SupportPal creates the user when it does not know the address).
// Neither the user nor the operators are mailed about it by SupportPal.
type Ticket struct {
	UserEmail string
	UserName  string // only used for a new user
	Subject   string
	Text      string
}

// Created identifies a ticket: ID in the API, Number as people see it.
// Warning says what went wrong on the side (the tag) of a ticket that was
// opened all the same.
type Created struct {
	ID      int
	Number  string
	Warning string
}

var client = &http.Client{Timeout: 30 * time.Second}

// CreateTicket opens t.
func CreateTicket(ctx context.Context, c Config, t Ticket) (Created, error) {
	if !c.Ready() {
		return Created{}, fmt.Errorf("the help desk is not configured (migration.support url, token, department_id, status_id, priority_id)")
	}
	// A ticket without its tag is better than no ticket: the tag is looked
	// up first, and a problem with it becomes a warning.
	warning := ""
	tagID := 0
	if c.Tag != "" && c.Tag != "-" {
		var err error
		if tagID, err = findOrCreateTag(ctx, c, c.Tag); err != nil {
			warning = fmt.Sprintf("tag %q not set: %v", c.Tag, err)
		}
	}
	form := url.Values{
		"user_email":           {t.UserEmail},
		"department":           {strconv.Itoa(c.DepartmentID)},
		"status":               {strconv.Itoa(c.StatusID)},
		"priority":             {strconv.Itoa(c.PriorityID)},
		"subject":              {t.Subject},
		"text":                 {TextHTML(t.Text)},
		"send_user_email":      {"0"},
		"send_operators_email": {"0"},
	}
	if t.UserName != "" {
		form.Set("user_firstname", t.UserName)
	}
	if c.BrandID > 0 {
		form.Set("brand", strconv.Itoa(c.BrandID))
	}
	if tagID > 0 {
		form.Set("tag[]", strconv.Itoa(tagID))
	}
	status, body, err := call(ctx, c, http.MethodPost, "/api/ticket/ticket", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return Created{}, err
	}

	var out struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			ID     int             `json:"id"`
			Number json.RawMessage `json:"number"`
		} `json:"data"`
	}
	jsonErr := json.Unmarshal(body, &out)
	if status < 200 || status > 299 || jsonErr != nil || out.Status != "success" || out.Data.ID == 0 {
		return Created{}, apiError(status, out.Message, body)
	}
	// The number is a string in the documentation; a bare number is taken too.
	number := strings.Trim(string(out.Data.Number), `"`)
	if number == "" || number == "null" {
		number = strconv.Itoa(out.Data.ID)
	}
	return Created{ID: out.Data.ID, Number: number, Warning: warning}, nil
}

// call sends one request to the help desk and returns the status and body.
func call(ctx context.Context, c Config, method, path, contentType string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	// SupportPal: the token is the user name, the password is ignored.
	req.SetBasicAuth(c.Token, "X")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	// support.xenius.be leaves requests from "Go-http-client" unanswered
	// (they time out), so the tool names itself.
	req.Header.Set("User-Agent", "cpmigrate")
	res, err := client.Do(req)
	if err != nil {
		// A *url.Error carries the URL, never the token (that is a header).
		return 0, nil, fmt.Errorf("help desk: %w", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, b, nil
}

func apiError(status int, message string, body []byte) error {
	if message == "" {
		message = strings.TrimSpace(string(body))
		if len(message) > 200 {
			message = message[:200] + "…"
		}
	}
	return fmt.Errorf("help desk: HTTP %d: %s", status, message)
}

// findOrCreateTag returns the id of the ticket tag called name, creating
// the tag when the help desk has none by that name. The tag list has no
// search, so it is read page by page.
func findOrCreateTag(ctx context.Context, c Config, name string) (int, error) {
	type tag struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	const page = 100
	for start := 0; start < 5000; start += page {
		status, body, err := call(ctx, c, http.MethodGet, fmt.Sprintf("/api/ticket/tag?start=%d&limit=%d", start, page), "", nil)
		if err != nil {
			return 0, err
		}
		var out struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Data    []tag  `json:"data"`
		}
		if jsonErr := json.Unmarshal(body, &out); status != http.StatusOK || jsonErr != nil || out.Status != "success" {
			return 0, apiError(status, out.Message, body)
		}
		for _, t := range out.Data {
			if strings.EqualFold(t.Name, name) {
				return t.ID, nil
			}
		}
		if len(out.Data) < page {
			break
		}
	}
	payload, _ := json.Marshal(map[string]string{"name": name})
	status, body, err := call(ctx, c, http.MethodPost, "/api/ticket/tag", "application/json", payload)
	if err != nil {
		return 0, err
	}
	var out struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    tag    `json:"data"`
	}
	if jsonErr := json.Unmarshal(body, &out); status < 200 || status > 299 || jsonErr != nil || out.Status != "success" || out.Data.ID == 0 {
		return 0, apiError(status, out.Message, body)
	}
	return out.Data.ID, nil
}

// TextHTML turns plain text into the HTML SupportPal shows a ticket
// message as: sent as it is, the line breaks are lost and the message
// becomes one block. Blank lines separate paragraphs, a single line break
// stays a line break.
func TextHTML(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var b strings.Builder
	for _, para := range strings.Split(text, "\n\n") {
		para = strings.Trim(para, "\n")
		if strings.TrimSpace(para) == "" {
			continue
		}
		b.WriteString("<p>")
		b.WriteString(strings.ReplaceAll(html.EscapeString(para), "\n", "<br>\n"))
		b.WriteString("</p>\n")
	}
	return b.String()
}
