// Package app is the pipeline shared by the command line and the terminal UI:
// open an export folder, index it, run queries, group hits into conversations
// and export them. It contains no terminal code so all of it can be tested
// directly.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/config"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/deep"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/output"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/query"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/scan"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/thread"
)

// Session is one opened export folder.
type Session struct {
	Root    string
	Scan    *scan.Result
	Threads []*model.Thread // most recent first
	Deep    *deep.Index

	// CacheDir is where the deep index is cached, "" when running without a
	// cache. CacheNote says why when the cache was wanted but is unavailable.
	CacheDir  string
	CacheNote string

	threads map[string]*model.Thread
}

// OpenOptions tunes Open.
type OpenOptions struct {
	NoCache  bool
	Progress func(done, total int) // scan progress, may be nil
}

// Open scans dir and rebuilds its conversations. Deep indexing is a separate
// step (BuildDeep) because it is slow and metadata search works without it.
func Open(ctx context.Context, dir string, opt OpenOptions) (*Session, error) {
	res, err := scan.Load(ctx, dir, scan.Options{Progress: opt.Progress})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	s := &Session{Root: res.Root, Scan: res, Threads: thread.Build(res.Messages)}
	s.threads = make(map[string]*model.Thread, len(s.Threads))
	for _, t := range s.Threads {
		s.threads[t.ID] = t
	}
	if !opt.NoCache {
		s.CacheDir, s.CacheNote = cacheDirFor(res.Root)
	}
	s.Deep = deep.Open(s.CacheDir)
	return s, nil
}

// cacheDirFor returns the cache directory to use for an export at root, or ""
// plus the reason when there is no safe one.
func cacheDirFor(root string) (dir, note string) {
	dir, err := config.CacheDir()
	if err != nil {
		return "", err.Error()
	}
	// The source is read-only: an export that happens to contain the cache
	// location (say, the home directory was pointed at) must not be written
	// into. Symlinks are resolved so a link cannot smuggle the cache inside.
	if within(resolve(dir), resolve(root)) {
		return "", fmt.Sprintf("cache directory %s is inside the export folder", dir)
	}
	return dir, ""
}

