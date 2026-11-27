// Package api serves the dashboard and its JSON API.
package api

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/discovery"
	"github.com/xenius/cpanel-migration/internal/mail"
	"github.com/xenius/cpanel-migration/internal/store"
	"github.com/xenius/cpanel-migration/internal/supportpal"
	"github.com/xenius/cpanel-migration/internal/worker"
)

type Server struct {
	cfg *config.Config
	db  *sql.DB
	st  *store.Store
	wk  *worker.Worker
	ui  fs.FS
}

func New(cfg *config.Config, db *sql.DB, st *store.Store, wk *worker.Worker, ui fs.FS) *Server {
	return &Server{cfg: cfg, db: db, st: st, wk: wk, ui: ui}
}

// Handler is the whole HTTP surface, behind basic auth when configured.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/config", s.config)
	mux.HandleFunc("GET /api/stats", s.stats)
	mux.HandleFunc("GET /api/jobs", s.listJobs)
	mux.HandleFunc("GET /api/servers", s.servers)
	mux.HandleFunc("GET /api/export/finished-domains.txt", s.exportFinishedDomains)
	mux.HandleFunc("GET /api/mail", s.mailServers)
	mux.HandleFunc("GET /api/mail/domains", s.mailDomains)
	mux.HandleFunc("POST /api/mail/scan", s.mailScan)
	mux.HandleFunc("POST /api/jobs/select", s.selectJobs)
	mux.HandleFunc("POST /api/jobs/remove", s.removeJobs)
	mux.HandleFunc("POST /api/jobs/retry-failed", s.retryFailed)
	mux.HandleFunc("GET /api/jobs/{id}/dns-email", s.dnsEmailPreview)
	mux.HandleFunc("POST /api/jobs/{id}/dns-email", s.dnsEmailSend)
	mux.HandleFunc("GET /api/jobs/{id}/migrated-email", s.migratedEmailPreview)
	mux.HandleFunc("POST /api/jobs/{id}/migrated-email", s.migratedEmailSend)
	mux.HandleFunc("POST /api/jobs/skip-dns", s.skipDNS)
	mux.HandleFunc("GET /api/jobs/{id}", s.getJob)
	mux.HandleFunc("GET /api/jobs/{id}/dns-instructions", s.dnsInstructions)
	mux.HandleFunc("GET /api/jobs/{id}/screens", s.screens)
	mux.HandleFunc("GET /api/jobs/{id}/screens/{file}", s.screenFile)
	mux.HandleFunc("POST /api/jobs/{id}/retry", s.retry)
	mux.HandleFunc("POST /api/jobs/{id}/approve", s.approve)
	mux.HandleFunc("POST /api/jobs/{id}/close", s.closeJob)
	mux.HandleFunc("POST /api/jobs/{id}/reopen", s.reopenJob)
	mux.HandleFunc("POST /api/jobs/{id}/dns-done", s.dnsDone)
	mux.HandleFunc("POST /api/jobs/{id}/dns-update", s.dnsUpdate)
	mux.HandleFunc("POST /api/discover", s.discover)
	mux.HandleFunc("POST /api/queue/run", s.run)
	mux.HandleFunc("POST /api/queue/pause", s.pause)
	mux.HandleFunc("POST /api/settings/auto-dns", s.setAutoDNS)
	mux.HandleFunc("POST /api/settings/dry-run", s.setDryRun)
	mux.HandleFunc("POST /api/settings/auto-migrated-mail", s.setAutoMigratedMail)
	mux.HandleFunc("POST /api/settings/auto-repair", s.setAutoRepair)
	mux.HandleFunc("POST /api/jobs/{id}/ai-undo", s.aiUndo)
	mux.HandleFunc("POST /api/queue/resume", s.resume)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "no such endpoint")
	})
	if s.ui != nil {
		mux.Handle("/", spa(s.ui))
	}
	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	user, pass := s.cfg.Migration.BasicAuth.User, s.cfg.Migration.BasicAuth.Password
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user != "" {
			u, p, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 || subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="cPanel migration"`)
				writeErr(w, http.StatusUnauthorized, "unauthorised")
				return
			}
		}
		// State-changing calls must come from the dashboard itself: a
		// cross-site form cannot send application/json.
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeErr(w, http.StatusUnsupportedMediaType, "send application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// spa serves the built dashboard, answering index.html for unknown paths.
func spa(ui fs.FS) http.Handler {
	files := http.FileServer(http.FS(ui))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if _, err := fs.Stat(ui, p); err == nil {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		b, err := fs.ReadFile(ui, "index.html")
		if err != nil {
			http.Error(w, "dashboard not built: run `make web`", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	log.Printf("api: %v", err)
	writeErr(w, http.StatusInternalServerError, err.Error())
}

func pathID(r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	return id, err == nil && id > 0
}

func decode(r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	ns := s.cfg.Migration.XeniusNameservers
	if ns == nil {
		ns = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dryRun":            s.wk.DryRun(),
		"targetSshReady":    s.targetSSHReady(),
		"cp4ApiUrl":         s.cfg.CP4.APIURL,
		"mailReady":         s.cfg.Migration.SMTP.Ready(),
		"mailRedirectTo":    s.cfg.Migration.SMTP.RedirectTo,
		"ticketReady":       s.cfg.Migration.Support.Ready(),
		"autoDns":           s.wk.AutoDNS(),
		"autoMigratedMail":  s.wk.AutoMigratedMail(),
		"aiReady":           s.wk.AIReady(),
		"autoRepair":        s.wk.AutoRepair(),
		"aiModel":           s.cfg.Migration.AI.Model,
		"xeniusNameservers": ns,
		"cp4PanelUrl":       strings.TrimRight(s.cfg.Migration.CP4PanelURL, "/"),
		"concurrency":       s.cfg.Migration.Concurrency,
	})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	st, err := s.st.Stats()
	if err != nil {
		s.fail(w, err)
		return
	}
	st.Paused = s.wk.Paused()
	st.Running = s.wk.Running()
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.Filter{Query: q.Get("q"), Server: q.Get("server"), Removed: q.Get("removed") == "1"}
	switch q.Get("selected") {
	case "1", "true":
		t := true
		f.Selected = &t
	case "0", "false":
		f2 := false
		f.Selected = &f2
	}
	for _, st := range strings.Split(q.Get("status"), ",") {
		if st = strings.TrimSpace(strings.ToUpper(st)); st != "" {
			f.Statuses = append(f.Statuses, st)
		}
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	jobs, total, err := s.st.List(f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "jobs": jobs})
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	events, err := s.st.Events(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "events": events})
}

// mailServers lists the cPanel servers with the totals of their last
// mailbox scan.
func (s *Server) mailServers(w http.ResponseWriter, r *http.Request) {
	sums, err := s.st.MailSummaries()
	if err != nil {
		s.fail(w, err)
		return
	}
	scanning := s.wk.MailScanning()
	out := []map[string]any{}
	for _, name := range s.wk.MailServers() {
		v := sums[name]
		row := map[string]any{
			"server": name, "scanning": scanning[name], "accounts": v.Accounts, "domains": v.Domains, "mailboxes": v.Mailboxes,
			"suspended": v.Suspended, "unlimited": v.Unlimited, "quotaBytes": v.QuotaBytes, "usedBytes": v.UsedBytes,
			"elsewhereDomains": v.ElsewhereDomains, "elsewhereMailboxes": v.ElsewhereMailboxes,
			"scannedAt": nil, "checked": 0, "failed": 0, "error": "",
		}
		if scan, ok, err := s.st.MailScanOf(name); err != nil {
			s.fail(w, err)
			return
		} else if ok {
			row["scannedAt"], row["checked"], row["failed"], row["error"] = scan.At, scan.Checked, scan.Failed, scan.Error
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

// mailDomains lists the mail domains of one server from its last scan.
func (s *Server) mailDomains(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	if _, ok := s.cfg.Migration.CPanelServers[server]; !ok {
		writeErr(w, http.StatusBadRequest, "server must be one of migration.cpanel_servers")
		return
	}
	rows, err := s.st.MailDomains(server)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"server": server, "domains": rows})
}

// mailScan starts a mailbox scan of one cPanel server, or of all of them.
// It only reads on those servers; the dashboard polls GET /api/mail for the
// result.
func (s *Server) mailScan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Server string `json:"server"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var servers []string
	if body.Server != "" {
		if _, ok := s.cfg.Migration.CPanelServers[body.Server]; !ok {
			writeErr(w, http.StatusBadRequest, "server must be one of migration.cpanel_servers")
			return
		}
		servers = []string{body.Server}
	}
	started := s.wk.StartMailScan(servers)
	if started == nil {
		started = []string{}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"started": started})
}

