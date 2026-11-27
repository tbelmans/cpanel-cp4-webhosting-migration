// Package aifix lets Claude find out why a migrated website differs from
// the original and repair what the move itself broke: database settings in
// a config file the migrator does not know, paths of the old server,
// .htaccess lines CP4 refuses, PHP settings.
//
// The model works only through the tools in tools.go, on the account's copy
// on the CP4 server. It cannot run commands, cannot reach the cPanel server,
// DNS or the CP4 API, and never sees a password (mask.go). What it may
// change is limited in code, and every changed file keeps its original as
// <file>.pre-ai. Whether a repair worked is not the model's call: the
// migration's own verification runs again afterwards.
package aifix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// Config is migration.ai in the config file.
type Config struct {
	APIKey string `json:"api_key"` // Anthropic API key; without it the repair step is off
	// Auto repairs after every failed verification. The dashboard's switch
	// is stored and wins over this.
	Auto             bool     `json:"auto"`
	Model            string   `json:"model"`              // default claude-opus-5-5
	Effort           string   `json:"effort"`             // low, medium, high (default), xhigh, max
	MaxRunsPerJob    int      `json:"max_runs_per_job"`   // default 2
	MaxRunsPerDay    int      `json:"max_runs_per_day"`   // default 100
	MaxIterations    int      `json:"max_iterations"`     // API calls per run, default 40
	TaskBudgetTokens int      `json:"task_budget_tokens"` // what one run may spend, default 150000
	PlatformNotes    []string `json:"platform_notes"`     // known limits of the platform, told to the model
	BaseURL          string   `json:"base_url"`           // empty: Anthropic's API
}

// Ready reports whether the repair step can run.
func (c Config) Ready() bool { return c.APIKey != "" }

// Defaults fills in what the config file left out.
func (c *Config) Defaults() {
	if c.Model == "" {
		c.Model = "claude-opus-5-5"
	}
	if c.Effort == "" {
		c.Effort = "high"
	}
	if c.MaxRunsPerJob <= 0 {
		c.MaxRunsPerJob = 2
	}
	if c.MaxRunsPerDay <= 0 {
		c.MaxRunsPerDay = 100
	}
	if c.MaxIterations <= 0 {
		c.MaxIterations = 40
	}
	if c.TaskBudgetTokens < 20000 { // the API's minimum
		c.TaskBudgetTokens = 150000
	}
}

// Input is what one run is told about the account.
type Input struct {
	Domain     string
	PHPVersion string   // of the website on the cPanel server
	SourceHome string   // /home/<user> on cPanel
	TargetHome string   // the account's home on CP4
	SiteDirs   []string // the website folders, relative to the home; the only ones that can be changed
	Databases  []DB
	// Notes is what verification found; Diagnosis what the fixed rules made
	// of the logs.
	Notes     string
	Diagnosis string
	// Earlier are the changes of a previous run on this account, when
	// verification failed again after them.
	Earlier []Change
	// ReadOnly leaves the write tools out: a diagnosis.
	ReadOnly bool
}

// Usage is what a run cost in tokens.
type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// Result of a run.
type Result struct {
	Report  *Report // nil when the model never gave one
	Summary string  // the model's last words
	Changes []Change
	Usage   Usage
	Calls   int // API calls made
	// Stopped says why a run ended early: "" (it finished), "limit" (the
	// iteration limit), "refusal", "length" or "context".
	Stopped string
	Model   string // the model that answered last
}

