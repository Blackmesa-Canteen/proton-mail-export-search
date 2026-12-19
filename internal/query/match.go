package query

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Match reports whether m satisfies the query and where each positive text
// alternative was found. d may be nil (not deep-indexed yet): body and nested
// locations are then skipped.
func (q *Query) Match(m *model.Message, d *model.DeepDoc) (bool, []Hit) {
	if q.Empty() {
		return true, nil
	}
	if !q.eval(m, d, nil) {
		return false, nil
	}
	return true, q.hits(m, d)
}

// eval decides the match. When counts is non-nil every counted alternative is
// evaluated even after the outcome is known, because TermCounts are defined
// per term regardless of the other clauses.
func (q *Query) eval(m *model.Message, d *model.DeepDoc, counts []int) bool {
	ok := true
	for i := range q.clauses {
		c := &q.clauses[i]
		if c.neg {
			if !ok {
				continue
			}
			for j := range c.alts {
				if c.alts[j].matches(m, d) {
					ok = false
					break
				}
			}
			if !ok && counts == nil {
				return false
			}
			continue
		}
		matched := false
		for j := range c.alts {
			a := &c.alts[j]
			if counts != nil && a.countIdx >= 0 {
				if a.matches(m, d) {
					counts[a.countIdx]++
					matched = true
				}
			} else if ok && !matched && a.matches(m, d) {
				matched = true
			}
		}
		if !matched {
			if counts == nil {
				return false
			}
			ok = false
		}
	}
	return ok
}

func (q *Query) hits(m *model.Message, d *model.DeepDoc) []Hit {
	var hits []Hit
	for i := range q.clauses {
		c := &q.clauses[i]
		if c.neg {
			continue
		}
		for j := range c.alts {
			if c.alts[j].kind == kindText {
				hits = c.alts[j].appendHits(hits, m, d)
			}
		}
	}
	return hits
}

func (a *alt) matches(m *model.Message, d *model.DeepDoc) bool {
	switch a.kind {
	case kindText:
		return a.matchText(m, d)
	case kindHasAtt:
		// Orphan .eml files have no metadata attachment list, so the MIME
		// tree is consulted as well when it is available.
		return m.NumAttachments > 0 || len(m.Attachments) > 0 || (d != nil && d.AttNames != "")
	case kindFailed:
		return m.State != model.StateOK
	case kindSent:
		return m.IsSent()
	case kindReceived:
		return m.Flags&1 != 0
	case kindAfter:
		return !m.Time.Before(a.when)
	case kindBefore:
		return m.Time.Before(a.when)
	}
	return false
}

// matchText checks the small blobs first; the header block and the body are
// by far the largest and are only scanned when nothing cheaper matched.
func (a *alt) matchText(m *model.Message, d *model.DeepDoc) bool {
	s, t, l := &m.Search, a.text, a.locs
	if l&bit(LocFrom) != 0 && strings.Contains(s.From, t) {
		return true
	}
	if l&bit(LocTo) != 0 && strings.Contains(s.To, t) {
		return true
	}
	if l&bit(LocCC) != 0 && strings.Contains(s.CC, t) {
		return true
	}
	if l&bit(LocBCC) != 0 && strings.Contains(s.BCC, t) {
		return true
	}
	if l&bit(LocReplyTo) != 0 && strings.Contains(s.ReplyTo, t) {
		return true
	}
	if l&bit(LocSubject) != 0 && strings.Contains(s.Subject, t) {
		return true
	}
	if l&bit(LocAttName) != 0 && strings.Contains(s.AttNames, t) {
		return true
	}
	if l&bit(LocFolder) != 0 {
		if _, ok := folderHit(m, t); ok {
			return true
		}
	}
	if l&bit(LocHeader) != 0 {
		// No suppression here: a header line that would be suppressed
		// implies its structured field matched above already.
		if _, ok := headerHit(s.Headers, t, 0); ok {
			return true
		}
	}
	if d != nil {
		if l&bit(LocBody) != 0 && strings.Contains(d.Body, t) {
			return true
		}
		if l&bit(LocNested) != 0 && strings.Contains(d.Nested, t) {
			return true
		}
		if l&bit(LocAttName) != 0 && strings.Contains(d.AttNames, t) {
			return true
		}
	}
	return false
}

func (a *alt) appendHits(hits []Hit, m *model.Message, d *model.DeepDoc) []Hit {
	s, t, l := &m.Search, a.text, a.locs
	term := a.term.Text

	var structured locMask
	field := func(loc Loc, blob string) {
		if l&bit(loc) != 0 && strings.Contains(blob, t) {
			structured |= bit(loc)
			hits = addHit(hits, term, loc, "")
		}
	}
	field(LocFrom, s.From)
	field(LocTo, s.To)
	field(LocCC, s.CC)
	field(LocBCC, s.BCC)
	field(LocReplyTo, s.ReplyTo)
	field(LocSubject, s.Subject)

	if l&bit(LocHeader) != 0 {
		if name, ok := headerHit(s.Headers, t, structured); ok {
			hits = addHit(hits, term, LocHeader, originalHeaderName(m, name))
		}
	}
	if d != nil {
		if l&bit(LocBody) != 0 && strings.Contains(d.Body, t) {
			hits = addHit(hits, term, LocBody, "")
		}
		if l&bit(LocNested) != 0 && strings.Contains(d.Nested, t) {
			hits = addHit(hits, term, LocNested, "")
		}
	}
	if l&bit(LocAttName) != 0 &&
		(strings.Contains(s.AttNames, t) || (d != nil && strings.Contains(d.AttNames, t))) {
		hits = addHit(hits, term, LocAttName, "")
	}
	if l&bit(LocFolder) != 0 {
		if name, ok := folderHit(m, t); ok {
			hits = addHit(hits, term, LocFolder, name)
		}
	}
	return hits
}

