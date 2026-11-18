// Package api serves the dashboard and its JSON API.
package api

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	mux.HandleFunc("POST /api/jobs/select", s.selectJobs)
	mux.HandleFunc("POST /api/jobs/remove", s.removeJobs)
	mux.HandleFunc("GET /api/jobs/{id}/dns-email", s.dnsEmailPreview)
	mux.HandleFunc("POST /api/jobs/{id}/dns-email", s.dnsEmailSend)
	mux.HandleFunc("POST /api/jobs/skip-dns", s.skipDNS)
	mux.HandleFunc("GET /api/jobs/{id}", s.getJob)
	mux.HandleFunc("GET /api/jobs/{id}/dns-instructions", s.dnsInstructions)
	mux.HandleFunc("GET /api/jobs/{id}/screens", s.screens)
	mux.HandleFunc("GET /api/jobs/{id}/screens/{file}", s.screenFile)
	mux.HandleFunc("POST /api/jobs/{id}/retry", s.retry)
	mux.HandleFunc("POST /api/jobs/{id}/approve", s.approve)
	mux.HandleFunc("POST /api/jobs/{id}/dns-done", s.dnsDone)
	mux.HandleFunc("POST /api/jobs/{id}/dns-update", s.dnsUpdate)
	mux.HandleFunc("POST /api/discover", s.discover)
	mux.HandleFunc("POST /api/queue/run", s.run)
	mux.HandleFunc("POST /api/queue/pause", s.pause)
	mux.HandleFunc("POST /api/settings/auto-dns", s.setAutoDNS)
	mux.HandleFunc("POST /api/settings/dry-run", s.setDryRun)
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
		"autoDns":           s.wk.AutoDNS(),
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
		step = job.FailedStep
		if step == "" || step == store.StepDiscover {
			step = job.NextStep
		}
	}
	if !slices.Contains(store.Steps, step) {
		writeErr(w, http.StatusBadRequest, "step must be one of "+strings.Join(store.Steps, ", "))
		return
	}
	if job.ErrorCode == store.CodeMissingOrg {
		writeErr(w, http.StatusConflict, "this client has no CP4 organisation: import it, then run discovery again")
		return
	}
	s.transition(w, id, retryable, store.Queued, step, "retry from "+step+" requested")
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
			"migrated": v.Migrated, "waiting": v.Waiting, "errors": v.Errors, "missingOrg": v.MissingOrg,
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
	sentTo, err := mail.Send(s.cfg.Migration.SMTP, m)
	if err != nil {
		_ = s.st.AddEvent(job.ID, "error", "OPERATOR", "DNS instructions mail to "+to+" failed: "+err.Error())
		writeErr(w, http.StatusBadGateway, err.Error())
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
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "sentTo": sentTo})
}
