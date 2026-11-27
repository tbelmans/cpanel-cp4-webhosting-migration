package aifix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/xenius/cpanel-migration/internal/rewrite"
)

// Site is the account's copy on the CP4 web server, as the tools see it.
// Paths are relative to the account's home; the implementation runs
// everything as the account itself and must refuse a path that leaves the
// home through a symlink (the tools already refuse ".." and absolute paths).
type Site interface {
	ListDir(ctx context.Context, dir string) (string, error)
	// ReadFile returns a text file. It fails on a missing, binary or
	// oversized file.
	ReadFile(ctx context.Context, file string) (string, error)
	// Search greps file contents under dir for an extended regular
	// expression; name limits it to files of that name pattern ("*.php").
	Search(ctx context.Context, pattern, dir, name string) (string, error)
	// WriteFile replaces or creates a file. The first time it changes an
	// existing file it keeps the original as <file>.pre-ai. created reports
	// that the file did not exist.
	WriteFile(ctx context.Context, file, content string) (created bool, err error)
	// Restore undoes WriteFile: it puts <file>.pre-ai back, or removes a
	// file that was created.
	Restore(ctx context.Context, file string, created bool) error
	// PHPLint runs "php -l" with the website's PHP version.
	PHPLint(ctx context.Context, file string) (ok bool, output string, err error)
	// Logs are the recent web server and PHP error log lines.
	Logs(ctx context.Context) (string, error)
	PHPInfo(ctx context.Context) (string, error)
	// DBSchema lists tables and columns, never rows. database is the name
	// on the cPanel server; "" is the account's first database.
	DBSchema(ctx context.Context, database string) (string, error)
	// FetchPage requests a path of the website from the CP4 server.
	FetchPage(ctx context.Context, urlPath string) (string, error)
	// ComparePage compares that path with the original website.
	ComparePage(ctx context.Context, urlPath string) (string, error)
}

// Change is one file the repair changed.
type Change struct {
	Path    string `json:"path"` // relative to the home
	Created bool   `json:"created,omitempty"`
	Lines   int    `json:"lines"`  // lines added or replaced
	Reason  string `json:"reason"` // the model's own words
}

// Limits on what one run may change.
const (
	maxChangedFiles = 5
	maxChangedLines = 200
	maxFileBytes    = 512 << 10 // of a file the tools write
	maxResultBytes  = 24 << 10  // of one tool result
	readLines       = 400       // default page of read_file
)

// Report is the model's own conclusion, given through the report tool.
type Report struct {
	Cause      string   `json:"cause"`
	Category   string   `json:"category"`
	NeedsHuman []string `json:"needs_human"`
}

// The categories of a Report.
const (
	CategoryMigration = "migration" // caused by the move: the kind this tool repairs
	CategoryPlatform  = "platform"  // CP4 cannot run the site as it is
	CategorySource    = "source"    // broken on the cPanel server too
	CategoryUnknown   = "unknown"
)

// session is one run's state: what was read, what was changed.
type session struct {
	site     Site
	mask     *masker
	roots    []string // folders the tools may write in, relative to the home
	readOnly bool
	logf     func(level, format string, a ...any)

	mu       sync.Mutex
	original map[string]string // content before the first change; "" for a created file
	created  map[string]bool
	changes  map[string]*Change
	order    []string
	report   *Report
}

func newSession(site Site, dbs []DB, roots []string, readOnly bool, logf func(string, string, ...any)) *session {
	if logf == nil {
		logf = func(string, string, ...any) {}
	}
	return &session{
		site: site, mask: newMasker(dbs), roots: roots, readOnly: readOnly, logf: logf,
		original: map[string]string{}, created: map[string]bool{}, changes: map[string]*Change{},
	}
}

// earlier tells the session which files a previous run on this account
// created: such a file has no original, so it never held a secret.
func (s *session) earlier(changes []Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range changes {
		if c.Created {
			if _, seen := s.original[c.Path]; !seen {
				s.original[c.Path] = ""
			}
		}
	}
}