// exportFinishedDomains is a text file with the domain of every finished
// migration (live on CP4: DNS updated or left alone), one per line.
func (s *Server) exportFinishedDomains(w http.ResponseWriter, r *http.Request) {
	domains, err := s.st.Domains([]string{store.DNSUpdated, store.CompletedNoDNS})
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="finished-domains-`+time.Now().Format("2006-01-02")+`.txt"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, domainLines(domains))
}

// domainLines is one domain per line, each line ended (an empty file when
// there are none).
func domainLines(domains []string) string {
	if len(domains) == 0 {
		return ""
	}
	return strings.Join(domains, "\n") + "\n"
}

func (s *Server) dnsInstructions(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if job.TargetServerIP == "" {
		writeErr(w, http.StatusConflict, "this job has no target server yet")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": worker.DNSInstructions(job, s.cfg.Migration.DNSTTL)})
}

// retryable are the statuses an operator may send back to the queue.
var retryable = []string{store.Failed, store.VerificationFailed, store.Verified, store.DNSManualRequired, store.CompletedNoDNS}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var body struct {
		Step string `json:"step"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	step := strings.ToUpper(body.Step)
	if step == "" {
		step = resumeStep(job)
	}
	if step == store.StepRepair {
		// "Repair with AI": only a copy that failed verification has
		// something to repair.
		switch {
		case !s.wk.AIReady():
			writeErr(w, http.StatusConflict, "the AI repair is not configured (migration.ai.api_key)")
		case s.wk.DryRun():
			writeErr(w, http.StatusConflict, "dry run is on: the AI repair changes files on CP4")
		default:
			s.transition(w, id, []string{store.VerificationFailed}, store.Queued, step, "AI repair requested")
		}
		return
	}
	if !slices.Contains(store.Steps, step) {
		writeErr(w, http.StatusBadRequest, "step must be one of "+strings.Join(store.Steps, ", "))
		return
	}
	if job.ErrorCode == store.CodeMissingOrg {
		writeErr(w, http.StatusConflict, "this client has no CP4 organisation: import it, then run discovery again")
		return
	}
	from := retryable
	if step == store.StepDNS {
		// A finished job may run the DNS step again: it changes nothing that
		// is already right and requests a certificate that is still missing.
		from = append(slices.Clone(retryable), store.DNSUpdated)
	}
	s.transition(w, id, from, store.Queued, step, "retry from "+step+" requested")
}

// resumeStep is where a retry without a chosen step continues: the step
// that failed, or the one the job was about to do.
func resumeStep(job *store.Job) string {
	if job.FailedStep == "" || job.FailedStep == store.StepDiscover {
		return job.NextStep
	}
	return job.FailedStep
}

// retryFailed sends every FAILED job of one server back to the queue, each
// from the step it failed in. Jobs without a CP4 organisation stay: a retry
// cannot get past that.
func (s *Server) retryFailed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Server string `json:"server"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Server == "" {
		writeErr(w, http.StatusBadRequest, "give a server")
		return
	}
	jobs, _, err := s.st.List(store.Filter{Statuses: []string{store.Failed}, Server: body.Server, Limit: 1000})
	if err != nil {
		s.fail(w, err)
		return
	}
	queued, skipped := 0, 0
	for _, job := range jobs {
		step := resumeStep(job)
		if job.ErrorCode == store.CodeMissingOrg || !slices.Contains(store.Steps, step) {
			skipped++
			continue
		}
		ok, err := s.st.Transition(job.ID, []string{store.Failed}, store.Queued, step)
		if err != nil {
			s.fail(w, err)
			return
		}
		if !ok {
			// Changed since it was listed.
			skipped++
			continue
		}
		_ = s.st.AddEvent(job.ID, "info", "OPERATOR", "retry from "+step+" requested (all failed jobs on this server)")
		queued++
	}
	writeJSON(w, http.StatusOK, map[string]int{"queued": queued, "skipped": skipped})
}

// closeJob ends a job that cannot be finished as CLOSED_FAILED, with the
// operator's reason. No retry takes such a job, neither the job's own nor
// "Retry failed"; reopenJob makes it an ordinary failed job again.
func (s *Server) closeJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" || len(reason) > 500 {
		writeErr(w, http.StatusBadRequest, "give a reason (at most 500 characters)")
		return
	}
	changed, err := s.st.Close(id, reason)
	s.closed(w, id, changed, err, "one of "+strings.Join(store.Closable, ", "), "closed as failed by an operator: "+reason)
}

