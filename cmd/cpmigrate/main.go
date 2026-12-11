// Command cpmigrate migrates active hosting accounts from the legacy cPanel
// servers to CP4.
//
//	cpmigrate [-config config.json] serve      dashboard + API + worker
//	cpmigrate [-config config.json] discover   read active accounts into migration_jobs
//	cpmigrate [-config config.json] audit      discover, then the read-only audit of every job, then a summary
//	cpmigrate [-config config.json] status     counts per status
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/xenius/cpanel-migration/internal/api"
	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/discovery"
	"github.com/xenius/cpanel-migration/internal/dnscheck"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/worker"
	"github.com/xenius/cpanel-migration/web"
)

func main() {
	cfgPath := flag.String("config", "config.json", "path to the JSON config file")
	dbSection := flag.String("db", "db", "database section of the config: db or staging (dbstaging)")
	cp4Section := flag.String("cp4", "cp4", "CP4 section of the config: cp4 or staging (cp4staging)")
	hostsFile := flag.String("hosts", "", "mail-client-notice: file of <job id> TAB <domain>[,<domain>…]")
	send := flag.Bool("send", false, "mail-client-notice: send and record (default: only show the mails)")
	convert := flag.Bool("convert", false, "myisam: convert the tables to InnoDB (default: only list them)")
	jobID := flag.Int("job", 0, "remove-vhost: the job id")
	componentID := flag.Int("component", 0, "remove-vhost: the CP4 component id of the virtual host")
	unlinked := flag.Bool("unlinked", false, "remove-vhost: every phplegacy virtual host without a URL, in all projects (listed; with -delete removed)")
	skip := flag.String("skip", "", "remove-vhost -unlinked: job ids to leave alone, comma-separated")
	del := flag.Bool("delete", false, "remove-vhost -unlinked: remove them (default: only list them)")
	reason := flag.String("reason", "", "remove-vhost: why, for the job's log")
	demo := flag.String("demo", "", "mail-client-notice: send the first notice to this address instead, record nothing")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprint(out, `usage: cpmigrate [flags] <command>

Migrates active hosting accounts from the legacy cPanel servers to CP4.

Commands:
  serve      dashboard, API and migration worker (migration.listen, e.g. http://127.0.0.1:8090)
  discover   read active accounts from the legacy database into the migration list
  audit      discover, then a read-only audit of every account, then a summary
             (always a dry run: nothing is created on CP4, no DNS is changed)
  status     number of accounts per status
  mail-client-notice
             one-off: tell customers whose MX the website move pointed at
             mail.<domain> to use it in their mail apps (-hosts, -send)
  myisam     list the MyISAM tables in the CP4 databases of the migrated
             accounts (CP4's MySQL refuses writes to them in a transaction);
             -convert makes them InnoDB
  remove-vhost
             delete one virtual host (phplegacy component) of a job in CP4,
             for a domain not served there (-job, -component, -reason);
             PROVISION does not create it again, its folder stays;
             -unlinked lists those without a URL in every project, and
             -unlinked -delete removes them
  help       this text

Dry run and Auto DNS are switched in the dashboard; that setting wins over
migration.dry_run / migration.auto_dns in the config file.

Flags:
`)
		flag.PrintDefaults()
		fmt.Fprint(out, `
Examples:
  cpmigrate -db staging -cp4 staging serve    local database, CP4 staging
  cpmigrate -db staging status
`)
	}
	flag.Parse()
	if flag.NArg() == 1 && (flag.Arg(0) == "help" || flag.Arg(0) == "-help") {
		flag.CommandLine.SetOutput(os.Stdout)
		flag.Usage()
		return
	}
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	switch flag.Arg(0) {
	case "serve", "discover", "audit", "status", "mail-client-notice", "myisam", "remove-vhost":
	default:
		fmt.Fprintf(os.Stderr, "cpmigrate: unknown command %q\n\n", flag.Arg(0))
		flag.Usage()
		os.Exit(2)
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := cfg.UseDB(*dbSection); err != nil {
		log.Fatal(err)
	}
	if err := cfg.UseCP4(*cp4Section); err != nil {
		log.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.DSN())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetConnMaxLifetime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		log.Fatalf("database: %v", err)
	}
	st, err := store.Open(db)
	if err != nil {
		log.Fatal(err)
	}
	client := cp4.New(cfg.CP4.APIURL, cfg.CP4.Token)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch flag.Arg(0) {
	case "serve":
		serve(ctx, cfg, db, st, client)
	case "discover":
		res, err := discovery.Run(ctx, db, cfg, st)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%d account(s) found: %d new, %d updated; no longer active: %d removed, %d kept (migration started), %d back; excluded package: %d removed\n", res.Found, res.Inserted, res.Updated, res.Removed, res.InactiveKept, res.Restored, res.Excluded)
		printStatus(st)
	case "audit":
		audit(ctx, cfg, db, st, client)
	case "status":
		printStatus(st)
	case "mail-client-notice":
		if *hostsFile == "" {
			log.Fatal("mail-client-notice needs -hosts")
		}
		if err := mailClientNotice(cfg, st, *hostsFile, *send, *demo); err != nil {
			log.Fatal(err)
		}
	case "myisam":
		if err := myisam(ctx, cfg, st, client, *convert); err != nil {
			log.Fatal(err)
		}
	case "remove-vhost":
		if *unlinked {
			if err := unlinkedVhosts(ctx, cfg, st, client, *del, *jobID, skipJobs(*skip)); err != nil {
				log.Fatal(err)
			}
			break
		}
		if err := removeVhost(ctx, cfg, st, client, *jobID, *componentID, *reason); err != nil {
			log.Fatal(err)
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
}

func serve(ctx context.Context, cfg *config.Config, db *sql.DB, st *store.Store, client *cp4.Client) {
	if err := checkListen(cfg); err != nil {
		log.Fatal(err)
	}
	wk := worker.New(cfg, st, client)
	if n, err := st.ReclassifyNS(func(ns []string) bool {
		return dnscheck.Classify(ns, cfg.Migration.XeniusNameservers, cfg.Migration.XeniusNSMin).IsXenius
	}); err != nil {
		log.Printf("cpmigrate: re-checking nameservers: %v", err)
	} else if n > 0 {
		log.Printf("cpmigrate: %d account(s) changed between Xenius and external nameservers", n)
	}
	srv := &http.Server{
		Addr:              cfg.Migration.Listen,
		Handler:           api.New(cfg, db, st, wk, web.FS()).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		wk.Run(ctx)
		close(done)
	}()
	go wk.WatchDNS(ctx)
	go wk.WatchDisk(ctx)
	go wk.RunMail(ctx)
	go wk.RunMailCopy(ctx)
	go wk.RunMailSchedule(ctx)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	mode := "LIVE"
	if wk.DryRun() {
		mode = "DRY RUN (read-only audit)"
	}
	log.Printf("cpmigrate: %s, auto DNS %v, concurrency %d, CP4 %s", mode, wk.AutoDNS(), cfg.Migration.Concurrency, cfg.CP4.APIURL)
	log.Printf("cpmigrate: dashboard on http://%s", cfg.Migration.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	log.Printf("cpmigrate: waiting for running jobs to stop…")
	<-done
}

// checkListen refuses to serve the dashboard beyond this machine without a
// password: it can rebuild sites and move DNS.
func checkListen(cfg *config.Config) error {
	host, _, err := net.SplitHostPort(cfg.Migration.Listen)
	if err != nil {
		return fmt.Errorf("migration.listen: %w", err)
	}
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !loopback && (cfg.Migration.BasicAuth.User == "" || cfg.Migration.BasicAuth.Password == "") {
		return fmt.Errorf("migration.listen is %s: set migration.basic_auth to serve beyond localhost", cfg.Migration.Listen)
	}
	return nil
}

// audit is the week-1 dry run from the command line: discovery, then the
// read-only audit of every pending job, then the numbers.
func audit(ctx context.Context, cfg *config.Config, db *sql.DB, st *store.Store, client *cp4.Client) {
	t := true
	cfg.Migration.DryRun = &t
	res, err := discovery.Run(ctx, db, cfg, st)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%d account(s) found: %d new, %d updated; no longer active: %d removed, %d kept (migration started), %d back; excluded package: %d removed\n", res.Found, res.Inserted, res.Updated, res.Removed, res.InactiveKept, res.Restored, res.Excluded)
	wk := worker.New(cfg, st, client)
	wk.ForceDryRun()
	for offset := 0; ctx.Err() == nil; {
		jobs, _, err := st.List(store.Filter{Statuses: []string{store.Pending}, Limit: 200, Offset: offset})
		if err != nil {
			log.Fatal(err)
		}
		if len(jobs) == 0 {
			break
		}
		for _, j := range jobs {
			if ctx.Err() != nil {
				break
			}
			wk.Process(ctx, j)
		}
		offset += len(jobs)
	}
	printStatus(st)
	jobs, _, err := st.List(store.Filter{Limit: 1000})
	if err == nil {
		ext, unknown := 0, 0
		for _, j := range jobs {
			switch {
			case j.IsXeniusNS == nil:
				unknown++
			case !*j.IsXeniusNS:
				ext++
			}
		}
		fmt.Printf("nameservers (first %d jobs): %d external, %d not checked\n", len(jobs), ext, unknown)
	}
}

func printStatus(st *store.Store) {
	s, err := st.Stats()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("total %d | pending %d | queued %d | in progress %d | verified %d | migrated %d | verification failed %d | failed %d | DNS manual %d | missing CP4 org %d\n",
		s.Total, s.Pending, s.Queued, s.InProgress, s.Verified, s.Migrated, s.VerificationFailed, s.Failed, s.DNSManual, s.MissingOrg)
}