// pristine is a file as the migration left it, before any repair run
// touched it: what it was before this run's first change, or its .pre-ai
// copy from an earlier run, or (untouched so far) what it is now.
func (s *session) pristine(ctx context.Context, p, now string) string {
	s.mu.Lock()
	orig, seen := s.original[p]
	s.mu.Unlock()
	if seen {
		return orig
	}
	if kept, err := s.site.ReadFile(ctx, p+".pre-ai"); err == nil {
		return kept
	}
	return now
}

// Changes are the files changed so far, in the order they were first changed.
func (s *session) Changes() []Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Change, 0, len(s.order))
	for _, p := range s.order {
		out = append(out, *s.changes[p])
	}
	return out
}

// ---- paths -------------------------------------------------------------------

// clean turns a path the model gave into one relative to the home, or
// refuses it. "" and "." are the home itself.
func clean(p string) (string, error) {
	p = strings.TrimSpace(p)
	if strings.ContainsAny(p, "\x00\n\r") {
		return "", errors.New("the path has a control character in it")
	}
	p = strings.TrimPrefix(p, "~/")
	if strings.HasPrefix(p, "/") {
		return "", errors.New("give the path relative to the account's home, not an absolute path")
	}
	p = path.Clean(p)
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", errors.New("the path leaves the account's home")
	}
	if sensitive(p) {
		return "", fmt.Errorf("%s is off limits: keys and credential files are not for this tool", p)
	}
	return p, nil
}

// Folders and files that hold keys or logins of the account itself. A
// repair never needs them, so no tool reads them, also not a search that
// starts in a folder above them.
var (
	sensitiveDirs  = []string{".ssh", ".gnupg", ".htpasswds", ".aws", ".docker"}
	sensitiveFiles = []string{
		".my.cnf", ".mylogin.cnf", ".netrc", ".pgpass", ".npmrc", ".git-credentials",
		".bash_history", ".mysql_history", ".zsh_history", ".htpasswd",
		".migrate-*.cnf", "id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
		"*.pem", "*.key", "*.p12", "*.pfx", "*.ppk",
	}
)