func (s *Server) reopenJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if err := decode(r, &struct{}{}); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	changed, err := s.st.Reopen(id)
	s.closed(w, id, changed, err, store.ClosedFailed, "reopened by an operator")
}

// closed answers a close or reopen: the job, or why it did not change.
func (s *Server) closed(w http.ResponseWriter, id int, changed bool, err error, needs, note string) {
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !changed {
		writeErr(w, http.StatusConflict, "job is "+job.Status+"; this action needs "+needs)
		return
	}
	_ = s.st.AddEvent(id, "info", "OPERATOR", note)
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	s.transition(w, id, []string{store.VerificationFailed}, store.Queued, store.StepDNS, "verification approved by an operator")
}

func (s *Server) transition(w http.ResponseWriter, id int, from []string, to, step, note string) {
	ok, err := s.st.Transition(id, from, to, step)
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusConflict, "job is "+job.Status+"; this action needs one of "+strings.Join(from, ", "))
		return
	}
	_ = s.st.AddEvent(id, "info", "OPERATOR", note)
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Server) dnsDone(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	done, err := s.st.MarkDNSDone(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !done {
		writeErr(w, http.StatusConflict, "job is "+job.Status+"; only DNS_MANUAL_REQUIRED or VERIFIED jobs can be marked")
		return
	}
	_ = s.st.AddEvent(id, "info", "OPERATOR", "DNS marked as updated by hand")
	// Not in the request: SMTP may take a while.
	go s.wk.NotifyMigrated(id)
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

// dnsUpdate points the domain at CP4 in the CP4 zone now (operator action).
func (s *Server) dnsUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.wk.UpdateDNSNow(r.Context(), job); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Server) discover(w http.ResponseWriter, r *http.Request) {
	res, err := discovery.Run(r.Context(), s.db, s.cfg, s.st)
	if err != nil {
		s.fail(w, err)
		return
	}
	log.Printf("discovery: %d found, %d new, %d updated; inactive: %d removed, %d kept, %d back",
		res.Found, res.Inserted, res.Updated, res.Removed, res.InactiveKept, res.Restored)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Limit int   `json:"limit"`
		IDs   []int `json:"ids"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Limit <= 0 && len(body.IDs) == 0 {
		body.Limit = 20
	}
	if body.Limit > 500 {
		writeErr(w, http.StatusBadRequest, "at most 500 per batch")
		return
	}
	n, err := s.st.QueuePending(body.Limit, body.IDs)
	if err != nil {
		s.fail(w, err)
		return
	}
	log.Printf("queue: %d job(s) queued at %s", n, time.Now().Format(time.RFC3339))
	writeJSON(w, http.StatusOK, map[string]int{"queued": n})
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request) {
	s.wk.Pause()
	writeJSON(w, http.StatusOK, map[string]bool{"paused": true})
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request) {
	s.wk.Resume()
	writeJSON(w, http.StatusOK, map[string]bool{"paused": false})
}

func (s *Server) servers(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.Servers()
	if err != nil {
		s.fail(w, err)
		return
	}
	// Servers in the config without jobs are listed too, so a server whose
	// accounts were not discovered stands out.
	seen := map[string]bool{}
	for _, v := range list {
		seen[v.Server] = true
	}
	for name := range s.cfg.Migration.CPanelServers {
		if !seen[name] {
			list = append(list, store.ServerSummary{Server: name})
		}
	}
	slices.SortFunc(list, func(a, b store.ServerSummary) int {
		if (a.Server == "") != (b.Server == "") {
			if a.Server == "" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Server, b.Server)
	})
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		_, configured := s.cfg.Migration.CPanelServers[v.Server]
		if !configured && v.Total == 0 {
			// Only removed accounts on a server that is not migrated
			// from (web1): nothing to show.
			continue
		}
		out = append(out, map[string]any{
			"server": v.Server, "configured": configured, "total": v.Total, "selected": v.Selected,
			"pending": v.Pending, "selectedPending": v.SelectedPending, "inProgress": v.InProgress,
			"migrated": v.Migrated, "waiting": v.Waiting, "errors": v.Errors, "failed": v.Failed, "missingOrg": v.MissingOrg, "closed": v.Closed,
			"removed": v.Removed,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

func (s *Server) selectJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Selected bool     `json:"selected"`
		IDs      []int    `json:"ids"`
		Server   string   `json:"server"`
		Statuses []string `json:"statuses"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.IDs) == 0 && body.Server == "" {
		writeErr(w, http.StatusBadRequest, "give ids or a server")
		return
	}
	if len(body.IDs) > 1000 {
		writeErr(w, http.StatusBadRequest, "at most 1000 ids at once")
		return
	}
	n, err := s.st.SetSelected(body.Selected, body.IDs, body.Server, body.Statuses)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"changed": n})
}

