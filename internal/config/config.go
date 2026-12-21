// Package config reads the JSON config file. It shares the cp4/db/filter
// sections with the other Xenius → CP4 migration tools, and adds a
// "migration" section for this one.
package config

import (
	"encoding/json"
	"fmt"
	netmail "net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/xenius/cpanel-migration/internal/aifix"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/supportpal"
)

type Config struct {
	CP4        CP4 `json:"cp4"`
	CP4Staging CP4 `json:"cp4staging"` // used instead of cp4 with -cp4 staging
	DB         DB  `json:"db"`
	DBStaging  DB  `json:"dbstaging"` // used instead of db with -db staging
	Filter     struct {
		EmailLike    string   `json:"email_like"`
		EmailDomains []string `json:"email_domains"`
		// ExcludePackageIDs keeps accounts with these legacy hosting
		// packages (tblsharedhosting.package_id) out of the migration. The
		// discovery query must return the column package_id.
		ExcludePackageIDs []int `json:"exclude_package_ids"`
	} `json:"filter"`
	Migration Migration `json:"migration"`

	// dir is the directory of the config file; relative paths in it are
	// resolved against it.
	dir string
}

// CP4 is a CP4 API endpoint and its token.
type CP4 struct {
	APIURL string `json:"api_url"`
	Token  string `json:"token"`
}

// UseCP4 picks the CP4 section: "" or "cp4" for cp4, "staging" or
// "cp4staging" for cp4staging.
func (c *Config) UseCP4(which string) error {
	switch which {
	case "", "cp4":
	case "staging", "cp4staging":
		c.CP4 = c.CP4Staging
	default:
		return fmt.Errorf("-cp4 must be cp4 or staging, not %q", which)
	}
	c.CP4.APIURL = strings.TrimRight(c.CP4.APIURL, "/")
	if c.CP4.APIURL == "" {
		return fmt.Errorf("the chosen cp4 section has no api_url")
	}
	return nil
}

// DB is a MySQL connection.
type DB struct {
	Host     string `json:"host"`   // host[:port]; ignored when socket is set
	Socket   string `json:"socket"` // e.g. /tmp/mysql.sock
	User     string `json:"user"`
	Password string `json:"password"`
	Name     string `json:"name"`
	// DefaultsFile is a MySQL option file (e.g. ~/.my.cnf) whose [client]
	// user and password fill in what is empty above, so the password need
	// not be copied into this file.
	DefaultsFile string `json:"defaults_file"`
}

// UseDB picks the database section: "" or "db" for db, "staging" or
// "dbstaging" for dbstaging. Call before anything opens the database.
func (c *Config) UseDB(which string) error {
	switch which {
	case "", "db":
	case "staging", "dbstaging":
		c.DB = c.DBStaging
	default:
		return fmt.Errorf("-db must be db or staging, not %q", which)
	}
	if c.DB.Name == "" {
		c.DB.Name = "xenius"
	}
	if c.DB.Host == "" && c.DB.Socket == "" {
		c.DB.Socket = "/tmp/mysql.sock"
	}
	return c.DB.readDefaultsFile()
}

// readDefaultsFile fills an empty user and password from the [client]
// section of DefaultsFile.
func (d *DB) readDefaultsFile() error {
	if d.DefaultsFile == "" {
		return nil
	}
	p := d.DefaultsFile
	if strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, p[2:])
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("db defaults_file: %w", err)
	}
	section := ""
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.Trim(line, "[] "))
			continue
		}
		if section != "client" && section != "mysql" && section != "mariadb" && section != "client-mariadb" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		switch k {
		case "user":
			if d.User == "" {
				d.User = v
			}
		case "password":
			if d.Password == "" {
				d.Password = v
			}
		}
	}
	return nil
}