// sensitive reports whether a path (relative to the home) is, or is inside,
// one of those.
func sensitive(p string) bool {
	parts := strings.Split(p, "/")
	for _, part := range parts {
		for _, d := range sensitiveDirs {
			if part == d {
				return true
			}
		}
	}
	base := strings.ToLower(parts[len(parts)-1])
	for _, pat := range sensitiveFiles {
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

// writable refuses the paths a repair has no business changing.
func (s *session) writable(p string) error {
	if s.readOnly {
		return errors.New("this run only reads: nothing can be changed")
	}
	if p == "." {
		return errors.New("that is a folder")
	}
	base := path.Base(p)
	for _, suffix := range []string{".pre-ai", ".pre-migration"} {
		if strings.HasSuffix(base, suffix) {
			return fmt.Errorf("%s is a backup copy and stays as it is", p)
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".git" {
			return errors.New("files inside .git stay as they are")
		}
	}
	for _, r := range s.roots {
		if p == r || strings.HasPrefix(p, strings.TrimSuffix(r, "/")+"/") {
			return nil
		}
	}
	return fmt.Errorf("%s is outside the website's folders (%s): only files in those can be changed", p, strings.Join(s.roots, ", "))
}

// ---- changing files ----------------------------------------------------------

// changedLines counts the lines of now that before did not have.
func changedLines(before, now string) int {
	have := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		have[l]++
	}
	n := 0
	for _, l := range strings.Split(now, "\n") {
		if have[l] > 0 {
			have[l]--
			continue
		}
		n++
	}
	if n == 0 && before != now {
		n = 1 // only lines removed
	}
	return n
}

// apply writes content (real values, not masked) to file p, within the
// run's limits. A PHP file that no longer parses is put back as it was.
func (s *session) apply(ctx context.Context, p, content, reason string, existed bool, before string) (string, error) {
	if len(content) > maxFileBytes {
		return "", fmt.Errorf("the file would be %d bytes; this tool writes at most %d", len(content), maxFileBytes)
	}
	if strings.ContainsRune(content, 0) {
		return "", errors.New("only text files can be written")
	}
	if strings.TrimSpace(reason) == "" {
		return "", errors.New("give the reason for this change")
	}

	s.mu.Lock()
	orig, seen := s.original[p]
	if !seen {
		orig = before
	}
	lines := changedLines(orig, content)
	total := lines
	for q, c := range s.changes {
		if q != p {
			total += c.Lines
		}
	}
	files := len(s.changes)
	if _, already := s.changes[p]; !already {
		files++
	}
	s.mu.Unlock()
	if files > maxChangedFiles {
		return "", fmt.Errorf("this run already changed %d files, the most it may: report what is left for a person", maxChangedFiles)
	}
	if total > maxChangedLines {
		return "", fmt.Errorf("that would bring this run to %d changed lines; the limit is %d. A repair this size is for a person: report it", total, maxChangedLines)
	}

	created, err := s.site.WriteFile(ctx, p, content)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(strings.ToLower(p), ".php") {
		if ok, out, lerr := s.site.PHPLint(ctx, p); lerr == nil && !ok {
			// Back to what it was before this call, not before the run.
			if existed {
				_, _ = s.site.WriteFile(ctx, p, before)
			} else {
				_ = s.site.Restore(ctx, p, true)
			}
			s.logf("warn", "AI: change to %s undone, PHP no longer parsed it", p)
			return "", fmt.Errorf("the change was undone because PHP cannot parse the file any more:\n%s", s.mask.Mask(out))
		}
	}

	s.mu.Lock()
	if !seen {
		s.original[p] = before
		s.created[p] = created && !existed
	}
	c := s.changes[p]
	if c == nil {
		c = &Change{Path: p, Created: s.created[p]}
		s.changes[p] = c
		s.order = append(s.order, p)
	}
	c.Lines, c.Reason = lines, strings.TrimSpace(reason)
	s.mu.Unlock()

	what := "changed"
	if !existed {
		what = "created"
	}
	s.logf("info", "AI: %s %s (%d line(s)): %s", what, p, lines, strings.TrimSpace(reason))
	return fmt.Sprintf("%s %s. %d of %d changed lines and %d of %d files used by this run.", what, p, total, maxChangedLines, files, maxChangedFiles), nil
}

// ---- the tools ---------------------------------------------------------------

type tool struct {
	name, description string
	schema            anthropic.BetaToolInputSchemaParam
	run               func(ctx context.Context, input json.RawMessage) (string, error)
}

func (t tool) Name() string                                    { return t.name }
func (t tool) Description() string                             { return t.description }
func (t tool) InputSchema() anthropic.BetaToolInputSchemaParam { return t.schema }
func (t tool) Execute(ctx context.Context, input json.RawMessage) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	out, err := t.run(ctx, input)
	if err != nil {
		return nil, err
	}
	if out == "" {
		out = "(nothing)"
	}
	return []anthropic.BetaToolResultBlockParamContentUnion{{OfText: &anthropic.BetaTextBlockParam{Text: out}}}, nil
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func schema(required []string, props map[string]any) anthropic.BetaToolInputSchemaParam {
	return anthropic.BetaToolInputSchemaParam{Properties: props, Required: required}
}

// limit keeps a tool result to a size, and says so when it cut.
func limit(out, how string) string {
	if len(out) <= maxResultBytes {
		return out
	}
	cut := out[:maxResultBytes]
	if i := strings.LastIndexByte(cut, '\n'); i > maxResultBytes/2 {
		cut = cut[:i]
	}
	return cut + fmt.Sprintf("\n[cut off here: %d of %d bytes shown. %s]", len(cut), len(out), how)
}

// tools are what the model can do. The write tools are left out of a run
// that only reads.
func (s *session) tools() []anthropic.BetaTool {
	read := []anthropic.BetaTool{
		tool{"list_dir", "List a folder of the account on the CP4 server (names, sizes, dates).",
			schema(nil, map[string]any{"path": str("Folder, relative to the account's home. Leave out for the home itself.")}),
			s.listDir},
		tool{"read_file", "Read a text file of the account on the CP4 server, with line numbers. Passwords and keys are shown as stand-ins such as {{DB_PASSWORD}} or ‹secret:3›; write them back exactly like that when you edit the file.",
			schema([]string{"path"}, map[string]any{
				"path":       str("File, relative to the account's home."),
				"start_line": map[string]any{"type": "integer", "description": "First line to show (1 when left out)."},
				"max_lines":  map[string]any{"type": "integer", "description": fmt.Sprintf("How many lines to show (%d when left out).", readLines)},
			}), s.readFile},
		tool{"search_files", "Search file contents on the CP4 server with an extended regular expression (grep -E). Use it to find where a site keeps its database settings, an old path or a host name.",
			schema([]string{"pattern"}, map[string]any{
				"pattern": str("Extended regular expression."),
				"path":    str("Folder to search, relative to the home. Leave out for the website's folders."),
				"name":    str("Only files whose name matches this shell pattern, e.g. *.php or .htaccess."),
			}), s.search},
		tool{"read_logs", "The recent lines of the web server and PHP error logs of this account on CP4. Request a page with fetch_page first if you want to see what that request logs.",
			schema(nil, map[string]any{}), s.logs},
		tool{"fetch_page", "Request a path of the website from the CP4 server (not the live site) and return the HTTP status and the text of the page.",
			schema([]string{"path"}, map[string]any{"path": str("Path with query, e.g. / or /contact.php?id=2.")}), s.fetch},
		tool{"compare_page", "Compare a path on the CP4 server with the same path on the original website: both HTTP statuses and how similar the pages are. This is the check the migration must pass.",
			schema([]string{"path"}, map[string]any{"path": str("Path with query, e.g. /.")}), s.compare},
		tool{"php_info", "The PHP version of the website on CP4, its loaded extensions and the .user.ini files of the website's folders.",
			schema(nil, map[string]any{}), s.phpInfo},
		tool{"db_schema", "The tables and columns of one of the account's databases on CP4. It never returns rows.",
			schema(nil, map[string]any{"database": str("The database's name on the cPanel server. Leave out for the account's first database.")}), s.dbSchema},
		tool{"report", "Give your conclusion. Call it once, when you are done, whether or not you changed anything.",
			schema([]string{"cause", "category"}, map[string]any{
				"cause": str("What makes the copy on CP4 differ from the original, with the evidence (file, line, log message)."),
				"category": map[string]any{"type": "string", "enum": []string{CategoryMigration, CategoryPlatform, CategorySource, CategoryUnknown},
					"description": "migration: caused by the move and repairable in the site's files. platform: CP4 cannot run the site as it is (PHP or MySQL version, missing extension). source: broken on the original server too. unknown: not found."},
				"needs_human": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "What a person still has to do or decide, one item each. Empty when nothing."},
			}), s.doReport},
	}
	if s.readOnly {
		return read
	}
	reason := str("One sentence: what this change repairs and why it is needed on CP4.")
	return append(read,
		tool{"replace_in_file", "Change part of a file: replace old_text (which must occur exactly once, unless replace_all) by new_text. The original is kept as <file>.pre-ai. Use {{DB_HOST}}, {{DB_NAME}}, {{DB_USER}} and {{DB_PASSWORD}} for the CP4 database; they are filled in on the server. {{DB_PASSWORD}} can only take the place of the password that is there, as the whole value of that setting, in the config file that holds the database settings. A ‹secret:N› stays where it is: in its own file, as the value of its own setting.",
			schema([]string{"path", "old_text", "new_text", "reason"}, map[string]any{
				"path":        str("File, relative to the account's home."),
				"old_text":    str("The exact text to replace, as read_file showed it (without the line numbers)."),
				"new_text":    str("What to put in its place."),
				"replace_all": map[string]any{"type": "boolean", "description": "Replace every occurrence."},
				"reason":      reason,
			}), s.replaceInFile},
		tool{"write_file", "Create a file, or replace a whole file. Prefer replace_in_file for a file that exists. A new file cannot hold passwords, keys or the database login.",
			schema([]string{"path", "content", "reason"}, map[string]any{
				"path": str("File, relative to the account's home."), "content": str("The whole new content."), "reason": reason,
			}), s.writeFile},
		tool{"set_php_ini", "Set PHP settings for one website folder in its .user.ini (PHP runs as FPM on CP4, so php_value lines in .htaccess do not work).",
			schema([]string{"dir", "settings", "reason"}, map[string]any{
				"dir":      str("The website folder, relative to the home."),
				"settings": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "php.ini name to value, e.g. {\"display_errors\": \"Off\"}."},
				"reason":   reason,
			}), s.setPHPIni},
		tool{"php_lint", "Check that PHP can parse a file (php -l).",
			schema([]string{"path"}, map[string]any{"path": str("File, relative to the account's home.")}), s.lint},
	)
}