const systemPrompt = `You repair websites that were just copied from a cPanel shared hosting server to a new hosting platform, CP4. The copy on CP4 is not live yet: visitors still reach the old server. A check compared the two and found that the copy answers differently. Your job is to find out why and, when the move itself is the cause, to repair the copy.

How the move works, so you know what to expect:
- The whole home was copied with rsync from /home/<user> on cPanel to the account's home on CP4. The databases were dumped and loaded into MySQL on a separate CP4 database server, under new names, users and passwords.
- The migrator already rewrote the database settings it recognises (WordPress wp-config.php, Laravel .env, Joomla configuration.php, MODX, CMS Builder), replaced /home/<user> paths in .htaccess and those config files, and commented out php_value lines and cPanel PHP handlers in .htaccess (PHP runs as FPM on CP4, behind a proxy that ends TLS).
- A file the migrator changed has its original next to it as <file>.pre-migration.

What usually breaks, and is yours to repair:
- Database host, name, user or password in a config file the migrator does not know (a custom CMS, an include file). The old host is almost always "localhost"; on CP4 the database is on another machine.
- Paths of the old server written into code or settings (/home/<user>/..., session or upload folders).
- .htaccess lines CP4's Apache refuses, redirect rules that loop behind the proxy, a different index file order.
- PHP settings the site relied on, which belong in the folder's .user.ini on CP4.

What is not yours to repair. Find the evidence, report it, and change nothing for it:
- The platform cannot run the site as it is: the code needs a PHP or MySQL feature this server does not have, or a missing PHP extension. Rewriting a customer's application to work around that is not a repair.
- The site is broken on the old server as well.
- Differences that are not errors: content that changes on every request, a counter, a date.

How to work:
- Start from the evidence you are given, then look: fetch the failing page from CP4, read the error logs, find the file the error names. Read before you change.
- Make the smallest change that repairs the cause, in the file where the cause is. Do not tidy, modernise or improve anything else: this is a customer's site and the goal is that it behaves as it did on the old server.
- Never make the check pass by hiding a problem (turning errors off while the page is still broken, replacing a page by a copy of its output, and the like).
- Passwords and keys reach you as stand-ins such as {{DB_PASSWORD}} or ‹secret:3›. Keep them exactly as they are in text you write back. To set the CP4 database in a config file, write {{DB_HOST}}, {{DB_NAME}}, {{DB_USER}} and {{DB_PASSWORD}}; the real values are filled in on the server.
- After a change, check it: fetch or compare the page again and read the logs.
- You have a limited number of steps, and one run may change at most 5 files and 200 lines. If the repair needs more than that, it is for a person: say what is needed.
- When you are done, call report once, then end with a short plain-language summary for the operator: the cause, what you changed and why, and what a person still has to do. No headings, no bullet lists unless you list changed files.`