// Migration holds the settings of this tool.
type Migration struct {
	// DryRun stops every write outside the migration_jobs table: no CP4
	// project, no transfer, no DNS change. Discovery and the nameserver
	// audit still run. On by default.
	DryRun *bool `json:"dry_run"`
	// AutoDNS lets the worker change A/AAAA records for domains on Xenius
	// nameservers. Off by default: verified jobs then wait in VERIFIED.
	AutoDNS bool `json:"auto_dns"`
	// AutoMigratedMail: mail the customer by itself when an account's
	// migration completes with its DNS on CP4 (DNS_UPDATED). Off: an
	// operator sends that mail from the dashboard. The dashboard's switch
	// is stored and wins over this.
	AutoMigratedMail bool `json:"auto_migrated_mail"`
	// Recipients sends a client's customer mails (DNS instructions, the
	// help desk ticket, "migration finished") to another address than the
	// one on the legacy platform: legacy client id → address. Discovery
	// applies it, so it takes effect at the next discovery run.
	Recipients map[int]string `json:"recipients"`
	// CustomerPanelURL is where customers manage their hosting, linked in
	// the "migration finished" mail (default https://my.xenius.be; "-" for
	// no link).
	CustomerPanelURL string `json:"customer_panel_url"`

	Concurrency int `json:"concurrency"` // jobs worked on at once (default 2)
	// NewSiteEveryMinutes: at most one new CP4 project per this many
	// minutes. CP4 gives every new website a preview address under
	// xeniuscloud.be with its own Let's Encrypt certificate, and Let's
	// Encrypt issues 50 per registered domain per 7 days, refilled at one
	// per 202 minutes. Default 202; -1 turns the limit off.
	NewSiteEveryMinutes int    `json:"new_site_every_minutes"`
	Listen              string `json:"listen"` // dashboard address (default 127.0.0.1:8080)
	BasicAuth           struct {
		User     string `json:"user"`
		Password string `json:"password"`
	} `json:"basic_auth"`
	CP4PanelURL string `json:"cp4_panel_url"` // for project links in the dashboard
	StateDir    string `json:"state_dir"`     // known_hosts, staging dirs (default "state")

	// PackageType finds the shared custom package to build projects from
	// (default "cosmos"); PackageID overrides the lookup.
	PackageType string `json:"package_type"`
	// OrganisationRole is the CP4 role an organisation needs before a
	// project can be built from the package (default "KMO": cosmos is a
	// KMO package). PROVISION adds it to an organisation that lacks it;
	// "-" turns that off.
	OrganisationRole string `json:"organisation_role"`
	PackageID        int    `json:"package_id"`

	XeniusNameservers []string `json:"xenius_nameservers"`
	// XeniusNSMin: a domain counts as on Xenius nameservers (DNS updated in
	// CP4, no mail to the customer) when at least this many of its
	// nameservers are in XeniusNameservers, or all of them if it has fewer.
	// Default 2.
	XeniusNSMin int `json:"xenius_ns_min"`
	// CPanelNameservers are the cPanel servers' DNS cluster (default
	// ns2.hostedby.be, ns3.hostedby.eu, ns4.hostedby.eu). It serves the
	// zones of the cPanel servers, not CP4's: a mail domain delegated to it
	// is switched in its zone on the account's cPanel server.
	CPanelNameservers []string `json:"cpanel_nameservers"`
	// BillNewMailboxes leaves the mailboxes the mail migration creates at
	// CP4's list price. Off (the default), each new mailbox's line in its
	// mailgroup's billable item gets price 0 right after it is created.
	// Mailboxes made before are never changed.
	BillNewMailboxes bool `json:"bill_new_mailboxes"`
	// Resolvers are queried for NS records (default 1.1.1.1:53, 8.8.8.8:53).
	Resolvers []string `json:"resolvers"`
	// DNSWatchInterval is how often the accounts that wait for the customer
	// to change DNS are looked at (default "10m"; "-" turns the watch off).
	// One whose domains now point at CP4 gets its certificate and is
	// completed.
	DNSWatchInterval string `json:"dns_watch_interval"`
	DNSTTL           int    `json:"dns_ttl"` // TTL suggested to customers who change DNS themselves (default 300); CP4 records take the zone's TTL

	VerifyThreshold float64 `json:"verify_threshold"` // default 0.95
	VerifyTimeout   string  `json:"verify_timeout"`   // default "30s"
	// VerifyPages internal pages (linked from the homepage) are compared
	// besides the homepage; -1 for the homepage only. Default 8.
	VerifyPages int `json:"verify_pages"`
	// VerifyAssets of the site's own images, CSS and JS are checked on the
	// target; -1 for none. Default 40.
	VerifyAssets int `json:"verify_assets"`
	// VerifyVisualPages pages (the homepage first) are rendered in headless
	// Chrome on both servers and the screenshots compared; -1 to turn the
	// visual check off. Default 3.
	VerifyVisualPages int `json:"verify_visual_pages"`
	// VerifyVisualThreshold is the share of the screen that must look the
	// same (default 0.90).
	VerifyVisualThreshold float64 `json:"verify_visual_threshold"`
	// HomeExcludes are rsync patterns, relative to the home, left out when
	// an account's home is copied (default DefaultHomeExcludes: mail,
	// logs, cPanel's own files, trash and backups). CP4's own files in the
	// target home are always kept.
	HomeExcludes []string `json:"home_excludes"`
	// ChromePath is the Chrome/Chromium binary for the visual check
	// (default: found in the usual places; "off" to turn the check off).
	ChromePath string `json:"chrome_path"`

	// TargetSSH is how the worker logs in on CP4 web servers: a key pair
	// whose public half is registered in CP4 as SSHKeyID. The key is linked
	// to each new PHP component.
	TargetSSH struct {
		PrivateKey string `json:"private_key"`
		SSHKeyID   int    `json:"sshkey_id"`
	} `json:"target_ssh"`

	// CPanelServers are the legacy servers, by the name the discovery query
	// returns as source_server. With an empty source_server every server is
	// probed for the account.
	CPanelServers map[string]SSHHost `json:"cpanel_servers"`

	// SMTP is the account customer mails (DNS instructions) go out through.
	SMTP mail.Config `json:"smtp"`

	// Support is the SupportPal help desk: a ticket is opened in the
	// customer's name with every DNS instructions mail. Off while empty.
	Support supportpal.Config `json:"support"`

	// AI is the repair that Claude attempts after a failed verification:
	// it reads the failing copy on CP4 and repairs what the move broke
	// (see internal/aifix). Off without an api_key.
	AI aifix.Config `json:"ai"`

	// MailTarget is how mail is copied to the mail servers CP4 put the
	// mailboxes on (the mailgroup's mailboxSystem). The copy runs on the
	// cPanel server and logs in on the mail server with a key kept on the
	// cPanel servers, whose public half the CP4 mail servers accept.
	MailTarget MailTarget `json:"mail_target"`

	// MailDNS are the records a mail domain gets when its mail moves to
	// CP4, and the settings customers are told to use.
	MailDNS MailDNS `json:"mail_dns"`
	// MailProxy keeps mail apps set up with mail.<domain> working after
	// the mail move (see MailProxy).
	MailProxy MailProxy `json:"mail_proxy"`

	Discovery struct {
		// Query lists the accounts to migrate. It must return the columns
		// hosting_id, domain, client_id, cpanel_user, source_server,
		// cp4_organisation_id, client_name, client_email; client_language
		// ("NL", "FR", "EN") is optional, and package_id is needed only
		// with filter.exclude_package_ids.
		Query string `json:"query"`
	} `json:"discovery"`
}