func decode(input json.RawMessage, v any) error {
	if err := json.Unmarshal(input, v); err != nil {
		return fmt.Errorf("the input is not what this tool takes: %v", err)
	}
	return nil
}

func (s *session) listDir(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := clean(in.Path)
	if err != nil {
		return "", err
	}
	s.logf("info", "AI: list %s", p)
	out, err := s.site.ListDir(ctx, p)
	return limit(out, "List a subfolder to see more."), err
}

func (s *session) readFile(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		MaxLines  int    `json:"max_lines"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := clean(in.Path)
	if err != nil {
		return "", err
	}
	content, err := s.site.ReadFile(ctx, p)
	if err != nil {
		return "", err
	}
	lines := strings.Split(s.mask.Mask(content), "\n")
	start, n := max(in.StartLine, 1), in.MaxLines
	if n <= 0 {
		n = readLines
	}
	if start > len(lines) {
		return "", fmt.Errorf("%s has %d lines", p, len(lines))
	}
	end := min(start-1+n, len(lines))
	s.logf("info", "AI: read %s (lines %d-%d of %d)", p, start, end, len(lines))
	var b strings.Builder
	for i := start - 1; i < end; i++ {
		fmt.Fprintf(&b, "%d\t%s\n", i+1, lines[i])
	}
	out := limit(b.String(), "Ask for fewer lines with start_line and max_lines.")
	if end < len(lines) && !strings.Contains(out, "[cut off here") {
		out += fmt.Sprintf("[lines %d-%d of %d shown; read on with start_line=%d]", start, end, len(lines), end+1)
	}
	return out, nil
}

func (s *session) search(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Name    string `json:"name"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Pattern) == "" {
		return "", errors.New("give a pattern")
	}
	if strings.ContainsAny(in.Name, "/\x00\n") {
		return "", errors.New("name is a file name pattern, without folders")
	}
	dirs := s.roots
	if strings.TrimSpace(in.Path) != "" {
		p, err := clean(in.Path)
		if err != nil {
			return "", err
		}
		dirs = []string{p}
	}
	s.logf("info", "AI: search %q in %s", in.Pattern, strings.Join(dirs, ", "))
	var b strings.Builder
	for _, d := range dirs {
		out, err := s.site.Search(ctx, in.Pattern, d, in.Name)
		if err != nil {
			return "", err
		}
		// The server leaves key and credential files out of the search
		// already; a match in one is dropped here as well.
		for _, line := range strings.SplitAfter(out, "\n") {
			if file, _, ok := strings.Cut(line, ":"); line == "" || (ok && sensitive(path.Clean(file))) {
				continue
			}
			b.WriteString(line)
		}
	}
	if b.Len() == 0 {
		return "no match", nil
	}
	return limit(s.mask.Mask(b.String()), "Narrow the pattern, the folder or the file name."), nil
}

