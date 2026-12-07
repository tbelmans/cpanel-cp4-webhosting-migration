package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/xenius/cpanel-migration/internal/config"
	"github.com/xenius/cpanel-migration/internal/cp4"
	"github.com/xenius/cpanel-migration/internal/source"
	"github.com/xenius/cpanel-migration/internal/store"
)

// fakeMailCP4 is the part of CP4 the mail run uses, with state.
type fakeMailCP4 struct {
	mu        sync.Mutex
	records   []cp4.Record
	nextRec   int
	domainMG  int
	toPay     bool
	mailboxes map[int]map[string]any
	nextBox   int
	forwards  []map[string]any
	posts     map[string]int // "POST path" → count
	// publishMX: linking a domain makes CP4 add its own MX, as it might
	// when it manages the domain's mail DNS.
	publishMX bool
	// noMailgroup: the account has no project, so CP4 has no mailgroup of
	// its organisation until one is created.
	noMailgroup bool
}

func newFakeMailCP4() *fakeMailCP4 {
	return &fakeMailCP4{
		records:   []cp4.Record{{ID: 1, Type: "MX", Name: "", Content: "mail.example.be", Priority: 0}, {ID: 2, Type: "A", Name: "mail", Content: "185.1.2.3"}, {ID: 3, Type: "TXT", Name: "", Content: "v=spf1 +a +mx ~all"}},
		nextRec:   10,
		mailboxes: map[int]map[string]any{},
		nextBox:   900,
		posts:     map[string]int{},
		publishMX: true,
	}
}

var reID = regexp.MustCompile(`/(\d+)`)