// SSHHost is a server reached over SSH.
type SSHHost struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	PrivateKey string `json:"private_key"`
	// Sudo runs every command (and rsync) through `sudo -n -H`, for a login
	// that is not root but has passwordless sudo.
	Sudo bool `json:"sudo"`
}

// DefaultDiscoveryQuery reads active shared hosting accounts and the CP4
// organisation each client was imported as. Clients that were never imported
// come back with cp4_organisation_id 0 and are recorded as MISSING_CP4_ORG.
const DefaultDiscoveryQuery = `
SELECT h.id                                        AS hosting_id,
       LOWER(TRIM(h.domain))                       AS domain,
       h.client_id                                 AS client_id,
       h.accountname                               AS cpanel_user,
       COALESCE(SUBSTRING_INDEX(s.hostname, '.', 1), '') AS source_server, -- web2.hostedby.eu → web2
       COALESCE(m.level27_organisation_id, 0)      AS cp4_organisation_id,
       TRIM(CONCAT_WS(' ', NULLIF(ct.company, ''), NULLIF(CONCAT_WS(' ', ct.first_name, ct.last_name), ''))) AS client_name,
       COALESCE(c.email, '')                       AS client_email,
       COALESCE(ct.lang, '')                       AS client_language,
       h.package_id                                AS package_id
FROM tblsharedhosting h
JOIN tblclients c ON c.id = h.client_id
LEFT JOIN tblcontacts ct ON ct.id = COALESCE(c.contact_id,
       (SELECT MIN(x.id) FROM tblcontacts x WHERE x.client_id = c.id))
LEFT JOIN xenius_level27_clientid m ON m.xenius_client_id = h.client_id
LEFT JOIN tblhostingservers s ON s.id = h.server
WHERE h.status = 'ACTIVE'`