func (s *session) logs(ctx context.Context, _ json.RawMessage) (string, error) {
	s.logf("info", "AI: read the error logs")
	out, err := s.site.Logs(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "the error logs hold nothing recent", nil
	}
	return limit(s.mask.MaskLog(out), "These are the most frequent messages."), nil
}

func urlPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, " \x00\n\r") {
		return "", errors.New("give a path on this website that starts with one /, e.g. /index.php?id=1")
	}
	return p, nil
}

func (s *session) fetch(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := urlPath(in.Path)
	if err != nil {
		return "", err
	}
	s.logf("info", "AI: fetch %s from CP4", p)
	out, err := s.site.FetchPage(ctx, p)
	return limit(s.mask.MaskLog(out), "This is the start of the page."), err
}

func (s *session) compare(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := urlPath(in.Path)
	if err != nil {
		return "", err
	}
	s.logf("info", "AI: compare %s with the original", p)
	out, err := s.site.ComparePage(ctx, p)
	return limit(s.mask.MaskLog(out), "This is the start of the comparison."), err
}

func (s *session) phpInfo(ctx context.Context, _ json.RawMessage) (string, error) {
	s.logf("info", "AI: read the PHP version, extensions and settings")
	out, err := s.site.PHPInfo(ctx)
	return limit(s.mask.Mask(out), ""), err
}