func (s *Server) removeJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs     []int `json:"ids"`
		Removed bool  `json:"removed"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.IDs) == 0 || len(body.IDs) > 1000 {
		writeErr(w, http.StatusBadRequest, "give 1 to 1000 ids")
		return
	}
	n, err := s.st.SetRemoved(body.Removed, body.IDs)
	if err != nil {
		s.fail(w, err)
		return
	}
	note := "removed from the list"
	if !body.Removed {
		note = "restored to the list"
	}
	if n > 0 {
		for _, id := range body.IDs {
			// Logged only on the jobs that did change.
			if j, err := s.st.Get(id); err == nil && (j.RemovedAt != nil) == body.Removed &&
				(!body.Removed || time.Since(*j.RemovedAt) < time.Minute) {
				_ = s.st.AddEvent(id, "info", "OPERATOR", note)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"changed": n, "skipped": len(body.IDs) - n})
}

func (s *Server) skipDNS(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs  []int `json:"ids"`
		Skip bool  `json:"skip"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.IDs) == 0 || len(body.IDs) > 1000 {
		writeErr(w, http.StatusBadRequest, "give 1 to 1000 ids")
		return
	}
	n, err := s.st.SetSkipDNS(body.Skip, body.IDs)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n > 0 {
		note := "update DNS turned on"
		if body.Skip {
			note = "update DNS turned off: DNS will be left alone"
		}
		for _, id := range body.IDs {
			_ = s.st.AddEvent(id, "info", "OPERATOR", note)
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"changed": n})
}

