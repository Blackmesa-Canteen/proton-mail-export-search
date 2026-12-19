// Command pmf searches a folder written by the Proton Mail Export Tool and
// exports the conversations it finds as raw .eml files.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/fixture"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/i18n"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/query"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/tui"
)

// version is overridden at release time with -ldflags "-X main.version=...".
var version = ""

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// cli carries what every subcommand needs.
type cli struct {
	ctx    context.Context
	t      *i18n.Strings
	stdout io.Writer
	stderr io.Writer
}

// usageError marks mistakes in how pmf was called (exit status 2).
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := &cli{ctx: ctx, t: i18n.For(i18n.Detect()), stdout: stdout, stderr: stderr}

	cmd, rest := "", args
	if len(args) > 0 {
		cmd, rest = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "search":
		err = c.search(rest)
	case "export":
		err = c.export(rest)
	case "check":
		err = c.check(rest)
	case "fixture":
		err = c.fixture(rest)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "pmf %s\n", versionString())
	case "help", "-h", "--help", "-help":
		fmt.Fprint(stdout, c.t.Usage)
	default:
		err = c.ui(args)
	}

	var ue *usageError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, c.t.Usage)
		return exitOK
	case errors.As(err, &ue):
		if ue.msg != "" {
			fmt.Fprintf(stderr, c.t.ErrPrefix+"\n\n", app.SanitizeLine(ue.msg))
		}
		fmt.Fprint(stderr, c.t.Usage)
		return exitUsage
	}
	fmt.Fprintf(stderr, c.t.ErrPrefix+"\n", app.Sanitize(err.Error()))
	return exitError
}

func versionString() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// common are the flags shared by the commands that open an export folder.
type common struct {
	dir, query, file string
	noCache, noDeep  bool
}

func (c *cli) flagSet(name string, o *common) *flag.FlagSet {
	fs := flag.NewFlagSet("pmf "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are reported once, by run
	fs.StringVar(&o.dir, "d", "", "")
	fs.StringVar(&o.query, "q", "", "")
	fs.StringVar(&o.file, "f", "", "")
	fs.BoolVar(&o.noCache, "no-cache", false, "")
	fs.BoolVar(&o.noDeep, "no-deep", false, "")
	return fs
}

// parse runs the flag set and rejects stray arguments.
func (c *cli) parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &usageError{err.Error()}
	}
	if fs.NArg() > 0 {
		return &usageError{fmt.Sprintf(c.t.ErrExtraArg, fs.Arg(0))}
	}
	return nil
}

// buildQuery merges the -f file into the query and parses it.
func (c *cli) buildQuery(o *common) (*query.Query, error) {
	raw := o.query
	if o.file != "" {
		terms, err := app.ReadTermFile(o.file)
		if err != nil {
			return nil, err
		}
		raw = app.MergeTerms(raw, terms)
	}
	q, err := query.Parse(raw)
	if err != nil {
		return nil, &usageError{err.Error()}
	}
	return q, nil
}

// open scans the folder and, unless disabled, waits for the body index so the
// answer is complete.
func (c *cli) open(o *common) (*app.Session, error) {
	scanP := c.progress(c.t.CLIScanning)
	s, err := app.Open(c.ctx, o.dir, app.OpenOptions{NoCache: o.noCache, Progress: scanP.update})
	scanP.finish()
	if err != nil {
		return nil, err
	}
	if s.CacheNote != "" {
		c.warn(s.CacheNote)
	}
	if o.noDeep {
		return s, nil
	}
	deepP := c.progress(c.t.CLIIndexing)
	err = s.BuildDeep(c.ctx, deepP.update)
	deepP.finish()
	if err != nil {
		if c.ctx.Err() != nil {
			return nil, err
		}
		// Only the cache could not be written; the index itself is complete.
		c.warn(err.Error())
	}
	return s, nil
}

func (c *cli) warn(msg string) {
	fmt.Fprintf(c.stderr, c.t.WarnPrefix+"\n", app.Sanitize(msg))
}

// progress prints "label: done/total" to stderr: redrawn in place on a
// terminal, otherwise only the final state so logs stay short.
type progress struct {
	w           io.Writer
	format      string
	tty         bool
	last        time.Time
	done, total int
	seen        bool
}

func (c *cli) progress(format string) *progress {
	return &progress{w: c.stderr, format: format, tty: isTerminal(c.stderr)}
}

func (p *progress) update(done, total int) {
	p.done, p.total, p.seen = done, total, true
	if !p.tty || time.Since(p.last) < 100*time.Millisecond {
		return
	}
	p.last = time.Now()
	fmt.Fprintf(p.w, "\r"+p.format, done, total)
}

func (p *progress) finish() {
	if !p.seen {
		return
	}
	if p.tty {
		fmt.Fprint(p.w, "\r")
	}
	fmt.Fprintf(p.w, p.format+"\n", p.done, p.total)
}

// isTerminal reports whether w is an interactive terminal. /dev/null is a
// character device too, so it is excluded explicitly.
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}