// Load reads a config file and fills in defaults.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, _ := filepath.Abs(path)
	c.dir = filepath.Dir(abs)

	c.CP4.APIURL = strings.TrimRight(c.CP4.APIURL, "/")
	if c.CP4.APIURL == "" {
		return nil, fmt.Errorf("%s: cp4.api_url is required", path)
	}
	if c.DB.Name == "" {
		c.DB.Name = "xenius"
	}
	if c.DB.Host == "" && c.DB.Socket == "" {
		c.DB.Socket = "/tmp/mysql.sock"
	}

	m := &c.Migration
	for id, addr := range m.Recipients {
		a, err := netmail.ParseAddress(strings.TrimSpace(addr))
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: migration.recipients: %q for client %d is not an e-mail address", path, addr, id)
		}
		m.Recipients[id] = a.Address
	}
	if m.Support.Tag == "" {
		m.Support.Tag = "dns-update-cpanel-migration"
	}
	if m.DryRun == nil {
		t := true
		m.DryRun = &t
	}
	if m.Concurrency <= 0 {
		m.Concurrency = 2
	}
	if m.NewSiteEveryMinutes == 0 {
		m.NewSiteEveryMinutes = 202
	}
	if m.Listen == "" {
		m.Listen = "127.0.0.1:8080"
	}
	if m.StateDir == "" {
		m.StateDir = "state"
	}
	m.StateDir = c.Path(m.StateDir)
	if m.PackageType == "" {
		m.PackageType = "cosmos"
	}
	switch m.CustomerPanelURL {
	case "":
		m.CustomerPanelURL = "https://my.xenius.be"
	case "-":
		m.CustomerPanelURL = ""
	}
	switch m.OrganisationRole {
	case "":
		m.OrganisationRole = "KMO"
	case "-":
		m.OrganisationRole = ""
	}
	if len(m.CPanelNameservers) == 0 {
		m.CPanelNameservers = []string{"ns2.hostedby.be", "ns3.hostedby.eu", "ns4.hostedby.eu"}
	}
	for i, ns := range m.CPanelNameservers {
		m.CPanelNameservers[i] = NormalizeHost(ns)
	}
	if len(m.Resolvers) == 0 {
		m.Resolvers = []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	if m.DNSTTL <= 0 {
		m.DNSTTL = 300
	}
	m.AI.Defaults()
	if m.VerifyThreshold <= 0 {
		m.VerifyThreshold = 0.95
	}
	if m.VerifyPages == 0 {
		m.VerifyPages = 8
	}
	if m.VerifyAssets == 0 {
		m.VerifyAssets = 40
	}
	if len(m.HomeExcludes) == 0 {
		m.HomeExcludes = DefaultHomeExcludes
	}
	if m.VerifyVisualPages == 0 {
		m.VerifyVisualPages = 3
	}
	if m.VerifyVisualThreshold <= 0 {
		m.VerifyVisualThreshold = 0.90
	}
	if m.Discovery.Query == "" {
		m.Discovery.Query = DefaultDiscoveryQuery
	}
	if m.XeniusNSMin <= 0 {
		m.XeniusNSMin = 2
	}
	for i, ns := range m.XeniusNameservers {
		m.XeniusNameservers[i] = NormalizeHost(ns)
	}
	if m.TargetSSH.PrivateKey != "" {
		m.TargetSSH.PrivateKey = c.Path(m.TargetSSH.PrivateKey)
	}
	if len(m.MailDNS.MX) == 0 {
		m.MailDNS.MX = []MXHost{{"smtp1.xenius.be", 10}, {"smtp2.xenius.be", 20}}
	}
	for i, mx := range m.MailDNS.MX {
		m.MailDNS.MX[i].Host = NormalizeHost(mx.Host)
	}
	if m.MailDNS.SPFInclude == "" {
		m.MailDNS.SPFInclude = "_spf.xenius.be"
	}
	if m.MailDNS.Autodiscover == "" {
		m.MailDNS.Autodiscover = "autodiscover.level27.eu"
	}
	if m.MailDNS.ClientHost == "" {
		m.MailDNS.ClientHost = "mail.xenius.be"
	}
	if m.MailDNS.WebmailURL == "" {
		m.MailDNS.WebmailURL = "https://webmail.xenius.be"
	}
	if m.MailProxy.APIURL == "" {
		m.MailProxy.APIURL = "https://mailproxy1.xenius.be/api/v1"
	}
	if m.MailProxy.Host == "" {
		m.MailProxy.Host = "mailproxy.xenius.be"
	}
	m.MailProxy.Host = NormalizeHost(m.MailProxy.Host)
	if m.MailTarget.User == "" {
		m.MailTarget.User = "root"
	}
	if m.MailTarget.Port == 0 {
		m.MailTarget.Port = 22
	}
	if m.MailTarget.Path == "" {
		m.MailTarget.Path = "/data/vmail/{username}"
	}
	if m.MailTarget.PrivateKey == "" {
		m.MailTarget.PrivateKey = "/root/.ssh/cpmigrate_mail"
	}
	switch m.MailTarget.Owner {
	case "":
		m.MailTarget.Owner = "virtualmail:virtualmail"
	case "-":
		m.MailTarget.Owner = ""
	}
	switch m.MailTarget.JumpHost {
	case "":
		m.MailTarget.JumpHost = "mail.level27.eu"
	case "-":
		m.MailTarget.JumpHost = ""
	}
	m.MailTarget.JumpHost = NormalizeHost(m.MailTarget.JumpHost)
	if m.MailTarget.JumpUser == "" {
		m.MailTarget.JumpUser = m.MailTarget.User
	}
	if m.MailTarget.JumpPort == 0 {
		m.MailTarget.JumpPort = 22
	}
	if !strings.HasPrefix(m.MailTarget.PrivateKey, "/") {
		return nil, fmt.Errorf("migration.mail_target.private_key must be an absolute path on the cPanel servers")
	}
	if !strings.HasPrefix(m.MailTarget.Path, "/") || !strings.Contains(m.MailTarget.Path, "{username}") || strings.Contains(m.MailTarget.Path, "..") {
		return nil, fmt.Errorf("migration.mail_target.path must be an absolute path with {username} in it")
	}
	if o := m.MailTarget.Owner; o != "" && !validOwner.MatchString(o) {
		return nil, fmt.Errorf("migration.mail_target.owner must be user or user:group")
	}
	for name, h := range m.CPanelServers {
		if h.Port == 0 {
			h.Port = 22
		}
		if h.User == "" {
			h.User = "root"
		}
		if h.PrivateKey != "" {
			h.PrivateKey = c.Path(h.PrivateKey)
		}
		m.CPanelServers[name] = h
	}
	return &c, nil
}