// resolve makes p absolute and resolves symlinks in its longest existing
// prefix; the cache directory usually does not exist yet.
func resolve(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	rest := ""
	for cur := abs; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// BuildDeep parses every message body for deep search. It blocks until done
// or ctx is cancelled. A non-nil error that is not ctx's is a warning only:
// the index is complete in memory, just not saved to the cache.
func (s *Session) BuildDeep(ctx context.Context, progress func(done, total int)) error {
	if err := s.Deep.Build(ctx, s.Scan.Messages, progress); err != nil {
		return fmt.Errorf("deep index: %w", err)
	}
	return nil
}

// Thread returns the conversation with the given ID, or nil.
func (s *Session) Thread(id string) *model.Thread { return s.threads[id] }

// ThreadHit is one conversation of a search result.
type ThreadHit struct {
	Thread  *model.Thread
	Matched []*model.Message       // the messages that matched, oldest first
	Hits    map[string][]query.Hit // message ID → where it matched
}

// SearchResult is a query's outcome grouped by conversation.
type SearchResult struct {
	Query      *query.Query
	Threads    []ThreadHit // most recent conversation first
	Messages   int         // matching messages over all threads
	TermCounts []query.TermCount
}

// Search runs q. A conversation is in the result when at least one of its
// messages matches. Body matches only cover what BuildDeep has indexed so far.
func (s *Session) Search(q *query.Query) *SearchResult {
	res := query.Run(q, s.Scan.Messages, s.Deep.Get)
	out := &SearchResult{Query: q, TermCounts: res.TermCounts}
	for _, t := range s.Threads {
		var th ThreadHit
		for _, m := range t.Messages {
			hits, ok := res.Hits[m.ID]
			if !ok {
				continue
			}
			if th.Hits == nil {
				th.Thread, th.Hits = t, map[string][]query.Hit{}
			}
			th.Matched = append(th.Matched, m)
			th.Hits[m.ID] = hits
		}
		if th.Thread != nil {
			out.Threads = append(out.Threads, th)
			out.Messages += len(th.Matched)
		}
	}
	return out
}

// Items turns search hits into export items. matchedOnly restricts each
// conversation to its matching messages; a conversation without any (one the
// user picked by hand, such as a related thread) is exported whole either way.
func Items(hits []ThreadHit, matchedOnly bool) []output.Item {
	items := make([]output.Item, 0, len(hits))
	for _, h := range hits {
		msgs := h.Thread.Messages
		if matchedOnly && len(h.Matched) > 0 {
			msgs = h.Matched
		}
		items = append(items, output.Item{Thread: h.Thread, Messages: msgs})
	}
	return items
}

// CountMessages is how many messages Items would export.
func CountMessages(hits []ThreadHit, matchedOnly bool) int {
	n := 0
	for _, it := range Items(hits, matchedOnly) {
		n += len(it.Messages)
	}
	return n
}

// HitNote renders hits as a short de-duplicated list such as
// "Cc, header (X-Original-To), body".
func HitNote(hits []query.Hit) string {
	var parts []string
	seen := map[string]bool{}
	for _, h := range hits {
		s := h.Loc.String()
		if h.Detail != "" {
			s += " (" + h.Detail + ")"
		}
		if !seen[s] {
			seen[s] = true
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

// MatchNotes builds output.Options.MatchNotes for a set of hits.
func MatchNotes(hits []ThreadHit) map[string]string {
	notes := map[string]string{}
	for _, h := range hits {
		for id, hs := range h.Hits {
			if n := HitNote(hs); n != "" {
				notes[id] = n
			}
		}
	}
	return notes
}

// ExportOptions describes one export.
type ExportOptions struct {
	OutDir      string
	Query       string // recorded in index.md
	Lang        string // language of index.md
	MatchedOnly bool
	Progress    func(done, total int)
}

// Export copies the given conversations to opt.OutDir. Like output.Export it
// can return a Result together with an error when only part of it succeeded.
func (s *Session) Export(ctx context.Context, hits []ThreadHit, opt ExportOptions) (*output.Result, error) {
	return output.Export(ctx, Items(hits, opt.MatchedOnly), output.Options{
		OutDir:     opt.OutDir,
		Query:      opt.Query,
		SourceRoot: s.Root,
		MatchNotes: MatchNotes(hits),
		Lang:       opt.Lang,
		Progress:   opt.Progress,
	})
}

// ReadTermFile reads search terms (typically addresses) from a file: one per
// line, surrounding whitespace trimmed, blank lines and lines starting with
// "#" ignored.
func ReadTermFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read term file: %w", err)
	}
	var terms []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		terms = append(terms, line)
	}
	if len(terms) == 0 {
		return nil, errors.New("read term file: " + path + " contains no terms")
	}
	return terms, nil
}

// QuoteTerm makes a term from a file safe to embed in a query. Quoting is
// what turns spaces, commas, a leading "-" and "field:" into literal text;
// the query language has no escape for a double quote itself, so those are
// dropped.
func QuoteTerm(term string) string {
	term = strings.ReplaceAll(term, `"`, "")
	if strings.ContainsAny(term, " \t,:") || strings.HasPrefix(term, "-") {
		return `"` + term + `"`
	}
	return term
}

// MergeTerms appends terms to a query string as one clause of alternatives,
// so the result reads "<q> AND (term1 OR term2 ...)".
func MergeTerms(q string, terms []string) string {
	quoted := make([]string, 0, len(terms))
	for _, t := range terms {
		if qt := QuoteTerm(t); qt != "" && qt != `""` {
			quoted = append(quoted, qt)
		}
	}
	if len(quoted) == 0 {
		return q
	}
	clause := strings.Join(quoted, ",")
	if strings.TrimSpace(q) == "" {
		return clause
	}
	return strings.TrimSpace(q) + " " + clause
}

// HumanSize formats a byte count for people.
func HumanSize(n int64) string {
	const unit = 1024
	switch {
	case n < unit:
		return fmt.Sprintf("%d B", n)
	case n < unit*unit:
		return fmt.Sprintf("%.1f KB", float64(n)/unit)
	case n < unit*unit*unit:
		return fmt.Sprintf("%.1f MB", float64(n)/(unit*unit))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(unit*unit*unit))
}