func (s *session) dbSchema(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Database string `json:"database"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if _, ok := s.mask.db(in.Database); !ok {
		return "", fmt.Errorf("%q is not a database of this account", in.Database)
	}
	s.logf("info", "AI: read the tables of database %s", orFirst(in.Database))
	out, err := s.site.DBSchema(ctx, in.Database)
	return limit(out, "Tables are listed in name order."), err
}

func orFirst(s string) string {
	if s == "" {
		return "(the first)"
	}
	return s
}

func (s *session) doReport(_ context.Context, input json.RawMessage) (string, error) {
	var r Report
	if err := decode(input, &r); err != nil {
		return "", err
	}
	switch r.Category {
	case CategoryMigration, CategoryPlatform, CategorySource, CategoryUnknown:
	default:
		return "", fmt.Errorf("category is one of %s, %s, %s, %s", CategoryMigration, CategoryPlatform, CategorySource, CategoryUnknown)
	}
	if strings.TrimSpace(r.Cause) == "" {
		return "", errors.New("give the cause")
	}
	s.mu.Lock()
	s.report = &r
	s.mu.Unlock()
	return "Noted. Verification runs again now if you changed anything; end your turn.", nil
}

func (s *session) replaceInFile(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path       string `json:"path"`
		OldText    string `json:"old_text"`
		NewText    string `json:"new_text"`
		ReplaceAll bool   `json:"replace_all"`
		Reason     string `json:"reason"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := clean(in.Path)
	if err != nil {
		return "", err
	}
	if err := s.writable(p); err != nil {
		return "", err
	}
	if in.OldText == "" {
		return "", errors.New("old_text is empty: use write_file to create a file")
	}
	before, err := s.site.ReadFile(ctx, p)
	if err != nil {
		return "", err
	}
	if !s.mask.RoundTrips(before) {
		return "", fmt.Errorf("%s holds text that looks like a stand-in for a secret, so it cannot be edited safely through this tool: report the change for a person", p)
	}
	masked := s.mask.Mask(before)
	switch n := strings.Count(masked, in.OldText); {
	case n == 0:
		return "", fmt.Errorf("old_text does not occur in %s as read_file shows it (check spaces, tabs and line ends)", p)
	case n > 1 && !in.ReplaceAll:
		return "", fmt.Errorf("old_text occurs %d times in %s: give more of the surrounding text, or set replace_all", n, p)
	}
	next := strings.ReplaceAll(masked, in.OldText, in.NewText)
	if err := s.standIns(p, true, s.pristine(ctx, p, before), next); err != nil {
		return "", err
	}
	real, err := s.mask.Unmask(next)
	if err != nil {
		return "", err
	}
	if real == before {
		return "", errors.New("that changes nothing in the file")
	}
	return s.apply(ctx, p, real, in.Reason, true, before)
}

// Files a web server hands out as they are. The database password is never
// written into one.
var staticTypes = []string{".txt", ".html", ".htm", ".js", ".css", ".svg", ".md", ".csv", ".log", ".htaccess"}