// MailTarget is the login on the mail servers and where mail goes there.
type MailTarget struct {
	User string `json:"user"` // default root
	Port int    `json:"port"` // default 22
	// PrivateKey is the key's path ON THE cPANEL SERVERS (the copy runs
	// there), default /root/.ssh/cpmigrate_mail. Its public half goes on
	// the CP4 mail servers, for User.
	PrivateKey string `json:"private_key"`
	// Sudo runs rsync's receiving side through sudo -n (for a User that is
	// not root).
	Sudo bool `json:"sudo"`
	// Path is a mailbox's Maildir on the mail server; {username} is the
	// mailbox's CP4 login (mbXXXXX). Default /data/vmail/{username}.
	Path string `json:"path"`
	// Owner is "user:group" the copied files get (rsync --chown): the user
	// Dovecot runs as on the CP4 mail servers. Default
	// virtualmail:virtualmail; "-" leaves them to User.
	Owner string `json:"owner"`
	// BWLimitKBps caps each copy's bandwidth in KB/s; 0 is no cap.
	BWLimitKBps int `json:"bwlimit_kbps"`
	// JumpHost is the public host the connection to the mail servers goes
	// through: they are on Level27's private network. Default
	// mail.level27.eu; "-" connects directly. The same key logs in on it,
	// as JumpUser (default User), on JumpPort (default 22).
	JumpHost string `json:"jump_host"`
	JumpUser string `json:"jump_user"`
	JumpPort int    `json:"jump_port"`
}