// addHit keeps one hit per (term, location): the same term can appear in
// several clauses, and the list is shown to the user as-is.
func addHit(hits []Hit, term string, loc Loc, detail string) []Hit {
	for i := range hits {
		if hits[i].Loc == loc && hits[i].Term == term {
			return hits
		}
	}
	return append(hits, Hit{Term: term, Loc: loc, Detail: detail})
}

// headerHit finds the first "name: value" line of the folded header blob
// whose value contains term, and returns the (folded) header name.
//
// Only values are searched: matching names would make words such as
// "received" or "list" hit nearly every message. Lines for From/To/Cc/Bcc/
// Reply-To/Subject are skipped when the corresponding bit is set in suppress, because
// that text was already reported from the structured field.
func headerHit(blob, term string, suppress locMask) (string, bool) {
	for off := 0; off < len(blob); {
		i := strings.Index(blob[off:], term)
		if i < 0 {
			return "", false
		}
		i += off
		start := strings.LastIndexByte(blob[:i], '\n') + 1
		end := len(blob)
		if n := strings.IndexByte(blob[i:], '\n'); n >= 0 {
			end = i + n
		}
		line := blob[start:end]
		colon := strings.Index(line, ": ")
		if colon < 0 {
			off = end + 1
			continue
		}
		if i < start+colon+2 {
			// The match begins inside the name; the value of the same
			// line may still contain the term further on.
			off = i + 1
			continue
		}
		name := line[:colon]
		if loc, ok := structuredHeader(name); ok && suppress&bit(loc) != 0 {
			off = end + 1
			continue
		}
		return name, true
	}
	return "", false
}

func structuredHeader(foldedName string) (Loc, bool) {
	switch foldedName {
	case "from":
		return LocFrom, true
	case "to":
		return LocTo, true
	case "cc":
		return LocCC, true
	case "bcc":
		return LocBCC, true
	case "reply-to":
		return LocReplyTo, true
	case "subject":
		return LocSubject, true
	}
	return 0, false
}

// originalHeaderName restores the spelling of a header name, which the search
// blob only has folded.
func originalHeaderName(m *model.Message, folded string) string {
	for i := range m.Headers {
		if strings.EqualFold(m.Headers[i].Name, folded) {
			return m.Headers[i].Name
		}
	}
	return folded
}

func folderHit(m *model.Message, term string) (string, bool) {
	for _, f := range m.Folders {
		if containsFold(f, term) {
			return f, true
		}
	}
	for _, f := range m.Labels {
		if containsFold(f, term) {
			return f, true
		}
	}
	return "", false
}

// containsFold reports whether Fold(h) contains the already folded needle.
// Folder names are not pre-folded in the model, and folding them for every
// message on every keystroke would allocate, so ASCII names are compared in
// place.
func containsFold(h, needle string) bool {
	for i := 0; i < len(h); i++ {
		if h[i] >= utf8.RuneSelf {
			return strings.Contains(model.Fold(h), needle)
		}
	}
	n := len(needle)
	for i := 0; i+n <= len(h); i++ {
		j := 0
		for ; j < n; j++ {
			c := h[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				break
			}
		}
		if j == n {
			return true
		}
	}
	return false
}

// TermCount is how many messages one positive text alternative matches on its
// own, ignoring every other clause.
type TermCount struct {
	Term  Term
	Count int
}

// Results is the outcome of running a query over a message set.
type Results struct {
	Hits       map[string][]Hit // message ID → where it matched; only matching messages are present
	TermCounts []TermCount      // same order as Query.Terms
}

// runBlock is how many messages a worker claims at a time: small enough to
// balance uneven message sizes, large enough that the shared counter is cold.
const runBlock = 512

// Run evaluates q over msgs in parallel. lookup returns the deep-search
// document of a message or nil when it is not indexed yet; lookup itself may
// be nil. It is called concurrently and only when q.NeedsDeep().
func Run(q *Query, msgs []*model.Message, lookup func(id string) *model.DeepDoc) *Results {
	if q.Empty() {
		hits := make(map[string][]Hit, len(msgs))
		for _, m := range msgs {
			if m != nil {
				hits[m.ID] = nil
			}
		}
		return &Results{Hits: hits}
	}
	if !q.needsDeep {
		lookup = nil
	}

	type matched struct {
		id   string
		hits []Hit
	}
	workers := min(runtime.GOMAXPROCS(0), (len(msgs)+runBlock-1)/runBlock)
	workers = max(workers, 1)
	found := make([][]matched, workers)
	counts := make([][]int, workers)

	var next atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]int, len(q.terms))
			var out []matched
			for {
				end := int(next.Add(runBlock))
				start := end - runBlock
				if start >= len(msgs) {
					break
				}
				for _, m := range msgs[start:min(end, len(msgs))] {
					if m == nil {
						continue
					}
					var d *model.DeepDoc
					if lookup != nil {
						d = lookup(m.ID)
					}
					if q.eval(m, d, local) {
						out = append(out, matched{m.ID, q.hits(m, d)})
					}
				}
			}
			found[w], counts[w] = out, local
		}()
	}
	wg.Wait()

	total := 0
	for _, f := range found {
		total += len(f)
	}
	res := &Results{
		Hits:       make(map[string][]Hit, total),
		TermCounts: make([]TermCount, len(q.terms)),
	}
	for _, f := range found {
		for _, mt := range f {
			res.Hits[mt.id] = mt.hits
		}
	}
	for i, t := range q.terms {
		res.TermCounts[i].Term = t
		for _, c := range counts {
			res.TermCounts[i].Count += c[i]
		}
	}
	return res
}