func (s *Server) setAutoDNS(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &body); err != nil || body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, `send {"enabled": true|false}`)
		return
	}
	if err := s.wk.SetAutoDNS(*body.Enabled); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"autoDns": s.wk.AutoDNS()})
}

// setAutoRepair turns the AI repair after a failed verification on or off.
func (s *Server) setAutoRepair(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &body); err != nil || body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, `send {"enabled": true|false}`)
		return
	}
	if *body.Enabled && !s.wk.AIReady() {
		writeErr(w, http.StatusConflict, "the AI repair is not configured (migration.ai.api_key)")
		return
	}
	if err := s.wk.SetAutoRepair(*body.Enabled); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"autoRepair": s.wk.AutoRepair()})
}

// aiUndo puts back the files the AI repair changed for a job.
func (s *Server) aiUndo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	if err := decode(r, &struct{}{}); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.wk.DryRun() {
		writeErr(w, http.StatusConflict, "dry run is on: nothing is changed on CP4")
		return
	}
	n, err := s.wk.UndoRepair(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, err)
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": n, "job": job})
}

func (s *Server) setAutoMigratedMail(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &body); err != nil || body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, `send {"enabled": true|false}`)
		return
	}
	if *body.Enabled && !s.cfg.Migration.SMTP.Ready() {
		writeErr(w, http.StatusConflict, "mail is not configured (migration.smtp host and from)")
		return
	}
	if err := s.wk.SetAutoMigratedMail(*body.Enabled); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"autoMigratedMail": s.wk.AutoMigratedMail()})
}