// MailDNS are the DNS records and client settings of the CP4 mail platform.
type MailDNS struct {
	// MX are the mail servers, best first. Default smtp1.xenius.be (10)
	// and smtp2.xenius.be (20).
	MX []MXHost `json:"mx"`
	// SPFInclude goes into the domain's SPF record (default _spf.xenius.be).
	SPFInclude string `json:"spf_include"`
	// Autodiscover is the target of the _autodiscover._tcp SRV and the
	// autoconfig CNAME (default autodiscover.level27.eu).
	Autodiscover string `json:"autodiscover"`
	// ClientHost is the IMAP/SMTP server mail apps use (default
	// mail.xenius.be); mail., imap., smtp. and pop. of a domain become a
	// CNAME to it.
	ClientHost string `json:"client_host"`
	// WebmailURL is shown to customers (default https://webmail.xenius.be).
	WebmailURL string `json:"webmail_url"`
	// SwitchGap is the least time between the switches of two accounts
	// (default "2m"). The next switch also waits until the Xenius
	// nameservers serve the new MX of the switches before it.
	SwitchGap string `json:"switch_gap"`
}

// Gap is SwitchGap as a duration: 2 minutes when unset or invalid, none
// for "0".
func (m MailDNS) Gap() time.Duration {
	if m.SwitchGap == "" {
		return 2 * time.Minute
	}
	d, err := time.ParseDuration(m.SwitchGap)
	if err != nil || d < 0 {
		return 2 * time.Minute
	}
	return d
}

// MailProxy is Xenius' mail proxy: it answers for mail.<domain> with a
// certificate of that name and passes IMAP, POP3 and SMTP on to the new
// mail servers, so mail apps set up with mail.<domain> keep working after
// the move. At a domain's switch mail.<domain> becomes a CNAME to Host and
// is provisioned through the API. Without a token it is not used:
// mail.<domain> then becomes a CNAME to MailDNS.ClientHost.
type MailProxy struct {
	// APIURL is the provisioning API (default
	// https://mailproxy1.xenius.be/api/v1). It only accepts calls from
	// allowlisted addresses.
	APIURL string `json:"api_url"`
	// Token is the API's bearer token: a secret, like the CP4 token.
	Token string `json:"token"`
	// Host is what mail.<domain> points at (default mailproxy.xenius.be).
	Host string `json:"host"`
}

// Enabled reports whether the proxy is used.
func (p MailProxy) Enabled() bool { return p.Token != "" && p.Host != "" && p.APIURL != "" }

// MXHost is one MX target.
type MXHost struct {
	Host     string `json:"host"`
	Priority int    `json:"priority"`
}

// MailboxPath is the Maildir of a mailbox with this CP4 login.
func (m MailTarget) MailboxPath(username string) string {
	return strings.ReplaceAll(m.Path, "{username}", username)
}

// IsDryRun reports whether writes are off.
func (c *Config) IsDryRun() bool { return *c.Migration.DryRun }