// context is the first user message: the facts of this account.
func (in Input) context(cfg Config) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Website: %s\n", in.Domain)
	fmt.Fprintf(&b, "PHP version on the cPanel server: %s\n", orUnknown(in.PHPVersion))
	fmt.Fprintf(&b, "Home on cPanel (old paths): %s\n", in.SourceHome)
	fmt.Fprintf(&b, "Home on CP4 (all tool paths are relative to it): %s\n", in.TargetHome)
	fmt.Fprintf(&b, "Website folders (the only ones you can change): %s\n", strings.Join(in.SiteDirs, ", "))
	if len(in.Databases) == 0 {
		b.WriteString("Databases: the account has none.\n")
	}
	for i, d := range in.Databases {
		suffix := ""
		if i > 0 {
			suffix = ":" + d.Source
		}
		fmt.Fprintf(&b, "Database %q on cPanel is now on CP4: host %s, name %s, user %s, password {{DB_PASSWORD%s}}", d.Source, d.Host, d.Name, d.User, suffix)
		if i > 0 {
			fmt.Fprintf(&b, " (placeholders for this one end in %s, e.g. {{DB_HOST%s}})", suffix, suffix)
		}
		b.WriteString("\n")
	}
	if len(cfg.PlatformNotes) > 0 {
		b.WriteString("\nKnown limits of this platform (a site that needs one of these cannot be repaired in its files: report it):\n")
		for _, n := range cfg.PlatformNotes {
			b.WriteString("- " + n + "\n")
		}
	}
	b.WriteString("\nWhat the check found (\"source\" is the old server, \"target\" is CP4):\n" + orUnknown(strings.TrimSpace(in.Notes)) + "\n")
	if d := strings.TrimSpace(in.Diagnosis); d != "" {
		b.WriteString("\nA first look at the logs on CP4:\n" + d + "\n")
	}
	if len(in.Earlier) > 0 {
		b.WriteString("\nAn earlier repair run already changed these files, and the check failed again afterwards (each original is next to it as <file>.pre-ai):\n")
		for _, c := range in.Earlier {
			fmt.Fprintf(&b, "- %s: %s\n", c.Path, c.Reason)
		}
	}
	if in.ReadOnly {
		b.WriteString("\nThis run only reads: find the cause and report the exact change a person should make.\n")
	}
	return b.String()
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Run lets the model examine the site and, unless the input says read
// only, repair it. logf receives one line per step for the job's log. The
// result is returned together with an error when the run broke off after
// it had already changed files.
func Run(ctx context.Context, cfg Config, in Input, site Site, logf func(level, format string, a ...any)) (*Result, error) {
	if !cfg.Ready() {
		return nil, errors.New("no API key (migration.ai.api_key)")
	}
	cfg.Defaults()
	if len(in.SiteDirs) == 0 {
		return nil, errors.New("the account's website folders are not known")
	}
	s := newSession(site, in.Databases, in.SiteDirs, in.ReadOnly, logf)
	s.earlier(in.Earlier)
	// The first message carries log lines and the check's notes: they are
	// masked like everything a tool returns.
	in.Notes, in.Diagnosis = s.mask.MaskLog(in.Notes), s.mask.MaskLog(in.Diagnosis)

	opts := []option.RequestOption{option.WithAPIKey(cfg.APIKey), option.WithMaxRetries(3), option.WithRequestTimeout(5 * time.Minute)}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	client := anthropic.NewClient(opts...)

	runner := client.Beta.Messages.NewToolRunner(s.tools(), anthropic.BetaToolRunnerParams{
		BetaMessageNewParams: anthropic.BetaMessageNewParams{
			Model:     anthropic.Model(cfg.Model),
			MaxTokens: 16000,
			System: []anthropic.BetaTextBlockParam{{
				Text: systemPrompt, CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
			}},
			// A breakpoint on the last block of every request: each call
			// reads the conversation so far from the cache.
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
			Messages:     []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(in.context(cfg)))},
			Thinking:     anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{}},
			OutputConfig: anthropic.BetaOutputConfigParam{
				Effort:     anthropic.BetaOutputConfigEffort(cfg.Effort),
				TaskBudget: anthropic.BetaTokenTaskBudgetParam{Total: int64(cfg.TaskBudgetTokens)},
			},
			// A request the model's safety checks decline is answered by
			// another model instead of ending the run.
			Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
			Betas: []anthropic.AnthropicBeta{
				anthropic.AnthropicBetaServerSideFallback2026_07_01,
				anthropic.AnthropicBetaTaskBudgets2026_03_13,
			},
		},
		MaxIterations: cfg.MaxIterations,
		// The whole conversation goes with every request, so nothing of it
		// is kept on a message thread at the API.
		DisableThread: true,
	})

	res := &Result{}
	var last *anthropic.BetaMessage
	for {
		msg, err := runner.NextMessage(ctx)
		if err != nil {
			res.Changes, res.Report = s.Changes(), s.report
			return res, fmt.Errorf("Claude API: %w", err)
		}
		if msg == nil {
			break
		}
		last = msg
		res.Calls++
		res.Model = string(msg.Model)
		res.Usage.Input += msg.Usage.InputTokens
		res.Usage.Output += msg.Usage.OutputTokens
		res.Usage.CacheRead += msg.Usage.CacheReadInputTokens
		res.Usage.CacheWrite += msg.Usage.CacheCreationInputTokens
		if t := text(msg); t != "" {
			res.Summary = t
		}
	}
	res.Changes, res.Report = s.Changes(), s.report
	if last == nil || last.StopReason == "" {
		return res, errors.New("Claude API: no usable answer")
	}
	switch last.StopReason {
	case anthropic.BetaStopReasonRefusal:
		res.Stopped = "refusal"
		res.Summary = strings.TrimSpace("The model declined to continue (" + string(last.StopDetails.Category) + "). " + last.StopDetails.Explanation)
	case anthropic.BetaStopReasonToolUse:
		res.Stopped = "limit" // still asking for tools when the iteration limit ended the run
	case anthropic.BetaStopReasonMaxTokens:
		res.Stopped = "length"
	case anthropic.BetaStopReasonModelContextWindowExceeded:
		res.Stopped = "context"
	}
	return res, nil
}

// text is the visible text of a message.
func text(msg *anthropic.BetaMessage) string {
	var parts []string
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok && strings.TrimSpace(t.Text) != "" {
			parts = append(parts, strings.TrimSpace(t.Text))
		}
	}
	return strings.Join(parts, "\n")
}
