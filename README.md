# cpanel-migration

Moves active shared hosting accounts from the legacy cPanel servers to CP4:
one Cosmos project per account, files and databases copied, the copy compared
with the live site, and DNS moved when Xenius serves it.

One Go binary (`cpmigrate`) holds the worker, the JSON API and the React
dashboard (`web/`, embedded at build time). State lives in the `xenius`
database, in `migration_jobs` and `migration_job_events`, which are created on
first start.

```
make build            # web/ → web/dist, then bin/cpmigrate
make test             # go vet, go test, tsc
bin/cpmigrate -config config.json discover   # active accounts → migration_jobs
bin/cpmigrate -config config.json audit      # discover + read-only audit of every job
bin/cpmigrate -config config.json status
bin/cpmigrate -config config.json -db staging -cp4 staging audit   # same, against the dbstaging and cp4staging sections
bin/cpmigrate -config config.json serve      # dashboard on migration.listen + worker
```

## How a job runs

| Step | What it does | On failure |
| --- | --- | --- |
| discover | `tblsharedhosting` (status `ACTIVE`) joined with `xenius_level27_clientid`. A row per `hosting_id`, upserted, so re-running is safe. Narrowed by `filter.email_like` / `filter.email_domains`. Accounts whose legacy hosting package (`tblsharedhosting.package_id`) is in `filter.exclude_package_ids` are left out: one already on the list is removed if its migration has not started (and comes back when the id is taken out of the list), one that has started stays, with a warning in its log. | No CP4 organisation → `FAILED` / `MISSING_CP4_ORG`. Back to `PENDING` once the client is imported and discovery runs again. |
| PROVISION | Finds the account on a `cpanel_servers` entry (probes all if the query gives no server). Reads the docroot, databases and PHP version (`whmapi1`/`uapi`), and the rest of the account: every domain in `/etc/userdatadomains`, the crontab, FTP users, cPanel redirects, CloudLinux PHP options and extensions. Reuses a CP4 project of the same name in the organisation, or builds one from the shared Cosmos package (root task). **Billing:** the package line of the project's billable item is made to end on the account's `tblsharedhosting.expiration_date` (CP4 would otherwise start a year that ends, and is invoiced, the day the project is created); an account whose date is missing or in the past keeps CP4's date and gets a follow-up. Sets the PHP version and serves the main folder. **Domains:** names served from the main folder (the domain, parked domains, subdomains there) become URLs on the website (with `www.` for main, parked and addon domains); every other folder becomes a virtual host (`phplegacy`, same hosting user, `path` = the folder relative to the home, the website's PHP version) with its names. cPanel's hidden subdomain behind an addon is skipped. Sets database passwords, makes extra MySQL components for extra databases, and links the migration SSH key. **Organisation role:** before a new project is built, an organisation without the role the package needs (`migration.organisation_role`, default `KMO`) gets it added to its roles in CP4 — CP4 refuses the build otherwise ("Organisation doesn't have role KMO"). The dry-run audit only reports it. Set it to `-` to leave roles alone. | `FAILED`, retry from PROVISION |
| DATA | rsync of the **whole home** (`/home/<user>` → `/var/web/<cp4user>`) through local staging (`state/stage/<id>`). Mail, logs, cPanel/CloudLinux files, trash, caches and backups are left out (`home_excludes`, default in `internal/config`). CP4's own files in the target home (`.ssh`, `logs`, `sessions`, …) are kept. `mysqldump --single-transaction` streamed over SSH into each CP4 database (DEFINERs stripped). Rewrites DB settings in every site's `wp-config.php`, `.env` and Joomla `configuration.php` (up to 3 folders deep), keeping a `.pre-migration` copy. **cPanel leftovers:** `php_value`/`php_flag` lines and cPanel PHP handlers in `.htaccess` are commented out (a 500 on CP4) and their values written to that folder's `.user.ini`; `/home/<user>` paths become the CP4 home. CloudLinux PHP options go into each site's `.user.ini`; the largest `memory_limit` sets CP4's memory limit; extensions CP4 lacks are reported. **Cron jobs** are created in CP4 with paths and PHP binaries adapted; one CP4 refuses is reported. Clears caches. | `FAILED`, retry from DATA |
| VERIFY | Fetches `https://domain/` live, then again with the domain pinned to the CP4 server's IP. This covers the homepage and up to `verify_pages` (8) internal pages linked from it; login, admin, cart, checkout and file links are skipped. Every page that answers 200 on the source must answer 200 on the target, with no PHP or DB error. Pages are reduced to element structure and visible text (scripts, nonces, timestamps, `?ver=` and the demo host are masked), then scored with a difflib-style ratio; each page needs `verify_threshold` (95%). Up to `verify_assets` (40) of the site's own images, CSS and JS are then requested on the target; one that fails there but loads on the source fails the check (`VERIFY_ASSETS`). Last, headless Chrome renders the homepage and the next compared pages, up to `verify_visual_pages` (3), on both servers, at 1280×2000. The screenshots are compared in 16×16 cells, and each page must look `verify_visual_threshold` (90%) the same (`VERIFY_VISUAL`). The screenshots and a differences image are kept in `state/screens/<job id>/` and shown in the job's detail panel. Chrome is found automatically, or set `chrome_path`; `"off"` or `verify_visual_pages: -1` turns this check off. Without Chrome it is skipped with a warning. An account without a website is the exception to all of this: when the old server answers `/` with a directory listing that holds nothing but `cgi-bin/` and CP4 (which lists no directories) answers 403, that is a match and the job goes on to DNS. | `VERIFICATION_FAILED` with the per-page results in the log and the diff of the worst page. DNS is not touched. Operator retries or force-approves. |
| DNS | NS lookup through public resolvers. **Xenius NS** with `auto_dns` on: apex and `www` A/AAAA set in the CP4 zone (CP4 records carry no TTL of their own: the zone's TTL applies; `dns_ttl` is only the TTL suggested to customers) (CNAMEs left alone, old A/AAAA/CNAME/MX logged in the target), then the same for the account's other domains whose zone is on Xenius NS. **HTTPS:** right after the switch a Let's Encrypt certificate is requested in CP4 for the switched names (those that resolve to the CP4 server on the Xenius nameservers), and assigned to their URLs once issued, usually within a minute; until then the new server answers https with its own wildcard. A certificate that cannot be issued is a warning and a follow-up, not a failed job. **Mail stays on the cPanel server:** an MX that reached it through the website's name is pointed at `mail.<domain>` (an A record on the old server), and mail names (`mail`, `webmail`, `autodiscover`, …) that are a CNAME to the website become A records on the old server, before the web records move. → `DNS_UPDATED`. With `auto_dns` off → `VERIFIED`, waiting for an operator. **External NS** → `DNS_MANUAL_REQUIRED`, with copyable instructions (and the customer mail) listing every name still to switch. **DNS watch:** every `dns_watch_interval` (default `10m`, `-` to turn it off; not in dry run) these accounts are looked up through the public resolvers. A domain that now points at the CP4 server, and at nothing else, gets its Let's Encrypt certificate; when no domain is left the job becomes `DNS_UPDATED`. A domain that also still has another address (usually an AAAA on the old server) is reported as a follow-up instead. A domain behind a proxy such as Cloudflare never resolves to the CP4 server, so it is not noticed: use **DNS done** for those and request the certificate in CP4. | `FAILED`, retry from DNS |

**A website that is hosted elsewhere.** An account can be active on the cPanel server while its domain points at another host (the customer moved the site and kept the hosting). A domain counts as hosted elsewhere when it resolves, and neither it nor its `www` name resolves to the cPanel server's address or to the CP4 server. A domain behind a proxy or CDN (Cloudflare, Sucuri, Fastly, CloudFront, Akamai) is never counted: its address says nothing about the server behind it. For such a domain VERIFY compares the copy with the cPanel server itself (pages and screenshots pinned to its address) instead of with the foreign site, and the DNS step changes nothing and ends the job as `COMPLETED_NO_DNS` ("Done, DNS untouched") with a follow-up that says where the domain points. No mail goes to the customer. When another domain of the account is still on the cPanel server the job follows the usual DNS path, and only the domains that are hosted elsewhere are left alone.

**Diagnosis of a failed verification.** When VERIFY fails, the worker logs in on the CP4 server as the account (read-only) and reads what was logged while the check ran: the web server's error logs in `logs/` (one per website and virtual host), PHP's logs under `logs/app`, and `error_log` files PHP wrote next to the code. Equal messages are grouped, and known causes get a suggestion: a PHP version that is too new for the code (`mysql_*`, removed functions, parse errors), a missing PHP extension or loader (ionCube), database login, name or host not rewritten, hard-coded `/home/<user>` paths, `.htaccess` directives CP4 refuses, rewrite loops behind the proxy, memory and time limits, permissions, session paths, missing index files. With nothing in the logs the suggestion follows from what the comparison saw (HTTP 404, 403, 500, a redirect, a page that differs). The result is in the job log (`diagnosis:` and `suggestion:` lines) and under the job's error in the detail panel.

**Closing a job as failed.** An account that cannot be finished (the domain is not registered, the customer left, …) can be ended from its detail panel with **Finish and mark as failed**, with a reason. The job becomes `CLOSED_FAILED`: it keeps its log and the step it stopped in, counts as finished ("Hide finished" hides it) and is not retried, neither from the job nor by **Retry failed**. Nothing changes in CP4, on the servers or in DNS. **Reopen** makes it an ordinary `FAILED` job again. Possible from `PENDING`, `FAILED`, `VERIFICATION_FAILED`, `VERIFIED` and `DNS_MANUAL_REQUIRED`.

**Retry failed** (Servers tab) queues every `FAILED` job of the chosen server again, each from the step it failed in. Jobs without a CP4 organisation, failed verifications and closed jobs are left alone.

`dry_run` (on by default) runs only the read-only part: package and project
lookups, source inspection and the NS check. The job then goes back to
`PENDING` with its findings in the notes. Nothing is created and no DNS
changes.

A worker that stops mid-step puts the job back in the queue on its next start.
Every step can run again safely: the project is found by name, URLs and
databases are only added when missing, rsync is incremental, and the dump
drops and recreates its tables.

## Setup

1. Copy `config.example.json` to `config.json` (git-ignored) and fill in:
   - A database section (`db`, or `dbstaging` with `-db staging`) can take `"defaults_file": "~/.my.cnf"`. Its `[client]` user and password then fill in empty fields, so no password needs to be in this file.
   - `cp4` and `db`: as for the other migration tools. The existing `config.json` here already has these. Add the `migration` section.
   - `migration.target_ssh`: an ed25519 key pair. Register its public half in CP4 as an SSH key under a user of an organisation that may link it, then put that key's id in `sshkey_id`.
   - `migration.cpanel_servers`: SSH key access to each legacy server, as `root`, or as a user with passwordless sudo and `"sudo": true`. With sudo, every source command runs as `sudo -n -H sh -c '…'` and rsync uses `--rsync-path="sudo -n -H rsync"`.
   - `migration.xenius_nameservers`: the nameservers Xenius serves through CP4 (ns*.xenius, dns1.xenius.be, dns2.xenius.be, dns3.xenius.io and the legacy ns2.hostedby.be, ns3.hostedby.eu, ns4.hostedby.eu). A domain counts as Xenius' when at least `xenius_ns_min` (2) of its nameservers are in the list, or all of them if it has fewer. For those domains no DNS mail is offered: **Update DNS in CP4** (job panel, DNS tab) sets the apex and www records in the CP4 zone right away, whatever Auto DNS says, and refuses in dry run. Changes to this list are applied to the recorded nameservers of every account when `serve` starts.
   - `migration.discovery.query`: leave empty for the default (see `internal/config/config.go`). Override it if `tblsharedhosting` has a server column, and return it as `source_server` so servers aren't probed.
2. Rollout (Phase 4 of the plan):
   - **Week 1:** keep `dry_run: true`. Run `cpmigrate audit` to see how many accounts lack a CP4 organisation and how many are on external nameservers.
   - **Week 2:** set `dry_run: false` with `auto_dns: false`, and narrow `filter` to 5–10 internal accounts. Jobs stop in `VERIFIED` or `DNS_MANUAL_REQUIRED`, so check them by hand.
   - **Week 3:** set `auto_dns: true` and queue batches of 20–50 from the dashboard.
3. The job panel shows the account: each folder and the domains it serves (website or virtual host), cron jobs, PHP settings and redirects that came along, and **Follow up by hand**: what CP4 cannot take over (extra FTP users, missing PHP extensions, crons CP4 refused, domains whose DNS is elsewhere). A dry-run audit fills the same overview without changing anything.
4. Customer mails: for a domain on nameservers Xenius does not manage, **Email DNS instructions** (in the job panel and the DNS tab) sends the customer the A records to set. The mail uses the my.xenius.be layout (logo, brand shell) and is written in Dutch, French or English, defaulting to the contact's `tblcontacts.lang`. It goes out through `migration.smtp` (host, port 587/465, username, password, from, reply_to, bcc). With `redirect_to` set, every mail goes to that address instead, with the real recipient in the subject; remove it to mail customers. The last send is recorded per account and shown in the dashboard.
   - **Migration finished mail:** for an account that is `DNS_UPDATED`, **Email “migration finished”** (Migrated tab and job panel) tells the customer the site now runs on the new platform, that mail is unchanged, and links to the customer panel (`migration.customer_panel_url`, default `https://my.xenius.be`, `-` for no link). Same layout, languages and `redirect_to` behaviour as the DNS mail; no ticket is opened. With the **Auto mail** switch on (or `migration.auto_migrated_mail`; the switch is stored and wins) it goes out by itself, once per account, the moment a job reaches `DNS_UPDATED` — after an automatic cutover, **Update DNS in CP4**, **Mark DNS updated** or the DNS watch. Accounts already migrated when the switch is turned on are not mailed.
   - **Help desk ticket:** with `migration.support` filled in (`url` of the SupportPal help desk, an API `token` with read/write access, and the SupportPal ids `department_id`, `status_id`, `priority_id`; `brand_id` is optional), sending the mail first opens a ticket in the customer's name, with the mail's subject and text (sent as HTML paragraphs, which is how SupportPal shows a message). The ticket gets the tag `tag` (default `dns-update-cpanel-migration`, `-` for none), which is created in SupportPal when it does not exist; a tag that cannot be set is a warning in the job log, the ticket is opened all the same. SupportPal itself mails nobody about it. One ticket per account: sending the mail again does not open another, and the ticket number is shown in the job panel. If the help desk refuses the ticket, nothing is mailed. With `redirect_to` set, the ticket is opened for that address instead, marked `[TEST → …]`, and not recorded. Without `migration.support` only the mail goes out.
5. Serving beyond localhost requires `basic_auth`. Every POST must be `application/json`, which a cross-site form cannot send.

## Layout

```
cmd/cpmigrate        CLI: serve | discover | audit | status
internal/config      config file, default discovery query
internal/store       migration_jobs / migration_job_events
internal/discovery   legacy DB → jobs
internal/cp4         CP4 API: packages, root tasks, components, URLs, SSH keys, records
internal/source      cPanel account inspection, mysqldump command
internal/remote      ssh / rsync / ssh→ssh pipes (system binaries, keys only)
internal/rewrite     wp-config.php, .env, configuration.php
internal/verify      normalised HTML comparison + pinned fetch, screenshot comparison (headless Chrome)
internal/dnscheck    NS lookup and classification
internal/worker      queue, state machine, steps
internal/api         JSON API + embedded dashboard
web/                 React + TypeScript dashboard (Vite)
```

Checking the verifier against a real site: `VERIFY_LIVE_DOMAIN=example.com go test ./internal/verify -run Live -v`.
The screenshot check: `VISUAL_LIVE_DOMAIN=example.com [VISUAL_LIVE_TARGET_IP=…] go test ./internal/verify -run LiveVisual -v`.