// migratedEmailJob loads a job that may get the "your website has moved"
// mail: its migration is complete and its DNS points at CP4.
func (s *Server) migratedEmailJob(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return nil, false
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return nil, false
	}
	if job.Status != store.DNSUpdated {
		writeErr(w, http.StatusConflict, "job is "+job.Status+"; this mail is for accounts whose migration is complete with DNS on CP4 (DNS_UPDATED)")
		return nil, false
	}
	return job, true
}

func (s *Server) migratedEmailPreview(w http.ResponseWriter, r *http.Request) {
	job, ok := s.migratedEmailJob(w, r)
	if !ok {
		return
	}
	m, to, lang, err := s.wk.MigratedMail(job, r.URL.Query().Get("to"), r.URL.Query().Get("lang"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"to": to, "language": lang, "languages": mail.Languages,
		"subject": m.Subject, "html": mail.PreviewHTML(m.HTML), "text": m.Text,
		"sentAt": job.MigratedEmailSentAt, "sentTo": job.MigratedEmailTo,
		"mailReady": s.cfg.Migration.SMTP.Ready(), "redirectTo": s.cfg.Migration.SMTP.RedirectTo,
		"ticketReady": false, "ticketNumber": "",
	})
}

func (s *Server) migratedEmailSend(w http.ResponseWriter, r *http.Request) {
	job, ok := s.migratedEmailJob(w, r)
	if !ok {
		return
	}
	var body struct {
		To       string `json:"to"`
		Language string `json:"language"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sentTo, err := s.wk.SendMigratedMail(job, strings.TrimSpace(body.To), body.Language, "OPERATOR")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	job, _ = s.st.Get(job.ID)
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "sentTo": sentTo, "ticket": "", "ticketCreated": false})
}

// targetSSHReady reports whether the key the worker logs in on CP4 servers
// with is configured: without it a live run fails at the DATA step.
func (s *Server) targetSSHReady() bool {
	t := s.cfg.Migration.TargetSSH
	if t.SSHKeyID == 0 || t.PrivateKey == "" {
		return false
	}
	_, err := os.Stat(t.PrivateKey)
	return err == nil
}

func (s *Server) setDryRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &body); err != nil || body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, `send {"enabled": true|false}`)
		return
	}
	if !*body.Enabled && !s.targetSSHReady() {
		writeErr(w, http.StatusConflict, "migration.target_ssh is not set up (sshkey_id and private_key): a live run would fail at the DATA step")
		return
	}
	if err := s.wk.SetDryRun(*body.Enabled); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"dryRun": s.wk.DryRun()})
}

// dnsEmailJob loads a job that may get the "change your DNS" mail: its
// domain is on nameservers Xenius does not run, and its CP4 server is known.
func (s *Server) dnsEmailJob(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad id")
		return nil, false
	}
	job, err := s.st.Get(id)
	if err != nil {
		s.fail(w, err)
		return nil, false
	}
	if job.IsXeniusNS == nil || *job.IsXeniusNS {
		writeErr(w, http.StatusConflict, "only for domains on nameservers Xenius does not manage (checked in the DNS step)")
		return nil, false
	}
	if job.TargetServerIP == "" {
		writeErr(w, http.StatusConflict, "this account has no CP4 server yet")
		return nil, false
	}
	return job, true
}

func (s *Server) dnsChangeMail(job *store.Job, to, lang string) (mail.Message, string, string, error) {
	if to == "" {
		to = job.ClientEmail
	}
	if lang == "" {
		lang = job.ClientLanguage
	}
	lang = mail.LanguageFor(lang)
	m, err := mail.DNSChange{
		To: to, ClientName: job.ClientName, Domain: job.Domain, Nameservers: job.Nameservers,
		TargetIP: job.TargetServerIP, PreviewURL: job.CP4DemoURL, Language: lang, Hosts: worker.PendingHosts(job),
	}.Render()
	return m, to, lang, err
}

func (s *Server) dnsEmailPreview(w http.ResponseWriter, r *http.Request) {
	job, ok := s.dnsEmailJob(w, r)
	if !ok {
		return
	}
	m, to, lang, err := s.dnsChangeMail(job, r.URL.Query().Get("to"), r.URL.Query().Get("lang"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"to": to, "language": lang, "languages": mail.Languages,
		"subject": m.Subject, "html": mail.PreviewHTML(m.HTML), "text": m.Text,
		"sentAt": job.DNSEmailSentAt, "sentTo": job.DNSEmailTo,
		"mailReady": s.cfg.Migration.SMTP.Ready(), "redirectTo": s.cfg.Migration.SMTP.RedirectTo,
		"ticketReady": s.cfg.Migration.Support.Ready(), "ticketNumber": job.DNSTicketNumber,
	})
}

func (s *Server) dnsEmailSend(w http.ResponseWriter, r *http.Request) {
	job, ok := s.dnsEmailJob(w, r)
	if !ok {
		return
	}
	var body struct {
		To       string `json:"to"`
		Language string `json:"language"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	m, to, lang, err := s.dnsChangeMail(job, strings.TrimSpace(body.To), body.Language)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if to == "" {
		writeErr(w, http.StatusBadRequest, "no recipient: this client has no email address")
		return
	}
	smtp := s.cfg.Migration.SMTP
	if !smtp.Ready() {
		writeErr(w, http.StatusConflict, "mail is not configured (migration.smtp host and from)")
		return
	}
	// The ticket comes first: when the help desk refuses it nothing was
	// mailed yet and the operator can simply send again. One ticket per
	// account: sending the mail again does not open a second one.
	ticket := job.DNSTicketNumber
	ticketCreated := false
	if sup := s.cfg.Migration.Support; sup.Ready() && (ticket == "" || smtp.RedirectTo != "") {
		t := supportpal.Ticket{UserEmail: to, UserName: job.ClientName, Subject: m.Subject, Text: m.Text}
		if smtp.RedirectTo != "" {
			// Test mode, as for the mail: not in the customer's name.
			t = supportpal.Ticket{UserEmail: smtp.RedirectTo, Subject: "[TEST → " + to + "] " + m.Subject, Text: m.Text}
		}
		tk, err := supportpal.CreateTicket(r.Context(), sup, t)
		if err != nil {
			_ = s.st.AddEvent(job.ID, "error", "OPERATOR", "help desk ticket for the DNS change failed, nothing mailed: "+err.Error())
			writeErr(w, http.StatusBadGateway, err.Error()+" — nothing was mailed")
			return
		}
		ticket, ticketCreated = tk.Number, true
		tnote := fmt.Sprintf("help desk ticket #%s opened for %s", tk.Number, t.UserEmail)
		if tk.Warning != "" {
			_ = s.st.AddEvent(job.ID, "warn", "OPERATOR", "help desk ticket #"+tk.Number+": "+tk.Warning)
		}
		if smtp.RedirectTo != "" {
			tnote += " — test mode, not in the customer's name"
		} else if err := s.st.MarkDNSTicket(job.ID, tk.ID, tk.Number); err != nil {
			s.fail(w, err)
			return
		}
		_ = s.st.AddEvent(job.ID, "info", "OPERATOR", tnote)
		log.Printf("job %d %s: %s", job.ID, job.Domain, tnote)
	}
	sentTo, err := mail.Send(smtp, m)
	if err != nil {
		msg := "DNS instructions mail to " + to + " failed: " + err.Error()
		if ticketCreated {
			msg += fmt.Sprintf(" (ticket #%s was opened; send again to mail the customer)", ticket)
		}
		_ = s.st.AddEvent(job.ID, "error", "OPERATOR", msg)
		writeErr(w, http.StatusBadGateway, msg)
		return
	}
	note := fmt.Sprintf("DNS instructions mailed to %s (%s)", to, lang)
	if sentTo != to {
		note += " — test mode, delivered to " + sentTo
	} else if err := s.st.MarkDNSEmailSent(job.ID, to); err != nil {
		s.fail(w, err)
		return
	}
	_ = s.st.AddEvent(job.ID, "info", "OPERATOR", note)
	log.Printf("job %d %s: %s", job.ID, job.Domain, note)
	job, _ = s.st.Get(job.ID)
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "sentTo": sentTo, "ticket": ticket, "ticketCreated": ticketCreated})
}
