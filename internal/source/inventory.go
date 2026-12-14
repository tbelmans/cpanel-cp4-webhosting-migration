package source

// The rest of a cPanel account besides its main website: the other domains
// it serves and from which folders, cron jobs, FTP users, redirects and PHP
// settings. Read-only, as root.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/xenius/cpanel-migration/internal/remote"
)

// Domain is one name the account serves (/etc/userdatadomains).
type Domain struct {
	Name    string `json:"name"`
	Type    string `json:"type"`    // main, addon, parked, sub
	Link    string `json:"link"`    // addon: its hidden subdomain; parked/sub: the main domain
	Docroot string `json:"docroot"` // absolute, on the source server
	IP      string `json:"ip"`      // the address the server serves it on
}

// Cron is one crontab line.
type Cron struct {
	Schedule string `json:"schedule"` // five fields
	Command  string `json:"command"`
}

// Redirect is one redirect set up in cPanel (it lives in an .htaccess).
type Redirect struct {
	Domain      string `json:"domain"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Status      string `json:"status"`
}

// PHPOption is a php.ini value the customer changed in the CloudLinux PHP
// selector.
type PHPOption struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Inventory is everything read from the account besides the main site.
type Inventory struct {
	Home          string      `json:"home"` // /home/<user>
	Domains       []Domain    `json:"domains"`
	Crons         []Cron      `json:"crons"`
	CronSkipped   []string    `json:"cronSkipped"` // lines that cannot be a CP4 cron (@reboot, unparsable)
	FTPUsers      []string    `json:"ftpUsers"`    // extra FTP accounts
	Redirects     []Redirect  `json:"redirects"`
	PHPOptions    []PHPOption `json:"phpOptions"`
	PHPExtensions []string    `json:"phpExtensions"` // enabled in the selector; empty when not CloudLinux
	HomeSizeMB    int         `json:"homeSizeMb"`
}

// ReadInventory reads the account. Parts that cannot be read are left
// empty; only the domain list is required.
func ReadInventory(ctx context.Context, h remote.Host, user string) (*Inventory, error) {
	if !ValidAccount(user) {
		return nil, fmt.Errorf("invalid cPanel user %q", user)
	}
	inv := &Inventory{}
	out, err := h.Run(ctx, "getent passwd "+user+" | cut -d: -f6")
	if err != nil {
		return nil, fmt.Errorf("home of %s: %w", user, err)
	}
	inv.Home = path.Clean(strings.TrimSpace(out))
	if !strings.HasPrefix(inv.Home, "/home") || strings.ContainsAny(inv.Home, "'\"`$\\\n ") {
		return nil, fmt.Errorf("unexpected home directory %q", inv.Home)
	}

	out, err = h.Run(ctx, "cat /etc/userdatadomains")
	if err != nil {
		return nil, fmt.Errorf("read /etc/userdatadomains: %w", err)
	}
	inv.Domains = ParseUserDataDomains(out, user)

	if out, err := h.Run(ctx, "crontab -l -u "+user+" 2>/dev/null || true"); err == nil {
		inv.Crons, inv.CronSkipped = ParseCrontab(out)
	}
	if out, err := h.Run(ctx, "uapi --user="+user+" --output=json Ftp list_ftp"); err == nil {
		inv.FTPUsers = ParseFTP(out)
	}
	if out, err := h.Run(ctx, "uapi --user="+user+" --output=json Mime list_redirects"); err == nil {
		inv.Redirects = ParseRedirects(out)
	}
	if out, err := h.Run(ctx, "command -v selectorctl >/dev/null && selectorctl --print-options --user="+user+" 2>/dev/null || true"); err == nil {
		inv.PHPOptions = ParseSelectorOptions(out)
	}
	if out, err := h.Run(ctx, "command -v selectorctl >/dev/null && selectorctl --list-user-extensions --user="+user+" 2>/dev/null || true"); err == nil {
		inv.PHPExtensions = strings.Fields(out)
	}
	if out, err := h.Run(ctx, "du -sm "+remote.Quote(inv.Home)+" 2>/dev/null | cut -f1"); err == nil {
		inv.HomeSizeMB, _ = strconv.Atoi(strings.TrimSpace(out))
	}
	return inv, nil
}

// ParseUserDataDomains reads /etc/userdatadomains lines of one user:
//
//	ertbrand.be: witsand==root==addon==ertbrand.be.witsand.be==/home/witsand/ertbrand.be==…
func ParseUserDataDomains(out, user string) []Domain {
	var ds []Domain
	for _, line := range strings.Split(out, "\n") {
		name, rest, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		f := strings.Split(rest, "==")
		if len(f) < 5 || f[0] != user {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		if !ValidDomain(name) {
			continue
		}
		ip := ""
		if len(f) > 5 {
			if h, _, err := net.SplitHostPort(f[5]); err == nil && net.ParseIP(h) != nil {
				ip = h
			}
		}
		ds = append(ds, Domain{Name: name, Type: f[2], Link: strings.ToLower(f[3]), Docroot: path.Clean(f[4]), IP: ip})
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Name < ds[j].Name })
	return ds
}

var cronShortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var cronField = regexp.MustCompile(`^[0-9*/,\-A-Za-z]+$`)
var cronEnv = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*=`)

// ParseCrontab splits a crontab into jobs. Comments and variables (SHELL,
// MAILTO) are dropped; @reboot and lines that are not a schedule plus a
// command are returned as skipped.
func ParseCrontab(out string) (crons []Cron, skipped []string) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || cronEnv.MatchString(line) {
			continue
		}
		f := strings.Fields(line)
		if strings.HasPrefix(f[0], "@") {
			if s, ok := cronShortcuts[f[0]]; ok && len(f) > 1 {
				crons = append(crons, Cron{Schedule: s, Command: strings.TrimSpace(strings.TrimPrefix(line, f[0]))})
				continue
			}
			skipped = append(skipped, line)
			continue
		}
		if len(f) < 6 {
			skipped = append(skipped, line)
			continue
		}
		ok := true
		for _, x := range f[:5] {
			if !cronField.MatchString(x) {
				ok = false
			}
		}
		if !ok {
			skipped = append(skipped, line)
			continue
		}
		cmd := line
		for i := 0; i < 5; i++ {
			cmd = strings.TrimSpace(cmd[len(strings.Fields(cmd)[0]):])
		}
		crons = append(crons, Cron{Schedule: strings.Join(f[:5], " "), Command: cmd})
	}
	return crons, skipped
}

// ParseFTP returns the account's extra FTP users from `uapi Ftp list_ftp`
// (the main login, log access and anonymous FTP are cPanel's own).
func ParseFTP(out string) []string {
	var resp struct {
		Result struct {
			Data []struct {
				User string `json:"user"`
				Type string `json:"type"`
			} `json:"data"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return nil
	}
	var users []string
	for _, u := range resp.Result.Data {
		switch u.Type {
		case "main", "logaccess", "anonymous":
			continue
		}
		users = append(users, u.User)
	}
	return users
}

// ParseRedirects reads `uapi Mime list_redirects`.
func ParseRedirects(out string) []Redirect {
	var resp struct {
		Result struct {
			Data []struct {
				Domain      string `json:"urldomain"`
				Source      string `json:"sourceurl"`
				Destination string `json:"destination"`
				Status      string `json:"statuscode"`
			} `json:"data"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return nil
	}
	var rs []Redirect
	for _, r := range resp.Result.Data {
		rs = append(rs, Redirect{Domain: r.Domain, Source: r.Source, Destination: r.Destination, Status: r.Status})
	}
	return rs
}

// ParseSelectorOptions reads `selectorctl --print-options --user=…`:
// blocks of TITLE/DEFAULT/COMMENT/TYPE[/VALUE]. A VALUE line is a value
// the customer set; only those are returned.
func ParseSelectorOptions(out string) []PHPOption {
	var opts []PHPOption
	var title, value string
	var has bool
	flush := func() {
		if title != "" && has {
			opts = append(opts, PHPOption{Name: title, Value: value})
		}
		title, value, has = "", "", false
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "TITLE:"):
			flush()
			title = strings.TrimSpace(strings.TrimPrefix(line, "TITLE:"))
		case strings.HasPrefix(line, "VALUE:"):
			value, has = strings.TrimSpace(strings.TrimPrefix(line, "VALUE:")), true
		}
	}
	flush()
	return opts
}

// TemporaryDomain reports cPanel's temporary names (example.be.185-59-17-106.cpanel.site):
// they only exist on the cPanel server and have no place on CP4.
func TemporaryDomain(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".cpanel.site") || strings.HasSuffix(n, ".cpanel.site.")
}

// Site is one document root on CP4 and the names it serves.
type Site struct {
	Dir     string   `json:"dir"`     // relative to the home: "public_html", "ertbrand.be", "public_html/blog"
	Domains []string `json:"domains"` // without the www. names
	Main    bool     `json:"main"`    // the website's own component; the others are virtual hosts
}

// PlanSites groups the account's domains by document root. The main site is
// mainDocroot (the job's domain's); parked domains and anything else served
// from that folder become extra names on it. Every other folder becomes a
// virtual host. An addon's hidden subdomain (addon.main.tld, same folder) is
// left out: it is cPanel bookkeeping. Domains whose folder is outside the
// home are returned as skipped.
func PlanSites(domains []Domain, home, mainDomain, mainDocroot string) (sites []Site, skipped []string) {
	rel := func(docroot string) string {
		r := strings.TrimPrefix(path.Clean(docroot), path.Clean(home)+"/")
		if r == path.Clean(docroot) || r == "" || strings.HasPrefix(r, "..") || strings.ContainsAny(r, "'\"`$\\\n ") {
			return ""
		}
		return r
	}
	shadow := map[string]bool{}
	for _, d := range domains {
		if d.Type == "addon" && d.Link != "" {
			shadow[d.Link] = true
		}
	}
	mainDir := rel(mainDocroot)
	byDir := map[string]*Site{}
	var order []string
	add := func(dir, name string) {
		s, ok := byDir[dir]
		if !ok {
			s = &Site{Dir: dir, Main: dir == mainDir}
			byDir[dir] = s
			order = append(order, dir)
		}
		for _, n := range s.Domains {
			if n == name {
				return
			}
		}
		s.Domains = append(s.Domains, name)
	}
	if mainDir != "" {
		add(mainDir, strings.ToLower(mainDomain))
	}
	for _, d := range domains {
		if d.Name == strings.ToLower(mainDomain) || shadow[d.Name] || TemporaryDomain(d.Name) {
			continue
		}
		dir := rel(d.Docroot)
		if dir == "" {
			skipped = append(skipped, fmt.Sprintf("%s: document root %s is outside %s", d.Name, d.Docroot, home))
			continue
		}
		add(dir, d.Name)
	}
	for _, dir := range order {
		sites = append(sites, *byDir[dir])
	}
	// The main site first, then by folder.
	sort.SliceStable(sites, func(i, j int) bool {
		if sites[i].Main != sites[j].Main {
			return sites[i].Main
		}
		return sites[i].Dir < sites[j].Dir
	})
	return sites, skipped
}