func (f *fakeMailCP4) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		_ = json.Unmarshal(b, &body)
	}
	path := r.URL.Path
	if r.Method == http.MethodPost {
		f.posts["POST "+reID.ReplaceAllString(path, "/N")]++
	}
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	ids := reID.FindAllStringSubmatch(path, -1)
	id := func(i int) int { n, _ := strconv.Atoi(ids[i][1]); return n }
	switch {
	case r.Method == "GET" && path == "/domains":
		if strings.HasSuffix(r.URL.Query().Get("filter"), "example.be") && r.URL.Query().Get("filter") == "example.be" {
			out(map[string]any{"domains": []map[string]any{{"id": 12, "name": "example", "fullname": "example.be"}}})
			return
		}
		out(map[string]any{"domains": []any{}})
	case r.Method == "GET" && path == "/domains/12":
		mg := any(nil)
		if f.domainMG != 0 {
			mg = map[string]any{"id": f.domainMG}
		}
		out(map[string]any{"domain": map[string]any{"id": 12, "organisation": map[string]any{"id": 3088}, "mailgroup": mg}})
	case r.Method == "GET" && path == "/domains/12/records":
		out(map[string]any{"records": f.records})
	case r.Method == "POST" && path == "/domains/12/records":
		f.nextRec++
		prio, _ := body["priority"].(float64)
		f.records = append(f.records, cp4.Record{ID: f.nextRec, Type: body["type"].(string), Name: fmt.Sprint(body["name"]), Content: body["content"].(string), Priority: int(prio)})
		out(map[string]any{})
	case r.Method == "DELETE" && strings.HasPrefix(path, "/domains/12/records/"):
		rid := id(1)
		for i, rec := range f.records {
			if rec.ID == rid {
				f.records = append(f.records[:i], f.records[i+1:]...)
				break
			}
		}
	case r.Method == "GET" && path == "/mailgroups":
		list := []map[string]any{{"id": 80, "name": "example.be", "organisation": map[string]any{"id": 9999}}} // somebody else's
		if !f.noMailgroup {
			list = append(list, map[string]any{"id": 77, "name": "example.be", "organisation": map[string]any{"id": 3088}})
		}
		out(map[string]any{"mailgroups": list})
	case r.Method == "POST" && path == "/mailgroups":
		if body["name"] != "example.be" || body["organisation"] != float64(3088) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.noMailgroup = false
		out(map[string]any{"mailgroup": map[string]any{"id": 77}})
	case r.Method == "GET" && path == "/mailgroups/77":
		out(map[string]any{"mailgroup": map[string]any{"id": 77, "status": "ok", "mailboxSystem": map[string]any{"id": 24, "name": "mail-box1.test.be"}}})
	case r.Method == "POST" && path == "/mailgroups/77/domains":
		f.domainMG = 77
		if f.publishMX {
			f.nextRec++
			f.records = append(f.records, cp4.Record{ID: f.nextRec, Type: "MX", Name: "", Content: "mx.xenius.be", Priority: 10})
			for i := range f.records {
				if f.records[i].Type == "TXT" {
					f.records[i].Content = "v=spf1 include:spf.xenius.be ~all"
				}
			}
		}
	case r.Method == "GET" && path == "/mailgroups/77/mailboxes":
		var list []map[string]any
		for _, m := range f.mailboxes {
			list = append(list, m)
		}
		out(map[string]any{"mailboxes": list})
	case r.Method == "POST" && path == "/mailgroups/77/mailboxes":
		f.nextBox++
		status := "to_create"
		m := map[string]any{"id": f.nextBox, "name": body["name"], "status": status, "username": "", "quota": 1, "addresses": []any{}}
		f.mailboxes[f.nextBox] = m
		out(map[string]any{"mailbox": m})
	case r.Method == "GET" && strings.HasPrefix(path, "/mailgroups/77/mailboxes/"):
		m, ok := f.mailboxes[id(1)]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.toPay {
			m["status"] = "to_pay"
		} else if m["status"] == "to_create" {
			m["status"], m["username"] = "ok", fmt.Sprintf("mb%d", id(1))
		}
		out(map[string]any{"mailbox": m})
	case r.Method == "POST" && strings.HasSuffix(path, "/addresses"):
		m := f.mailboxes[id(1)]
		m["addresses"] = append(m["addresses"].([]any), map[string]any{"id": 1, "address": body["address"]})
	case r.Method == "PUT" && strings.HasPrefix(path, "/mailgroups/77/mailboxes/"):
		m := f.mailboxes[id(1)]
		m["oooEnabled"], m["oooSubject"] = body["oooEnabled"], body["oooSubject"]
	case r.Method == "GET" && path == "/mailgroups/77/mailforwarders":
		out(map[string]any{"mailforwarders": f.forwards})
	case r.Method == "POST" && path == "/mailgroups/77/mailforwarders":
		f.forwards = append(f.forwards, map[string]any{"id": len(f.forwards) + 1, "address": body["address"], "destination": strings.Split(body["destination"].(string), ",")})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"unexpected ` + r.Method + " " + path + `"}`))
	}
}

type testMailLog struct{ lines []string }

func (l *testMailLog) Info(f string, a ...any) {
	l.lines = append(l.lines, "info: "+fmt.Sprintf(f, a...))
}
func (l *testMailLog) Warn(f string, a ...any) {
	l.lines = append(l.lines, "warn: "+fmt.Sprintf(f, a...))
}
func (l *testMailLog) Error(f string, a ...any) {
	l.lines = append(l.lines, "error: "+fmt.Sprintf(f, a...))
}

func testRun(boxes []store.MailboxRow, fws []store.ForwarderRow) (*mailRun, *testMailLog, map[string]store.MailboxRow, map[string]store.ForwarderRow) {
	lg := &testMailLog{}
	savedB := map[string]store.MailboxRow{}
	savedF := map[string]store.ForwarderRow{}
	r := &mailRun{
		org: 3088, project: "example.be", domains: []string{"example.be", "sub.example.be"},
		autoresponders: []source.Autoresponder{{Address: "info@example.be", Subject: "Weg", Body: "Terug maandag", Active: true}},
		boxes:          boxes, forwarders: fws,
		report:        &store.MailReport{},
		lg:            lg,
		saveBox:       func(b store.MailboxRow) error { savedB[b.Address] = b; return nil },
		saveForwarder: func(f store.ForwarderRow) error { savedF[f.Address] = f; return nil },
		password:      randomPassword,
	}
	return r, lg, savedB, savedF
}

func cpanelBoxes() []store.MailboxRow {
	return []store.MailboxRow{
		{JobID: 1, Address: "info@example.be", Domain: "example.be", UsedBytes: 5 << 20, HashKind: "sha512", Autoresponder: true, OnCPanel: true, Status: store.ItemPending},
		{JobID: 1, Address: "jan@example.be", Domain: "example.be", Suspended: true, HashKind: "locked", OnCPanel: true, Status: store.ItemPending},
		{JobID: 1, Address: "_bad@example.be", Domain: "example.be", OnCPanel: true, Status: store.ItemPending},
		{JobID: 1, Address: "x@sub.example.be", Domain: "sub.example.be", OnCPanel: true, Status: store.ItemPending},
	}
}

func cpanelForwarders() []store.ForwarderRow {
	return []store.ForwarderRow{{JobID: 1, Address: "sales@example.be", Destinations: []string{"info@example.be", "boss@gmail.com"}, OnCPanel: true, Status: store.ItemPending}}
}

func TestRunMailCP4(t *testing.T) {
	fake := newFakeMailCP4()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	w := &Worker{cfg: &config.Config{}, cp4: cp4.New(srv.URL, "tok")}
	ctx := context.Background()
	before := append([]cp4.Record(nil), fake.records...)

	r, lg, savedB, savedF := testRun(cpanelBoxes(), cpanelForwarders())
	if err := w.runMailCP4(ctx, r); err != nil {
		t.Fatalf("run: %v\n%s", err, strings.Join(lg.lines, "\n"))
	}
	if r.failed != 0 || r.createdBoxes != 2 || r.createdForwarders != 1 {
		t.Errorf("failed %d, boxes %d, forwarders %d\n%s", r.failed, r.createdBoxes, r.createdForwarders, strings.Join(lg.lines, "\n"))
	}
	// The MX CP4 added and the SPF it changed are put back.
	if a, rm := mailRecordDiff(before, fake.records); len(a)+len(rm) > 0 {
		t.Errorf("mail records not put back: added %v, removed %v", a, rm)
	}
	if len(r.report.DNSChanges) != 3 {
		t.Errorf("DNS changes reported: %v", r.report.DNSChanges)
	}
	if got := savedB["info@example.be"]; got.Status != store.ItemCreated || got.CP4MailgroupID != 77 || got.CP4Username == "" || got.MailServer != "mail-box1.test.be" ||
		!strings.Contains(got.Note, "more than its CP4 quota of 1 MB") {
		t.Errorf("info = %+v", got)
	}
	if got := savedB["jan@example.be"]; got.Status != store.ItemCreated || !strings.Contains(got.Note, "login suspended") {
		t.Errorf("jan = %+v", got)
	}
	if got := savedB["_bad@example.be"]; got.Status != store.ItemSkipped {
		t.Errorf("_bad = %+v", got)
	}
	if got := savedB["x@sub.example.be"]; got.Status != store.ItemSkipped || !strings.Contains(got.Note, "subdomain") {
		t.Errorf("subdomain mailbox = %+v", got)
	}
	if got := savedF["sales@example.be"]; got.Status != store.ItemCreated || got.CP4MailgroupID != 77 {
		t.Errorf("forwarder = %+v", got)
	}
	var info map[string]any
	for _, m := range fake.mailboxes {
		if m["name"] == "info" {
			info = m
		}
	}
	if info == nil || info["oooEnabled"] != true || info["oooSubject"] != "Weg" {
		t.Errorf("out-of-office not set: %v", info)
	}
	if fake.posts["POST /mailgroups/N/mailboxes"] != 2 || fake.posts["POST /mailgroups/N/mailforwarders"] != 1 || fake.posts["POST /mailgroups"] != 0 {
		t.Errorf("posts after the first run: %v", fake.posts)
	}

	// A second run creates nothing: everything is found.
	var rows []store.MailboxRow
	for _, b := range cpanelBoxes() {
		if s, ok := savedB[b.Address]; ok {
			s.OnCPanel = true
			rows = append(rows, s)
		}
	}
	r2, lg2, _, savedF2 := testRun(rows, cpanelForwarders())
	if err := w.runMailCP4(ctx, r2); err != nil {
		t.Fatalf("second run: %v\n%s", err, strings.Join(lg2.lines, "\n"))
	}
	if fake.posts["POST /mailgroups/N/mailboxes"] != 2 || fake.posts["POST /mailgroups/N/mailforwarders"] != 1 || fake.posts["POST /mailgroups/N/domains"] != 1 {
		t.Errorf("the second run created something: %v", fake.posts)
	}
	if r2.createdBoxes != 2 || savedF2["sales@example.be"].Status != store.ItemCreated {
		t.Errorf("second run: boxes %d, forwarder %+v", r2.createdBoxes, savedF2["sales@example.be"])
	}
}

func TestRunMailCP4WithoutProject(t *testing.T) {
	fake := newFakeMailCP4()
	fake.noMailgroup = true
	fake.publishMX = false
	srv := httptest.NewServer(fake)
	defer srv.Close()
	w := &Worker{cfg: &config.Config{}, cp4: cp4.New(srv.URL, "tok")}
	r, lg, savedB, _ := testRun(cpanelBoxes()[:1], nil)
	if err := w.runMailCP4(context.Background(), r); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(lg.lines, "\n"))
	}
	if fake.posts["POST /mailgroups"] != 1 || fake.posts["POST /mailgroups/N/domains"] != 1 {
		t.Errorf("posts: %v", fake.posts)
	}
	if got := savedB["info@example.be"]; got.Status != store.ItemCreated || got.CP4MailgroupID != 77 {
		t.Errorf("info = %+v", got)
	}
	// A second run finds the mailgroup it made, through the domain.
	r2, _, _, _ := testRun(cpanelBoxes()[:1], nil)
	if err := w.runMailCP4(context.Background(), r2); err != nil {
		t.Fatal(err)
	}
	if fake.posts["POST /mailgroups"] != 1 {
		t.Errorf("a second mailgroup was created: %v", fake.posts)
	}
}

func TestRunMailCP4ResumesAMailboxWithoutAddress(t *testing.T) {
	fake := newFakeMailCP4()
	fake.domainMG = 77
	fake.mailboxes[950] = map[string]any{"id": 950, "name": "info", "status": "to_create", "username": "", "addresses": []any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	w := &Worker{cfg: &config.Config{}, cp4: cp4.New(srv.URL, "tok")}
	boxes := []store.MailboxRow{{JobID: 1, Address: "info@example.be", Domain: "example.be", OnCPanel: true, Status: store.ItemPending, CP4MailgroupID: 77, CP4MailboxID: 950}}
	r, lg, savedB, _ := testRun(boxes, nil)
	if err := w.runMailCP4(context.Background(), r); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(lg.lines, "\n"))
	}
	if fake.posts["POST /mailgroups/N/mailboxes"] != 0 || fake.posts["POST /mailgroups/N/mailboxes/N/addresses"] != 1 {
		t.Errorf("posts: %v", fake.posts)
	}
	if got := savedB["info@example.be"]; got.Status != store.ItemCreated || got.CP4MailboxID != 950 {
		t.Errorf("info = %+v", got)
	}
}

func TestRunMailCP4StopsOnToPay(t *testing.T) {
	fake := newFakeMailCP4()
	fake.toPay = true
	srv := httptest.NewServer(fake)
	defer srv.Close()
	w := &Worker{cfg: &config.Config{}, cp4: cp4.New(srv.URL, "tok")}
	r, _, _, _ := testRun(cpanelBoxes()[:2], nil)
	err := w.runMailCP4(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "to_pay") {
		t.Fatalf("err = %v", err)
	}
	if fake.posts["POST /mailgroups/N/mailboxes"] != 1 {
		t.Errorf("went on creating after to_pay: %v", fake.posts)
	}
}

func TestMailRecordDiff(t *testing.T) {
	before := []cp4.Record{{ID: 1, Type: "MX", Content: "mail.example.be"}, {ID: 2, Type: "A", Name: "www", Content: "1.2.3.4"}, {ID: 3, Type: "CNAME", Name: "autodiscover", Content: "x"}}
	after := []cp4.Record{{ID: 1, Type: "MX", Content: "mail.example.be."}, {ID: 2, Type: "A", Name: "www", Content: "5.6.7.8"}, {ID: 9, Type: "CNAME", Name: "autoconfig", Content: "y"}}
	added, removed := mailRecordDiff(before, after)
	if len(added) != 1 || added[0].ID != 9 || len(removed) != 1 || removed[0].ID != 3 {
		t.Errorf("added %v removed %v (a web record changing is not a mail change; a trailing dot is not a change)", added, removed)
	}
}

func TestRandomPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := randomPassword()
		if err != nil {
			t.Fatal(err)
		}
		var up, digit bool
		for _, c := range p {
			up = up || unicode.IsUpper(c)
			digit = digit || unicode.IsDigit(c)
			if unicode.IsSpace(c) || strings.ContainsRune(`:"'`, c) {
				t.Fatalf("%q has a character CP4 refuses", p)
			}
		}
		if len(p) != mailPasswordLength || !up || !digit || seen[p] {
			t.Fatalf("%q does not meet the rules (or repeats)", p)
		}
		seen[p] = true
	}
}