var validOwner = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}(:[a-z_][a-z0-9_-]{0,31})?$`)

// DefaultHomeExcludes leave out of the home copy what is not the website:
// mail and its settings, logs, cPanel/CloudLinux/Imunify state, trash,
// caches and backups.
var DefaultHomeExcludes = []string{
	"/mail/", "/etc/", "/logs/", "/access-logs", "/tmp/", "/.trash/", "/www",
	"/.cpanel/", "/.cagefs/", "/.cl.selector/", "/.spamassassin*", "/.cphorde/", "/.caldav/",
	"/.autorespond/", "/.contactemail", "/.lastlogin", "/.pyzor/", "/.razor/", "/.sqmailattach/",
	"/.sqmaildata/", "/.subaccounts/", "/.cpaddons/", "/.imunify*", "/.myimunify_id", "/.koality/",
	"/.pki/", "/.appdata/", "/.ssh/", "/ssl/", "/public_ftp/",
	"/.bash_logout", "/.bash_profile", "/.bashrc", "/.zshrc", "/.bash_history",
	"/cpbackup-exclude.conf", "/backup-*.tar.gz", "/softaculous_backups/", "/application_backups/",
	"/wordpress-backups/", "/.wp-toolkit/", "/.wp-toolkit-identifier", "/lscache/", "/cache/",
	"/.cache/", "/.wp-cli/cache/",
	"error_log", ".well-known/acme-challenge/", "/public_html/cgi-bin/",
}

// CP4HomeKeep are the files CP4 keeps in a website's home: never deleted or
// overwritten by the copy.
var CP4HomeKeep = []string{
	"/.ssh/", "/.bashrc", "/.bashrc.d/", "/.bash_profile", "/.bin/", "/.cache/", "/.component_name",
	"/.project_name", "/filegator_private/", "/logs/", "/sessions/", "/varnish/",
}

// ScreensDir is where the visual check keeps a job's screenshots.
func (c *Config) ScreensDir(jobID int) string {
	return filepath.Join(c.Migration.StateDir, "screens", strconv.Itoa(jobID))
}

// DNSWatchInterval is the pause between two rounds of the DNS watch; 0
// when it is turned off.
func (c *Config) DNSWatchInterval() time.Duration {
	v := strings.TrimSpace(c.Migration.DNSWatchInterval)
	if v == "-" {
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil && d >= time.Minute {
		return d
	}
	return 10 * time.Minute
}

// VerifyTimeout is the HTTP timeout for fetching a site.
func (c *Config) VerifyTimeout() time.Duration {
	if d, err := time.ParseDuration(c.Migration.VerifyTimeout); err == nil && d > 0 {
		return d
	}
	return 30 * time.Second
}

// Path resolves p against the config file's directory.
func (c *Config) Path(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.dir, p)
}

// DSN is the go-sql-driver connection string.
func (c *Config) DSN() string {
	m := mysql.NewConfig()
	m.User, m.Passwd, m.DBName = c.DB.User, c.DB.Password, c.DB.Name
	if c.DB.Socket != "" {
		m.Net, m.Addr = "unix", c.DB.Socket
	} else {
		m.Net, m.Addr = "tcp", c.DB.Host
	}
	m.ParseTime = true
	// The session runs in UTC, so NOW() and CURRENT_TIMESTAMP write UTC
	// and the driver reads it back as UTC, whatever zone the database
	// server is in. (Read as UTC from a server writing CET, every time was
	// an hour off.)
	m.Loc = time.UTC
	m.Params = map[string]string{"charset": "utf8mb4", "time_zone": "'+00:00'"}
	return m.FormatDSN()
}

// NormalizeHost lower-cases a hostname and drops a trailing dot.
func NormalizeHost(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
}

// ClientEmail is where a client's customer mails go: the address from
// migration.recipients when the client has one, else the legacy platform's.
func (c *Config) ClientEmail(clientID int, legacy string) string {
	if to := c.Migration.Recipients[clientID]; to != "" {
		return to
	}
	return legacy
}