// standIns decides whether the stand-ins in text the model wants written to
// file p may be turned back into real values there. What a site's files and
// logs say reaches the model, and could tell it to copy a password to where
// a visitor can fetch it. So the decision never rests on anything the model
// could have arranged: it is taken against the file as the migration left
// it (pristine), and a real value only goes back into a place of the kind
// it came from.
//
//   - A new file, or one a repair run created, gets none.
//   - A ‹secret:N› only into the file it was read from.
//   - A real value only as the whole value of a place where a password, key
//     or token is set (the places Mask hides), never in other code or text.
//   - The file ends up with no more such places holding a real value than
//     it had: one secret can take the place of another, none can be added.
//   - The CP4 database password, in addition, only into a file that named
//     one of the account's databases, and never into a file served as it is.
//
// {{DB_HOST}}, {{DB_NAME}} and {{DB_USER}} are not secrets (the model is
// told those values) and are not restricted. next is in masked form.
func (s *session) standIns(p string, existed bool, pristine, next string) error {
	inSlot, stray := standInSlots(next)
	if inSlot+stray == 0 {
		return nil
	}
	if !existed || pristine == "" {
		return errors.New("a file this tool creates cannot hold passwords or keys: those stay in the files they are in")
	}
	password := strings.Contains(next, "{{DB_PASSWORD")
	if password {
		lower := strings.ToLower(p)
		for _, ext := range staticTypes {
			if strings.HasSuffix(lower, ext) {
				return fmt.Errorf("%s is served to visitors as it is: the database password is not written into such a file", p)
			}
		}
	}
	was := s.mask.Mask(pristine)
	for _, t := range reSecretToken.FindAllString(next, -1) {
		if !strings.Contains(was, t) {
			return fmt.Errorf("%s was read from another file: a secret stays in the file it came from", t)
		}
	}
	if stray > 0 {
		return errors.New("a password or key can only be written as the whole value of the setting that holds it (as in $db_pass = '{{DB_PASSWORD}}';), not into other code or text")
	}
	if had, _ := standInSlots(was); inSlot > had {
		return fmt.Errorf("%s would hold %d passwords or keys where it had %d: a secret can replace the one that was there, none can be added", p, inSlot, had)
	}
	if !password {
		return nil
	}
	if strings.Contains(was, "{{DB_PASSWORD") {
		return nil // it held the CP4 password already
	}
	for _, d := range s.mask.dbs {
		names := []string{d.Source, d.Name, d.User}
		if i := strings.IndexByte(d.Source, '_'); i >= 3 {
			names = append(names, d.Source[:i+1]) // cPanel's prefix of the account's database names and users
		}
		for _, n := range names {
			if n != "" && strings.Contains(pristine, n) {
				return nil
			}
		}
	}
	return fmt.Errorf("%s did not name a database of this account: the database password is only written into the config file that holds the database settings", p)
}

func (s *session) writeFile(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Reason  string `json:"reason"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := clean(in.Path)
	if err != nil {
		return "", err
	}
	if err := s.writable(p); err != nil {
		return "", err
	}
	before, rerr := s.site.ReadFile(ctx, p)
	existed := rerr == nil
	if existed && !s.mask.RoundTrips(before) {
		return "", fmt.Errorf("%s holds text that looks like a stand-in for a secret, so it cannot be replaced safely through this tool: report the change for a person", p)
	}
	if !existed && strings.HasSuffix(strings.ToLower(p), ".php") {
		return "", errors.New("a repair does not add PHP files to a customer's website: change the file that is wrong, or report it")
	}
	pristine := ""
	if existed {
		pristine = s.pristine(ctx, p, before)
	}
	if err := s.standIns(p, existed, pristine, in.Content); err != nil {
		return "", err
	}
	real, err := s.mask.Unmask(in.Content)
	if err != nil {
		return "", err
	}
	if existed && real == before {
		return "", errors.New("that changes nothing in the file")
	}
	return s.apply(ctx, p, real, in.Reason, existed, before)
}

func (s *session) setPHPIni(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Dir      string            `json:"dir"`
		Settings map[string]string `json:"settings"`
		Reason   string            `json:"reason"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	d, err := clean(in.Dir)
	if err != nil {
		return "", err
	}
	if len(in.Settings) == 0 {
		return "", errors.New("give at least one setting")
	}
	for k, v := range in.Settings {
		if strings.ContainsAny(k+v, "\n\r\x00") || strings.TrimSpace(k) == "" {
			return "", errors.New("a setting's name and value are one line each")
		}
	}
	p := path.Join(d, ".user.ini")
	if err := s.writable(p); err != nil {
		return "", err
	}
	before, rerr := s.site.ReadFile(ctx, p)
	existed := rerr == nil
	if !existed {
		before = ""
	}
	next, keys := rewrite.UserINI(before, in.Settings)
	if len(keys) == 0 {
		return "", errors.New("the .user.ini already has these values")
	}
	return s.apply(ctx, p, next, in.Reason, existed, before)
}

func (s *session) lint(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	p, err := clean(in.Path)
	if err != nil {
		return "", err
	}
	ok, out, err := s.site.PHPLint(ctx, p)
	if err != nil {
		return "", err
	}
	if ok {
		return "PHP parses " + p + " without errors.", nil
	}
	return "PHP cannot parse " + p + ":\n" + s.mask.Mask(out), nil
}