func TestHashFile(t *testing.T) {
	entries := []store.HashFileEntry{
		{CPanelUser: "exuser", Address: "info@example.be", Domain: "example.be"},
		{CPanelUser: "exuser", Address: "jan@example.be", Domain: "example.be"},
		{CPanelUser: "exuser", Address: "Info@example.be", Domain: "example.be"},
	}
	hashes := map[string]string{"info@example.be": "$6$salt$abc", "other@example.be": "$6$x$y"}
	content, count, left := hashFileContent(entries, hashes)
	if content != "info@example.be:$6$salt$abc\n" || count != 1 || left != 1 {
		t.Errorf("content %q count %d left %d", content, count, left)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "mail-hashes", "web8.passwd")
	if err := writeSecretFile(path, content); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretFile(path, content+"second:$1$a$b\n"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, %v", st.Mode(), err)
	}
	if d, _ := os.Stat(filepath.Dir(path)); d.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", d.Mode())
	}
	if got, _ := os.ReadFile(path); string(got) != content+"second:$1$a$b\n" {
		t.Errorf("file = %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "mail-hashes", ".*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	// What is stored about a hash file carries counts, never a hash.
	b, _ := json.Marshal(store.HashFile{Count: 1, LeftOut: 1})
	var fields map[string]any
	_ = json.Unmarshal(b, &fields)
	var names []string
	for k := range fields {
		names = append(names, k)
	}
	got := map[string]bool{}
	for _, n := range names {
		got[n] = true
	}
	if !reflect.DeepEqual(map[string]bool{"at": true, "checkedAt": true, "count": true, "leftOut": true}, got) {
		t.Errorf("stored hash file fields: %v", names)
	}
}

func TestHashFilePath(t *testing.T) {
	w := &Worker{cfg: &config.Config{}}
	w.cfg.Migration.StateDir = "/opt/cpmigrate/state"
	w.cfg.Migration.CPanelServers = map[string]config.SSHHost{"web8": {}, "../x": {}}
	if p, err := w.HashFilePath("web8"); err != nil || p != "/opt/cpmigrate/state/mail-hashes/web8.passwd" {
		t.Errorf("path %q, %v", p, err)
	}
	for _, bad := range []string{"../x", "web9", ""} {
		if _, err := w.HashFilePath(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestMailSSHMessage(t *testing.T) {
	ms := source.MailServer{Host: "mail-box1.test.be", Port: 22, Login: "root", Key: "/root/.ssh/cpmigrate_mail"}
	for problem, want := range map[string]string{
		"":                    "web8 logs in on mail-box1.test.be as root",
		source.SSHDenied:      "add the SSH key (the public half of /root/.ssh/cpmigrate_mail) to the CP4 mail server mail-box1.test.be, for root",
		source.SSHNoKey:       "There is no mail key at /root/.ssh/cpmigrate_mail on web8",
		source.SSHUnreachable: "web8 cannot reach mail-box1.test.be on port 22",
		source.SSHNoBase:      "/data/vmail does not exist there",
	} {
		if got := mailSSHMessage(problem, "x", "web8", "mail-box1.test.be", ms, "/data/vmail"); !strings.Contains(got, want) {
			t.Errorf("%q: %q lacks %q", problem, got, want)
		}
	}
}