func (c *cli) ui(args []string) error {
	fs := flag.NewFlagSet("pmf", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	noCache := fs.Bool("no-cache", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &usageError{err.Error()}
	}
	if fs.NArg() > 1 {
		return &usageError{fmt.Sprintf(c.t.ErrExtraArg, fs.Arg(1))}
	}
	// A pipe or a file cannot host the full-screen UI; whoever ran pmf that
	// way most likely wants to know the subcommands.
	if !isTerminal(c.stdout) || !isTerminal(os.Stdin) {
		return &usageError{}
	}
	return tui.Run(c.ctx, tui.Options{Dir: fs.Arg(0), NoCache: *noCache, Lang: c.t.Lang})
}

func (c *cli) search(args []string) error {
	var o common
	fs := c.flagSet("search", &o)
	asJSON := fs.Bool("json", false, "")
	if err := c.parse(fs, args); err != nil {
		return err
	}
	if o.dir == "" {
		return &usageError{c.t.ErrNeedDir}
	}
	q, err := c.buildQuery(&o)
	if err != nil {
		return err
	}
	s, err := c.open(&o)
	if err != nil {
		return err
	}
	res := s.Search(q)
	if *asJSON {
		return c.searchJSON(s, res, !o.noDeep)
	}

	t := c.t
	for _, th := range res.Threads {
		fmt.Fprintf(c.stdout, t.CLIThreadLine+"  %s  %s  [%s]\n",
			day(th.Thread.First()), day(th.Thread.Last()),
			len(th.Thread.Messages), len(th.Matched), th.Thread.AttachmentCount(),
			clean(strings.Join(th.Thread.Participants(), ", ")),
			c.subject(th.Thread.Subject()),
			clean(strings.Join(th.Thread.Folders(), ", ")))
		for _, m := range th.Matched {
			line := fmt.Sprintf("    %s  %s  %s", m.Time.Local().Format("2006-01-02 15:04"),
				clean(m.Sender.String()), c.subject(m.Subject))
			if m.State != model.StateOK {
				line += "  (" + t.MessageStates[m.State.String()] + ")"
			}
			if note := app.HitNote(th.Hits[m.ID]); note != "" {
				line += "  — " + clean(note)
			}
			fmt.Fprintln(c.stdout, line)
		}
	}
	if len(res.Threads) == 0 {
		fmt.Fprintln(c.stderr, t.CLINoMatch)
	} else {
		fmt.Fprintf(c.stderr, t.CLISearchSummary+"\n", len(res.Threads), res.Messages)
	}
	if o.noDeep && q.NeedsDeep() {
		c.warn(t.CLINoDeep)
	}
	return nil
}

// clean is the gate every mail-derived string passes before it is printed.
func clean(s string) string { return app.SanitizeLine(s) }

func (c *cli) subject(s string) string {
	if s = clean(s); strings.TrimSpace(s) != "" {
		return s
	}
	return c.t.NoSubject
}

func day(t time.Time) string { return t.Local().Format("2006-01-02") }

// The JSON shape is a contract for scripts: add fields, never rename them.
type jsonResult struct {
	Query      string       `json:"query"`
	Root       string       `json:"root"`
	Deep       bool         `json:"deep"` // false: bodies were not searched
	Threads    int          `json:"threads"`
	Messages   int          `json:"messages"`
	TermCounts []jsonTerm   `json:"term_counts"`
	Results    []jsonThread `json:"results"`
}

type jsonTerm struct {
	Term  string `json:"term"`
	Field string `json:"field"`
	Count int    `json:"count"`
}

type jsonThread struct {
	ID           string        `json:"id"`
	Subject      string        `json:"subject"`
	First        time.Time     `json:"first"`
	Last         time.Time     `json:"last"`
	Messages     int           `json:"messages"`
	Matched      int           `json:"matched"`
	Attachments  int           `json:"attachments"`
	Participants []string      `json:"participants"`
	Folders      []string      `json:"folders"`
	Related      []string      `json:"related"`
	Hits         []jsonMessage `json:"hits"`
}

type jsonMessage struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"time"`
	From        string    `json:"from"`
	To          []string  `json:"to"`
	Cc          []string  `json:"cc"`
	Bcc         []string  `json:"bcc"`
	Subject     string    `json:"subject"`
	Folders     []string  `json:"folders"`
	Labels      []string  `json:"labels"`
	Attachments []string  `json:"attachments"`
	State       string    `json:"state"`
	Path        string    `json:"path"`
	Hits        []jsonHit `json:"matched_in"`
}

type jsonHit struct {
	Term     string `json:"term"`
	Location string `json:"location"`
	Detail   string `json:"detail,omitempty"`
}

func (c *cli) searchJSON(s *app.Session, res *app.SearchResult, deep bool) error {
	out := jsonResult{
		Query: res.Query.Raw, Root: s.Root, Deep: deep,
		Threads: len(res.Threads), Messages: res.Messages,
		TermCounts: []jsonTerm{}, Results: []jsonThread{},
	}
	for _, tc := range res.TermCounts {
		out.TermCounts = append(out.TermCounts, jsonTerm{Term: tc.Term.Text, Field: tc.Term.Field, Count: tc.Count})
	}
	addrs := func(as []model.Address) []string {
		list := make([]string, len(as))
		for i, a := range as {
			list[i] = a.String()
		}
		return list
	}
	for _, th := range res.Threads {
		jt := jsonThread{
			ID: th.Thread.ID, Subject: th.Thread.Subject(),
			First: th.Thread.First(), Last: th.Thread.Last(),
			Messages: len(th.Thread.Messages), Matched: len(th.Matched),
			Attachments:  th.Thread.AttachmentCount(),
			Participants: th.Thread.Participants(),
			Folders:      th.Thread.Folders(),
			Related:      append([]string{}, th.Thread.Related...),
		}
		for _, m := range th.Matched {
			jm := jsonMessage{
				ID: m.ID, Time: m.Time, From: m.Sender.String(),
				To: addrs(m.To), Cc: addrs(m.CC), Bcc: addrs(m.BCC),
				Subject:     m.Subject,
				Folders:     append([]string{}, m.Folders...),
				Labels:      append([]string{}, m.Labels...),
				Attachments: []string{},
				State:       m.State.String(),
				Path:        m.EMLPath,
				Hits:        []jsonHit{},
			}
			if jm.Path == "" {
				jm.Path = m.PartsDir
			}
			for _, a := range m.Attachments {
				jm.Attachments = append(jm.Attachments, a.Name)
			}
			for _, h := range th.Hits[m.ID] {
				jm.Hits = append(jm.Hits, jsonHit{Term: h.Term, Location: h.Loc.String(), Detail: h.Detail})
			}
			jt.Hits = append(jt.Hits, jm)
		}
		out.Results = append(out.Results, jt)
	}
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return fmt.Errorf("write JSON: %w", err)
	}
	return nil
}

func (c *cli) export(args []string) error {
	var o common
	fs := c.flagSet("export", &o)
	outDir := fs.String("o", "", "")
	matchedOnly := fs.Bool("matched-only", false, "")
	if err := c.parse(fs, args); err != nil {
		return err
	}
	switch {
	case o.dir == "":
		return &usageError{c.t.ErrNeedDir}
	case *outDir == "":
		return &usageError{c.t.ErrNeedOut}
	}
	q, err := c.buildQuery(&o)
	if err != nil {
		return err
	}
	// Exporting a whole mailbox by leaving out the query is far more likely
	// a mistake than an intention.
	if q.Empty() {
		return &usageError{c.t.ErrNeedQuery}
	}
	s, err := c.open(&o)
	if err != nil {
		return err
	}
	if o.noDeep && q.NeedsDeep() {
		c.warn(c.t.CLINoDeep)
	}
	res := s.Search(q)
	if len(res.Threads) == 0 {
		fmt.Fprintln(c.stderr, c.t.CLINoMatch)
		return nil
	}

	p := c.progress(c.t.CLIExporting)
	result, err := s.Export(c.ctx, res.Threads, app.ExportOptions{
		OutDir: *outDir, Query: q.Raw, Lang: string(c.t.Lang),
		MatchedOnly: *matchedOnly, Progress: p.update,
	})
	p.finish()
	// A partial export reports what was written as well as what failed.
	if result != nil {
		for _, w := range result.Warnings {
			c.warn(w)
		}
		fmt.Fprintf(c.stdout, c.t.CLIExportSummary+"\n", len(result.Threads), result.Files,
			app.HumanSize(result.Bytes), clean(*outDir))
		for _, tr := range result.Threads {
			fmt.Fprintln(c.stdout, clean(tr.Dir))
		}
	}
	return err
}

func (c *cli) check(args []string) error {
	var o common
	fs := c.flagSet("check", &o)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &usageError{err.Error()}
	}
	// "pmf check DIR" reads naturally, so accept it next to -d.
	if o.dir == "" && fs.NArg() == 1 {
		o.dir = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return &usageError{fmt.Sprintf(c.t.ErrExtraArg, fs.Arg(0))}
	}
	if o.dir == "" {
		return &usageError{c.t.ErrNeedDir}
	}
	o.noDeep = true // the report is about what is on disk, not about bodies
	s, err := c.open(&o)
	if err != nil {
		return err
	}
	for _, line := range s.HealthReport(c.t) {
		fmt.Fprintln(c.stdout, line)
	}
	return nil
}

func (c *cli) fixture(args []string) error {
	fs := flag.NewFlagSet("pmf fixture", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	seed := fs.Int64("seed", 1, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &usageError{err.Error()}
	}
	if fs.NArg() != 1 {
		return &usageError{c.t.ErrNeedFixture}
	}
	info, err := fixture.Generate(fs.Arg(0), fixture.Options{Seed: *seed})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, c.t.CLIFixtureDone+"\n", info.Root, info.Root)
	return nil
}
