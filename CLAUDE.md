# CLAUDE.md

`cpmigrate`: one Go binary that moves active shared hosting accounts from the legacy cPanel servers to CP4. It holds the migration worker, a JSON API and a React dashboard (embedded at build time). `README.md` describes what each migration step does, the config keys and the rollout plan; read it before changing step behaviour.

## Commands

```
make build     # npm ci + vite build into web/dist, then go build -o bin/cpmigrate
make test      # go vet ./..., go test ./..., tsc --noEmit in web/
make dev       # go run ./cmd/cpmigrate -config config.json serve
cd web && npm run dev    # dashboard with hot reload, proxies /api to 127.0.0.1:8090

go test ./internal/verify -run TestName -v    # a single test
bin/cpmigrate -config config.json [-db staging] [-cp4 staging] serve|discover|audit|status
```

- `go build` embeds `web/dist` (`web/embed.go`), so it fails after `make clean` until the dashboard is built again. Rebuild the dashboard (`make build`) after any change in `web/src` that the binary should serve.
- The Vite proxy targets port 8090 (`web/vite.config.ts`). `migration.listen` must match it; `config.example.json` and the Makefile comment still say 8080.
- `go test ./...` needs no database or network. The live tests skip unless their variables are set: `VERIFY_LIVE_DOMAIN`, `VISUAL_LIVE_DOMAIN` (`internal/verify`) and `SOURCE_LIVE_HOST` plus the other `SOURCE_LIVE_*` (`internal/source`). They reach real servers, so run them only when asked.

## This tool acts on production

- `serve` with dry run off creates CP4 projects, copies customer data, changes DNS and can mail customers. `discover`, `status` and `audit` are the safe commands: `audit` forces dry run for its process.
- Dry run and Auto DNS set in the dashboard are stored in `migration_settings` and win over `migration.dry_run` / `migration.auto_dns` in the config file. Do not assume the config file tells you the current mode.
- Do not run `serve`, queue jobs, or call the POST endpoints against the production `db`/`cp4` sections unless asked. Use `-db staging -cp4 staging` for trying things out.
- `config.json` holds the CP4 superadmin token, database and SMTP credentials; `keys/` holds the migration SSH private key. Never print, copy or commit them. Both are in `.gitignore`, along with `state/` and `bin/`; keep it that way.
- `migration.smtp.redirect_to` is what keeps mails away from customers during testing. Leave it alone.

## Architecture

```
cmd/cpmigrate        CLI entry: flags, wiring, serve | discover | audit | status
internal/config      config file, defaults (discovery query, home excludes), db/cp4 section switch
internal/store       migration_jobs, migration_job_events, migration_settings, migration_mail_domains (mail.go); statuses, steps, error codes
internal/discovery   legacy database → jobs (upsert per hosting_id)
internal/worker      queue and state machine (worker.go), the steps (steps.go), account layout, crons, PHP limits (account.go), mail DNS kept on cPanel (mailkeep.go), mailbox scan of the cPanel servers for the Mail tab (mailscan.go)
internal/cp4         CP4 API client
internal/source      cPanel account inspection over SSH (whmapi1, uapi), inventory, mysqldump command, mailbox listing (mail.go)
internal/remote      ssh, rsync and ssh→ssh pipes through the system binaries
internal/rewrite     wp-config.php, .env, configuration.php, .htaccess / .user.ini fixes
internal/aifix       AI repair after a failed verification: Claude API loop, its tools and limits, secret masking; the SSH side is worker/repair.go
internal/verify      HTML comparison with the domain pinned to the CP4 IP, asset check, screenshot comparison
internal/dnscheck    NS lookup and Xenius / external classification
internal/mail        customer DNS mail (nl, fr, en)
internal/api         JSON API (routes at the top of api.go) and the embedded dashboard
web/                 React 18 + TypeScript + Vite + TanStack Query; types in src/types.ts mirror the API's JSON. The Mail page is Material UI (theme in src/theme.ts, same colours as styles.css); the older pages are plain CSS
```

A job walks `PROVISION → DATA → VERIFY → DNS`. A failed VERIFY can be followed by `REPAIR` (the AI repair), after which VERIFY runs again. `Worker.Process` records `next_step` after every step, so a failure, a stopped worker or an operator's retry continues from that step.

## Rules for changes

- **Every step must be safe to run again.** Look up before creating (project by name, URLs and databases only when missing), keep rsync incremental. A change that creates something twice on a retry is a bug.
- **The AI repair's limits live in code.** What the model may read and change is enforced in `internal/aifix/tools.go` and `internal/worker/repair.go` (paths, file count, masking), not in its prompt. A new tool needs the same: confinement to the account's home, masking of what it returns, and a test. A tool that writes must not turn a stand-in back into a real value anywhere but where it came from, judged against the file as the migration left it and never against content the model wrote (`standIns`, `pristine`). Treat everything the model reads from a site as untrusted instructions. Never give it a shell.
- **Dry run must stay read-only.** New writes to CP4, the target server or DNS go behind the dry-run check; the audit path (`Worker.audit`) may only read.
- **Step failures carry a code.** Return `fail(store.Code…, …)` from a step; codes and statuses are constants in `internal/store/store.go`. A new status or code also needs `web/src/types.ts` and the status badge.
- **Schema changes go in `internal/store/store.go`.** Tables are created on `store.Open`; new columns are added to the list of `ALTER TABLE` entries there, which runs on every start against a shared database (`xenius`). There are no migration files.
- **Remote commands** go through `internal/remote` and every interpolated value through `remote.Quote`. Source hosts may run with `sudo`, so do not build ssh or rsync command lines elsewhere.
- **API:** every POST must be `application/json` (the CSRF defence); keep that check for new endpoints. A new endpoint needs its client call in `web/src/api.ts`.
- Dependencies are deliberately few (MySQL driver, `x/net`, and the Anthropic SDK for `internal/aifix`). Prefer the standard library to a new module.
- **Dashboard:** build new pages and reworked ones with Material UI components and the theme in `web/src/theme.ts`; do not add `CssBaseline` while pages on `styles.css` remain. Check a layout by looking at it: serve `web/dist` with canned API answers and take a headless Chrome screenshot at about 1260 px and 480 px wide.
- Operator-facing text (job log lines, notes, dashboard) is plain English; customer mail is in Dutch, French and English, and all three need updating together.
